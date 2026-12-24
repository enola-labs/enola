package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
)

func TestServePool_ReuseWaiterUsesLeaderBaseline(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, tc := range []struct {
		name, warning string
		edit, commit  bool
	}{
		{"CommittedChange", "commit moved", true, true},
		{"UncommittedChange", "uncommitted changes", true, false},
		{"EmptyCommit", "commit moved", false, true},
		{"FailedCheck", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testReuseWaiter(t, tc.edit, tc.commit, tc.warning)
		})
	}
}

func testReuseWaiter(t *testing.T, edit, commit bool, warning string) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("a\n")
	git("add", "a.txt")
	git("commit", "-qm", "X")
	x := git("rev-parse", "HEAD")

	p := &Pool{graphs: map[string]*pooledGraph{}, checks: map[any]*currentCheck{}}
	session := func() *Server {
		cfg := config.Default()
		eng, err := engine.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		eng.SetGlobalReceipt(false)
		return &Server{eng: eng, cfg: cfg, pool: p, served: true}
	}
	owner, leader, waiter := session(), session(), session()
	if _, err := owner.eng.GenerateSnapshot(t.Context(), repo, false); err != nil {
		t.Fatal(err)
	}
	g := owner.eng.Graph()
	p.graphs[graphKey(g.RepoPaths(), g.ExtractorVersion())] = &pooledGraph{g: g}
	args := generateSnapshotArgs{RepoPath: repo, NoCluster: true}
	leader.eng.Adopt(g)
	waiter.eng.Adopt(g)
	notice := func() string {
		t.Helper()
		const payload = `{"facts":[]}`
		result := textResult(payload)
		callFreshness(t, waiter, "query_facts", result, nil)
		checkFreshnessJSON(t, result, payload)
		banner, _ := result.Meta["enola/freshness"].(string)
		return banner
	}
	if got := notice(); got != "" {
		t.Fatalf("unexpected warning at X: %q", got)
	}
	before, cached := waiter.eng.Snapshot(), waiter.freshAt

	// Verify at Y with the same content as pooled X. Delay publishing the
	// result until the waiter joins, after HEAD or the worktree may have changed.
	git("commit", "--allow-empty", "-qm", "Y")
	y := git("rev-parse", "HEAD")
	success := edit || commit
	if !success {
		write("drift before the walk\n")
	}
	result := p.current(leader.eng, g)
	view := leader.eng.PrepareReuse(result)
	if (view != nil) != success {
		t.Fatalf("leader reuse = %v, want %v", view != nil, success)
	}
	if view != nil {
		leader.eng.Adopt(view)
	}
	if !success {
		write("a\n") // A fresh walk would succeed, but the shared one failed.
	}
	if edit {
		write("changed after the walk\n")
	}
	if commit {
		git("commit", "--allow-empty", "-qam", "Z")
	}

	synctest.Test(t, func(t *testing.T) {
		check := &currentCheck{done: make(chan struct{})}
		p.checks[g.Key()] = check
		reused := make(chan bool, 1)
		go func() { reused <- waiter.reuseGraph(args) != nil }()
		synctest.Wait()
		if len(reused) != 0 || waiter.eng.Snapshot() != before {
			t.Error("waiter did not wait for the shared check")
		}
		check.result = result
		delete(p.checks, g.Key())
		close(check.done)
		if got := <-reused; got != success {
			t.Errorf("waiter reuse = %v, want %v", got, success)
		}
	})
	if !success {
		if waiter.eng.Snapshot() != before || waiter.freshAt != cached || waiter.snapshotsGenerated {
			t.Error("failed verification changed the waiter's snapshot or freshness cache")
		}
		return
	}
	if !waiter.freshAt.IsZero() || !waiter.snapshotsGenerated {
		t.Error("successful reuse did not invalidate the cache and mark the graph generated")
	}
	if waiter.eng.Snapshot() == before || waiter.eng.Snapshot() == leader.eng.Snapshot() {
		t.Error("waiter did not receive its own snapshot view")
	}
	checkBaseline := func(s *Server, want string) {
		t.Helper()
		if !s.eng.Graph().Same(g) {
			t.Error("session no longer shares the pooled graph")
		}
		if snap, member := s.eng.Snapshot().Meta.Git, s.eng.MetaFor(repo).Git; snap == nil || member == nil ||
			snap.Commit != want || member.Commit != want || snap.Dirty || member.Dirty {
			t.Errorf("snapshot Git = %+v, member Git = %+v, want clean %s", snap, member, want)
		}
	}
	checkBaseline(owner, x)
	checkBaseline(leader, y)
	checkBaseline(waiter, y)
	if got := notice(); !strings.Contains(got, warning) {
		t.Errorf("waiter freshness warning = %q, want %q", got, warning)
	}

	wantWaiter := y
	if edit {
		if waiter.reuseGraph(args) != nil {
			t.Error("subsequent reuse ignored real content drift")
		}
	} else {
		wantWaiter = git("rev-parse", "HEAD") // Z
		if waiter.reuseGraph(args) == nil {
			t.Fatal("empty commit prevented subsequent reuse")
		}
		if got := notice(); got != "" {
			t.Errorf("warning after verifying empty commit: %q", got)
		}
	}
	checkBaseline(owner, x)
	checkBaseline(leader, y)
	checkBaseline(waiter, wantWaiter)
}
