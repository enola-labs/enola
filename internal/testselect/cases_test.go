package testselect

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/locate"
)

// casesFixture: package p with production P.A, P.B, P.C, and three test files: one
// calling A directly, one whose test reaches B through a helper declared in another
// file, and one whose TestMain calls C.
func casesFixture() *facts.Store {
	sym := func(name string, line int) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: "ex.com/m/p." + name, File: "p/p.go", Line: line, EndLine: line + 2,
			Props: map[string]any{"language": "go", "symbol_kind": "function"}}
	}
	ref := func(file string, targets []string, cases ...facts.TestCase) facts.Fact {
		f := facts.Fact{Kind: facts.KindTestRef, Name: file, File: file,
			Props: map[string]any{"language": "go", facts.PropTestPackage: "p"}}
		for _, t := range targets {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: "ex.com/m/p." + t})
		}
		var enc []string
		for _, c := range cases {
			enc = append(enc, c.String())
		}
		f.Props[facts.PropTestCases] = enc
		return f
	}
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindModule, Name: "ex.com/m/p", File: "p", Props: map[string]any{"language": "go"}},
		sym("A", 3), sym("B", 7), sym("C", 11),
		ref("p/a_test.go", []string{"A"},
			facts.TestCase{Kind: facts.TestCaseTest, Name: "TestA", Rels: []int{0}},
			facts.TestCase{Kind: facts.TestCaseTest, Name: "TestOther"}),
		ref("p/helpers_test.go", []string{"B"},
			facts.TestCase{Kind: facts.TestCaseHelper, Name: "setup", Rels: []int{0}}),
		ref("p/b_test.go", nil,
			facts.TestCase{Kind: facts.TestCaseTest, Name: "TestB", Refs: []string{"setup"}},
			facts.TestCase{Kind: facts.TestCaseTest, Name: "TestUnrelated"}),
		ref("p/main_test.go", []string{"C"},
			facts.TestCase{Kind: facts.TestCasePackage, Name: "TestMain", Rels: []int{0}}),
		// q's TestMain names p.C, but q's test binary does not link p: the walk
		// over-reached (name-based dispatch does), so q must not run.
		facts.Fact{Kind: facts.KindModule, Name: "ex.com/m/q", File: "q", Props: map[string]any{"language": "go"}},
		func() facts.Fact {
			f := ref("q/main_test.go", []string{"C"}, facts.TestCase{Kind: facts.TestCasePackage, Name: "TestMain", Rels: []int{0}})
			f.Name, f.File = "q/main_test.go", "q/main_test.go"
			return f
		}(),
	)
	s.BuildGraph()
	return s
}

func TestSelectTestFunctions(t *testing.T) {
	store := casesFixture()
	sel := func(name string) Package {
		got := Select(store, Change{Symbols: []locate.Symbol{symbol(store, "p."+name)}}, Options{})
		if got.Full || len(got.Packages) != 1 {
			t.Fatalf("%s: got %+v", name, got)
		}
		return got.Packages[0]
	}
	if p := sel("A"); p.Whole || p.Run != "^(TestA)$" {
		t.Errorf("a direct call runs that test only: %+v", p)
	}
	if p := sel("B"); p.Whole || p.Run != "^(TestB)$" {
		t.Errorf("a helper in another file runs the tests naming it: %+v", p)
	}
	if p := sel("C"); !p.Whole || p.Run != "" || p.Dir != "p" {
		t.Errorf("TestMain runs for every test: its package runs whole, and only a package linking the change: %+v", p)
	}
}
