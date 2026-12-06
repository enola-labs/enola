package command

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/enola-labs/enola/pkg/cli"
)

// A command that answered ends with the update notice: quiet, the run shows only its
// answer, and the notice is the one line about the binary itself.
func TestExitCarriesTheUpdateNotice(t *testing.T) {
	seedUpdateCache(t, "0.3.12", "")
	out := captureExit(t, New(cli.Binary{Name: "enola"}, "upgrade"), 3)
	if !strings.Contains(out, "v0.3.12 is available") {
		t.Fatalf("no update notice when a command ends:\n%q", out)
	}
}

// A wrapper ships through its own release path, so enola's manifest says nothing
// about it (see selfUpgrades).
func TestExitInAWrapperSaysNothing(t *testing.T) {
	seedUpdateCache(t, "0.3.12", "")
	if out := captureExit(t, New(cli.Binary{Name: "wrapper"}), 0); out != "" {
		t.Fatalf("a wrapper printed enola's notice:\n%q", out)
	}
}

// captureExit runs r.exit(code) and returns what it wrote to stderr, checking that
// it exited with code.
func captureExit(t *testing.T, r *Runner, code int) string {
	t.Helper()
	rd, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	got := -1
	osExit = func(c int) { got = c }
	t.Cleanup(func() { os.Stderr, osExit = stderr, os.Exit })
	r.exit(code)
	_ = w.Close()
	os.Stderr = stderr
	b, _ := io.ReadAll(rd)
	if got != code {
		t.Fatalf("exited %d, want %d", got, code)
	}
	return string(b)
}
