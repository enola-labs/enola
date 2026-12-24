package server

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/testutil/testpath"
)

func writeRestorable(t *testing.T, id string, at time.Time) string {
	t.Helper()
	dir := t.TempDir()
	line, _ := json.Marshal(facts.Fact{Kind: facts.KindModule, Name: "m", File: "m"})
	if err := os.WriteFile(filepath.Join(dir, "facts.jsonl"), append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(facts.SnapshotMeta{SnapshotID: id, GeneratedAt: at.UTC().Format(time.RFC3339)})
	if err := os.WriteFile(filepath.Join(dir, "snapshot.meta.json"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The banner is cached for a few seconds because it shells out to git. The cache was not
// tied to the graph, so the calls right after generate_snapshot were told the graph they
// had just replaced was a day old.
func TestFreshnessBanner_NewSnapshotIsNotServedTheOldBanner(t *testing.T) {
	testpath.SetHome(t, t.TempDir())
	eng, err := engine.New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{eng: eng}

	if err := eng.RestoreFromDir(writeRestorable(t, "old", time.Now().Add(-48*time.Hour)), nil, "r"); err != nil {
		t.Fatal(err)
	}
	if b := s.freshnessBanner(); !strings.Contains(b, "old") {
		t.Fatalf("a two-day-old graph must be flagged, got %q", b)
	}

	if err := eng.RestoreFromDir(writeRestorable(t, "new", time.Now()), nil, "r"); err != nil {
		t.Fatal(err)
	}
	if b := s.freshnessBanner(); b != "" {
		t.Errorf("a graph loaded a moment ago got the previous graph's banner: %q", b)
	}
}

// TestFreshnessBanner_ReusedGraphAdoptsPresentCommit is the enola-labs/enola#855
// regression: a reused graph whose HEAD moved without a file change must stop reading
// as "commit moved" once the reuse re-records the present commit.
func TestFreshnessBanner_ReusedGraphAdoptsPresentCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	testpath.SetHome(t, t.TempDir())

	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "init")

	eng, err := engine.New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	eng.SetSnapshot(&facts.Snapshot{Meta: facts.SnapshotMeta{
		RepoPath:    repo,
		GeneratedAt: now.Format(time.RFC3339),
		Git:         &facts.GitInfo{Commit: "0000000000000000000000000000000000000000"},
	}})
	if err := eng.WriteGlobalReceipt(); err != nil {
		t.Fatalf("write receipt: %v", err)
	}
	s := &Server{eng: eng}

	// HEAD moves with no file change: the recorded commit is now behind.
	git("commit", "-q", "--allow-empty", "-m", "two")

	if b := s.freshnessBanner(); !strings.Contains(b, "commit moved") {
		t.Fatalf("precondition: moved HEAD should read 'commit moved', got %q", b)
	}

	// The reuse path re-records the present commit and drops the cached banner.
	if err := eng.RefreshReceiptCommit(); err != nil {
		t.Fatalf("refresh receipt: %v", err)
	}
	s.invalidateFreshness()

	if b := s.freshnessBanner(); strings.Contains(b, "commit moved") {
		t.Errorf("reused graph still read 'commit moved': %q", b)
	}
}
