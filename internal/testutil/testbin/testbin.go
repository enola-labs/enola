// Package testbin builds the enola binary for tests that run it as a subprocess, so
// that what those runs execute can be counted with the rest of the suite.
//
// A subprocess never shows up in `go test -cover`. With ENOLA_TEST_COVERDIR set, the
// binary is built with coverage instrumentation, and GOCOVERDIR is set for the test
// process so every run that inherits its environment writes its counters there. CI
// points ENOLA_TEST_COVERDIR at the directory it passes as -test.gocoverdir, and
// `go tool covdata` reads the in-process and subprocess counters as one profile:
//
//	dir=$PWD/covdata; mkdir -p "$dir"
//	ENOLA_TEST_COVERDIR=$dir go test -cover -covermode=atomic -coverpkg=./... ./... -args -test.gocoverdir="$dir"
//	go tool covdata percent -i="$dir"
//
// Only test files import it.
package testbin

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// CoverDirEnv names the directory instrumented binaries write their counters to.
const CoverDirEnv = "ENOLA_TEST_COVERDIR"

// Module is the import path prefix an instrumented binary counts.
const Module = "github.com/enola-labs/enola/..."

// Command returns the `go build` that writes the package pkg (a path, such as
// ../../cmd/enola) to out, or to out.exe on Windows. When CoverDirEnv is set the build is instrumented over the
// whole module in atomic mode, which a -race test run uses too, so covdata can merge
// the two; and GOCOVERDIR is set in this process for the binary's runs to inherit.
func Command(ctx context.Context, out, pkg string) (*exec.Cmd, error) {
	args := []string{"build"}
	if dir := os.Getenv(CoverDirEnv); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.Setenv("GOCOVERDIR", dir); err != nil {
			return nil, err
		}
		args = append(args, "-cover", "-covermode=atomic", "-coverpkg="+Module)
	}
	// go build -o writes exactly the name it is given, and Windows runs only a file
	// with an executable extension. exec finds out+".exe" when it is asked for out.
	if runtime.GOOS == "windows" && !strings.HasSuffix(out, ".exe") {
		out += ".exe"
	}
	args = append(args, "-o", out, pkg)
	return exec.CommandContext(ctx, goTool(), args...), nil
}

// Build runs Command and returns its combined output on failure.
func Build(out, pkg string) ([]byte, error) {
	cmd, err := Command(context.Background(), out, pkg)
	if err != nil {
		return nil, err
	}
	return cmd.CombinedOutput()
}

func goTool() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	return "go"
}
