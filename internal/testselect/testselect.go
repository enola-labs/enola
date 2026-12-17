// Package testselect answers which tests a change has to run, from the graph.
//
// A change is a set of changed symbols and changed files. Every test whose references
// reach a changed symbol, at any distance and through interfaces, is selected; so is
// every test of a package the change touches. What the graph cannot place widens the
// selection instead of narrowing it: lines outside any declaration widen to the
// packages that import the file's package, and a file no rule recognises widens to the
// whole suite. Each widening is reported with its reason, so an empty or partial
// selection is never silent.
//
// Only Go is selected for now. A change in another language widens to the whole
// suite, as an unrecognised file does.
package testselect

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/locate"
	"github.com/enola-labs/enola/internal/pathglob"
)

// Change is what a diff changed, as the graph names it.
type Change struct {
	// Symbols are the changed symbols the graph of the tree after the change holds.
	Symbols []locate.Symbol
	// Gone are symbols of the tree before the change that the tree after it does not
	// declare: deleted or renamed. Tests naming them no longer compile.
	Gone []locate.Symbol
	// Files are every file the diff changed, with what the graph made of it.
	Files []File
	// OldUnknown says the tree before the change could not be read, so a deleted or
	// renamed symbol cannot be named. Each changed package then widens to its importers,
	// which is where a test naming such a symbol can be.
	OldUnknown string
}

// File is one changed file.
type File struct {
	Path string
	// Matched says the graph holds symbols for this file.
	Matched bool
	// Outside counts changed lines that fall in no declaration and can change what the
	// package does: imports, build constraints, directives. Blank lines and comments
	// are not counted.
	Outside int
	// TestFuncs, when TestScoped, are the test functions a change to a test file is
	// confined to (TestFuncsChanged); none when it only touched imports.
	TestFuncs  []string
	TestScoped bool
}

// Selection is the tests a change has to run.
type Selection struct {
	// Empty says the change changed nothing a selection reads (enola's own output
	// aside), so nothing runs. It tells that apart from a change no test reaches,
	// which selects nothing too.
	Empty bool `json:"empty,omitempty"`
	// Full says the whole suite has to run; Widened says why.
	Full     bool      `json:"full"`
	Packages []Package `json:"packages"`
	Widened  []Widened `json:"widened,omitempty"`
	// Truncated says the walk stopped at its node limit, so tests beyond it are missing.
	Truncated bool `json:"truncated,omitempty"`
	// Coverage grades each changed symbol by how near its nearest test is: where the
	// change is tested directly, and where only from afar or not at all.
	Coverage []Graded `json:"coverage,omitempty"`
	// Modules are the directories of the repository's Go modules, when it has more
	// than the one at its root: a full run tests each from inside it.
	Modules []string `json:"modules,omitempty"`
	// Commands are the go test invocations that run the selection, for CI to execute.
	Commands []string `json:"commands"`
	// NoCommand says why a full run has no command: no Go module holds the tests to
	// run, so go test would test nothing, and the repository's own suite is not one
	// enola knows.
	NoCommand string `json:"no_command,omitempty"`
}

// Grades of a changed symbol's nearest test.
const (
	GradeDirect = "direct" // a test calls it
	GradeNear   = "near"   // two or three steps away
	GradeFar    = "far"    // further: only an integration-like path reaches it
	GradeNone   = "none"   // no test reaches it
)

// Graded is one changed symbol and its nearest test.
type Graded struct {
	Symbol string `json:"symbol"`
	File   string `json:"file"`
	Line   int    `json:"line,omitempty"`
	Grade  string `json:"grade"`
	// Steps is the distance to Test; 0 with grade none.
	Steps int    `json:"steps,omitempty"`
	Test  string `json:"test,omitempty"`
}

// Package is one test package to run.
type Package struct {
	// Dir is the package's directory as the graph files it.
	Dir string `json:"dir"`
	// Module is the directory of the Go module the package belongs to, when it is not
	// the one at the repository root. Its tests run from there.
	Module string `json:"module,omitempty"`
	// Whole says every test in the package runs, not only Tests' files: the change
	// is in the package itself, or a widening reached it.
	Whole bool   `json:"whole,omitempty"`
	Tests []Test `json:"tests,omitempty"`
	// Reason is why the whole package runs, when Whole.
	Reason string `json:"reason,omitempty"`
	// Run, when the package does not run whole and every selected test is named, is
	// the `go test -run` pattern that runs only them.
	Run string `json:"run,omitempty"`
}

