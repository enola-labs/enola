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

// gitRepoWithCommit makes a repository with one commit and returns its HEAD.
// The environment is pinned so the test does not depend on the machine's git
// config and cannot touch a real repository.
func gitRepoWithCommit(t *testing.T) (string, string) {
	t.Helper()
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+filepath.Join(t.TempDir(), "gitconfig"),
			"GIT_CONFIG_SYSTEM="+filepath.Join(t.TempDir(), "gitconfig"),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "init")
	return repo, run("rev-parse", "HEAD")
}

// A rerun over unchanged inputs keeps its snapshot id, and generated_at is RFC
// 3339 in whole seconds, so two builds in one second shared the cache key. The
// banner computed between them was served for up to freshTTL after the rebuild
// that made it wrong: every answer in that window warned about a graph that was
// current, and told the agent to run the call it had just made.
func TestFreshnessBanner_SameSecondRebuildRecomputes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	testpath.SetHome(t, t.TempDir())
	repo, head := gitRepoWithCommit(t)

	eng, err := engine.New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{eng: eng}

	// One build records the commit before an edit, seen from a tree that has
	// already moved: the banner says so.
	at := time.Now().UTC().Format(time.RFC3339)
	eng.SetSnapshot(&facts.Snapshot{Meta: facts.SnapshotMeta{
		SnapshotID: "same", GeneratedAt: at, RepoPath: repo,
		Git: &facts.GitInfo{Commit: strings.Repeat("0", 40)},
	}})
	if b := s.freshnessBanner(); !strings.Contains(b, "commit moved") {
		t.Fatalf("a snapshot whose commit is behind HEAD must be flagged, got %q", b)
	}

	// The rebuild that follows is inside the same second and finds no reason to
	// warn. Its key is identical to the one the stale banner was cached under.
	eng.SetSnapshot(&facts.Snapshot{Meta: facts.SnapshotMeta{
		SnapshotID: "same", GeneratedAt: at, RepoPath: repo,
		Git: &facts.GitInfo{Commit: head},
	}})
	if b := s.freshnessBanner(); b != "" {
		t.Errorf("the rebuild cleared the warning but the memo still served it: %q", b)
	}
}
