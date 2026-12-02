package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runEnolaStdout runs the binary and returns stdout and stderr apart, failing on a
// non-zero exit.
func runEnolaStdout(t *testing.T, bin, home, workDir string, args ...string) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = workDir
	cmd.Env = sandboxEnv(home)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("enola %s: %v\n%s", strings.Join(args, " "), err, errOut.String())
	}
	return out.String(), errOut.String()
}

// keepFacts copies a snapshot's facts.jsonl alone into a directory of its own, as a
// consumer keeps it, and returns that directory.
func keepFacts(t *testing.T, graphDir string) string {
	t.Helper()
	kept := t.TempDir()
	data, err := os.ReadFile(filepath.Join(graphDir, "facts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "facts.jsonl"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return kept
}

// impact, flows and endpoint answer from a kept facts.jsonl exactly as they answer
// over the working tree, after the repositories are gone.
func TestStoredSnapshot_AnswersAsTheWorkingTreeDoes(t *testing.T) {
	bin := enolaBinary(t)
	home := t.TempDir()
	cluster := filepath.Join(t.TempDir(), "services")
	for _, name := range []string{"api", "consumer"} {
		repo := copyFixture(t, "go_httpclient_multirepo/"+name, filepath.Join(cluster, name))
		cmd := exec.Command("git", "-C", repo, "init", "-q")
		cmd.Env = sandboxEnv(home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
	}
	runEnolaStdout(t, bin, home, cluster, "--generate", ".")
	graphs, _ := filepath.Glob(filepath.Join(home, ".enola", "graphs", "*", "facts.jsonl"))
	if len(graphs) != 1 {
		t.Fatalf("want one cluster graph under the sandbox home, got %v", graphs)
	}
	kept := keepFacts(t, filepath.Dir(graphs[0]))

	queries := [][]string{
		{"impact", "--json", "getThing"},
		{"flows", "--json"},
		{"endpoint", "--json", "/v1/things"},
	}
	want := make([]string, len(queries))
	for i, q := range queries {
		want[i], _ = runEnolaStdout(t, bin, home, cluster, append(q, "cluster.yaml")...)
		// Equal to an empty answer proves nothing.
		if !strings.Contains(want[i], "/v1/things") && !strings.Contains(want[i], "getThing") {
			t.Fatalf("%s over the working tree names neither the route nor its caller:\n%s", q[0], want[i])
		}
	}
	if err := os.RemoveAll(cluster); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	for i, q := range queries {
		args := append([]string{q[0], "--facts", kept}, q[1:]...)
		got, stderr := runEnolaStdout(t, bin, home, elsewhere, args...)
		if got != want[i] {
			t.Errorf("%s from the kept facts differs from the working tree's answer\nkept:\n%s\ntree:\n%s", q[0], got, want[i])
		}
		if !strings.Contains(stderr, "answering from the snapshot in "+kept) {
			t.Errorf("%s does not say where it answered from:\n%s", q[0], stderr)
		}
	}
}

// plan answers from a kept snapshot with the declarations compiled into it, and
// refuses a patch, which it would evaluate over a working tree it does not have.
func TestStoredSnapshot_Plan(t *testing.T) {
	bin := enolaBinary(t)
	home := t.TempDir()
	repo := copyFixture(t, "go_httpclient_multirepo/api", filepath.Join(t.TempDir(), "api"))
	runEnolaStdout(t, bin, home, repo, "--generate", ".")
	kept := keepFacts(t, filepath.Join(repo, ".enola"))

	targets := func(doc string) string {
		t.Helper()
		var report struct {
			Targets json.RawMessage `json:"targets"`
		}
		if err := json.Unmarshal([]byte(doc), &report); err != nil {
			t.Fatalf("plan --json: %v\n%s", err, doc)
		}
		return string(report.Targets)
	}
	tree, _ := runEnolaStdout(t, bin, home, repo, "plan", "--json", "--paths", "server.go", ".")
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	stored, _ := runEnolaStdout(t, bin, home, t.TempDir(), "plan", "--json", "--facts", kept, "server.go")
	if !strings.Contains(targets(tree), "server.go") {
		t.Fatalf("plan over the working tree has no target for server.go: %s", targets(tree))
	}
	if targets(stored) != targets(tree) {
		t.Errorf("plan targets from the kept facts differ\nkept: %s\ntree: %s", targets(stored), targets(tree))
	}

	patch := filepath.Join(t.TempDir(), "p.diff")
	if err := os.WriteFile(patch, []byte("--- a/x.go\n+++ b/x.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "plan", "--facts", kept, "--patch", patch)
	cmd.Env = sandboxEnv(home)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "--patch is evaluated over a copy of the working tree") {
		t.Errorf("plan --facts --patch should be refused; err %v:\n%s", err, out)
	}
}

// --facts takes no repository: the two name different graphs.
func TestStoredSnapshot_RefusesARepositoryBeside(t *testing.T) {
	bin := enolaBinary(t)
	home := t.TempDir()
	kept := t.TempDir()
	if err := os.WriteFile(filepath.Join(kept, "facts.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"impact", "--facts", kept, "x", t.TempDir()},
		{"flows", "--facts", kept, t.TempDir()},
		{"endpoint", "--facts", kept, "/x", t.TempDir()},
	} {
		cmd := exec.Command(bin, args...)
		cmd.Env = sandboxEnv(home)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "it takes no repository") {
			t.Errorf("enola %s: want a refusal; err %v:\n%s", strings.Join(args, " "), err, out)
		}
	}
}