// Test is one test file and why it runs.
type Test struct {
	File string `json:"file"`
	// Depth is the hops from a changed symbol to the test: 1 calls it directly.
	Depth int `json:"depth"`
	// Why is the path from the test to the changed symbol, test first.
	Why []string `json:"why,omitempty"`
	// ThroughInterface says the path crosses an interface: another implementation
	// may be what the test runs.
	ThroughInterface bool `json:"through_interface,omitempty"`
	// Funcs, when set, are the only test functions of File that have to run; none
	// means the whole file.
	Funcs []string `json:"funcs,omitempty"`

	only bool // Funcs is a restriction, not yet widened to the file
}

// Widened is a scope the selection grew to without a path through the graph.
type Widened struct {
	Scope  string `json:"scope"`
	Reason string `json:"reason"`
}

// Options bound the walk. MaxNodes 0 walks the whole reach.
type Options struct {
	MaxNodes int
	// Dispatch maps an implementing method to the interface methods it implements
	// (impact.InterfaceDispatch), so a test calling through an interface is reached.
	Dispatch map[string][]string
	// Ignore lists globs of files no test reads (test_selection.ignore): an ignored
	// file the rules do not place runs only the packages whose Go files name it.
	Ignore []string
	// Reads declares which test packages read which files (test_selection.reads): a
	// changed file the rules do not place runs the packages declared to read it
	// instead of the whole suite.
	Reads []Reads
	// Namer, when set, finds the Go files that name a changed file in a path literal;
	// their packages run. It never stands in for a full run.
	Namer *Namer
}

// Reads says the Go packages in Packages (directories relative to the repository root)
// read the files matching Files.
type Reads struct {
	Files    []string
	Packages []string
}

// FromDiff names what a unified diff changed. after indexes the graph of the tree with
// the change applied; before, when not nil, indexes the symbols of the changed files as
// they were, which is what names a deleted or renamed symbol. Without it, a deletion
// is seen only where it falls inside a symbol that still exists.
func FromDiff(diff string, after, before *locate.Index, declared func(name string) bool) (Change, error) {
	var ch Change
	res, err := after.Diff(diff, locate.SideNew)
	if err != nil {
		return ch, err
	}
	// locate counts every changed line outside a declaration; only the ones that can
	// change what the package does widen the selection.
	outside := substantiveOutside(diff, after, before)
	seen := map[string]bool{}
	for _, f := range res.Files {
		ch.Files = append(ch.Files, File{Path: f.Path, Matched: f.File != "", Outside: outside[f.Path]})
		for _, s := range f.Symbols {
			if key := s.ID + "\x00" + s.Name; !seen[key] {
				seen[key] = true
				ch.Symbols = append(ch.Symbols, s.Symbol)
			}
		}
	}
	if before == nil {
		return ch, nil
	}
	old, err := before.Diff(diff, locate.SideOld)
	if err != nil {
		return ch, err
	}
	for _, f := range old.Files {
		for _, s := range f.Symbols {
			if declared(s.Name) {
				// Still declared: its new version is already a changed symbol, or the
				// change to it was a pure deletion of lines, which the walk from its
				// name covers below.
				if key := s.ID + "\x00" + s.Name; !seen[key] {
					seen[key] = true
					ch.Symbols = append(ch.Symbols, s.Symbol)
				}
				continue
			}
			ch.Gone = append(ch.Gone, s.Symbol)
		}
	}
	return ch, nil
}

// Select returns the tests change has to run, from the graph of the tree after it.
// empty reports whether the change changed nothing a selection reads: no symbol,
// added or removed, and no file but enola's own output.
func (c Change) empty() bool {
	if len(c.Symbols) > 0 || len(c.Gone) > 0 {
		return false
	}
	for _, f := range c.Files {
		if !isEnolaOutput(f.Path) {
			return false
		}
	}
	return true
}

// isEnolaOutput reports whether a changed path is enola's own output, which a
// repository need not ignore in git.
func isEnolaOutput(p string) bool {
	return strings.HasPrefix(p, ".enola/") || strings.Contains(p, "/.enola/")
}

