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

func TestServePool_ReuseWaiterCapturesOwnHEAD(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	repo := t.TempDir()
	git := func(t *testing.T, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(t, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, "add", "a.txt")
	git(t, "commit", "-qm", "X")
	x := git(t, "rev-parse", "HEAD")

	p := &Pool{graphs: map[string]*pooledGraph{}, checks: map[any]*currentCheck{}}
	session := func() *Server {
		cfg := config.Default()
		eng, err := engine.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return &Server{eng: eng, cfg: cfg, pool: p}
	}
	owner, a, b := session(), session(), session()
	if _, err := owner.eng.GenerateSnapshot(t.Context(), repo, false); err != nil {
		t.Fatal(err)
	}
	g := owner.eng.Graph()
	p.graphs[graphKey(g.RepoPaths(), g.ExtractorVersion())] = &pooledGraph{g: g}
	args := generateSnapshotArgs{RepoPath: repo, NoCluster: true}
	if a.reuseGraph(args) == nil {
		t.Fatal("session A could not reuse the graph at X")
	}

	synctest.Test(t, func(t *testing.T) {
		// Hold A's check open while B joins at Y. Capturing after the wait
		// would give B Z; sharing A's capture would give it X.
		for _, current := range []bool{true, false} {
			check := &currentCheck{done: make(chan struct{})}
			p.checks[g.Key()] = check
			if current {
				git(t, "commit", "--allow-empty", "-qm", "Y")
			}
			want := git(t, "rev-parse", "HEAD")
			before := b.eng.Snapshot()
			reused := make(chan bool, 1)
			go func() { reused <- b.reuseGraph(args) != nil }()
			synctest.Wait()
			if len(reused) != 0 || b.eng.Snapshot() != before {
				t.Fatal("session B did not wait for the shared content check")
			}
			if current {
				git(t, "commit", "--allow-empty", "-qm", "Z")
			}
			check.current = current
			delete(p.checks, g.Key())
			close(check.done)
			if got := <-reused; got != current {
				t.Fatalf("reuse = %v, want shared result %v", got, current)
			}
			if !current {
				if b.eng.Snapshot() != before {
					t.Error("failed verification replaced B's snapshot")
				}
				continue
			}
			if snap, member := b.eng.Snapshot().Meta.Git, b.eng.MetaFor(repo).Git; snap == nil || member == nil ||
				snap.Commit != want || member.Commit != want {
				t.Errorf("B snapshot Git = %+v, member Git = %+v, want Y (%s), not X (%s) or Z", snap, member, want, x)
			}
		}
	})
	if !a.eng.Graph().Same(g) || !b.eng.Graph().Same(g) {
		t.Error("sessions no longer share the pooled graph")
	}
	for _, s := range []*Server{owner, a} {
		if s.eng.Snapshot().Meta.Git.Commit != x || s.eng.MetaFor(repo).Git.Commit != x {
			t.Error("B changed the pooled graph or A's Git baseline")
		}
	}
}
