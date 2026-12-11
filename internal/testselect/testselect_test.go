package testselect

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/locate"
)

// A small Go module, shaped as the Go extractor writes it:
//
//	a.F <- b.G <- c.K       b imports a, c imports b
//	a.T.M implements a.I.M; d.Use calls a.I.M
//	a/a_test.go calls a.F; b/b_test.go calls b.G; c/c_test.go calls c.K
//	d/d_test.go calls d.Use; e/e_test.go calls e.Alone (unrelated)
//	old/old_test.go calls a.Removed, which the change deleted
func fixture() *facts.Store {
	sym := func(name, file string, line, end int, calls ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindSymbol, Name: "ex.com/m/" + name, File: file, Line: line, EndLine: end,
			Props: map[string]any{"language": "go", "symbol_kind": "function"}}
		for _, c := range calls {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: "ex.com/m/" + c})
		}
		return f
	}
	mod := func(dir string, embeds ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindModule, Name: "ex.com/m/" + dir, File: dir, Props: map[string]any{"language": "go"}}
		if len(embeds) > 0 {
			f.Props[facts.PropEmbeds] = embeds
		}
		return f
	}
	dep := func(from, to string) facts.Fact {
		return facts.Fact{Kind: facts.KindDependency, Name: "ex.com/m/" + from + " -> ex.com/m/" + to, File: from + "/x.go",
			Props:     map[string]any{"language": "go", "source": "internal"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "ex.com/m/" + to}}}
	}
	test := func(file string, imports []string, calls ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindTestRef, Name: file, File: file, Props: map[string]any{"language": "go"}}
		for _, imp := range imports {
			f.Props[facts.PropTestImports] = append(f.PropStrings(facts.PropTestImports), "ex.com/m/"+imp)
		}
		for _, c := range calls {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: "ex.com/m/" + c})
		}
		return f
	}
	s := facts.NewStore()
	s.Add(
		mod("a"), mod("b", "static", "tmpl/*.tmpl"), mod("c"), mod("d"), mod("e"), mod("z"), mod("t"),
		dep("b", "a"), dep("c", "b"), dep("d", "a"), dep("e", "vend"),
		sym("a.F", "a/a.go", 5, 9),
		sym("a.I.M", "a/a.go", 11, 11),
		sym("a.T.M", "a/a.go", 13, 15),
		sym("a.Lonely", "a/a.go", 17, 18),
		sym("b.G", "b/b.go", 3, 6, "a.F"),
		sym("c.K", "c/c.go", 3, 6, "b.G"),
		sym("d.Use", "d/d.go", 3, 6, "a.I.M"),
		sym("e.Alone", "e/e.go", 3, 6),
		// z calls a method named like a's interface method without importing a:
		// what name-based dispatch over-reaches to.
		sym("z.Use", "z/z.go", 3, 6, "a.I.M"),
		test("a/a_test.go", nil, "a.F"),
		test("b/b_test.go", nil, "b.G"),
		test("c/c_test.go", nil, "c.K"),
		test("d/d_test.go", nil, "d.Use"),
		func() facts.Fact {
			f := test("e/e_test.go", nil, "e.Alone")
			f.Props[facts.PropEmbeds] = []string{"cases/*.json"}
			return f
		}(),
		test("z/z_test.go", nil, "z.Use"),
		// t imports b only from its test file.
		test("t/t_test.go", []string{"b"}, "b.G"),
		test("old/old_test.go", []string{"a"}, "a.Removed"),
	)
	s.BuildGraph()
	return s
}

func symbol(store *facts.Store, name string) locate.Symbol {
	for f := range store.OfKind(facts.KindSymbol) {
		if f.Name == "ex.com/m/"+name {
			return locate.Symbol{Name: f.Name, File: f.File, Line: f.Line, EndLine: f.EndLine, SymbolKind: f.PropString("symbol_kind")}
		}
	}
	panic("no symbol " + name)
}

func pkgOf(sel Selection, dir string) *Package {
	for i := range sel.Packages {
		if sel.Packages[i].Dir == dir {
			return &sel.Packages[i]
		}
	}
	return nil
}