func Select(store *facts.Store, change Change, opt Options) Selection {
	g := store.Graph()
	s := &selector{
		store:  store,
		pkgs:   map[string]*Package{},
		widen:  map[string]Widened{},
		goDirs: goPackageDirs(store),
		keep:   map[string]bool{},
		placed: map[string]bool{},

		walkWholes: map[string]string{},
	}
	s.sel.Empty = change.empty()

	// Files first: what the graph cannot place widens.
	for _, f := range change.Files {
		s.file(f, change.OldUnknown, opt)
	}
	for _, sym := range change.Symbols {
		// A symbol in a file a rule placed, such as embedded JavaScript, is covered by
		// what placed the file: the whole suite runs no other tests for it.
		if !isGoSource(sym.File) && !s.placed[sym.File] {
			s.full("changed " + sym.Name + " in " + sym.File + ": only Go tests are selected")
		}
	}

	// The walk: every test that reaches a changed symbol, however far.
	var seeds []string
	for _, sym := range change.Symbols {
		key := g.KeyOf(&facts.Fact{Name: sym.Name, Repo: sym.Repo})
		seeds = append(seeds, g.RollupSeeds(key)...)
	}
	reach, truncated := g.ReverseReachPaths(seeds, opt.MaxNodes, opt.Dispatch)
	s.sel.Truncated = truncated
	reachedIn := map[string][]Test{} // directory -> its reached test files
	for f := range store.OfKind(facts.KindTestRef) {
		r, ok := reach[g.KeyOf(&f)]
		if !ok || f.PropString("language") != "go" {
			continue
		}
		why, through := pathOf(reach, g.KeyOf(&f))
		t := Test{File: f.File, Depth: r.Depth, Why: why, ThroughInterface: through}
		if facts.TestCases(f) == nil {
			s.test(path.Dir(f.File), t) // nothing says which of its tests: all of them
			continue
		}
		reachedIn[path.Dir(f.File)] = append(reachedIn[path.Dir(f.File)], t)
	}
	for dir, tests := range reachedIn {
		s.testCases(dir, tests, func(target, repo string) bool {
			_, ok := reach[g.KeyOf(&facts.Fact{Name: target, Repo: repo})]
			return ok
		})
	}

	s.sel.Coverage = grade(g, change.Symbols, opt.Dispatch, store)

	// Tests naming a symbol the change removed no longer compile.
	if len(change.Gone) > 0 {
		gone := map[string]bool{}
		for _, sym := range change.Gone {
			gone[sym.Name] = true
		}
		for f := range store.OfKind(facts.KindTestRef) {
			for _, rel := range f.Relations {
				if gone[rel.Target] {
					s.keep[path.Dir(f.File)] = true
					s.test(path.Dir(f.File), Test{File: f.File, Depth: 1, Why: []string{f.File, rel.Target + " (removed)"}})
					break
				}
			}
		}
		for _, sym := range change.Gone {
			s.whole(path.Dir(sym.File), "it declared "+sym.Name+", which the change removed")
		}
	}

	// A Go test runs only code linked into its test binary: a package the walk
	// reached whose binary cannot link any changed package is dropped. The walk
	// over-reaches through method names an interface shares; this bounds it.
	var changed []string
	for _, sym := range change.Symbols {
		changed = append(changed, path.Dir(sym.File))
	}
	for _, sym := range change.Gone {
		changed = append(changed, path.Dir(sym.File))
	}
	if linked, ok := s.linking(changed); ok {
		for dir, p := range s.pkgs {
			if !p.Whole && !linked[dir] && !s.keep[dir] {
				delete(s.pkgs, dir)
			}
		}
	}
	for dir, reason := range s.walkWholes {
		if _, kept := s.pkgs[dir]; kept {
			s.whole(dir, reason)
		}
	}
	sel := s.result()
	sel.Commands = append([]string{}, Commands(sel)...)
	return sel
}

// file applies the rules that place one changed file.
func (s *selector) file(f File, oldUnknown string, opt Options) {
	if isEnolaOutput(f.Path) {
		return
	}
	switch base := path.Base(f.Path); {
	case (base == "go.mod" || base == "go.sum" || base == "go.work" || base == "go.work.sum") && !inTestdata(f.Path):
		// A fixture module under testdata is data to the package that owns it.
		s.full("changed " + f.Path + ": module requirements reach every package")
		return
	case isGoSource(f.Path) && !inTestdata(f.Path):
		s.goFile(f, oldUnknown)
		return
	}
	// Any other file: every rule that places it adds what it selects.
	placed := false
	if dir, ok := testdataOwner(f.Path); ok {
		// Go resolves testdata from the package directory, and builds nothing in it.
		s.whole(dir, "its testdata changed: "+f.Path)
		placed = true
	}
	if s.embedded(f.Path) {
		placed = true
	}
	// A Go file naming the path is a reader, not proof that nothing else reads it:
	// its package runs, and the file still widens unless a rule above placed it or
	// the repository declared it read by no test.
	if opt.Namer != nil {
		for _, g := range opt.Namer.NamedBy(f.Path) {
			s.whole(path.Dir(g), g+" names "+f.Path)
		}
	}
	if s.declaredReaders(f.Path, opt.Reads) {
		placed = true
	}
	if placed {
		s.placed[f.Path] = true
		return
	}
	if _, ok := pathglob.Match(f.Path, opt.Ignore); ok {
		s.placed[f.Path] = true
		s.widen["-\x00"+f.Path] = Widened{Scope: "no other tests", Reason: "changed " + f.Path + ": test_selection.ignore says no test reads it"}
		return
	}
	s.full("changed " + f.Path + ": no rule says which tests read it")
}

