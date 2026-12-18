package command

import (
	"path/filepath"
	"strings"
	"testing"
)

// A read-only check grades the snapshot on disk while a generate would only arrive at
// it again, and what it grades is that snapshot's content: the layer the change
// crossed, not an empty delta. --write, a snapshot older than the baseline, and a tree
// with anything uncommitted take a snapshot as before.
func TestCheckGradesTheSnapshotOnDiskOfACleanTree(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	const reused = "grading the snapshot written"
	bin := buildEnola(t)
	repo, home := filepath.Join(t.TempDir(), "shop"), t.TempDir()
	writeFiles(t, repo, map[string]string{
		"go.mod":            "module example.com/shop\n\ngo 1.22\n",
		"web/w.go":          "package web\n\nimport \"example.com/shop/storage\"\n\nfunc Serve() int { return storage.Read() }\n",
		"storage/s.go":      "package storage\n\nfunc Read() int { return 1 }\n",
		"enola-intent.yaml": "layers:\n  - {name: web, paths: [\"web/**\"]}\n  - {name: storage, paths: [\"storage/**\"]}\n",
	})
	commitAll(t, repo, "base")
	check := func(args ...string) enolaRun {
		t.Helper()
		return runEnola(t, bin, repo, home, append(append([]string{"check", "--fail-on=layers"}, args...), repo)...)
	}

	if res := runEnola(t, bin, repo, home, "baseline", "pin", repo); res.code != 0 {
		t.Fatalf("baseline pin: exit %d\n%s", res.code, res.stderr)
	}
	if res := check(); res.code != 0 || !strings.Contains(res.stderr, reused) {
		t.Fatalf("an unchanged tree was not graded from the snapshot the pin wrote: exit %d\n%s%s", res.code, res.stdout, res.stderr)
	}

	// storage reaches up into web. The change is committed and the snapshot of that
	// tree is written.
	writeFiles(t, repo, map[string]string{
		"storage/leak.go": "package storage\n\nimport \"example.com/shop/web\"\n\nfunc Leak() int { return web.Serve() }\n",
	})
	commitAll(t, repo, "storage reaches up")
	if res := runEnola(t, bin, repo, home, "--generate", repo); res.code != 0 {
		t.Fatalf("--generate: exit %d\n%s", res.code, res.stderr)
	}
	res := check()
	if res.code != 1 || !strings.Contains(res.stdout, "Layer violation") {
		t.Fatalf("exit %d, want 1 for the layer the change crossed\n%s%s", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, reused) {
		t.Errorf("a snapshot was taken of a tree the one on disk already describes:\n%s", res.stderr)
	}

	if res := check("--write"); res.code != 1 || strings.Contains(res.stderr, reused) {
		t.Errorf("--write: exit %d, want 1 from a snapshot taken for the run\n%s", res.code, res.stderr)
	}

	// Older than the baseline, the snapshot on disk would be declined as an inverted
	// pair. The pin above is the baseline, and it was written after this says it was.
	backdateSnapshot(t, filepath.Join(repo, ".enola"))
	if res := check(); res.code != 1 || strings.Contains(res.stderr, reused) {
		t.Errorf("a snapshot older than the baseline: exit %d, want 1 from a snapshot taken for the run\n%s%s", res.code, res.stdout, res.stderr)
	}

	// Something uncommitted, and the snapshot of exactly that tree on disk. Its hashes
	// match, and they do not cover the test files a generate also reads.
	writeFiles(t, repo, map[string]string{"billing/b.go": "package billing\n\nfunc Bill() int { return 2 }\n"})
	if res := runEnola(t, bin, repo, home, "--generate", repo); res.code != 0 {
		t.Fatalf("--generate: exit %d\n%s", res.code, res.stderr)
	}
	if res := check(); res.code != 1 || strings.Contains(res.stderr, reused) {
		t.Errorf("a dirty tree: exit %d, want 1 from a snapshot taken for the run\n%s", res.code, res.stderr)
	}
}
