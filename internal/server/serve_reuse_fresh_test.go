package server_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/enola-labs/enola/pkg/bootstrap"
)

// git runs one git command in repo with a fixed identity and no user config.
func gitIn(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo, "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

const staleNotice = "Snapshot may be stale"

// After a commit that changed no file, generate_snapshot reuses the held graph,
// which is current for the new HEAD: the "commit moved" notice must clear, or its
// remedy is the call that just ran. A session that holds the same graph and did not
// check it still sees the commit move.
func TestServe_ReusedGraphIsCurrentForTheNewCommit(t *testing.T) {
	s := startServed(t, bootstrap.ServeOptions{})
	gitIn(t, s.repo, "init", "-q", "-b", "main")
	gitIn(t, s.repo, "add", "-A")
	gitIn(t, s.repo, "commit", "-q", "-m", "base")

	a, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	a.generate(t, s.repo)
	if out := b.generate(t, s.repo); !strings.Contains(out, "Reused the graph") {
		t.Fatalf("the second session did not reuse the graph:\n%s", out)
	}

	gitIn(t, s.repo, "commit", "-q", "--allow-empty", "-m", "empty")
	if out := text(a.call(t, "query_facts", map[string]any{"kind": "module", "output_mode": "summary"})); !strings.Contains(out, "commit moved") {
		t.Fatalf("the commit was not noticed before the refresh:\n%s", out)
	}
	if out := a.generate(t, s.repo); !strings.Contains(out, "Reused the graph") {
		t.Fatalf("an empty commit made the graph rebuild instead of reuse:\n%s", out)
	}
	if out := text(a.call(t, "query_facts", map[string]any{"kind": "module", "output_mode": "summary"})); strings.Contains(out, staleNotice) {
		t.Errorf("the reused graph is still called stale after generate_snapshot:\n%s", out)
	}
	if out := text(b.call(t, "query_facts", map[string]any{"kind": "module", "output_mode": "summary"})); !strings.Contains(out, "commit moved") {
		t.Errorf("a session that did not refresh lost its notice:\n%s", out)
	}
}