// declaredReaders runs the packages test_selection.reads declares to read file, and
// reports whether any entry matched. A declared package that is not a Go package in the
// tree places nothing: the declaration is out of date, so the file runs the suite.
func (s *selector) declaredReaders(file string, reads []Reads) bool {
	placed := false
	for _, r := range reads {
		if _, ok := pathglob.Match(file, r.Files); !ok {
			continue
		}
		for _, dir := range r.Packages {
			dir = path.Clean(strings.TrimPrefix(dir, "./"))
			if !s.isGoDir(dir) {
				s.full("changed " + file + ": test_selection.reads names " + dir + ", which is not a Go package here")
				return true
			}
			s.whole(dir, "test_selection.reads says it reads "+file)
			placed = true
		}
	}
	return placed
}

// isGoDir reports whether dir holds a Go package, its tests included.
func (s *selector) isGoDir(dir string) bool {
	if _, ok := s.goDirs[dir]; ok {
		return true
	}
	for f := range s.store.OfKind(facts.KindTestRef) {
		if path.Dir(f.File) == dir && f.PropString("language") == "go" {
			return true
		}
	}
	return false
}

// goFile places a changed Go source file outside testdata.
func (s *selector) goFile(f File, oldUnknown string) {
	dir := path.Dir(f.Path)
	switch {
	case isGoTest(f.Path):
		if f.TestScoped {
			s.test(dir, Test{File: f.Path, Why: []string{f.Path + " changed"}, Funcs: f.TestFuncs, only: len(f.TestFuncs) > 0})
		} else {
			s.whole(dir, "a test file in it changed outside its test functions: "+f.Path)
		}
	case !f.Matched:
		// A Go file reaches other code only through its package, whatever the graph
		// holds of it (cgo files hold nothing).
		s.importers(dir, "the graph holds no declarations for "+f.Path)
	default:
		s.whole(dir, "the change is in this package")
		if f.Outside > 0 {
			s.importers(dir, "changed lines outside any declaration in "+f.Path)
		}
		if oldUnknown != "" {
			s.importers(dir, "what "+f.Path+" declared before the change is unknown: "+oldUnknown)
		}
	}
}

func inTestdata(file string) bool { _, ok := testdataOwner(file); return ok }

// embedded selects the packages whose //go:embed patterns take in file: a package's
// own, with what links it; a test file's, its package. False when none does.
func (s *selector) embedded(file string) bool {
	found := false
	for m := range s.store.OfKind(facts.KindModule) {
		if !facts.IsGoPackage(m) {
			continue
		}
		dir := facts.ModulePath(m)
		if embeds(m.PropStrings(facts.PropEmbeds), dir, file) {
			s.importers(dir, "it embeds "+file)
			found = true
		}
	}
	for t := range s.store.OfKind(facts.KindTestRef) {
		dir := path.Dir(t.File)
		if embeds(t.PropStrings(facts.PropEmbeds), dir, file) {
			s.whole(dir, "its test file "+t.File+" embeds "+file)
			found = true
		}
	}
	return found
}

// embeds reports whether one of patterns, written relative to dir, takes in file: the
// pattern names the file, or a directory above it (embedded whole). Files the go
// command skips (dot and underscore names) are matched anyway; that only selects more.
func embeds(patterns []string, dir, file string) bool {
	rel, ok := under(file, dir)
	if !ok || rel == "" {
		return false
	}
	for _, p := range patterns {
		p = strings.TrimPrefix(p, "all:")
		for a := rel; a != "." && a != ""; a = path.Dir(a) {
			if m, _ := path.Match(p, a); m {
				return true
			}
		}
	}
	return false
}

// testdataOwner returns the package directory that owns a file under a testdata
// directory: the directory holding the first testdata segment.
func testdataOwner(file string) (string, bool) {
	parts := strings.Split(file, "/")
	for i, p := range parts[:len(parts)-1] {
		if p == "testdata" {
			if i == 0 {
				return ".", true
			}
			return strings.Join(parts[:i], "/"), true
		}
	}
	return "", false
}

