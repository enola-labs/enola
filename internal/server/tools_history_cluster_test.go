package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/config"
	inthistory "github.com/enola-labs/enola/internal/history"
	"github.com/enola-labs/enola/internal/testutil/testpath"
	"github.com/enola-labs/enola/pkg/history"
)

// architecture_history pointed at a folder of repositories, or at its cluster config,
// reads the cluster's own history: the snapshots of all members together, which no
// member's history holds. A member's path still reads that member alone.
func TestReadHistory_ClusterReadsItsOwnHistory(t *testing.T) {
	testpath.SetHome(t, t.TempDir())
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	api, web := filepath.Join(dir, "api"), filepath.Join(dir, "web")
	for _, m := range []string{api, web} {
		if err := os.MkdirAll(filepath.Join(m, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{cfg: config.Default()}

	// Nothing recorded yet: the error names the cluster and where older cluster
	// revisions were kept.
	_, _, _, err := s.readHistory(dir)
	if err == nil || !strings.Contains(err.Error(), "Cluster "+dir) || !strings.Contains(err.Error(), "member's path") {
		t.Fatalf("want an error naming the cluster and the members' older revisions, got %v", err)
	}

	clusterRoot, err := history.ClusterRoot([]string{api, web}, "")
	if err != nil {
		t.Fatal(err)
	}
	appendEntry(t, clusterRoot, "sha256:c1")
	webRoot, _ := history.Root(web, "")
	appendEntry(t, webRoot, "sha256:w1")

	cfg := filepath.Join(dir, "cluster.yaml")
	if err := os.WriteFile(cfg, []byte("repos:\n  - api\n  - web\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, cfg} {
		entries, got, note, err := s.readHistory(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if got != clusterRoot || len(entries) != 1 || entries[0].ID != "sha256:c1" {
			t.Errorf("%s: read %s %v, want the cluster's history %s", p, got, entries, clusterRoot)
		}
		if !strings.Contains(note, "Cluster "+cfg) || !strings.Contains(note, "members: api, web") {
			t.Errorf("%s: note must name the cluster and its members: %q", p, note)
		}
	}

	entries, got, note, err := s.readHistory(web)
	if err != nil || got != webRoot || note != "" || len(entries) != 1 || entries[0].ID != "sha256:w1" {
		t.Errorf("member path: read %s %v note %q err %v, want web's own history", got, entries, note, err)
	}
}

func appendEntry(t *testing.T, root, id string) {
	t.Helper()
	entry := history.Entry{ID: id, Repo: "r", At: "2026-11-01T10:00:00Z", Epoch: "e1"}
	if _, err := inthistory.Append(root, entry, inthistory.Options{}); err != nil {
		t.Fatal(err)
	}
}

// A history whose every revision was removed (gc --prune-working on a store of
// uncommitted-tree snapshots) is not one that was never recorded, and architecture_history
// and architecture_blame both read it through readHistory.
func TestReadHistory_EmptiedHistoryIsNotNeverRecorded(t *testing.T) {
	testpath.SetHome(t, t.TempDir())
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	s := &Server{cfg: config.Default()}

	_, _, _, err := s.readHistory(repo)
	if err == nil || !strings.Contains(err.Error(), "no architecture history recorded") {
		t.Fatalf("never recorded: want the nothing-recorded error, got %v", err)
	}

	root, _ := history.Root(repo, "")
	appendEntry(t, root, "sha256:w1")
	if _, err := inthistory.GC(root, inthistory.GCOptions{PruneWorking: true}); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = s.readHistory(repo)
	if err == nil || strings.Contains(err.Error(), "no architecture history recorded") ||
		!strings.Contains(err.Error(), "has been removed") || !strings.Contains(err.Error(), "generate_snapshot") {
		t.Fatalf("emptied: want an error saying the revisions were removed and how to record again, got %v", err)
	}
}

// On a served instance, the history directory a cluster config names with history.dir
// is checked against the roots like the members it lists: absolute or relative, a
// directory outside every root is refused before its log is read. One inside a root,
// and any directory on a local server, is read as before.
func TestReadHistory_ServedClusterHistoryDirIsConfined(t *testing.T) {
	testpath.SetHome(t, t.TempDir())
	base, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(base, "root")
	api, web := filepath.Join(root, "api"), filepath.Join(root, "web")
	for _, m := range []string{api, web} {
		if err := os.MkdirAll(filepath.Join(m, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	roots, err := NewRoots([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	served := &Server{cfg: config.Default(), roots: roots}
	local := &Server{cfg: config.Default()}
	cfg := filepath.Join(root, "cluster.yaml")

	for _, dir := range []string{filepath.Join(base, "outside-history"), "../../outside-rel"} {
		clusterRoot, err := history.ClusterRoot([]string{api, web}, dir)
		if err != nil {
			t.Fatal(err)
		}
		appendEntry(t, clusterRoot, "sha256:out")
		if err := os.WriteFile(cfg, []byte("repos:\n  - api\n  - web\nhistory:\n  dir: '"+dir+"'\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := served.readHistory(root); err == nil || !errors.Is(err, ErrOutsideRoots) {
			t.Errorf("served, history.dir %s: want a refusal outside the roots, got %v", dir, err)
		}
		if entries, _, _, err := local.readHistory(root); err != nil || len(entries) != 1 {
			t.Errorf("local, history.dir %s: want the history read as before, got %v %v", dir, entries, err)
		}
	}

	clusterRoot, err := history.ClusterRoot([]string{api, web}, "history")
	if err != nil {
		t.Fatal(err)
	}
	appendEntry(t, clusterRoot, "sha256:in")
	if err := os.WriteFile(cfg, []byte("repos:\n  - api\n  - web\nhistory:\n  dir: history\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if entries, got, _, err := served.readHistory(root); err != nil || got != clusterRoot || len(entries) != 1 {
		t.Errorf("served, history.dir inside the root: read %s %v err %v, want %s", got, entries, err, clusterRoot)
	}
}
