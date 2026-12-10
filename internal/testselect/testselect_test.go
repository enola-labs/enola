package testselect

import (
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
	mod := func(dir string) facts.Fact {
		return facts.Fact{Kind: facts.KindModule, Name: "ex.com/m/" + dir, File: dir, Props: map[string]any{"language": "go"}}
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
		mod("a"), mod("b"), mod("c"), mod("d"), mod("e"), mod("z"), mod("t"),
		dep("b", "a"), dep("c", "b"), dep("d", "a"), dep("e", "vend"),
		sym("a.F", "a/a.go", 5, 9),
		sym("a.I.M", "a/a.go", 11, 11),
		sym("a.T.M", "a/a.go", 13, 15),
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
		test("e/e_test.go", nil, "e.Alone"),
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
			return locate.Symbol{Name: f.Name, File: f.File, Line: f.Line, EndLine: f.EndLine}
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
		t.Errorf("an import is a change outside declarations: %+v", ch.Files)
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
