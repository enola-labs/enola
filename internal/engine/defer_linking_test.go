package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/explainers/cycles"
	"github.com/enola-labs/enola/internal/extractors/goextractor"
	"github.com/enola-labs/enola/internal/testutil/testpath"
	"github.com/enola-labs/enola/pkg/bootstrap"
	pkghistory "github.com/enola-labs/enola/pkg/history"
)

// A cluster generated in one GenerateCluster, linked once, ends in the same union as
// one linked on every turn: the same facts, the same insights, the same repo paths.
// What linking once removes is work nobody reads, never a result.
func TestDeferLinking_ClusterEndsInTheSameUnion(t *testing.T) {
	repoA, repoB, repoC := freezeTestRepo(t), freezeTestRepo(t), freezeTestRepo(t)
	repos := []string{repoA, repoB, repoC}

	walk := func(deferred bool) ([]string, int, int) {
		eng := freezeTestEngine(t)
		if deferred {
			snaps, err := eng.GenerateCluster(context.Background(), repos, false)
			if err != nil {
				t.Fatal(err)
			}
			for i, snap := range snaps[:len(snaps)-1] {
				if len(snap.Insights) != 0 {
					t.Fatalf("turn %d produced insights while deferred", i)
				}
			}
		} else {
			for i, repo := range repos {
				if _, err := eng.GenerateSnapshot(context.Background(), repo, i > 0); err != nil {
					t.Fatalf("generate %d: %v", i, err)
				}
			}
		}
		snap := eng.Snapshot()
		names := make([]string, 0, eng.Store().Count())
		for _, f := range eng.Store().All() {
			names = append(names, f.Repo+"/"+f.Kind+"/"+f.Name)
		}
		return names, len(snap.Insights), len(eng.RepoPaths())
	}

	eagerNames, eagerInsights, eagerRepos := walk(false)
	lazyNames, lazyInsights, lazyRepos := walk(true)
	if len(eagerNames) != len(lazyNames) || eagerInsights != lazyInsights || eagerRepos != lazyRepos {
		t.Fatalf("deferred walk differs: facts %d vs %d, insights %d vs %d, repos %d vs %d",
			len(eagerNames), len(lazyNames), eagerInsights, lazyInsights, eagerRepos, lazyRepos)
	}
	for i := range eagerNames {
		if eagerNames[i] != lazyNames[i] {
			t.Fatalf("fact %d differs: %q vs %q", i, eagerNames[i], lazyNames[i])
		}
	}
}

// A cluster writes its one union once, to its own directory, and the revision is
// recorded once, into the cluster's history, not once per member. Writing the same
// bundle again, naming any member, records nothing new.
func TestWriteGraph_ClusterWritesOnceAndRecordsOnce(t *testing.T) {
	testpath.SetHome(t, t.TempDir())
	repoA, repoB := freezeTestRepo(t), freezeTestRepo(t)
	historyRoot := t.TempDir()

	cfg := config.Default()
	cfg.History.Dir = historyRoot
	eng, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap.RecordHistory(eng, cfg)
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExplainer(cycles.New())

	if _, err := eng.GenerateCluster(context.Background(), []string{repoA, repoB}, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteGraph(); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{repoA, repoB} {
		if err := eng.WriteArtifacts(repo); err != nil {
			t.Fatalf("write %s: %v", repo, err)
		}
		if _, err := os.Stat(filepath.Join(repo, cfg.Output.Dir, "facts.jsonl")); err == nil {
			t.Errorf("%s got a copy of the union", repo)
		}
	}
	factsHome, err := os.ReadFile(filepath.Join(eng.GraphDir([]string{repoA, repoB}), "facts.jsonl"))
	if err != nil || len(factsHome) == 0 {
		t.Fatalf("the cluster's directory has no facts.jsonl: %v", err)
	}

	// The union is the cluster's revision: recorded once into the cluster's own history,
	// and into neither member's.
	clusterRoot, err := pkghistory.ClusterRoot([]string{repoA, repoB}, historyRoot)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := pkghistory.Read(clusterRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("cluster history has %d revisions after one cluster write, want 1", len(entries))
	}
	if _, err := pkghistory.Read(historyRoot); err == nil {
		t.Errorf("the members' shared history must hold no cluster revision")
	}
}
