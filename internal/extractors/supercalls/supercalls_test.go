package supercalls

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func mix(kind, name string) string { return kind + " " + name }

func class(name, base string, mixins ...string) facts.Fact {
	f := facts.Fact{Kind: facts.KindSymbol, Name: name, Props: map[string]any{"symbol_kind": facts.SymbolClass}}
	if base != "" {
		f.SetProp(facts.PropSuperBase, base)
	}
	for _, m := range mixins {
		kind, mod, _ := strings.Cut(m, " ")
		AddMixin(&f, kind, mod)
	}
	return f
}

func module(name string) facts.Fact {
	f := class(name, "")
	f.SetProp("symbol_kind", facts.SymbolInterface)
	return f
}

func method(name string, supers ...string) facts.Fact {
	f := facts.Fact{Kind: facts.KindSymbol, Name: name, Props: map[string]any{"symbol_kind": facts.SymbolMethod}}
	f.AddPropStrings(facts.PropSuperCalls, supers...)
	return f
}

// The lookup order is Ruby's, the one with every kind of mixin in it.
func TestBind_WalksUpFromTheCallersClass(t *testing.T) {
	inc, pre, ext := mix(Include, "Mod"), mix(Prepend, "Mod"), mix(Extend, "Mod")
	for name, c := range map[string]struct {
		all        []facts.Fact
		want       string // of Kid's calls, "" for none
		unresolved []string
	}{
		"the parent's": {[]facts.Fact{
			class("Kid", "Base"), method("Kid#m", "#m"), class("Base", ""), method("Base#m")}, "Base#m", nil},
		"a grandparent's": {[]facts.Fact{
			class("Kid", "Mid"), method("Kid#m", "#m"), class("Mid", "Base"), class("Base", ""), method("Base#m")}, "Base#m", nil},
		"an included module before the parent": {[]facts.Fact{
			class("Kid", "Base", inc), method("Kid#m", "#m"), module("Mod"), method("Mod#m"), class("Base", ""), method("Base#m")}, "Mod#m", nil},
		"the last module included first": {[]facts.Fact{
			class("Kid", "", inc, mix(Include, "Late")), method("Kid#m", "#m"),
			module("Mod"), method("Mod#m"), module("Late"), method("Late#m")}, "Late#m", nil},
		"a module prepended to the parent before the parent": {[]facts.Fact{
			class("Kid", "Base"), method("Kid#m", "#m"), module("Mod"), method("Mod#m"), class("Base", "", pre), method("Base#m")}, "Mod#m", nil},
		"never one prepended to the class itself": {[]facts.Fact{
			class("Kid", "", pre), method("Kid#m", "#m"), module("Mod"), method("Mod#m")}, "", []string{"m"}},
		"an extended module's instance method for a class method": {[]facts.Fact{
			class("Kid", "Base", ext), method("Kid.m", "m"), module("Mod"), method("Mod#m"), class("Base", ""), method("Base.m")}, "Mod#m", nil},
		"a class method is no instance method": {[]facts.Fact{
			class("Kid", "Base"), method("Kid.m", "m"), class("Base", ""), method("Base#m")}, "", []string{"m"}},
		"no edge past a parent outside the repository": {[]facts.Fact{
			class("Kid", "Gem"), method("Kid#m", "#m"), class("Other", ""), method("Other#m")}, "", []string{"m"}},
		"no edge past a module outside the repository": {[]facts.Fact{
			class("Kid", "Base", mix(Include, "Gem")), method("Kid#m", "#m"), class("Base", ""), method("Base#m")}, "", []string{"m"}},
		"no edge where two declarations name different parents": {[]facts.Fact{
			class("Kid", "Base"), class("Kid", "Else"), method("Kid#m", "#m"), class("Base", ""), method("Base#m"), class("Else", "")}, "", []string{"m"}},
		"a class that inherits from itself ends": {[]facts.Fact{
			class("Kid", "Mid"), method("Kid#m", "#m"), class("Mid", "Kid")}, "", []string{"m"}},
	} {
		t.Run(name, func(t *testing.T) {
			Bind(c.all, Options{})
			for _, f := range c.all {
				if f.PropStrings(facts.PropSuperBase) != nil || f.PropStrings(facts.PropSuperCalls) != nil || f.PropString(facts.PropSuperBase) != "" {
					t.Errorf("%s keeps the working props: %v", f.Name, f.Props)
				}
				if f.Name != "Kid#m" && f.Name != "Kid.m" {
					continue
				}
				got := ""
				if len(f.Relations) > 0 {
					got = f.Relations[0].Target
				}
				if got != c.want || !slices.Equal(f.PropStrings(facts.PropUnresolvedSuper), c.unresolved) {
					t.Errorf("calls %q, unresolved %v; want %q, %v", got, f.PropStrings(facts.PropUnresolvedSuper), c.want, c.unresolved)
				}
			}
		})
	}
}

// A trait's method is the class's own in PHP: parent:: steps over it, and a class
// further down finds it before the parent's.
func TestBind_TraitIsCopiedIntoItsClass(t *testing.T) {
	use := mix(Trait, "T")
	all := []facts.Fact{
		class("Kid", "Mid", use), method("Kid::m", "m"),
		class("Mid", "Base", use), method("Mid::n"),
		class("Base", ""), method("Base::m"), module("T"), method("T::m"),
		class("Lone", "Base", use), method("Lone::m", "m"),
	}
	Bind(all, Options{Written: "parent::"})
	if got := all[1].Relations; len(got) != 1 || got[0].Target != "T::m" {
		t.Errorf("Kid::m calls %v, want Mid's T::m", got)
	}
	if got := all[9].Relations; len(got) != 1 || got[0].Target != "Base::m" {
		t.Errorf("Lone::m calls %v, want Base::m", got)
	}
}