// testCases selects, in one directory whose test files the walk reached, the test
// functions that reach the change: through their own calls, or through a helper of
// their package in any test file of the directory that does. Code that runs for every
// test (TestMain, init, a var initializer), a method (any test may call it) and a
// helper no declaration names (it may be called in ways the extractor cannot see) run
// the package whole when they reach the change. A reached file none of whose
// declarations explains runs its package whole.
func (s *selector) testCases(dir string, reached []Test, reaches func(target, repo string) bool) {
	type entry struct {
		file string
		pkg  string
		c    facts.TestCase
		hit  bool
	}
	var entries []*entry
	for _, f := range s.testRefs()[dir] {
		pkg := f.PropString(facts.PropTestPackage)
		for _, c := range facts.TestCases(f) {
			e := &entry{file: f.File, pkg: pkg, c: c}
			for _, i := range c.Rels {
				if i < len(f.Relations) && reaches(f.Relations[i].Target, f.Repo) {
					e.hit = true
					break
				}
			}
			entries = append(entries, e)
		}
	}
	// A declaration naming a helper that reaches the change reaches it too.
	hitHelper, named := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		for _, r := range e.c.Refs {
			named[e.pkg+"\x00"+r] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, e := range entries {
			if !e.hit {
				for _, r := range e.c.Refs {
					if hitHelper[e.pkg+"\x00"+r] {
						e.hit, changed = true, true
						break
					}
				}
			}
			if e.hit && e.c.Kind == facts.TestCaseHelper && !hitHelper[e.pkg+"\x00"+e.c.Name] {
				hitHelper[e.pkg+"\x00"+e.c.Name] = true
				changed = true
			}
		}
	}

	byFile := map[string]Test{}
	nearest := reached[0]
	for _, t := range reached {
		byFile[t.File] = t
		if t.Depth < nearest.Depth {
			nearest = t
		}
	}
	funcs := map[string][]string{}
	explained := map[string]bool{}
	for _, e := range entries {
		if !e.hit {
			continue
		}
		explained[e.file] = true
		switch e.c.Kind {
		case facts.TestCasePackage:
			s.walkWhole(dir, "the change reaches "+e.c.Name+" in "+e.file+", which runs for every test of the package")
		case facts.TestCaseMethod:
			s.walkWhole(dir, "the change reaches the method "+e.c.Name+" in "+e.file+", which any test of the package may call")
		case facts.TestCaseHelper:
			if !named[e.pkg+"\x00"+e.c.Name] {
				s.walkWhole(dir, "the change reaches "+e.c.Name+" in "+e.file+", which nothing in the package names")
			}
		case facts.TestCaseTest:
			funcs[e.file] = append(funcs[e.file], e.c.Name)
		}
	}
	for file, names := range funcs {
		t, ok := byFile[file]
		if !ok {
			// Reached through a helper in another file of the directory.
			t = Test{Depth: nearest.Depth + 1, Why: append([]string{file}, nearest.Why...), ThroughInterface: nearest.ThroughInterface}
		}
		t.File, t.Funcs, t.only = file, names, true
		s.test(dir, t)
	}
	for _, t := range reached {
		if !explained[t.File] {
			s.walkWhole(dir, "the walk reached "+t.File+" through nothing its declarations record")
		}
	}
}

// walkWhole marks a package to run whole because the walk reached code every test of
// it may run. Unlike a rule's whole package, it is bound by the test binary like any
// test the walk reached.
func (s *selector) walkWhole(dir, reason string) {
	if s.walkWholes[dir] == "" {
		s.walkWholes[dir] = reason
	}
	s.pkg(dir)
}

// testRefs indexes the Go test_refs by directory, once.
func (s *selector) testRefs() map[string][]facts.Fact {
	if s.refsByDir == nil {
		s.refsByDir = map[string][]facts.Fact{}
		for f := range s.store.OfKind(facts.KindTestRef) {
			if f.PropString("language") == "go" {
				s.refsByDir[path.Dir(f.File)] = append(s.refsByDir[path.Dir(f.File)], f)
			}
		}
	}
	return s.refsByDir
}

// testNames lists a test file's test functions, and false when its test_ref does not
// say.
func (s *selector) testNames(file string) ([]string, bool) {
	for _, f := range s.testRefs()[path.Dir(file)] {
		if f.File != file {
			continue
		}
		cases := facts.TestCases(f)
		if cases == nil {
			return nil, false
		}
		var names []string
		for _, c := range cases {
			if c.Kind == facts.TestCaseTest {
				names = append(names, c.Name)
			}
		}
		return names, true
	}
	return nil, false
}

