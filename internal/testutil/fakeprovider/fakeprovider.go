// Package fakeprovider writes fake enola providers for tests: a small Go program that
// honours the provider contract and does what a Spec says, so the same test runs on
// every platform. A shell script did this before, and Windows cannot run one.
//
// The program is built once per test process. Write links it into the test's own
// directory beside its Spec, and the program reads the Spec it finds next to itself.
// Only test files import this package.
package fakeprovider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/enola-labs/enola/internal/testutil/testbin"
)

// Spec says what one fake provider does.
type Spec struct {
	// Version is printed when the provider is asked for --version.
	Version string `json:"version"`
	// Marker, when set, is a file each run (not a --version probe) appends "ran" to.
	Marker string `json:"marker,omitempty"`
	// PerFile, when set, is printed once per file the --files listing names, with
	// {file} replaced by that file. A run without a listing fails.
	PerFile string `json:"per_file,omitempty"`
	// Stdout is printed after the per-file lines, as it is.
	Stdout string `json:"stdout,omitempty"`
	// Stderr is printed to standard error.
	Stderr string `json:"stderr,omitempty"`
	// SleepMS delays the output.
	SleepMS int `json:"sleep_ms,omitempty"`
}

var (
	buildOnce sync.Once
	buildDir  string
	built     string
	buildErr  error
)

// Write puts a fake provider named name in a new directory of t's, and returns the path
// to run it by.
func Write(t *testing.T, name string, spec Spec) string {
	t.Helper()
	bin := program(t)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.Link(bin, path); err != nil {
		data, rerr := os.ReadFile(bin)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SpecPath(path), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// SpecPath is where the program at path reads its Spec.
func SpecPath(path string) string {
	return strings.TrimSuffix(path, ".exe") + ".json"
}

// Cleanup removes the built program. A package's TestMain calls it after its tests.
func Cleanup() {
	if buildDir != "" {
		_ = os.RemoveAll(buildDir)
	}
}

func program(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		buildDir, buildErr = os.MkdirTemp("", "enola-fakeprovider-")
		if buildErr != nil {
			return
		}
		built = filepath.Join(buildDir, "fakeprovider")
		var out []byte
		if out, buildErr = testbin.Build(built, "github.com/enola-labs/enola/internal/testutil/fakeprovider/cmd/fakeprovider"); buildErr != nil {
			buildErr = &buildError{err: buildErr, out: string(out)}
		}
		if runtime.GOOS == "windows" {
			built += ".exe"
		}
	})
	if buildErr != nil {
		t.Fatalf("building the fake provider: %v", buildErr)
	}
	return built
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + "\n" + e.out }
