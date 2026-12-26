package swiftextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/extractors/supercalls"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

const superWritten = "super."

// noteSuperCall records `super.name(…)` for resolveSuperCalls, and reports whether
// callee is one. `super.store.save()` is a call on a property.
func (w *astWalker) noteSuperCall(callee *sitter.Node, name string) bool {
	target := callee.ChildByFieldName("target")
	if target == nil {
		target = firstNamedChild(callee)
	}
	idx := w.currentOwner()
	if target == nil || kindOf(target) != "super_expression" || idx < 0 {
		return false
	}
	w.out[idx].AddPropStrings(facts.PropSuperCalls, name)
	w.recordInLoopCall(superWritten + name)
	return true
}

// superType is what a call on super reads of a type.
type superType struct {
	base    string   // a class's superclass, or the protocol written in its place
	others  []string // every supertype it names
	class   bool
	methods map[string]string // by short name, its extensions' included
}

// resolveSuperCalls binds each `super.m()` to the nearest m above the class: along its
// superclasses, then in the extensions of the protocols those conform to. The protocols
// the class itself adds are no part of super. declared names the repository's
// declaration of a type a fact names; another type goes by its simple name, under which
// the repository's extensions of it are found.
func resolveSuperCalls(allFacts []facts.Fact, declared func(f *facts.Fact, typ string) string) {
	var types map[string]*superType
	name := func(f *facts.Fact, typ string) string {
		if t := declared(f, typ); t != "" {
			return t
		}
		return lastDotComponent(typ)
	}
	owner := func(f *facts.Fact) string {
		if t := types[f.Name]; t != nil && t.class {
			return f.Name // a stored property's initializer
		}
		o := ownerOf(f.Name)
		if t := types[o]; o == "" || t != nil && t.class {
			return o
		}
		return name(f, lastDotComponent(o)) // an extension in another directory
	}
	supercalls.Apply(allFacts, superWritten, func(f *facts.Fact, member string) string {
		if types == nil {
			types = superTypes(allFacts, name)
		}
		t := types[owner(f)]
		if t == nil {
			return ""
		}
		var line []*superType
		seen := map[*superType]bool{t: true}
		for next := types[t.base]; next != nil && !seen[next]; next = types[next.base] {
			if m := next.methods[member]; m != "" {
				return m
			}
			seen[next] = true
			line = append(line, next)
		}
		for len(line) > 0 {
			t, line = line[0], line[1:]
			for _, o := range t.others {
				p := types[o]
				if p == nil || seen[p] {
					continue
				}
				if m := p.methods[member]; m != "" {
					return m
				}
				seen[p] = true
				line = append(line, p)
			}
		}
		return ""
	})
}

// superTypes indexes the types by declared name, or by simple name for a type only
// extended here.
func superTypes(allFacts []facts.Fact, name func(f *facts.Fact, typ string) string) map[string]*superType {
	types := map[string]*superType{}
	at := func(n string) *superType {
		if types[n] == nil {
			types[n] = &superType{methods: map[string]string{}}
		}
		return types[n]
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolInterface, facts.SymbolExtension:
			own := f.Name
			if i := strings.IndexByte(own, '+'); i > 0 { // `extension Repo: Greets`
				own = name(f, lastDotComponent(own[:i]))
			}
			t := at(own)
			t.class = t.class || own == f.Name
			if b := f.PropString(facts.PropSuperBase); b != "" {
				t.base = name(f, b)
			}
			for _, r := range f.Relations {
				if r.Kind == facts.RelImplements {
					t.others = append(t.others, name(f, r.Target))
				}
			}
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		// A requirement has no body for super to run.
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolMethod || f.PropBool(propRequirement) {
			continue
		}
		o := ownerOf(f.Name)
		if t := types[o]; t == nil || !t.class {
			if o = lastDotComponent(o); o == "" {
				continue
			}
			o = name(f, o)
		}
		if t, short := at(o), lastDotComponent(f.Name); t.methods[short] == "" {
			t.methods[short] = f.Name
		}
	}
	return types
}
