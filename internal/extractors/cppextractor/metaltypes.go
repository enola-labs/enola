package cppextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// A shader's types are its interface: the struct a vertex function returns and a
// fragment function takes, the uniforms both read. C++ records a type where it is
// constructed, and a shader rarely constructs one, so here every function and type
// also names the types its own lines mention. The name is the one the file declares
// or includes, and a name several of those declare is none.

// nameMetalTypes adds a names edge from each function and type to the types it uses.
func nameMetalTypes(all []facts.Fact, inc *includeGraph) {
	types := map[string][]metalDecl{} // simple name -> its declarations
	for i := range all {
		f := &all[i]
		switch f.PropString("symbol_kind") {
		case facts.SymbolStruct, facts.SymbolClass, facts.SymbolEnum, facts.SymbolType:
			if f.Kind == facts.KindSymbol {
				s := lastScopeComponent(f.Name)
				types[s] = append(types[s], metalDecl{f.File, f.Name})
			}
		}
	}
	if len(types) == 0 {
		return
	}
	lines := map[string][]string{}
	visible := map[string]map[string]bool{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.EndLine < f.Line || f.Line < 1 {
			continue
		}
		if lines[f.File] == nil {
			lines[f.File] = strings.Split(string(blankComments(inc.source(f.File))), "\n")
			visible[f.File] = inc.closure([]string{f.File})
		}
		if f.Line > len(lines[f.File]) {
			continue
		}
		span := strings.Join(lines[f.File][f.Line-1:min(f.EndLine, len(lines[f.File]))], "\n")
		for _, w := range identifiers(span) {
			target := soleType(types[w], f.File, visible[f.File])
			if target == "" || target == f.Name || strings.HasPrefix(f.Name, target+"::") ||
				f.HasRelation(facts.RelNames, target) ||
				f.HasRelation(facts.RelInstantiates, target) || f.HasRelation(facts.RelImplements, target) {
				continue
			}
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelNames, Target: target})
		}
	}
}

// soleType is the one declaration of a name in a file, or else in what it includes.
func soleType(decls []metalDecl, file string, visible map[string]bool) string {
	own, seen := map[string]bool{}, map[string]bool{}
	for _, d := range decls {
		switch {
		case d.file == file:
			own[d.name] = true
		case visible[d.file]:
			seen[d.name] = true
		}
	}
	if len(own) == 0 {
		own = seen
	}
	if len(own) != 1 {
		return ""
	}
	for name := range own {
		return name
	}
	return ""
}

// identifiers are the distinct words of a text that do not follow a member access.
func identifiers(text string) []string {
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(text); {
		if !isWordByte(text[i]) {
			i++
			continue
		}
		j := i
		for j < len(text) && isWordByte(text[j]) {
			j++
		}
		if w := text[i:j]; (i == 0 || text[i-1] != '.') && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
		i = j
	}
	return out
}

// blankComments is src with comments and string literals blanked, lines kept.
func blankComments(src []byte) []byte {
	m := &metalScanner{src: src, out: append([]byte(nil), src...), line: 1}
	for m.pos < len(src) {
		from, c := m.pos, src[m.pos]
		switch {
		case c == '/' && m.skipComment():
		case c == '"':
			m.advance(skipQuoted(src, m.pos))
		default:
			m.advance(m.pos + 1)
			continue
		}
		m.blank(from, m.pos)
	}
	return m.out
}
