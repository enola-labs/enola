package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/facts"
)

func graphEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func graphRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

// Unloading a graph must let go of every reference the engine keeps to it, not only
// the published one: after a build, the scratch store is the published store. Missing
// it, an unloaded graph stays resident and a memory budget unloads nothing.
func TestAdopt_NilReleasesEveryReference(t *testing.T) {
	repo := graphRepo(t)
	e := graphEngine(t)
	if _, err := e.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	if err := e.WriteArtifacts(repo); err != nil {
		t.Fatal(err)
	}
	published := e.current.Load().store
	if e.store != published {
		t.Fatalf("precondition: the scratch store should be the published store")
	}
	e.Adopt(nil)
	if e.Graph() != nil {
		t.Error("the engine still serves a graph")
	}
	if e.store == published {
		t.Error("the scratch store still holds the unloaded graph")
	}
}

// A graph published by one engine is served by another as it is, and is current only
// while the tree it was built from is unchanged.
func TestGraph_SharedAndCurrent(t *testing.T) {
	repo := graphRepo(t)
	a := graphEngine(t)
	if _, err := a.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	g := a.Graph()
	b := graphEngine(t)
	b.Adopt(g)
	if b.Snapshot() != a.Snapshot() || !b.Graph().Same(g) {
		t.Fatal("the adopting engine does not serve the same graph")
	}
	abs, _ := filepath.Abs(repo)
	if got := g.RepoPaths(); len(got) != 1 || got[0] != abs {
		t.Errorf("RepoPaths = %v, want [%s]", got, abs)
	}
	if !b.Current(g) {
		t.Error("an unchanged tree is not current")
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b.Current(g) {
		t.Error("a tree with a new file is still current")
	}
}

func graphGitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	repo := graphRepo(t)
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "add", "a.txt")
	gitIn(t, repo, "commit", "-qm", "initial")
	return repo
}

func TestGraph_ReuseRefreshesGit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := graphGitRepo(t)
	e := graphEngine(t)
	if _, err := e.GenerateSnapshot(t.Context(), repo, false); err != nil {
		t.Fatal(err)
	}
	// A matching receipt from a different process still describes the old HEAD.
	if err := e.WriteGlobalReceipt(); err != nil {
		t.Fatal(err)
	}
	e.SetGlobalReceipt(false)
	g := e.Graph()
	old := e.Snapshot()
	oldGit := old.Meta.Git
	oldMember := g.b.members[repo].Git
	commit := oldGit.Commit
	gitIn(t, repo, "commit", "--allow-empty", "-qm", "advance")
	head := gitInfo(repo, e.cfg.Output.Dir)

	// An in-flight reader can keep the original bundle across both swaps.
	var readers sync.WaitGroup
	readers.Go(func() {
		for range 100 {
			if old.Meta.Git != oldGit || oldGit.Commit != commit ||
				g.b.members[repo].Git != oldMember || oldMember.Commit != commit {
				t.Error("reuse mutated published Git metadata")
				return
			}
		}
	})
	defer readers.Wait()
	for range 2 {
		view := e.PrepareReuse(e.CheckReuse(e.Graph()))
		if view == nil || view.b.snapshot == old || view.b.reuseOf != g.b {
			t.Fatal("expected a fresh view of the original graph")
		}
		e.Adopt(view)
		if !g.Same(view) || g.Key() != view.Key() || g.b.store != view.b.store ||
			g.SnapshotID() != view.SnapshotID() || old.Meta.GeneratedAt != e.Snapshot().Meta.GeneratedAt {
			t.Fatal("refresh changed the graph identity, store or generation time")
		}
		if *e.Snapshot().Meta.Git != *head || *e.MetaFor(repo).Git != *head {
			t.Fatal("snapshot and member must both describe the new HEAD")
		}
	}
	if old.Meta.Git.Commit != commit || g.b.members[repo].Git.Commit != commit {
		t.Fatal("original graph no longer describes the original commit")
	}
	if st := e.Staleness(24*time.Hour, time.Now()); st.Stale() {
		t.Fatalf("matching receipt overrode refreshed Git metadata: %+v", st)
	}
	if st := e.Staleness(24*time.Hour, time.Now().Add(48*time.Hour)); !st.TooOld {
		t.Error("reuse suppressed the age warning")
	}
}

