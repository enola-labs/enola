package swiftextractor

import (
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A static factory, a static or class method that states it returns its own type
// (`static func make() -> Report`, `-> Self`, `-> Self?`), makes a value of that
// type. A call to it is recorded as a call to the method and an instantiation of
// the type, as `Report()` is: the type is constructed, by a method of its own.
// A factory that returns another type, a collection or a Result of it, is a call
// alone, and so is one an extension adds to a type the repository does not
// declare (`extension UIFont { static func brand() -> UIFont }`): the value is the
// framework's, and the call to the extension's method records the dependency.

// propStaticFactory marks a static factory for markStaticFactoryCalls; it does not
// leave the extractor.
const propStaticFactory = "swift_static_factory"

// noteStaticFactory marks f, the function fn declared in the type enclosing, when
// it is a static or class method that states it returns that type.
func noteStaticFactory(f *facts.Fact, enclosing, modifierText string, fn *sitter.Node, src []byte) {
	if enclosing == "" {
		return
	}
	if !isTypeMember(modifierText, fn) {
		return
	}
	if t := statedReturnType(fn, src); t == "Self" || t != "" && t == lastDotComponent(enclosing) {
		f.SetProp(propStaticFactory, true)
	}
}

// isTypeMember reports whether the function fn is a static or class method. The
// grammar keeps `static` in the modifiers, and `class` with them only when another
// modifier precedes it: alone it is a child of the declaration.
func isTypeMember(modifierText string, fn *sitter.Node) bool {
	for _, m := range strings.Fields(modifierText) {
		if m == "static" || m == "class" {
			return true
		}
	}
	for i := uint(0); i < fn.ChildCount(); i++ {
		switch kindOf(fn.Child(i)) {
		case "class":
			return true
		case "func", "simple_identifier":
			return false
		}
	}
	return false
}

// statedReturnType returns the type a function declaration states after its
// arrow, as statedType reads it; "" when it states none.
func statedReturnType(fn *sitter.Node, src []byte) string {
	arrow := false
	for i := uint(0); i < fn.ChildCount(); i++ {
		c := fn.Child(i)
		if arrow && c.IsNamed() {
			return statedType(c, src)
		}
		if kindOf(c) == "->" {
			arrow = true
		}
	}
	return ""
}

// markStaticFactoryCalls adds an instantiates edge to the type for each call to
// one of its static factories, except from the factory itself. A call made only
// under a condition (conditional.go) makes the type under the same condition. It
// runs after markConditionalCalls, on the targets the facts keep.
func markStaticFactoryCalls(allFacts []facts.Fact) {
	types := map[string]bool{}
	var marked []string
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind == facts.KindSymbol {
			switch f.PropString("symbol_kind") {
			case facts.SymbolClass, facts.SymbolStruct, facts.SymbolEnum, facts.SymbolType:
				types[f.Name] = true
			}
		}
		if f.PropAny(propStaticFactory) != nil {
			f.DelProp(propStaticFactory)
			marked = append(marked, f.Name)
		}
	}
	factories := map[string]string{}
	for _, name := range marked {
		if dot := strings.LastIndexByte(name, '.'); dot > 0 && types[name[:dot]] {
			factories[name] = name[:dot]
		}
	}
	if len(factories) == 0 {
		return
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef {
			continue
		}
		var made []string
		cond := map[string]string{}
		conds := conditionalCallMap(f)
		for _, r := range f.Relations {
			typ, ok := factories[r.Target]
			if r.Kind != facts.RelCalls || !ok || r.Target == f.Name {
				continue
			}
			if !containsString(made, typ) {
				made = append(made, typ)
			}
			if c, ok := conds[r.Target]; ok {
				// Conditional only while every factory call that makes it is.
				if prev, seen := cond[typ]; !seen || prev != "" {
					cond[typ] = c
				}
			} else {
				cond[typ] = ""
			}
		}
		for _, typ := range made {
			if f.HasRelation(facts.RelInstantiates, typ) {
				continue
			}
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelInstantiates, Target: typ})
			if c := cond[typ]; c != "" {
				conds[typ] = c
			}
		}
		setConditionalCallMap(f, conds)
	}
}

// conditionalCallMap reads a fact's conditional_calls and their conditions.
func conditionalCallMap(f *facts.Fact) map[string]string {
	out := map[string]string{}
	targets, _ := f.PropAny(facts.PropConditionalCalls).([]string)
	conds, _ := f.PropAny(facts.PropConditionalCallConditions).([]string)
	for j, t := range targets {
		if j < len(conds) {
			out[t] = conds[j]
		}
	}
	return out
}

// setConditionalCallMap writes m back as conditional_calls, sorted as
// markConditionalCalls writes it, when it holds more than the fact has.
func setConditionalCallMap(f *facts.Fact, m map[string]string) {
	targets, _ := f.PropAny(facts.PropConditionalCalls).([]string)
	if len(m) == len(targets) {
		return
	}
	targets = targets[:0:0]
	for t := range m {
		targets = append(targets, t)
	}
	sort.Strings(targets)
	conds := make([]string, len(targets))
	for j, t := range targets {
		conds[j] = m[t]
	}
	f.SetProp(facts.PropConditionalCalls, targets)
	f.SetProp(facts.PropConditionalCallConditions, conds)
}
