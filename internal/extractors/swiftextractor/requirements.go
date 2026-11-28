package swiftextractor

import "github.com/enola-labs/enola/internal/facts"

// propRequirement marks a method symbol a protocol declares as a requirement: it
// has no body of its own, and a call bound to it runs a conforming type's
// implementation.
const propRequirement = "requirement"

// dropRequirementsWithDefaults removes the requirement symbol a protocol extension
// implements by default. Both are named <module>.<Protocol>.<method>, and the
// default implementation is the declaration with a body, so it stands for the
// requirement, and stays an ordinary method: dead-code analysis still judges it.
// Overloaded requirements keep one symbol of the name.
func dropRequirementsWithDefaults(all []facts.Fact) []facts.Fact {
	impl := map[string]int{}
	for i := range all {
		f := &all[i]
		if f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolMethod && !f.PropBool(propRequirement) {
			if _, ok := impl[f.Name]; !ok {
				impl[f.Name] = i
			}
		}
	}
	drop := make([]bool, len(all))
	seen := map[string]bool{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || !f.PropBool(propRequirement) {
			continue
		}
		if _, ok := impl[f.Name]; ok {
			drop[i] = true
			continue
		}
		drop[i] = seen[f.Name]
		seen[f.Name] = true
	}
	out := all[:0]
	for i := range all {
		if !drop[i] {
			out = append(out, all[i])
		}
	}
	return out
}
