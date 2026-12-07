package cppextractor

import (
	"slices"

	"github.com/enola-labs/enola/internal/facts"
)

// propPreprocAlternative marks a type declared only in an #else or #elif branch: the
// configuration a build picks when the #if before it fails. A header can hold a
// stand-in for a library it otherwise includes (`#ifndef NO_THREADS` / `#include
// "queue.h"` / `#else` / a stub of the same types), and a name both declare is then
// the library's in the default build. typeIndex.resolve prefers that one when the
// caller sees both. It is resolution's only, and dropped before facts are emitted.
const propPreprocAlternative = "preproc_alternative"

// markAlternatives marks each type out declares inside one of the spans.
func markAlternatives(out []facts.Fact, spans [][2]int) {
	if len(spans) == 0 {
		return
	}
	for i := range out {
		f := &out[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolStruct, facts.SymbolEnum, facts.SymbolInterface:
		default:
			continue
		}
		for _, s := range spans {
			if f.Line >= s[0] && f.Line <= s[1] {
				f.SetProp(propPreprocAlternative, true)
				break
			}
		}
	}
}

// dropAlternativeMarks removes the mark once resolution is done.
func dropAlternativeMarks(all []facts.Fact) {
	for i := range all {
		if all[i].PropAny(propPreprocAlternative) != nil {
			all[i].DelProp(propPreprocAlternative)
		}
	}
}

// preferPrimary drops from candidates the directories whose declaration of name is
// only a preprocessor alternative, when one that is not remains.
func (t typeIndex) preferPrimary(name string, candidates []string) []string {
	if len(candidates) < 2 {
		return candidates
	}
	var primary []string
	for _, dir := range candidates {
		if t.primary[dir+"."+name] {
			primary = append(primary, dir)
		}
	}
	if len(primary) == 0 || len(primary) == len(candidates) {
		return candidates
	}
	return primary
}

// alternativeIn reports whether dir declares name only as a preprocessor
// alternative.
func (t typeIndex) alternativeIn(name, dir string) bool {
	return slices.Contains(t.dirs[name], dir) && !t.primary[dir+"."+name]
}