type selector struct {
	store  *facts.Store
	sel    Selection
	pkgs   map[string]*Package
	widen  map[string]Widened
	goDirs map[string]string // directory -> Go package name
	keep   map[string]bool   // directories whose tests run however they link
	// placed holds the non-Go files a rule placed: their packages run, or the
	// repository declared no test reads them.
	placed map[string]bool

	importedBy map[string][]string // import path -> importers, built on first use
	refsByDir  map[string][]facts.Fact
	walkWholes map[string]string // directory -> why the walk runs it whole
}

func (s *selector) pkg(dir string) *Package {
	p := s.pkgs[dir]
	if p == nil {
		p = &Package{Dir: dir}
		s.pkgs[dir] = p
	}
	return p
}

func (s *selector) whole(dir, reason string) {
	p := s.pkg(dir)
	if !p.Whole {
		p.Whole, p.Reason = true, reason
	}
}

func (s *selector) test(dir string, t Test) {
	p := s.pkg(dir)
	for i, have := range p.Tests {
		if have.File != t.File {
			continue
		}
		// The file runs whole unless both ask for some functions only.
		funcs, only := []string(nil), have.only && t.only
		if only {
			funcs = append(append(funcs, have.Funcs...), t.Funcs...)
			sort.Strings(funcs)
			funcs = slices.Compact(funcs)
		}
		if t.Depth < have.Depth {
			have = t
		}
		have.Funcs, have.only = funcs, only
		p.Tests[i] = have
		return
	}
	p.Tests = append(p.Tests, t)
}

func (s *selector) full(reason string) {
	s.sel.Full = true
	s.widen["*\x00"+reason] = Widened{Scope: "all tests", Reason: reason}
}

// importers widens to every Go package whose test binary links dir's package, and
// dir itself: what the graph cannot place in a declaration can only reach other
// code through the package.
func (s *selector) importers(dir, reason string) {
	linked, ok := s.linking([]string{dir})
	if !ok {
		s.full(reason + ": no Go package is filed under " + dir)
		return
	}
	s.whole(dir, reason)
	for d := range linked {
		s.whole(d, reason)
	}
	s.widen[dir+"\x00"+reason] = Widened{Scope: "packages importing " + dir, Reason: reason}
}

// linking returns the directories of the Go packages whose test binary links one
// of the packages in dirs: the packages themselves, every package importing them
// at any distance, and every package with a test file that imports one of those.
// False when a directory holds no Go package the graph knows, so nothing bounds it.
func (s *selector) linking(dirs []string) (map[string]bool, bool) {
	if len(dirs) == 0 {
		return nil, false
	}
	var seeds []string
	names := map[string]bool{}
	for _, d := range dirs {
		name := s.goDirs[d]
		if name == "" {
			// A directory the configuration ignores holds no package fact, yet
			// the import edges of other packages still name it.
			if name = s.importPathOf(d); name == "" {
				return nil, false
			}
		}
		seeds = append(seeds, name)
		names[name] = true
	}
	out := map[string]bool{}
	for _, d := range dirs {
		out[d] = true
	}
	byName := map[string]string{}
	for d, name := range s.goDirs {
		byName[name] = d
	}
	importers := s.goImporters()
	for queue := seeds; len(queue) > 0; {
		name := queue[0]
		queue = queue[1:]
		for _, from := range importers[name] {
			if !names[from] {
				names[from] = true
				queue = append(queue, from)
				if d, ok := byName[from]; ok {
					out[d] = true
				}
			}
		}
	}
	for f := range s.store.OfKind(facts.KindTestRef) {
		for _, imp := range f.PropStrings(facts.PropTestImports) {
			if names[imp] {
				out[path.Dir(f.File)] = true
				break
			}
		}
	}
	return out, true
}

func (s *selector) result() Selection {
	out := s.sel
	if out.Full {
		// The whole suite runs; listing packages would only suggest otherwise.
		out.Packages = nil
	} else {
		for _, p := range s.pkgs {
			sort.Slice(p.Tests, func(i, j int) bool {
				if p.Tests[i].Depth != p.Tests[j].Depth {
					return p.Tests[i].Depth < p.Tests[j].Depth
				}
				return p.Tests[i].File < p.Tests[j].File
			})
			p.Run = s.runPattern(p)
			out.Packages = append(out.Packages, *p)
		}
		sort.Slice(out.Packages, func(i, j int) bool {
			a, b := out.Packages[i], out.Packages[j]
			if da, db := nearest(a), nearest(b); da != db {
				return da < db
			}
			return a.Dir < b.Dir
		})
	}
	keys := make([]string, 0, len(s.widen))
	for k := range s.widen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out.Widened = append(out.Widened, s.widen[k])
	}
	return out
}

