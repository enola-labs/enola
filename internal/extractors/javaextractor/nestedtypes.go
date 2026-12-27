package javaextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A type's simple name inside another type.
//
//	class Outer {
//	  int run() { return new Parser().parse(); }   // app.Outer.Parser
//	  static class Parser { … }
//	}
//
// javac looks for the name among the member types of each enclosing type, its
// inherited ones included, before it reads an import or the package (JLS 8.5). The
// types of the file are known before the walk, so a member type declared here is
// settled at once. One that a supertype in another file declares is a candidate of
// the choice typechoice.go writes, as typeCandidates names it for a type use.

// noteFileTypes records the types a body declares, qualified by their enclosing types.
func (w *astWalker) noteFileTypes(body *sitter.Node, outer string) {
	if body == nil {
		return
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		c := body.NamedChild(i)
		switch kindOf(c) {
		case "enum_body_declarations":
			w.noteFileTypes(c, outer)
		case "class_declaration", "interface_declaration", "enum_declaration",
			"record_declaration", "annotation_type_declaration":
			name := c.ChildByFieldName("name")
			if name == nil {
				continue
			}
			q := nodeText(name, w.src)
			if outer != "" {
				q = outer + "." + q
			}
			w.fileTypes[q] = true
			w.noteFileTypes(classBody(c), q)
		}
	}
}

// noteFileType records a type the walk enters, and forgets the names resolved
// without it.
func (w *astWalker) noteFileType(qualified string) {
	if !w.fileTypes[qualified] {
		w.fileTypes[qualified] = true
		w.typeNames = nil
	}
}

// fqnForSimple resolves a simple type name: a member type of an enclosing type, its
// single-type import, else the file's own package, else a package the file imports on
// demand. Which of several declares the name is known only once every file is read, so
// it returns the choice (typechoice.go). "" for a java.lang type.
func (w *astWalker) fqnForSimple(simple string) string {
	if t, ok := w.typeNames[simple]; ok {
		return t
	}
	t := ""
	if cands, own := w.simpleCandidates(simple, len(w.typeStack)); len(cands) > 0 {
		t = typeChoice(cands, own)
	}
	if w.typeNames == nil {
		w.typeNames = make(map[string]string)
	}
	w.typeNames[simple] = t
	return t
}

// simpleCandidates returns the types a simple name may denote within the depth
// outermost enclosing types, in javac's order, and the index of the own-package one.
func (w *astWalker) simpleCandidates(simple string, depth int) (cands []string, own int) {
	for k := depth; k > 0; k-- {
		if q := strings.Join(w.typeStack[:k], ".") + "." + simple; w.fileTypes[q] {
			return append(cands, w.fqn(q)), 0
		}
		if k > len(w.superStack) || javaLangTypes[simple] {
			continue
		}
		for _, st := range w.superStack[k-1] {
			cands = append(cands, w.inheritedCandidates(st, simple, k-1)...)
		}
	}
	if fqn, ok := w.importMap[simple]; ok {
		// An import and an inherited member type of one name are not written together.
		return []string{fqn}, 0
	}
	if javaLangTypes[simple] {
		return nil, 0
	}
	own = len(cands)
	cands = append(cands, qualifyIn(w.pkg, simple))
	if w.fileTypes[simple] {
		return cands, own
	}
	for _, wc := range w.wildcards {
		cands = append(cands, wc+"."+simple)
	}
	return cands, own
}

// inheritedCandidates returns simple as a member type of the supertype st, written
// within the depth outermost enclosing types. A supertype this file declares either
// has the member or does not.
func (w *astWalker) inheritedCandidates(st, simple string, depth int) []string {
	head, rest, dotted := strings.Cut(st, ".")
	if head == "" {
		return nil
	}
	if dotted {
		rest = "." + rest
		if c := head[0]; c >= 'a' && c <= 'z' {
			return []string{st + "." + simple}
		}
	}
	supers, _ := w.simpleCandidates(head, depth)
	var out []string
	for _, s := range supers {
		s += rest
		local := s
		if w.pkg != "" {
			local = strings.TrimPrefix(s, w.pkg+".")
		}
		if w.fileTypes[local] && !w.fileTypes[local+"."+simple] {
			continue
		}
		out = append(out, s+"."+simple)
	}
	return out
}
