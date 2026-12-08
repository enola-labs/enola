package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A header under include/ declares what a source under src/ defines: the two are
// one function, and a caller that includes only the header calls the definition.
// A free function bears the definition's name, a member its class's.

func countNamed(ff []facts.Fact, name string) int {
	n := 0
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && f.Name == name {
			n++
		}
	}
	return n
}

func TestCppSplitDeclarationJoinsItsDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.hpp": "int Api_Init(int flags);\nnamespace ns { class Engine { public: void Start(); }; }\n",
		"src/api.cc":      "#include \"api.hpp\"\nint Api_Init(int flags) { return flags; }\nnamespace ns { void Engine::Start() {} }\n",
		"bin/main.cc":     "#include \"api.hpp\"\nint main() { ns::Engine e; e.Start(); return Api_Init(0); }\n",
		"other/other.cc":  "int Helper() { return 1; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 0 {
		t.Errorf("the declaration should be joined with its definition, got %d facts", n)
	}
	def := mustFact(t, ff, "src.Api_Init")
	if !def.PropBool("has_body") || def.File != "src/api.cc" {
		t.Errorf("the definition keeps its place, got %+v", def)
	}
	main := mustFact(t, ff, "bin.main")
	for _, want := range []string{"src.Api_Init", "include.ns::Engine::Start"} {
		if !hasRelation(main, facts.RelCalls, want) {
			t.Errorf("main should call %s, got %+v", want, main.Relations)
		}
	}
	// A member keeps the name its class gives it, and the definition's place.
	if n := countNamed(ff, "src.ns::Engine::Start"); n != 0 {
		t.Errorf("the method's definition should be joined with its prototype, got %d facts", n)
	}
	if start := mustFact(t, ff, "include.ns::Engine::Start"); start.File != "src/api.cc" || !start.PropBool("has_body") {
		t.Errorf("the joined member should be at its definition, got %+v", start)
	}
}

func TestCppSplitDeclarationWithTwoDefinitionsStaysApart(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.h": "int Api_Init(int flags);\n",
		"src/a/api.cc":  "#include \"api.h\"\nint Api_Init(int flags) { return flags; }\n",
		"src/b/api.cc":  "#include \"api.h\"\nint Api_Init(int flags) { return 0; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 1 {
		t.Errorf("two definitions are two candidates: the declaration stays, got %d", n)
	}
}

func TestCppSplitDeclarationNeedsTheHeaderInSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.h":      "int Api_Init(int flags);\n",
		"vendor/lib/impl.cc": "int Api_Init(int flags) { return flags; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 1 {
		t.Errorf("a definition whose file cannot include the header is another program's, got %d", n)
	}
}

func TestCppPrototypeBesideItsCallersJoinsTheDefinitionItReaches(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"geo/model.h":        "class Entity {};\n",
		"geo/arrays.cc":      "#include \"model.h\"\nunsigned ColorOf(Entity *e) { return 1; }\nunsigned SizeOf(Entity *e) { return 2; }\n",
		"graphics/arch.h":    "#include \"model.h\"\nextern unsigned SizeOf(Entity *e);\n",
		"graphics/draw.cc":   "#include \"arch.h\"\nextern unsigned ColorOf(Entity *e);\nvoid Draw(Entity *e) { ColorOf(e); SizeOf(e); }\n",
		"tools/unrelated.cc": "extern unsigned ColorOf(Entity *e);\nvoid Other(Entity *e) { ColorOf(e); }\n",
		"pal/pal.h":          "inline int Cas(int x) { return x; }\n",
		"win/intrin.h":       "#include \"../pal/pal.h\"\nextern int Cas(int x);\n",
	})
	if n := countNamed(ff, "graphics.ColorOf"); n != 0 {
		t.Errorf("a prototype where it is called is the definition's, got %d facts", n)
	}
	if n := countNamed(ff, "graphics.SizeOf"); n != 0 {
		t.Errorf("a header's prototype whose directory reaches the definition is the definition's, got %d facts", n)
	}
	draw := mustFact(t, ff, "graphics.Draw")
	for _, want := range []string{"geo.ColorOf", "geo.SizeOf"} {
		if !hasRelation(draw, facts.RelCalls, want) {
			t.Errorf("Draw should call %s, got %+v", want, draw.Relations)
		}
	}
	if n := countNamed(ff, "win.Cas"); n != 1 {
		t.Errorf("a header's inline definition is another platform's, not the prototype's, got %d", n)
	}
	if n := countNamed(ff, "tools.ColorOf"); n != 1 {
		t.Errorf("a source file that reaches nothing of the definition's keeps its prototype, got %d", n)
	}
}

func TestCppSplitDeclarationOfAnotherSignatureStaysApart(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/api.h": "int Api_Init(double flags);\n",
		"src/api.cc":    "#include \"api.h\"\nint Api_Init(int flags) { return flags; }\n",
	})
	if n := countNamed(ff, "include.Api_Init"); n != 1 {
		t.Errorf("an overload with no definition stays a declaration, got %d", n)
	}
}

func TestCppSplitDeclarationLeavesADefinitionItsOwnDirectoryDeclares(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mesh/tet.h":        "class Tet { public: void Out(const char *f); };\n",
		"mesh/tet.cpp":      "#include <tet.h>\nvoid Tet::Out(const char *f) {}\n",
		"contrib/hxt/tet.h": "class Tet { public: void Out(const char *f); };\n",
		"contrib/hxt/a.cpp": "#include \"tet.h\"\nint a() { return 0; }\n",
	})
	if out := mustFact(t, ff, "mesh.Tet::Out"); out.File != "mesh/tet.cpp" {
		t.Errorf("the definition stays with its own header's declaration, got %+v", out)
	}
	if n := countNamed(ff, "contrib/hxt.Tet::Out"); n != 1 {
		t.Errorf("a vendored copy's declaration stays its own, got %d", n)
	}
}
