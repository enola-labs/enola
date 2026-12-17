package command

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/testselect"
	"github.com/enola-labs/enola/internal/testutil/testpath"
)

// selectionRepo is a git repository with one Go package and a notes file, the notes
// changed in the working tree; it returns the repository and a diff of that change.
func selectionRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "app")
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	write("go.mod", "module example.com/app\n\ngo 1.22\n")
	write("a/a.go", "package a\n\nfunc A() int { return 1 }\n")
	write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = A() }\n")
	write("NOTES.txt", "one\n")
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "start")
	write("NOTES.txt", "two\n")
	diff := filepath.Join(t.TempDir(), "change.diff")
	if err := os.WriteFile(diff, []byte(git("diff")), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, diff
}

func runSelection(t *testing.T, args ...string) testselect.Selection {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := testRunner().runTests(context.Background(), append([]string{"--json"}, args...), nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var sel testselect.Selection
	if err := json.Unmarshal(out.Bytes(), &sel); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	return sel
}

const ignoreNotes = "test_selection:\n  ignore: [\"NOTES.txt\"]\n"

// test_selection names paths of one repository, so only that repository's own config,
// or a config file named on the command line, may narrow its selection: never the
// config of the directory the command ran in.
func TestTestsTakesTestSelectionFromTheRepository(t *testing.T) {
	testpath.SetHome(t, t.TempDir())

	t.Run("the working directory's config does not apply", func(t *testing.T) {
		repo, diff := selectionRepo(t)
		cwd := t.TempDir()
		if err := os.WriteFile(filepath.Join(cwd, "mcp-arch.yaml"), []byte(ignoreNotes), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(cwd)
		if sel := runSelection(t, "--diff", diff, repo); !sel.Full {
			t.Fatalf("another directory's ignore narrowed this repository: %+v", sel)
		}
	})
	t.Run("the repository's own config applies", func(t *testing.T) {
		repo, diff := selectionRepo(t)
		if err := os.WriteFile(filepath.Join(repo, "mcp-arch.yaml"), []byte(ignoreNotes), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(t.TempDir())
		sel := runSelection(t, "--diff", diff, repo)
		if sel.Full || len(sel.Widened) != 1 || !strings.Contains(sel.Widened[0].Reason, "test_selection.ignore") {
			t.Fatalf("got %+v", sel)
		}
	})
	t.Run("a config file named on the command line applies", func(t *testing.T) {
		repo, diff := selectionRepo(t)
		cfg := filepath.Join(t.TempDir(), "ci.yaml")
		if err := os.WriteFile(cfg, []byte("repo: "+repo+"\n"+ignoreNotes), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(t.TempDir())
		if sel := runSelection(t, "--diff", diff, cfg); sel.Full {
			t.Fatalf("the named config was not applied: %+v", sel)
		}
	})
}
