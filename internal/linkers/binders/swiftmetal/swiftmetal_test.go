package swiftmetal

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func metalFn(module, name, stage string, hostNames ...string) facts.Fact {
	f := facts.Fact{Kind: facts.KindSymbol, Name: module + "." + name, File: module + "/a.metal",
		Props:     map[string]any{"language": "metal", "symbol_kind": facts.SymbolFunc, facts.PropMetalStage: stage},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: module}}}
	if len(hostNames) > 0 {
		f.SetProp(facts.PropMetalHostNames, hostNames)
	}
	return f
}

func swiftFn(module, name string, metal ...string) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: module + "." + name, File: module + "/a.swift",
		Props:     map[string]any{"language": "swift", "symbol_kind": facts.SymbolFunc, facts.PropMetalFunctions: metal},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: module}}}
}

// A name binds to the one function it names, the module's own before another's, and to
// none when several or only a helper have it.
func TestBindsOneFunctionPerName(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		metalFn("Lib", "scale@A_metal", "kernel"),
		metalFn("Lib", "helper", ""),
		metalFn("Lib", "twice@A_metal", "vertex"), metalFn("Lib", "twice@B_metal", "vertex"),
		metalFn("Other", "scale", "kernel"),
		metalFn("Other", "mul", "kernel", "mul_f32", "mul_f16"),
		metalFn("X", "shared", "kernel"), metalFn("Y", "shared", "kernel"),
		swiftFn("Lib", "host", "scale", "helper", "twice", "mul_f16", "shared", "missing"),
		swiftFn("App", "far", "scale"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{"Lib.host": {"Lib.scale@A_metal", "Other.mul"}, "App.far": nil} {
		f := store.ByName(name)[0]
		var got []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelNames {
				got = append(got, r.Target)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s names %v, want %v", name, got, want)
		}
		if cross := f.PropStrings(facts.PropCrossLanguage); !slices.Equal(cross, want) {
			t.Errorf("%s cross-language %v, want %v", name, cross, want)
		}
	}
	// The graph keeps the bound edge, so the kernel's dependents include the host.
	g := facts.NewGraph(store.All())
	res := g.Traverse("Lib.scale@A_metal", "reverse", nil, nil, 2, 10)
	if !slices.ContainsFunc(res.Nodes, func(n facts.TraversalNode) bool { return n.Name == "Lib.host" }) {
		t.Errorf("the kernel's dependents = %v", res.Nodes)
	}
}

// An edge into another language that no binder resolved is a coincidence of names.
func TestUnboundEdgeAcrossLanguagesIsDropped(t *testing.T) {
	host := swiftFn("Lib", "host")
	host.Relations = append(host.Relations, facts.Relation{Kind: facts.RelCalls, Target: "Lib.mix"})
	g := facts.NewGraph([]facts.Fact{host, metalFn("Lib", "mix", "")})
	res := g.Traverse("Lib.host", "forward", nil, nil, 2, 10)
	if slices.ContainsFunc(res.Nodes, func(n facts.TraversalNode) bool { return n.Name == "Lib.mix" }) {
		t.Errorf("host reaches %v", res.Nodes)
	}
}

// A directory another language has a module for keeps that one alone.
func TestSharedModuleIsOneFact(t *testing.T) {
	mod := func(name, lang string) facts.Fact {
		return facts.Fact{Kind: facts.KindModule, Name: name, File: name, Props: map[string]any{"language": lang}}
	}
	store := facts.NewStore()
	store.Add(mod("Core", "metal"), mod("Core", "swift"), mod("Shaders", "metal"))
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range store.All() {
		got = append(got, f.Name+" "+f.PropString("language"))
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"Core swift", "Shaders metal"}) {
		t.Errorf("modules = %v", got)
	}
}
