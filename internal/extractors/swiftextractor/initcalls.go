package swiftextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A construction `Box(value: 1)` instantiates Box and runs one of its inits. The
// walk writes the second edge as `Box.init(value:)`, the type as written and the
// argument labels; resolveInitCalls binds it once canonicalizeTargets has bound the
// instantiated type. The init whose labels the call writes binds, else the type's
// only init when it takes those labels (a defaulted parameter, a trailing closure,
// can leave a label out; `String(x)` cannot call an extension's
// `init(urlQueryFragmentValue:)`). A
// type with no declared init (a memberwise one), a framework type, or several
// inits none of which matches, keep the instantiates edge alone.
func resolveInitCalls(allFacts []facts.Fact) {
	inits := map[string][]string{} // qualified type -> its init facts
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolMethod && isInitName(lastDotComponent(f.Name)) {
			owner := ownerOf(f.Name)
			if !containsString(inits[owner], f.Name) {
				inits[owner] = append(inits[owner], f.Name)
			}
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		if len(f.Relations) == 0 || !hasBareInitCall(f.Relations) {
			continue
		}
		types := map[string]string{} // simple type -> the instantiated declaration
		for _, r := range f.Relations {
			if r.Kind == facts.RelInstantiates && strings.Contains(r.Target, ".") {
				simple := lastDotComponent(r.Target)
				if prev, ok := types[simple]; ok && prev != r.Target {
					types[simple] = "" // two types of the name: bind neither
					continue
				}
				types[simple] = r.Target
			}
		}
		rels := f.Relations[:0]
		for _, r := range f.Relations {
			typ, init, ok := bareInitCall(r)
			if !ok {
				rels = append(rels, r)
				continue
			}
			q, known := types[typ]
			// self.init: the declaring type of the init making the call, when it
			// declares inits (an extension's type may be another module's).
			if own := ownerOf(f.Name); !known && lastDotComponent(own) == typ && len(inits[own]) > 0 {
				q, known = own, true
			}
			if !known {
				// super.init: the one type of the name that declares inits.
				q = initOwnerNamed(inits, typ)
			}
			target := ""
			switch cands := inits[q]; {
			case q == "":
			case containsString(cands, q+"."+init):
				target = q + "." + init
			case len(cands) == 1 && labelsAccept(initLabels(lastDotComponent(cands[0])), initLabels(init)):
				target = cands[0]
			}
			if target == "" || f.HasRelation(facts.RelCalls, target) {
				continue
			}
			rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: target})
		}
		f.Relations = rels
	}
}

// noteInitDelegation records the init a `.init(…)` call on a named receiver runs:
// the enclosing type's for self.init (a delegating init), the superclass's for
// super.init, and the type's for Type.init, which also instantiates it. It reports
// whether it recorded one.
func (w *astWalker) noteInitDelegation(callee, call *sitter.Node) bool {
	text := nodeText(callee, w.src)
	if !strings.HasSuffix(text, ".init") {
		return false
	}
	recv := strings.TrimSpace(strings.TrimSuffix(text, ".init"))
	init := initName(callArgumentLabels(call, w.src))
	switch recv {
	case "self", "Self":
		if t := lastDotComponent(w.enclosingType()); t != "" {
			w.addOwnerEdge(facts.RelCalls, t+"."+init)
			return true
		}
	case "super":
		if n := len(w.superclasses); n > 0 && w.superclasses[n-1] != "" {
			w.addOwnerEdge(facts.RelCalls, w.superclasses[n-1]+"."+init)
			return true
		}
	default:
		target := callee.ChildByFieldName("target")
		if target == nil {
			target = firstNamedChild(callee)
		}
		// A bare type only: a nested path (`Outer.Inner.init`) keeps the rooted-call
		// handling, which names the type it is rooted at.
		if t := staticReceiver(target, w.src); t != "" && kindOf(target) == "simple_identifier" && !isSystemType(t) {
			w.addOwnerEdge(facts.RelInstantiates, t)
			w.addOwnerEdge(facts.RelCalls, t+"."+init)
			return true
		}
	}
	// Any other receiver (`env.dateType.init()`) is a member call like another.
	return false
}

// bareInitCall splits the walk's `Type.init(labels:)` call edge.
func bareInitCall(r facts.Relation) (typ, init string, ok bool) {
	if r.Kind != facts.RelCalls {
		return "", "", false
	}
	typ, init, ok = strings.Cut(r.Target, ".init(")
	if !ok || typ == "" || strings.ContainsAny(typ, "./") || !isCapitalized(typ) {
		return "", "", false
	}
	return typ, "init(" + init, true
}

// initOwnerNamed is the one type of simple name typ that declares an init, "" when
// none or several do.
func initOwnerNamed(inits map[string][]string, typ string) string {
	found := ""
	for owner := range inits {
		if lastDotComponent(owner) == typ {
			if found != "" {
				return ""
			}
			found = owner
		}
	}
	return found
}

func hasBareInitCall(rels []facts.Relation) bool {
	for _, r := range rels {
		if _, _, ok := bareInitCall(r); ok {
			return true
		}
	}
	return false
}