func TestGraph_ReuseMissingGitPreservesSessionBaseline(t *testing.T) {
	repo := graphGitRepo(t)
	e := graphEngine(t)
	e.SetGlobalReceipt(false)
	if _, err := e.GenerateSnapshot(t.Context(), repo, false); err != nil {
		t.Fatal(err)
	}
	pooled := e.Graph()
	original := *e.Snapshot().Meta.Git
	other := graphEngine(t)
	other.SetGlobalReceipt(false)
	other.Adopt(pooled)
	gitIn(t, repo, "commit", "--allow-empty", "-qm", "advance")
	head := gitInfo(repo, e.cfg.Output.Dir)
	if head == nil || head.Commit == original.Commit {
		t.Fatal("expected HEAD to advance")
	}
	reuse := func(t *testing.T, session *Engine, check ReuseCheck, want facts.GitInfo) {
		t.Helper()
		view := session.PrepareReuse(check)
		if !view.Same(pooled) || view.b.store != pooled.b.store {
			t.Fatal("expected verified reuse of the pooled graph and store")
		}
		session.Adopt(view)
		if snap, member := session.Snapshot().Meta.Git, session.MetaFor(repo).Git; snap == nil || member == nil ||
			*snap != want || *member != want {
			t.Errorf("snapshot Git = %+v, member Git = %+v, want %+v", snap, member, want)
		}
	}
	reuse(t, e, e.CheckReuse(pooled), *head)
	t.Run("Git unavailable", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if gitInfo(repo, e.cfg.Output.Dir) != nil {
			t.Fatal("expected Git capture to fail")
		}
		// Only the leader has verified the new HEAD. The waiter must not inherit it.
		check := e.CheckReuse(pooled)
		reuse(t, e, check, *head)
		reuse(t, other, check, original)
	})
	if *pooled.b.snapshot.Meta.Git != original || *pooled.b.members[repo].Git != original {
		t.Error("reuse changed the pooled baseline")
	}
	if st := e.Staleness(time.Hour, time.Now()); st.Stale() {
		t.Errorf("stale after Git recovered: %+v", st)
	}
	if st := other.Staleness(time.Hour, time.Now()); len(st.Changed) != 1 || st.Changed[0].Reason != "commit moved" {
		t.Errorf("waiter lost its original baseline after Git recovered: %+v", st)
	}
}

func TestGraph_ReuseWithoutGitRepository(t *testing.T) {
	repo := graphRepo(t)
	e := graphEngine(t)
	if _, err := e.GenerateSnapshot(t.Context(), repo, false); err != nil {
		t.Fatal(err)
	}
	g := e.Graph()
	view := e.PrepareReuse(e.CheckReuse(g))
	if !view.Same(g) || view.b.snapshot.Meta.Git != nil || view.b.members[repo].Git != nil {
		t.Fatal("expected verified reuse without Git metadata")
	}
}

func TestGraph_ReuseRetainsDrift(t *testing.T) {
	first, second := graphGitRepo(t), graphGitRepo(t)
	writeTree(t, first, map[string]string{"a.txt": "indexed\n"})
	e := graphEngine(t)
	e.SetGlobalReceipt(false)
	if _, err := e.GenerateCluster(t.Context(), []string{first, second}, false); err != nil {
		t.Fatal(err)
	}
	if !e.MetaFor(first).Git.Dirty {
		t.Fatal("first member should have been indexed dirty")
	}
	gitIn(t, first, "commit", "-qam", "indexed")
	view := e.PrepareReuse(e.CheckReuse(e.Graph()))
	if view == nil {
		t.Fatal("committing indexed content prevented reuse")
	}
	e.Adopt(view)
	if e.MetaFor(first).Git.Dirty || e.Staleness(time.Hour, time.Now()).Stale() {
		t.Fatal("the committed member should now be clean")
	}
	writeTree(t, first, map[string]string{"a.txt": "changed\n"})
	if e.PrepareReuse(e.CheckReuse(view)) != nil {
		t.Error("a real content change allowed reuse")
	}
	if st := e.Staleness(time.Hour, time.Now()); len(st.Changed) != 1 ||
		st.Changed[0].Label != e.MetaFor(first).Label() || st.Changed[0].Reason != "uncommitted changes" {
		t.Fatalf("expected newly dirty first member, got %+v", st)
	}
}

