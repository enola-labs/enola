package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A macro before a template return type makes the parser read the macro as the type
// and the type as the function's scope.
func TestMacroBeforeReturnTypeIsNoScope(t *testing.T) {
	ff := extractProject(t, map[string]string{"lib/api.hpp": `#pragma once
namespace lib {
LIB_API std::vector<int> items(int a);
LIB_API std::vector<int> build(int a) { return fill(a); }
std::vector<int> Widget::other(int a) { return 1; }
}
`, "lib/api.cpp": "#include \"api.hpp\"\nnamespace lib {\nstd::vector<int> items(int a) { return build(a); }\n}\n"})
	for _, name := range []string{"lib.lib::items", "lib.lib::build"} {
		f := mustFact(t, ff, name)
		if sk := f.PropString("symbol_kind"); sk != facts.SymbolFunc {
			t.Errorf("%s is a %s", name, sk)
		}
		if r := f.PropString("receiver"); r != "" {
			t.Errorf("%s has receiver %q", name, r)
		}
		if !f.PropBool(propBehindMacro) {
			t.Errorf("%s is declared behind a macro", name)
		}
	}
	if n := countByName(ff, "lib.lib::items"); n != 1 {
		t.Errorf("%d facts for items, want its prototype and definition in 1", n)
	}
	if !hasRelation(mustFact(t, ff, "lib.lib::items"), facts.RelCalls, "lib.lib::build") {
		t.Error("items calls build")
	}
	if f := mustFact(t, ff, "lib.lib::Widget::other"); f.PropString("receiver") != "Widget" || f.PropBool(propBehindMacro) {
		t.Errorf("other: %+v, want a plain member of Widget", f.Props)
	}
}

// A macro after the name takes the parameters, and is not the name.
func TestMacroAfterTheNameIsNotTheName(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"lib/old.cpp": "LIB_API std::vector<int> ARGS(int a);\nint f() { return 1; }\n",
	})
	mustFact(t, ff, "lib.f")
	if _, ok := findFact(ff, "lib.ARGS"); ok {
		t.Error("a macro is declared as a symbol")
	}
}

// A call statement with an argument of a dependent type reads as a declaration.
func TestCallWithDependentTypeArgument(t *testing.T) {
	ff := extractProject(t, map[string]string{"lib/copy.cpp": `template <class L> void copy_(const L &l, int b, int tag) {}
namespace gmm { template <class L> void mult_(const L &l, int tag) {} }
template <class L> void copy(const L &l, int b) {
	copy_(l, b, typename traits<L>::tag());
	for (int i = 0; i < b; ++i)
		gmm::mult_(l, typename traits<L>::tag());
	int local(int);
}
`})
	f := mustFact(t, ff, "lib.copy")
	for _, callee := range []string{"lib.copy_", "lib.gmm::mult_"} {
		if !hasRelation(f, facts.RelCalls, callee) {
			t.Errorf("copy calls %s: %+v", callee, f.Relations)
		}
	}
	if hasRelation(f, facts.RelCalls, "lib.local") {
		t.Error("a prototype is no call")
	}
}
