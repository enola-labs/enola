package swiftextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// canonicalizeConformances names the protocol or class each implements edge points
// at by the declaration the file sees, as a type name in code binds (typeuses.go,
// typevisibility.go): `struct DiskStore: Store` implements Sources/Lib.Store. A
// supertype the repository does not declare (UIApplicationDelegate, Error) stays
// as written. It runs last: the extractor's own passes read supertypes by their
// simple names, and the graph needs the declaration's, so a call through a protocol
// can cross to its conforming types (impact's interface dispatch).
func canonicalizeConformances(allFacts []facts.Fact, index *swiftIndexes, vis *swiftTypeVisibility, named *swiftNamedTypes) {
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || len(f.Relations) == 0 {
			continue
		}
		rels := f.Relations[:0]
		for _, r := range f.Relations {
			if r.Kind == facts.RelImplements && !strings.Contains(r.Target, ".") {
				if t := declaredType(f, r.Target, index, vis, named); t != "" {
					r.Target = t
				}
				if t := r.Target; slices.ContainsFunc(rels, func(x facts.Relation) bool { return x.Kind == r.Kind && x.Target == t }) {
					continue
				}
			}
			rels = append(rels, r)
		}
		f.Relations = rels
	}
}

// declaredType returns the repository's declaration of a type named in f by its simple
// name, or "".
func declaredType(f *facts.Fact, typ string, index *swiftIndexes, vis *swiftTypeVisibility, named *swiftNamedTypes) string {
	if t := named.resolve(f, typ, vis); t != "" {
		return t
	}
	if dir := vis.resolve(f, index.forFile(f.File).typeDirs[typ]); dir != "" {
		return dir + "." + typ
	}
	return ""
}