// Engines sharing a drift memo hash a file once between them.
func TestDriftMemo_SharedBetweenEngines(t *testing.T) {
	requireMemo(t)
	repo := graphRepo(t)
	a := graphEngine(t)
	if _, err := a.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	memo := NewDriftMemo()
	// An hour from now every file's change time has settled, so the memo trusts it.
	memo.m.clock = func() time.Time { return time.Now().Add(time.Hour) }
	a.UseDriftMemo(memo)
	b := graphEngine(t)
	b.UseDriftMemo(memo)
	g := a.Graph()
	a.Current(g)
	reads := memo.m.reads.Load()
	b.Adopt(g)
	b.Current(g)
	if got := memo.m.reads.Load(); got != reads {
		t.Errorf("the second engine read %d files the first had hashed", got-reads)
	}
}

// A baseline outlives its graph, and applies only to the build it was taken from: a
// later build of the same facts records its own, newer, commit.
func TestGraph_GitBaseline(t *testing.T) {
	repo := graphGitRepo(t)
	e := graphEngine(t)
	e.SetGlobalReceipt(false)
	if _, err := e.GenerateSnapshot(t.Context(), repo, false); err != nil {
		t.Fatal(err)
	}
	g := e.Graph()
	if base := g.GitBaseline(); base.git != nil || g.WithGitBaseline(base) != g {
		t.Error("a graph nobody reused has a baseline of its own")
	}
	built := *e.Snapshot().Meta.Git
	gitIn(t, repo, "commit", "--allow-empty", "-qm", "advance")
	head := gitInfo(repo, e.cfg.Output.Dir)
	base := e.PrepareReuse(e.CheckReuse(g)).GitBaseline()

	view := g.WithGitBaseline(base)
	if !view.Same(g) || view.b.store != g.b.store {
		t.Fatal("the baseline changed which graph it is")
	}
	if *view.b.snapshot.Meta.Git != *head || *view.b.members[repo].Git != *head {
		t.Error("the view is not at the verified HEAD")
	}
	if *g.b.snapshot.Meta.Git != built || *g.b.members[repo].Git != built {
		t.Error("the baseline changed the shared graph")
	}

	later := *g.b
	snap := *later.snapshot
	snap.Meta.GeneratedAt = "2100-01-01T00:00:00Z"
	later.snapshot = &snap
	if other := (&Graph{b: &later}); other.WithGitBaseline(base) != other {
		t.Error("the baseline was applied to another build")
	}
}

// Every member of a cluster keeps the commit it was verified at.
func TestGraph_GitBaselineCoversClusterMembers(t *testing.T) {
	a, b := graphGitRepo(t), graphGitRepo(t)
	e := graphEngine(t)
	e.SetGlobalReceipt(false)
	if _, err := e.GenerateSnapshot(t.Context(), a, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.GenerateSnapshot(t.Context(), b, true); err != nil {
		t.Fatal(err)
	}
	g := e.Graph()
	gitIn(t, a, "commit", "--allow-empty", "-qm", "advance")
	gitIn(t, b, "commit", "--allow-empty", "-qm", "advance")
	base := e.PrepareReuse(e.CheckReuse(g)).GitBaseline()

	e.Adopt(nil) // unloaded
	e.Adopt(g.WithGitBaseline(base))
	if st := e.Staleness(24*time.Hour, time.Now()); st.Stale() {
		t.Errorf("stale at the verified commits: %+v", st)
	}
	gitIn(t, a, "commit", "--allow-empty", "-qm", "again")
	if st := e.Staleness(24*time.Hour, time.Now()); len(st.Changed) != 1 {
		t.Errorf("a's later commit was not reported alone: %+v", st)
	}
}