// runPattern is the -run pattern naming every test the package has to run, or "" when
// it runs whole or a selected file's tests are not known by name.
func (s *selector) runPattern(p *Package) string {
	if p.Whole || len(p.Tests) == 0 {
		return ""
	}
	var names []string
	for _, t := range p.Tests {
		if t.only {
			names = append(names, t.Funcs...)
			continue
		}
		all, ok := s.testNames(t.File)
		if !ok {
			return ""
		}
		names = append(names, all...)
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return "^(" + strings.Join(slices.Compact(names), "|") + ")$"
}

// nearest orders packages: the change's own first, then by their closest test.
func nearest(p Package) int {
	if p.Whole {
		return 0
	}
	d := 1 << 30
	for _, t := range p.Tests {
		if t.Depth < d {
			d = t.Depth
		}
	}
	return d
}

func pathOf(reach map[string]facts.Reached, key string) ([]string, bool) {
	var why []string
	through := false
	for k := key; k != ""; {
		why = append(why, k)
		r := reach[k]
		through = through || r.ThroughInterface
		k = r.Via
		if len(why) > len(reach) {
			break // a cycle cannot happen in a BFS tree; this only guards the loop
		}
	}
	return why, through
}

// importPathOf derives the import path of a directory holding no package fact
// from the module root of the nearest package that has one: a package's import path
// ends in its directory, and what precedes it is the module's path. Empty when no
// known package lies under the same module root.
func (s *selector) importPathOf(dir string) string {
	best, bestRoot := "", -1
	for d, name := range s.goDirs {
		root, mod := d, name
		for root != "." && path.Base(root) == path.Base(mod) && mod != path.Dir(mod) {
			root, mod = path.Dir(root), path.Dir(mod)
		}
		rel, ok := under(dir, root)
		if !ok || len(root) <= bestRoot {
			continue
		}
		best, bestRoot = mod, len(root)
		if rel != "" {
			best = mod + "/" + rel
		}
	}
	return best
}

// under reports whether dir is root or lies below it, and dir relative to root.
func under(dir, root string) (string, bool) {
	switch {
	case root == ".":
		return dir, true
	case dir == root:
		return "", true
	case strings.HasPrefix(dir, root+"/"):
		return dir[len(root)+1:], true
	}
	return "", false
}

// goImporters maps a Go import path to the packages importing it, from the Go
// dependency facts ("<importer> -> <import path>"). Read by name, not through graph
// keys, so a package the configuration ignores is still found by what imports it.
func (s *selector) goImporters() map[string][]string {
	if s.importedBy != nil {
		return s.importedBy
	}
	s.importedBy = map[string][]string{}
	for f := range s.store.OfKind(facts.KindDependency) {
		if f.PropString("language") != "go" {
			continue
		}
		from, _, ok := strings.Cut(f.Name, " -> ")
		if !ok {
			continue
		}
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelImports {
				s.importedBy[rel.Target] = append(s.importedBy[rel.Target], from)
			}
		}
	}
	return s.importedBy
}

func goPackageDirs(store *facts.Store) map[string]string {
	dirs := map[string]string{}
	for m := range store.OfKind(facts.KindModule) {
		if facts.IsGoPackage(m) {
			dirs[facts.ModulePath(m)] = m.Name
		}
	}
	return dirs
}

func isGoSource(p string) bool { return strings.HasSuffix(p, ".go") }

func isGoTest(p string) bool { return strings.HasSuffix(p, "_test.go") }

