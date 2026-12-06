package rustextractor

import (
	"context"
	"os"
	"path/filepath"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
)

// ExtractWithTests implements plugin.TestAwareExtractor: Extract over files, plus one
// facts.KindTestRef fact per test file. testFiles are the Rust files the test globs set
// aside (Cargo integration tests and benches under tests/ and benches/, and tests/
// module directories under src/), and only their calls into production code are read.
//
// Each is walked exactly as Extract walks a file a parent declares as
// `#[cfg(test)] mod name;`: in test mode, so it emits no symbol and every call it
// makes goes to the file's test reference. The calls then land on the same
// declarations production calls do, which takes the functions and re-exports of the
// whole program: a test cannot name a function that shares its directory-based name
// with one in a sibling file otherwise.
func (e *RustExtractor) ExtractWithTests(ctx context.Context, repoPath string, files, testFiles []string) ([]facts.Fact, error) {
	return e.extract(ctx, repoPath, files, testFiles)
}

// walkTestFiles walks the test files in test mode. The test files join the module
// sets because a test resolves its own `mod common;` against them.
func walkTestFiles(ctx context.Context, repoPath string, testFiles, prodRustFiles []string, crates []crateInfo) []rustFileOut {
	var rsFiles []string
	for _, relFile := range testFiles {
		if isRustFile(relFile) {
			rsFiles = append(rsFiles, relFile)
		}
	}
	moduleDirs := make(map[string]bool)
	moduleFiles := make(map[string]bool)
	for _, set := range [][]string{prodRustFiles, rsFiles} {
		for _, relFile := range set {
			moduleDirs[factpath.Dir(relFile)] = true
			moduleFiles[factpath.Slash(relFile)] = true
		}
	}
	return parallel.MapFiles(ctx, rsFiles, func(relFile string) rustFileOut {
		src, err := os.ReadFile(filepath.Join(repoPath, relFile))
		if err != nil {
			clilog.Warnf("[rust-extractor] error reading test file %s: %v", relFile, err)
			return rustFileOut{}
		}
		return extractRustFile(src, relFile, crates, moduleDirs, moduleFiles, true).testRefsOnly()
	})
}

// testRefsOnly keeps a test file's test references and the calls they own.
func (r rustFileOut) testRefsOnly() rustFileOut {
	out := rustFileOut{reexports: r.reexports}
	for i, f := range r.facts {
		if f.Kind != facts.KindTestRef {
			continue
		}
		for _, c := range r.freeCalls {
			if c.owner == i {
				c.owner = len(out.facts)
				out.freeCalls = append(out.freeCalls, c)
			}
		}
		out.facts = append(out.facts, f)
	}
	return out
}
