package command

import (
	"context"
	"strings"
	"testing"

	"github.com/enola-labs/enola/pkg/bootstrap"
	"github.com/enola-labs/enola/pkg/check"
)

// hookEngine is the engine a hook builds for repo: the config it resolves, and no
// other.
func hookEngine(t *testing.T, repo string) *bootstrap.Engine {
	t.Helper()
	eng, _, err := (&Runner{}).newEngine(bootstrap.Options{ConfigPath: configForRepo(repo)})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// writeHookSnapshot writes repo's snapshot as a generate under the hook's config
// writes it, and returns the engine that did.
func writeHookSnapshot(t *testing.T, repo string) *bootstrap.Engine {
	t.Helper()
	eng := hookEngine(t, repo)
	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteGraph(); err != nil {
		t.Fatal(err)
	}
	return eng
}

// cancelled is a context no snapshot can be taken under: the walk stops at its first
// entry. A hook that answers under it answered from the snapshot on disk.
func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// The Stop hook grades the snapshot on disk while a generate would only arrive at it
// again, and what it grades is that snapshot's content: the cycle the session closed
// and committed, not an empty delta. A tree with anything uncommitted is snapshotted
// as before, whatever the hashes say.
func TestGradeQuietly_GradesTheSnapshotOnDiskOfACleanTree(t *testing.T) {
	repo := t.TempDir()
	writeFiles(t, repo, map[string]string{
		"go.mod": "module example.com/e2e\n\ngo 1.25\n",
		"a/a.go": "package a\n\nfunc A() string { return \"a\" }\n",
		"b/b.go": "package b\n\nimport \"example.com/e2e/a\"\n\nfunc B() string { return a.A() }\n",
	})
	commitAll(t, repo, "base")
	if err := writeHookSnapshot(t, repo).SetBaseline(repo); err != nil {
		t.Fatal(err)
	}

	// The session closes a cycle and commits it, and the snapshot of that tree is
	// written, as the MCP's generate_snapshot writes it.
	writeFiles(t, repo, map[string]string{
		"a/a.go": "package a\n\nimport \"example.com/e2e/b\"\n\nfunc A() string { return \"a\" + b.B() }\n",
	})
	commitAll(t, repo, "close the cycle")
	writeHookSnapshot(t, repo)

	r := &Runner{}
	verdict, _, ok := r.gradeQuietly(cancelled(), repo)
	if !ok {
		t.Fatal("the hook took a snapshot of a tree the one on disk already describes")
	}
	if !strings.Contains(verdict.Render(), "Cyclic dependency") {
		t.Errorf("the cycle in the snapshot on disk was not graded:\n%s", verdict.Render())
	}

	// Older than the baseline, the snapshot on disk would be declined as an inverted
	// pair, which a snapshot taken for the run never is.
	outDir := hookEngine(t, repo).OutputDir(repo)
	backdateSnapshot(t, outDir)
	if _, _, ok := r.gradeQuietly(cancelled(), repo); ok {
		t.Error("a snapshot older than the baseline was graded")
	}
	if verdict, _, ok := r.gradeQuietly(context.Background(), repo); !ok || verdict.Status == check.StatusIncomparable {
		t.Errorf("with the snapshot on disk older than the baseline the hook did not grade: ok=%v status=%v", ok, verdict.Status)
	}

	// Something uncommitted, and the snapshot of exactly that tree on disk. Its hashes
	// match, and they do not cover the test files a generate also reads.
	writeFiles(t, repo, map[string]string{"b/more.go": "package b\n\nfunc More() {}\n"})
	writeHookSnapshot(t, repo)
	if _, stale := snapshotIsCurrent(hookEngine(t, repo), []string{repo}); stale != "" {
		t.Fatalf("the snapshot is not current, so taking another proves nothing: %s", stale)
	}
	if _, _, ok := r.gradeQuietly(cancelled(), repo); ok {
		t.Fatal("a dirty tree was graded without a snapshot of its own, so the grade above proves nothing either")
	}
	if _, _, ok := r.gradeQuietly(context.Background(), repo); !ok {
		t.Error("a dirty tree was not graded at all")
	}
}
