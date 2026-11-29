package swiftc

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func cModule(name, target string) facts.Fact {
	return facts.Fact{Kind: facts.KindModule, Name: name, File: name, Repo: "kit",
		Props: map[string]any{"language": "c", "spm_target": target}}
}

func cFunc(name, file string) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Repo: "kit",
		Props: map[string]any{"language": "c", "symbol_kind": facts.SymbolFunc}}
}

func swiftFn(name, file string, calls ...string) facts.Fact {
	f := facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Repo: "kit",
		Props: map[string]any{"language": "swift", "symbol_kind": facts.SymbolFunc, "calls_in_loop": slices.Clone(calls)}}
	for _, c := range calls {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: c})
	}
	return f
}

func swiftImport(from, file, target string) facts.Fact {
	return facts.Fact{Kind: facts.KindDependency, Name: from + " -> " + target, File: file, Repo: "kit",
		Props:     map[string]any{"language": "swift"},
		Relations: []facts.Relation{{Kind: facts.RelImports, Target: target}}}
}

func fact(store *facts.Store, name string) facts.Fact {
	for _, f := range store.FactsRef() {
		if f.Name == name {
			return f
		}
	}
	return facts.Fact{}
}

func callsOf(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls {
			out = append(out, r.Target)
		}
	}
	return out
}

// A Swift call of a C function binds through the C target its module imports. A
// call its own module answers, a name two imported C targets declare, and a C
// target the module does not import bind nothing.
func TestSwiftCallOfACFunctionBindsThroughTheImportedTarget(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		cModule("Sources/CShim", "CShim"),
		cModule("Sources/COther", "COther"),
		cModule("Sources/CHidden", "CHidden"),
		cFunc("Sources/CShim.shim_flush", "Sources/CShim/shim.c"),
		cFunc("Sources/CShim.dup", "Sources/CShim/shim.c"),
		cFunc("Sources/COther.dup", "Sources/COther/other.c"),
		cFunc("Sources/CHidden.hidden", "Sources/CHidden/hidden.c"),
		swiftImport("Sources/Lib", "Sources/Lib/Disk.swift", "Sources/CShim"),
		swiftImport("Sources/Lib", "Sources/Lib/Disk.swift", "Sources/COther"),
		swiftFn("Sources/Lib.local", "Sources/Lib/Disk.swift"),
		swiftFn("Sources/Lib.flushDisk", "Sources/Lib/Disk.swift",
			"Sources/Lib.shim_flush", "Sources/Lib.dup", "Sources/Lib.hidden", "Sources/Lib.local"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	f := fact(store, "Sources/Lib.flushDisk")
	want := []string{"Sources/CShim.shim_flush", "Sources/Lib.dup", "Sources/Lib.hidden", "Sources/Lib.local"}
	if got := callsOf(f); !slices.Equal(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if got, _ := f.PropAny("calls_in_loop").([]string); !slices.Equal(got, want) {
		t.Errorf("calls_in_loop = %v, want %v", got, want)
	}
}

// A C module without SwiftPM identity is no Clang module a Swift file imports.
func TestSwiftCNeedsASwiftPMCTarget(t *testing.T) {
	store := facts.NewStore()
	m := cModule("src", "")
	store.Add(m, cFunc("src.f", "src/f.c"),
		swiftImport("App", "App/a.swift", "src"),
		swiftFn("App.run", "App/a.swift", "App.f"))
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := callsOf(fact(store, "App.run")); !slices.Equal(got, []string{"App.f"}) {
		t.Errorf("calls = %v", got)
	}
}

// A fact read from the extractor cache holds its lists as []any; a warm run must rename
// what a cold run renames.
func TestSwiftCRenamesLoopCallsOfACachedFact(t *testing.T) {
	store := facts.NewStore()
	cached := swiftFn("Sources/Lib.flushDisk", "Sources/Lib/Disk.swift", "Sources/Lib.shim_flush")
	cached.Props["calls_in_loop"] = []any{"Sources/Lib.shim_flush"}
	store.Add(cModule("Sources/CShim", "CShim"),
		cFunc("Sources/CShim.shim_flush", "Sources/CShim/shim.c"),
		swiftImport("Sources/Lib", "Sources/Lib/Disk.swift", "Sources/CShim"),
		cached)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	f := fact(store, "Sources/Lib.flushDisk")
	if got, want := f.PropStrings("calls_in_loop"), []string{"Sources/CShim.shim_flush"}; !slices.Equal(got, want) {
		t.Errorf("calls_in_loop = %v, want %v", got, want)
	}
}
