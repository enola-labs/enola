package swiftextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// A construction `Box(value: 1)` instantiates Box and runs one of its inits. The
// walk writes the second edge as `Box.init(value:)`, the type as written and the
// argument labels; resolveInitCalls binds it once canonicalizeTargets has bound the
// instantiated type. The init whose labels the call writes binds, else the type's
// only init (a defaulted parameter, a trailing closure, can leave a label out). A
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
			q := types[typ]
			target := ""
			switch cands := inits[q]; {
			case q == "":
			case containsString(cands, q+"."+init):
				target = q + "." + init
			case len(cands) == 1:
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

func hasBareInitCall(rels []facts.Relation) bool {
	for _, r := range rels {
		if _, _, ok := bareInitCall(r); ok {
			return true
		}
	}
	return false
}