func TestSelectReachesTestsAtAnyDepth(t *testing.T) {
	store := fixture()
	sel := Select(store, Change{
		Symbols: []locate.Symbol{symbol(store, "a.F")},
		Files:   []File{{Path: "a/a.go", Matched: true}},
	}, Options{})
	if sel.Full {
		t.Fatalf("a symbol change must not run the whole suite: %+v", sel.Widened)
	}
	a := pkgOf(sel, "a")
	if a == nil || !a.Whole {
		t.Fatalf("the changed package runs whole: %+v", sel.Packages)
	}
	for dir, depth := range map[string]int{"b": 2, "c": 3} {
		p := pkgOf(sel, dir)
		if p == nil || len(p.Tests) != 1 || p.Tests[0].Depth != depth {
			t.Fatalf("package %s: want its test at depth %d, got %+v", dir, depth, p)
		}
	}
	c := pkgOf(sel, "c").Tests[0]
	if want := []string{"c/c_test.go", "ex.com/m/c.K", "ex.com/m/b.G", "ex.com/m/a.F"}; strings.Join(c.Why, " ") != strings.Join(want, " ") {
		t.Errorf("why = %v, want %v", c.Why, want)
	}
	if pkgOf(sel, "e") != nil || pkgOf(sel, "d") != nil {
		t.Errorf("tests that do not reach the change are selected: %+v", sel.Packages)
	}
	if sel.Packages[0].Dir != "a" {
		t.Errorf("the changed package comes first, got %s", sel.Packages[0].Dir)
	}
}

func TestSelectCrossesInterfaces(t *testing.T) {
	store := fixture()
	sel := Select(store, Change{
		Symbols: []locate.Symbol{symbol(store, "a.T.M")},
		Files:   []File{{Path: "a/a.go", Matched: true}},
	}, Options{Dispatch: map[string][]string{"ex.com/m/a.T.M": {"ex.com/m/a.I.M"}}})
	d := pkgOf(sel, "d")
	if d == nil || len(d.Tests) != 1 || !d.Tests[0].ThroughInterface {
		t.Fatalf("a test calling the interface must be selected, marked through it: %+v", sel.Packages)
	}
	none := Select(store, Change{
		Symbols: []locate.Symbol{symbol(store, "a.T.M")},
		Files:   []File{{Path: "a/a.go", Matched: true}},
	}, Options{})
	if pkgOf(none, "d") != nil {
		t.Fatalf("without dispatch the interface caller is not reachable; the fixture is wrong")
	}
	if pkgOf(sel, "z") != nil {
		t.Errorf("z's test binary does not link a, so no test in it can run the change: %+v", sel.Packages)
	}
}

func TestSelectWidens(t *testing.T) {
	store := fixture()
	t.Run("unrecognised file runs everything", func(t *testing.T) {
		sel := Select(store, Change{Files: []File{{Path: "config/settings.yaml"}}}, Options{})
		if !sel.Full || len(sel.Packages) != 0 || len(sel.Widened) != 1 || !strings.Contains(sel.Widened[0].Reason, "settings.yaml") {
			t.Fatalf("got %+v", sel)
		}
	})
	t.Run("lines outside declarations widen to importers", func(t *testing.T) {
		sel := Select(store, Change{Files: []File{{Path: "a/a.go", Matched: true, Outside: 1}}}, Options{})
		for _, dir := range []string{"a", "b", "c", "d", "t"} {
			if p := pkgOf(sel, dir); p == nil || !p.Whole {
				t.Errorf("package %s imports a, directly or not, and must run whole: %+v", dir, sel.Packages)
			}
		}
		if pkgOf(sel, "e") != nil || pkgOf(sel, "z") != nil {
			t.Errorf("e and z do not import a")
		}
	})
	t.Run("unknown old side widens to importers", func(t *testing.T) {
		sel := Select(store, Change{Files: []File{{Path: "b/b.go", Matched: true}}, OldUnknown: "no git"}, Options{})
		if p := pkgOf(sel, "c"); p == nil || !p.Whole {
			t.Fatalf("c imports b: %+v", sel.Packages)
		}
		if pkgOf(sel, "a") != nil {
			t.Errorf("a does not import b")
		}
	})
	t.Run("a Go file the graph holds nothing of widens to importers", func(t *testing.T) {
		sel := Select(store, Change{Files: []File{{Path: "b/cgo.go"}}}, Options{})
		if sel.Full || pkgOf(sel, "c") == nil || !pkgOf(sel, "c").Whole || pkgOf(sel, "a") != nil {
			t.Fatalf("got %+v", sel)
		}
		// An ignored directory holds no package fact; its import path follows from
		// the module root, and the import edges naming it still lead to importers.
		ignored := Select(store, Change{Files: []File{{Path: "vend/v.go"}}}, Options{})
		if ignored.Full || pkgOf(ignored, "vend") == nil || pkgOf(ignored, "e") == nil || pkgOf(ignored, "a") != nil {
			t.Fatalf("an ignored package widens to what imports it: %+v", ignored)
		}
	})
	t.Run("a test file change runs its package", func(t *testing.T) {
		sel := Select(store, Change{Files: []File{{Path: "e/e_test.go"}}}, Options{})
		if sel.Full || pkgOf(sel, "e") == nil {
			t.Fatalf("got %+v", sel)
		}
	})
}

