package goextractor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// targetsOf returns the RelCalls targets of a single test-ref fact, failing the
// test unless exactly one fact was produced and it has the shape the contract
// demands: kind test_ref, name == file == relFile, language "go", and no
// relation other than "calls".
func targetsOf(t *testing.T, ff []facts.Fact, relFile string) map[string]bool {
	t.Helper()
	if len(ff) != 1 {
		t.Fatalf("want exactly 1 test_ref fact, got %d: %+v", len(ff), ff)
	}
	f := ff[0]
	if f.Kind != facts.KindTestRef {
		t.Fatalf("kind = %q, want %q", f.Kind, facts.KindTestRef)
	}
	if f.Name != relFile || f.File != relFile {
		t.Fatalf("name/file = %q/%q, want %q", f.Name, f.File, relFile)
	}
	if lang, _ := f.Props["language"].(string); lang != "go" {
		t.Fatalf("props[language] = %v, want \"go\"", f.Props["language"])
	}
	out := map[string]bool{}
	for _, r := range f.Relations {
		if r.Kind != facts.RelCalls {
			t.Fatalf("relation kind = %q, want only %q", r.Kind, facts.RelCalls)
		}
		out[r.Target] = true
	}
	return out
}

// TestExtractTestRefs_InPackageCallResolvesToProductionSymbol pins the dominant Go
// idiom: a `_test.go` in the SAME package calls the production function
// unqualified. The emitted target must equal the production symbol's fact name
// ("<pkgDir>.<Name>"), which is what orphans.candidateNames matches against. This
// is the shape behind golf's NewRateLimiter false positive. (v100)
func TestExtractTestRefs_InPackageCallResolvesToProductionSymbol(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/svc.go": `package svc

func NewThing() *Thing { return &Thing{} }

type Thing struct{}

func (t *Thing) Allow() bool { return true }
`,
		"pkg/svc/svc_test.go": `package svc

import "testing"

func TestNewThing(t *testing.T) {
	thing := NewThing()
	if !thing.Allow() {
		t.Fatal("denied")
	}
}
`,
	})

	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"pkg/svc/svc_test.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ff = dirNamed(t, dir, ff)
	got := targetsOf(t, ff, "pkg/svc/svc_test.go")

	if !got["pkg/svc.NewThing"] {
		t.Errorf("missing target pkg/svc.NewThing; got %v", got)
	}
	// `thing := NewThing()` is resolved through collectLocalTypes' constructor
	// convention, so the method call lands on the canonical method fact name
	// rather than dangling on a raw "thing.Allow" join.
	if !got["pkg/svc.Thing.Allow"] {
		t.Errorf("missing target pkg/svc.Thing.Allow; got %v", got)
	}
}

// TestExtractTestRefs_ExternalTestPackageResolvesThroughImport pins the other Go
// test idiom: `package svc_test` importing the package under test. The import
// alias must resolve to the module-relative package dir so the target is the same
// canonical name the in-package idiom produces. (v100)
func TestExtractTestRefs_ExternalTestPackageResolvesThroughImport(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/svc.go": `package svc

func NewThing() int { return 1 }
`,
		"pkg/svc/ext_test.go": `package svc_test

import (
	"strings"
	"testing"

	"testmod/pkg/svc"
)

func TestExternal(t *testing.T) {
	if svc.NewThing() != 1 {
		t.Fatal("bad")
	}
}
`,
	})

	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"pkg/svc/ext_test.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ff = dirNamed(t, dir, ff)
	got := targetsOf(t, ff, "pkg/svc/ext_test.go")

	if !got["pkg/svc.NewThing"] {
		t.Errorf("missing target pkg/svc.NewThing; got %v", got)
	}
}

// TestExtractTestRefs_SkipsBuiltinsAndEmitsNoSymbols guards the two invariants the
// plugin.TestRefExtractor contract states: reference-only facts (never a symbol,
// module or route fact — test code must not become a dead-code candidate), and no
// phantom targets for Go's predeclared identifiers.
//
// `min` is the load-bearing case: since Go 1.21 it is a builtin, but a package may
// still declare its own. goBuiltins drops it, so a package-level `min` exercised
// only by its test stays an orphan — exactly as it does when production code calls
// it. That is parity with the production resolver, not a regression. (v100)
func TestExtractTestRefs_SkipsBuiltinsAndEmitsNoSymbols(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/svc.go": `package svc

func Helper(xs []int) int { return len(xs) }

func min(a, b int) int { return a }
`,
		"pkg/svc/svc_test.go": `package svc

import "testing"

func TestHelper(t *testing.T) {
	xs := make([]int, 0)
	_ = len(xs)
	_ = string(rune(65))
	_ = min(1, 2)
	_ = Helper(xs)
}
`,
	})

	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"pkg/svc/svc_test.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ff = dirNamed(t, dir, ff)
	for _, f := range ff {
		if f.Kind != facts.KindTestRef {
			t.Fatalf("emitted a non-test_ref fact: %+v", f)
		}
	}
	got := targetsOf(t, ff, "pkg/svc/svc_test.go")

	if !got["pkg/svc.Helper"] {
		t.Errorf("missing target pkg/svc.Helper; got %v", got)
	}
	for _, builtin := range []string{"len", "make", "string", "rune", "min", "pkg/svc.min"} {
		if got[builtin] {
			t.Errorf("builtin %q must not become a target; got %v", builtin, got)
		}
	}
}

// TestExtractTestRefs_IgnoresFilesItDoesNotOwn is the guard for the engine's
// hand-off. GoExtractor deliberately does NOT implement plugin.FileOwner (doing so
// would switch on its incremental caching and re-partition every other extractor's
// cache key), so runTestRefExtractors passes it EVERY test file in the repo —
// including Ruby specs. It must filter to *_test.go itself, and must not treat a
// production .go file as a test. (v100)
func TestExtractTestRefs_IgnoresFilesItDoesNotOwn(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/svc.go": "package svc\n\nfunc NewThing() int { return 1 }\n",
	})
	if err := os.MkdirAll(filepath.Join(dir, "spec"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spec", "thing_spec.rb"), []byte("Thing.new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{
		"spec/thing_spec.rb", // Ruby's, not ours
		"pkg/svc/svc.go",     // production source, not a test
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ff) != 0 {
		t.Fatalf("want no facts from files goextractor does not own, got %+v", ff)
	}
}

// TestExtractTestRefs_ReferenceFreeFileYieldsNoFact mirrors refsFromRuby: a test
// file that references nothing produces no fact at all, rather than an empty one.
func TestExtractTestRefs_ReferenceFreeFileYieldsNoFact(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/empty_test.go": "package svc\n\nvar x = 1\n",
	})

	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"pkg/svc/empty_test.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ff = dirNamed(t, dir, ff)
	if len(ff) != 0 {
		t.Fatalf("want no fact for a reference-free test file, got %+v", ff)
	}
}

// A test reaches a method through what a function returns: a helper declared in
// another test file of the package (`testRunner().printSkills(...)`), or a production
// constructor not named New<Type> (`r := build(); r.Run()`). Both were dropped: the
// test pass resolved only plain selector chains, with no return types to type a call's
// result, so a method exercised only this way read as untested.
func TestExtractTestRefs_CallThroughAFunctionsResult(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/cmd/runner.go": `package cmd

type Runner struct{}

func build() *Runner { return &Runner{} }

func (r *Runner) printSkills(dir string) {}

func (r *Runner) Run() {}
`,
		"pkg/cmd/helpers_test.go": `package cmd

func testRunner() *Runner { return &Runner{} }
`,
		"pkg/cmd/doctor_test.go": `package cmd

import "testing"

func TestDoctor(t *testing.T) {
	testRunner().printSkills("x")
	r := build()
	r.Run()
}
`,
	})

	tests := []string{"pkg/cmd/doctor_test.go", "pkg/cmd/helpers_test.go"}
	prods := []string{"pkg/cmd/runner.go"}
	ff, err := New().ExtractTestRefs(context.Background(), dir, tests, prods)
	if err != nil {
		t.Fatal(err)
	}
	ff = dirNamed(t, dir, ff)
	var doctor []facts.Fact
	for _, f := range ff {
		if f.File == "pkg/cmd/doctor_test.go" {
			doctor = append(doctor, f)
		}
	}
	got := targetsOf(t, doctor, "pkg/cmd/doctor_test.go")
	for _, want := range []string{"pkg/cmd.Runner.printSkills", "pkg/cmd.Runner.Run", "pkg/cmd.testRunner", "pkg/cmd.build"} {
		if !got[want] {
			t.Errorf("missing target %s; got %v", want, got)
		}
	}
}

// TestExtractTestRefs_RecordsTheRepositoryPackagesItImports pins test_imports: the
// packages of the repository's own modules a test file imports, sorted, and nothing
// from the standard library. Test selection bounds a test by them. (v887)
func TestExtractTestRefs_RecordsTheRepositoryPackagesItImports(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/svc.go": `package svc

func NewThing() int { return 1 }
`,
		"pkg/util/util.go": `package util

func Help() int { return 1 }
`,
		"pkg/svc/ext_test.go": `package svc_test

import (
	"strings"
	"testing"

	"testmod/pkg/util"
	"testmod/pkg/svc"
)

func TestExternal(t *testing.T) {
	if svc.NewThing() != util.Help() {
		t.Fatal("bad")
	}
}
`,
	})

	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"pkg/svc/ext_test.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ff) != 1 {
		t.Fatalf("want 1 test_ref, got %d", len(ff))
	}
	got := ff[0].PropStrings(facts.PropTestImports)
	want := []string{"testmod/pkg/svc", "testmod/pkg/util"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("test_imports = %v, want %v", got, want)
	}
}

// TestExtractTestRefs_RecordsTestCases pins test_cases: each test function with the
// calls it makes and the same-package helpers it names (called or passed as a value,
// in any test file of the directory), and the declarations that run for every test
// (TestMain, var initializers) or that any test may call (methods). (v889)
func TestExtractTestRefs_RecordsTestCases(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/svc.go":          "package svc\n\nfunc A() int { return 1 }\nfunc B() int { return 2 }\nfunc C() int { return 3 }\nfunc D() int { return 4 }\n",
		"pkg/svc/helpers_test.go": "package svc\n\nfunc setup() int { return B() }\n",
		"pkg/svc/svc_test.go": `package svc

import "testing"

var table = []int{C()}

type fake struct{}

func (fake) Get() int { return D() }

func TestMain(m *testing.M) { m.Run() }

func TestA(t *testing.T) { _ = A() }

func TestSetup(t *testing.T) { t.Run("x", func(t *testing.T) { _ = setup() }) }

func TestValue(t *testing.T) { f := setup; _ = f }

func TestNothing(t *testing.T) {}
`,
	})
	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"pkg/svc/helpers_test.go", "pkg/svc/svc_test.go"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ff = dirNamed(t, dir, ff)
	byFile := map[string]facts.Fact{}
	for _, f := range ff {
		byFile[f.File] = f
	}
	tr := byFile["pkg/svc/svc_test.go"]
	if got := tr.PropString(facts.PropTestPackage); got != "svc" {
		t.Errorf("test_package = %q", got)
	}
	target := func(c facts.TestCase) []string {
		var out []string
		for _, i := range c.Rels {
			out = append(out, tr.Relations[i].Target)
		}
		return out
	}
	got := map[string]string{}
	for _, c := range facts.TestCases(tr) {
		got[string(c.Kind)+" "+c.Name] = strings.Join(target(c), ",") + " | " + strings.Join(c.Refs, ",")
	}
	want := map[string]string{
		"p table":       "pkg/svc.C | ",
		"m Get":         "pkg/svc.D | ",
		"p TestMain":    "m.Run | ",
		"t TestA":       "pkg/svc.A | ",
		"t TestSetup":   "testing.T.Run,pkg/svc.setup | setup", // relations as before: every call target
		"t TestValue":   " | setup",
		"t TestNothing": " | ",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	h := facts.TestCases(byFile["pkg/svc/helpers_test.go"])
	if len(h) != 1 || h[0].Kind != facts.TestCaseHelper || h[0].Name != "setup" {
		t.Errorf("helpers_test.go cases = %+v", h)
	}
}