// Commands are the go test invocations that run sel: the whole suite on a full run,
// otherwise the packages that run whole together, each package with a -run pattern on
// its own. A package of a nested module runs from inside it (go -C), since the go
// command tests only the packages of the module it runs in.
func Commands(sel Selection) []string {
	if sel.NoCommand != "" {
		return nil
	}
	if sel.Full {
		if len(sel.Modules) == 0 {
			return []string{"go test ./..."}
		}
		out := make([]string, 0, len(sel.Modules))
		for _, m := range sel.Modules {
			out = append(out, goTest(m)+" ./...")
		}
		return out
	}
	var mods []string
	byMod := map[string][]Package{}
	for _, p := range sel.Packages {
		if _, ok := byMod[p.Module]; !ok {
			mods = append(mods, p.Module)
		}
		byMod[p.Module] = append(byMod[p.Module], p)
	}
	sort.Strings(mods)
	var out []string
	for _, m := range mods {
		var whole, run []string
		for _, p := range byMod[m] {
			dir := "./" + p.Dir
			if m != "" {
				dir = "./" + strings.TrimPrefix(p.Dir, m+"/")
				if p.Dir == m {
					dir = "."
				}
			}
			if p.Dir == "." {
				dir = "."
			}
			if p.Run == "" {
				whole = append(whole, dir)
				continue
			}
			run = append(run, goTest(m)+" "+dir+" -run '"+p.Run+"'")
		}
		if len(whole) > 0 {
			out = append(out, goTest(m)+" "+strings.Join(whole, " "))
		}
		out = append(out, run...)
	}
	return out
}

// goTest is the go test invocation for the module in directory mod ("" or "." for the
// one at the root).
func goTest(mod string) string {
	if mod == "" || mod == "." {
		return "go test"
	}
	return "go -C " + mod + " test"
}

// grade finds, for each changed Go symbol, its nearest Go test.
func grade(g *facts.Graph, syms []locate.Symbol, dispatch map[string][]string, store *facts.Store) []Graded {
	tests := map[string]string{} // graph key -> test file
	for f := range store.OfKind(facts.KindTestRef) {
		if f.PropString("language") == "go" {
			tests[g.KeyOf(&f)] = f.File
		}
	}
	var out []Graded
	seen := map[string]bool{}
	for _, sym := range syms {
		// Functions and methods: a test reaches them by calling them. Constants,
		// variables and types it reaches by naming them, which test references do not
		// record, so grading those would call them untested when they are not.
		if !isGoSource(sym.File) || seen[sym.Name] || (sym.SymbolKind != "function" && sym.SymbolKind != "method") {
			continue
		}
		seen[sym.Name] = true
		r := Graded{Symbol: sym.Name, File: sym.File, Line: sym.Line, Grade: GradeNone}
		key := g.KeyOf(&facts.Fact{Name: sym.Name, Repo: sym.Repo})
		if hit, steps, ok := g.NearestReverse(g.RollupSeeds(key), dispatch, func(k string) bool { _, t := tests[k]; return t }); ok {
			r.Steps, r.Test = steps, tests[hit]
			switch {
			case steps <= 1:
				r.Grade = GradeDirect
			case steps <= 3:
				r.Grade = GradeNear
			default:
				r.Grade = GradeFar
			}
		}
		out = append(out, r)
	}
	// Untested first, then the furthest tested: what most needs a test leads.
	rank := map[string]int{GradeNone: 0, GradeFar: 1, GradeNear: 2, GradeDirect: 3}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.Grade] != rank[b.Grade] {
			return rank[a.Grade] < rank[b.Grade]
		}
		if a.Steps != b.Steps {
			return a.Steps > b.Steps
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return out
}

// CoverageText says how near the change is tested: a count per grade, then the
// symbols no test reaches and, with far, those only a distant test reaches, at most
// limit of them. Empty when nothing was graded.
func CoverageText(cov []Graded, far bool, limit int) []string {
	if len(cov) == 0 {
		return nil
	}
	count := map[string]int{}
	for _, g := range cov {
		count[g.Grade]++
	}
	out := []string{fmt.Sprintf("%d changed symbol(s): %d tested directly, %d near, %d only from far, %d by no test",
		len(cov), count[GradeDirect], count[GradeNear], count[GradeFar], count[GradeNone])}
	listed := 0
	for _, g := range cov {
		if g.Grade != GradeNone && (g.Grade != GradeFar || !far) {
			continue
		}
		if listed == limit {
			out = append(out, fmt.Sprintf("and %d more", count[GradeNone]+boolCount(far, count[GradeFar])-limit))
			break
		}
		listed++
		at := g.File
		if g.Line > 0 {
			at = fmt.Sprintf("%s:%d", g.File, g.Line)
		}
		if g.Grade == GradeNone {
			out = append(out, fmt.Sprintf("untested: %s (%s): a test calling it would be the first", g.Symbol, at))
		} else {
			out = append(out, fmt.Sprintf("far: %s (%s): nearest test %s, %d steps away", g.Symbol, at, g.Test, g.Steps))
		}
	}
	return out
}

func boolCount(b bool, n int) int {
	if b {
		return n
	}
	return 0
}
