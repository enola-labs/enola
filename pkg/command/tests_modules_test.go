package command

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/testutil/testpath"
)

// A repository holding a nested Go module: the go command tests a module's packages
// only from inside it, so the commands must run each module from its own directory,
// and they must actually pass when run.
func TestTestsCommandsRunEachModuleFromItsOwnDirectory(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	testpath.SetHome(t, t.TempDir())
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
	write("go.mod", "module example.com/root\n\ngo 1.22\n")
	write("r/r.go", "package r\n\nfunc R() int { return 1 }\n")
	write("r/r_test.go", "package r\n\nimport \"testing\"\n\nfunc TestR(t *testing.T) { _ = R() }\n")
	write("tools/go.mod", "module example.com/tools\n\ngo 1.22\n")
	write("tools/p/p.go", "package p\n\nfunc P() int { return 1 }\n")
	write("tools/p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) { _ = P() }\n")
	write("tools/t.go", "package tools\n\nfunc T() int { return 1 }\n")
	write("tools/t_test.go", "package tools\n\nimport \"testing\"\n\nfunc TestT(t *testing.T) { _ = T() }\n")
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "start")

	selectFor := func(t *testing.T) []string {
		t.Helper()
		diff := filepath.Join(t.TempDir(), "change.diff")
		if err := os.WriteFile(diff, []byte(git("diff")), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(t.TempDir())
		return runSelection(t, "--diff", diff, dir).Commands
	}
	run := func(t *testing.T, cmds []string) {
		t.Helper()
		for _, c := range cmds {
			cmd := exec.Command("sh", "-c", c)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", c, err, out)
			}
		}
	}

	t.Run("a change in the nested module runs from inside it", func(t *testing.T) {
		write("tools/p/p.go", "package p\n\nfunc P() int { return 2 }\n")
		write("tools/t.go", "package tools\n\nfunc T() int { return 2 }\n")
		t.Cleanup(func() { git("checkout", "-q", "--", ".") })
		cmds := selectFor(t)
		if want := []string{"go -C tools test . ./p"}; !slices.Equal(cmds, want) {
			t.Fatalf("commands %q, want %q", cmds, want)
		}
		run(t, cmds)
	})
	full := func(name string, change func(), want ...string) {
		t.Run(name, func(t *testing.T) {
			change()
			t.Cleanup(func() {
				git("reset", "-q", "--hard")
				git("clean", "-qfd")
			})
			cmds := selectFor(t)
			if !slices.Equal(cmds, want) {
				t.Fatalf("commands %q, want %q", cmds, want)
			}
			run(t, cmds)
		})
	}
	full("a full run leaves out a module the root does not build with",
		func() { write("go.mod", "module example.com/root\n\ngo 1.22\n\n// a requirement changed\n") },
		"go test ./...")
	full("a full run covers the modules the go.work uses",
		func() {
			write("go.work", "go 1.22\n\nuse (\n\t. // the root\n\t./tools\n)\n")
			git("add", "go.work")
			write("go.mod", "module example.com/root\n\ngo 1.22\n\n// a requirement changed\n")
		},
		"go test ./...", "go -C tools test ./...")
	full("a full run covers a nested module the change touched",
		func() { write("tools/go.mod", "module example.com/tools\n\ngo 1.22\n\n// a requirement changed\n") },
		"go test ./...", "go -C tools test ./...")
}