func TestSelectFileRules(t *testing.T) {
	store := fixture()
	sel := func(opt Options, files ...File) Selection { return Select(store, Change{Files: files}, opt) }
	t.Run("testdata runs the package that owns it", func(t *testing.T) {
		got := sel(Options{}, File{Path: "c/testdata/golden/x.json"}, File{Path: "c/testdata/fixture.go"})
		if got.Full || len(got.Packages) != 1 || got.Packages[0].Dir != "c" || !got.Packages[0].Whole {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a file a package embeds runs the package and what links it", func(t *testing.T) {
		for _, f := range []string{"b/static/css/site.css", "b/tmpl/page.tmpl"} {
			got := sel(Options{}, File{Path: f})
			if got.Full || pkgOf(got, "b") == nil || pkgOf(got, "c") == nil || pkgOf(got, "a") != nil {
				t.Fatalf("%s: got %+v", f, got)
			}
		}
		if got := sel(Options{}, File{Path: "b/tmpl/sub/page.tmpl"}); !got.Full {
			t.Errorf("a pattern does not reach below its own directory: %+v", got)
		}
	})
	t.Run("a file a test embeds runs its package only", func(t *testing.T) {
		got := sel(Options{}, File{Path: "e/cases/one.json"})
		if got.Full || len(got.Packages) != 1 || got.Packages[0].Dir != "e" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a symbol in a placed file needs no full run", func(t *testing.T) {
		embedded := Select(store, Change{
			Files:   []File{{Path: "e/cases/one.json"}},
			Symbols: []locate.Symbol{{Name: "e/cases.render", File: "e/cases/one.json", Line: 1}},
		}, Options{})
		if embedded.Full || pkgOf(embedded, "e") == nil {
			t.Fatalf("the embedding package covers it: %+v", embedded)
		}
		loose := Select(store, Change{
			Files:   []File{{Path: "web/app.js"}},
			Symbols: []locate.Symbol{{Name: "web.render", File: "web/app.js", Line: 1}},
		}, Options{Reads: []Reads{{Files: []string{"other/**"}, Packages: []string{"c"}}}})
		if !loose.Full {
			t.Fatalf("a symbol in a file no rule places runs everything: %+v", loose)
		}
	})
	t.Run("enola's own output selects nothing", func(t *testing.T) {
		got := sel(Options{}, File{Path: ".enola/baseline/facts.jsonl"}, File{Path: "sub/.enola/receipt.json"})
		if got.Full || len(got.Packages) != 0 || len(got.Widened) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("module files run everything", func(t *testing.T) {
		got := sel(Options{}, File{Path: "go.sum"})
		if !got.Full || !strings.Contains(got.Widened[0].Reason, "module requirements") {
			t.Fatalf("got %+v", got)
		}
		if got := sel(Options{}, File{Path: "c/testdata/repo/go.mod"}); got.Full || pkgOf(got, "c") == nil {
			t.Fatalf("a fixture module is its owner's testdata: %+v", got)
		}
	})
	t.Run("ignored files select nothing", func(t *testing.T) {
		got := sel(Options{Ignore: []string{"docs/**", "*.md"}}, File{Path: "docs/guide/x.md"}, File{Path: "README.md"})
		if got.Full || len(got.Packages) != 0 || len(got.Widened) != 2 {
			t.Fatalf("got %+v", got)
		}
		if got := sel(Options{}, File{Path: "README.md"}); !got.Full {
			t.Errorf("without the ignore list an unplaced file runs everything")
		}
	})
	t.Run("declared readers run instead of the suite", func(t *testing.T) {
		reads := []Reads{{Files: []string{"**/*.md"}, Packages: []string{"./c", "b"}}}
		got := sel(Options{Reads: reads}, File{Path: "docs/guide/x.md"})
		if got.Full || len(got.Packages) != 2 || !pkgOf(got, "b").Whole || !pkgOf(got, "c").Whole {
			t.Fatalf("got %+v", got)
		}
		if !strings.Contains(pkgOf(got, "c").Reason, "test_selection.reads") {
			t.Errorf("the reason names the declaration: %q", pkgOf(got, "c").Reason)
		}
		if got := sel(Options{Reads: reads}, File{Path: "notes.txt"}); !got.Full {
			t.Errorf("a file no entry matches still runs everything")
		}
		stale := []Reads{{Files: []string{"*.md"}, Packages: []string{"gone"}}}
		if got := sel(Options{Reads: stale}, File{Path: "README.md"}); !got.Full || !strings.Contains(got.Widened[0].Reason, "not a Go package") {
			t.Errorf("a declaration naming no package runs everything: %+v", got)
		}
	})
	t.Run("a test confined to its functions runs them", func(t *testing.T) {
		got := sel(Options{}, File{Path: "c/c_test.go", TestScoped: true, TestFuncs: []string{"TestK"}})
		c := pkgOf(got, "c")
		if c == nil || c.Whole || len(c.Tests) != 1 || !slices.Equal(c.Tests[0].Funcs, []string{"TestK"}) {
			t.Fatalf("got %+v", got)
		}
		// The walk reaching the same file runs it whole.
		both := Select(store, Change{
			Symbols: []locate.Symbol{symbol(store, "c.K")},
			Files:   []File{{Path: "c/c.go", Matched: true}, {Path: "c/c_test.go", TestScoped: true, TestFuncs: []string{"TestK"}}},
		}, Options{})
		for _, tt := range pkgOf(both, "c").Tests {
			if tt.File == "c/c_test.go" && len(tt.Funcs) != 0 {
				t.Errorf("a file the walk reaches runs whole: %+v", tt)
			}
		}
		if got := sel(Options{}, File{Path: "c/c_test.go"}); !pkgOf(got, "c").Whole {
			t.Errorf("a test file changed outside its tests runs its package whole")
		}
	})
}

func TestSelectTestsNamingARemovedSymbol(t *testing.T) {
	store := fixture()
	sel := Select(store, Change{
		Gone:  []locate.Symbol{{Name: "ex.com/m/a.Removed", File: "a/a.go", Line: 20}},
		Files: []File{{Path: "a/a.go", Matched: true}},
	}, Options{})
	p := pkgOf(sel, "old")
	if p == nil || len(p.Tests) != 1 || p.Tests[0].File != "old/old_test.go" {
		t.Fatalf("a test naming the removed symbol no longer compiles and must run: %+v", sel.Packages)
	}
}

// Blank lines and comments outside declarations change nothing; an import does.
func TestImportPathOfAnIgnoredDirectory(t *testing.T) {
	s := &selector{goDirs: map[string]string{
		"a":         "ex.com/m/a",
		"sub/x":     "ex.com/other/x",
		"sub/x/y":   "ex.com/other/x/y",
		"gen/proto": "ex.com/m/gen/proto",
	}}
	for dir, want := range map[string]string{
		"vend":        "ex.com/m/vend",
		"sub/vend":    "ex.com/other/vend",
		"sub":         "ex.com/other",
		"deep/er/one": "ex.com/m/deep/er/one",
	} {
		if got := s.importPathOf(dir); got != want {
			t.Errorf("importPathOf(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestFromDiffOutsideLines(t *testing.T) {
	store := fixture()
	after := locate.NewIndex(store.FactsRef())
	declared := func(string) bool { return true }
	diff := func(body string) string { return "--- a/a/a.go\n+++ b/a/a.go\n" + body }

	ch, err := FromDiff(diff("@@ -1,2 +1,4 @@\n package a\n+\n+// A comment.\n \n"), after, locate.NewIndex(nil), declared)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Files[0].Outside != 0 {
		t.Errorf("blank and comment lines counted as outside: %+v", ch.Files)
	}
	ch, err = FromDiff(diff("@@ -1,2 +1,3 @@\n package a\n+import _ \"ex.com/m/driver\"\n \n"), after, locate.NewIndex(nil), declared)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Files[0].Outside != 1 {
		t.Errorf("a blank import is a change outside declarations: %+v", ch.Files)
	}
	ch, err = FromDiff(diff("@@ -1,2 +1,3 @@\n package a\n+import \"strings\"\n \n"), after, locate.NewIndex(nil), declared)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Files[0].Outside != 0 {
		t.Errorf("a named import is local to its file: %+v", ch.Files)
	}
	ch, err = FromDiff(diff("@@ -1,2 +1,3 @@\n package a\n+//go:build linux\n \n"), after, locate.NewIndex(nil), declared)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Files[0].Outside != 1 {
		t.Errorf("a build constraint is a change outside declarations: %+v", ch.Files)
	}
}

func TestFromDiffNamesRemovedSymbols(t *testing.T) {
	store := fixture()
	after := locate.NewIndex(store.FactsRef())
	before := locate.NewIndex([]facts.Fact{{Kind: facts.KindSymbol, Name: "ex.com/m/a.Removed", File: "a/a.go", Line: 17, EndLine: 19,
		Props: map[string]any{"language": "go", "symbol_kind": "function"}}})
	declared := map[string]bool{}
	for f := range store.OfKind(facts.KindSymbol) {
		declared[f.Name] = true
	}
	diff := "--- a/a/a.go\n+++ b/a/a.go\n@@ -16,4 +16,1 @@\n \n-func Removed() {\n-\treturn\n-}\n"
	ch, err := FromDiff(diff, after, before, func(n string) bool { return declared[n] })
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Gone) != 1 || ch.Gone[0].Name != "ex.com/m/a.Removed" {
		t.Fatalf("gone = %+v", ch.Gone)
	}
}

func TestSelectGradesEachChangedSymbol(t *testing.T) {
	store := fixture()
	sel := Select(store, Change{Symbols: []locate.Symbol{symbol(store, "a.F"), symbol(store, "a.I.M"), symbol(store, "a.Lonely"), symbol(store, "c.K")}}, Options{})
	got := map[string]string{}
	for _, g := range sel.Coverage {
		got[strings.TrimPrefix(g.Symbol, "ex.com/m/")] = fmt.Sprintf("%s %d %s", g.Grade, g.Steps, g.Test)
	}
	want := map[string]string{
		"a.F":      "direct 1 a/a_test.go",
		"a.I.M":    "near 2 d/d_test.go",
		"a.Lonely": "none 0 ",
		"c.K":      "direct 1 c/c_test.go",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
}

func TestCommandsRunEachModuleFromInsideIt(t *testing.T) {
	sel := Selection{Packages: []Package{
		{Dir: "a", Whole: true},
		{Dir: "tools", Module: "tools", Whole: true},
		{Dir: "tools/p", Module: "tools", Run: "^(TestP)$"},
	}}
	want := []string{"go test ./a", "go -C tools test .", "go -C tools test ./p -run '^(TestP)$'"}
	if got := Commands(sel); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	full := Selection{Full: true, Modules: []string{".", "tools"}}
	if got := Commands(full); !slices.Equal(got, []string{"go test ./...", "go -C tools test ./..."}) {
		t.Errorf("full run %q", got)
	}
	if got := Commands(Selection{Full: true}); !slices.Equal(got, []string{"go test ./..."}) {
		t.Errorf("one module %q", got)
	}
}
