package javaextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// A simple type name a file neither declares nor imports by name is looked up as
// javac does: in the file's own package, then in each package it imports on
// demand (`import com.acme.mapper.*;`). A member type an enclosing type inherits
// comes before both (nestedtypes.go). The walker sees one file and cannot tell
// which declares the name, so it writes the choice, `{Super.Name|!own.Name|wc1.Name}`,
// wherever it writes a type: a supertype, a `new`, an injected type, a field's,
// local's or parameter's type, a method's return type. A call on such a receiver
// may append to it (`{...}.make()`, factoryreturns.go).
//
// resolveTypeChoices replaces each choice, once every declared type is indexed,
// by the first candidate the repository declares, or by the own-package reading
// when none is: a library type imported on demand is not guessed at.

// typeChoice writes the candidates javac would try, in its order. own is the index of
// the own-package reading, which stands when the repository declares none of them.
func typeChoice(cands []string, own int) string {
	if len(cands) == 1 {
		return cands[0]
	}
	var b strings.Builder
	b.WriteString("{")
	for i, c := range cands {
		if i > 0 {
			b.WriteString("|")
		}
		if i == own && i > 0 {
			b.WriteString(ownMark)
		}
		b.WriteString(c)
	}
	b.WriteString("}")
	return b.String()
}

// ownMark precedes the own-package candidate where it is not the first.
const ownMark = "!"

// pickType returns t with each choice in it resolved against typeIndex. A receiver's
// type starts with one; the type of a conditional may hold one per branch.
func pickType(t string, typeIndex map[string]string) string {
	for at := strings.IndexByte(t, '{'); at >= 0; at = strings.IndexByte(t, '{') {
		end := strings.IndexByte(t[at:], '}')
		if end < 0 {
			return t
		}
		t = t[:at] + pickCandidate(t[at+1:at+end], typeIndex) + t[at+end+1:]
	}
	return t
}

// pickCandidate returns the first candidate typeIndex declares, else the own-package one.
func pickCandidate(choice string, typeIndex map[string]string) string {
	cands := strings.Split(choice, "|")
	chosen := cands[0]
	for i, c := range cands {
		if own, ok := strings.CutPrefix(c, ownMark); ok {
			cands[i], chosen = own, own
		}
	}
	for _, c := range cands {
		if _, ok := typeIndex[c]; ok {
			return c
		}
	}
	return chosen
}

// resolveTypeChoices resolves every choice the walker wrote: in the supertype,
// instantiation and injection targets, the field types, the return types and
// the typed-call notes.
func resolveTypeChoices(all []facts.Fact, typeIndex map[string]string) {
	for i := range all {
		f := &all[i]
		for j := range f.Relations {
			r := &f.Relations[j]
			switch r.Kind {
			case facts.RelImplements, facts.RelInstantiates, facts.RelInjects:
				r.Target = pickType(r.Target, typeIndex)
			}
		}
		if f.Kind != facts.KindSymbol {
			continue
		}
		if ft, ok := f.PropAny(facts.PropFieldTypes).(map[string]string); ok {
			for k, v := range ft {
				ft[k] = pickType(v, typeIndex)
			}
		}
		if rt, ok := f.PropAny(propReturnType).(string); ok {
			f.SetProp(propReturnType, pickType(rt, typeIndex))
		}
		if calls, ok := f.PropAny(propTypedCalls).([]typedCall); ok {
			for k := range calls {
				calls[k].typ = pickType(calls[k].typ, typeIndex)
			}
		}
		if reads, ok := f.PropAny(propFieldReads).([]fieldRead); ok {
			for k := range reads {
				reads[k].typ = pickType(reads[k].typ, typeIndex)
				for t := range reads[k].types {
					reads[k].types[t] = pickType(reads[k].types[t], typeIndex)
				}
			}
		}
	}
}
