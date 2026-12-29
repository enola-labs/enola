package javaextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A field's reads.
//
//	int read() { return size; }                    // Box.size
//	int other(Box b) { return b.size + MAX; }      // Box.size, Box.MAX
//	int cap() { return Limits.MAX; }               // Limits.MAX
//
// A field is a symbol, and nothing recorded that code reads it, so every field read
// as an orphan. Each read becomes a RelNames edge from the method, or, in an
// initializer, from the type: a reference and not a call.
//
// A bare name is a variable in scope before it is a field, and a field of the
// innermost type that has one, inherited ones included, before an outer type's or a
// static import's. The walker writes the types that may have it in that order, and
// resolveFieldReads keeps the first that does. The target of a plain assignment is no
// read. An enum's constants are no symbols, and a read of one stays a use of the enum.

// propFieldReads is the walker's note to resolveFieldReads. It never leaves the
// extractor.
const propFieldReads = "field_reads"

// fieldRead is one field read, by the types that may declare it.
type fieldRead struct {
	field string
	// types are fully-qualified names in lookup order, and typ, tried after them, a
	// receiver's type as receiverType writes it.
	types []string
	typ   string
	// above looks the field up from the types' supertypes: `super.size`.
	above bool
}

// valueParents are the nodes every identifier directly under which is a value.
var valueParents = map[string]bool{
	"argument_list": true, "binary_expression": true, "unary_expression": true, "update_expression": true,
	"parenthesized_expression": true, "ternary_expression": true, "return_statement": true,
	"array_access": true, "array_initializer": true, "throw_statement": true, "switch_label": true,
	"assert_statement": true, "yield_statement": true, "dimensions_expr": true, "for_statement": true,
	"expression_statement": true, "annotation_argument_list": true, "element_value_array_initializer": true,
	"string_interpolation": true,
}

// valueFields names, for the other nodes that hold a value, the fields that do.
var valueFields = map[string][]string{
	"variable_declarator":    {"value"},
	"method_invocation":      {"object"},
	"field_access":           {"object"},
	"lambda_expression":      {"body"},
	"enhanced_for_statement": {"value"},
	"cast_expression":        {"value"},
	"instanceof_expression":  {"left"},
	"element_value_pair":     {"value"},
	"resource":               {"value"},
}

// noteFieldReads records the fields node reads itself: each bare name that is a value
// directly under it, and node when it is a member access.
func (w *astWalker) noteFieldReads(node *sitter.Node, kind string, owner int) {
	if owner == noOwner {
		return
	}
	switch kind {
	case "assignment_expression":
		w.noteBareRead(node.ChildByFieldName("right"), owner)
		left := node.ChildByFieldName("left")
		if op := node.ChildByFieldName("operator"); op == nil || nodeText(op, w.src) != "=" {
			w.noteBareRead(left, owner)
		} else if left != nil && kindOf(left) == "field_access" {
			w.written = left.Id()
		}
		return
	case "method_reference":
		w.noteBareRead(node.NamedChild(0), owner)
		return
	case "field_access":
		if node.Id() == w.written {
			w.written = 0
		} else {
			w.noteMemberRead(node, owner)
		}
	}
	if valueParents[kind] {
		for i := range node.NamedChildCount() {
			w.noteBareRead(node.NamedChild(i), owner)
		}
		return
	}
	for _, field := range valueFields[kind] {
		w.noteBareRead(node.ChildByFieldName(field), owner)
	}
}

// noteBareRead records n when it is a bare name no variable in scope has.
func (w *astWalker) noteBareRead(n *sitter.Node, owner int) {
	if n == nil || kindOf(n) != "identifier" {
		return
	}
	name := nodeText(n, w.src)
	if w.isLocalVariable(name) {
		return
	}
	last := len(w.fieldNames) - 1
	if len(w.bodyTypes) == 0 && last >= 0 && w.fieldNames[last][name] {
		w.noteRead(owner, fieldRead{field: name, types: []string{w.fqn(w.enclosingType())}})
		return
	}
	if _, isType := w.importMap[name]; isType || w.fileTypes[name] {
		return // `Limits` in `Limits.MAX`
	}
	types := w.ownTypes()
	if t := w.staticMembers[name]; t != "" {
		types = append(types, t)
	}
	w.noteRead(owner, fieldRead{field: name, types: append(types, w.staticHolders...)})
}

// noteMemberRead records the field a member access reads.
func (w *astWalker) noteMemberRead(n *sitter.Node, owner int) {
	obj, f := n.ChildByFieldName("object"), n.ChildByFieldName("field")
	if obj == nil || f == nil || kindOf(f) != "identifier" {
		return
	}
	read := fieldRead{field: nodeText(f, w.src)}
	switch {
	case kindOf(obj) == "this", kindOf(obj) == "super":
		if read.types = w.ownTypes(); len(read.types) > 0 {
			read.types = read.types[:1]
		}
		// A class body's own type is written as the supertype it extends already.
		read.above = kindOf(obj) == "super" && len(w.bodyTypes) == 0
	case isNameChain(obj):
		name := strings.Join(strings.Fields(nodeText(obj, w.src)), "")
		if head, _, _ := strings.Cut(name, "."); !w.isVariable(head) && !w.isLocalVariable(head) && !w.isTypeParam(head) {
			read.types = typeCandidates(name, w.pkg, w.typeStack, w.superStack, w.importMap, w.wildcards)
		}
		read.typ = w.receiverType(obj)
	case kindOf(obj) == "field_access" && kindOf(obj.ChildByFieldName("field")) == "this":
		// `Outer.this.size`
		if o := obj.ChildByFieldName("object"); isNameChain(o) {
			read.types = typeCandidates(nodeText(o, w.src), w.pkg, w.typeStack, w.superStack, w.importMap, w.wildcards)
		}
	default:
		read.typ = w.receiverType(obj)
	}
	if len(read.types) > 0 || read.typ != "" {
		w.noteRead(owner, read)
	}
}

// ownTypes returns the types a bare member name is looked up on, innermost first.
func (w *astWalker) ownTypes() []string {
	var out []string
	for i := len(w.bodyTypes) - 1; i >= 0; i-- {
		if t := w.bodyTypes[i].typ; t != "" {
			out = append(out, t)
		}
	}
	for k := len(w.typeStack); k > 0; k-- {
		out = append(out, w.fqn(strings.Join(w.typeStack[:k], ".")))
	}
	return out
}

func (w *astWalker) noteRead(owner int, r fieldRead) {
	reads, _ := w.out[owner].PropAny(propFieldReads).([]fieldRead)
	for _, have := range reads {
		if have.field == r.field && have.typ == r.typ && have.above == r.above && slices.Equal(have.types, r.types) {
			return
		}
	}
	w.out[owner].SetProp(propFieldReads, append(reads, r))
}

// typeBody is a class body without a declaration of its own: an anonymous class's or
// an enum constant's.
type typeBody struct {
	typ   string          // the type it extends, or ""
	names map[string]bool // every variable declared in it
}

// enterTypeBody opens the body of `new Base() { … }` under node, and returns what
// closes it. Its fields, parameters and locals hide the enclosing types' fields.
func (w *astWalker) enterTypeBody(body *sitter.Node, typ string) (leave func()) {
	names := map[string]bool{}
	for i := range body.NamedChildCount() {
		collectVariableNames(body.NamedChild(i), w.src, names)
	}
	w.bodyTypes = append(w.bodyTypes, typeBody{typ: typ, names: names})
	return func() { w.bodyTypes = w.bodyTypes[:len(w.bodyTypes)-1] }
}

// isLocalVariable reports whether a variable of the enclosing method, initializer or
// class body has the name.
func (w *astWalker) isLocalVariable(name string) bool {
	if w.scopeNode != nil && w.scopeVars == nil {
		w.scopeVars = map[string]bool{}
		collectVariableNames(w.scopeNode, w.src, w.scopeVars)
	}
	if w.scopeVars[name] {
		return true
	}
	if _, ok := w.localTypes[name]; ok {
		return true
	}
	return slices.ContainsFunc(w.bodyTypes, func(b typeBody) bool { return b.names[name] })
}

// resolveFieldReads turns the walker's notes into RelNames edges to the fields the
// repository declares.
func resolveFieldReads(all []facts.Fact, typeIndex map[string]string, supers map[string][]string) {
	fields := make(map[string]bool)
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			switch all[i].PropString("symbol_kind") {
			case facts.SymbolVariable, facts.SymbolConstant:
				fields[all[i].Name] = true
			}
		}
	}
	// declared is the field a name reaches from types, breadth first through what they
	// extend.
	declared := func(types []string, field string) string {
		seen := map[string]bool{}
		for queue := types; len(queue) > 0; {
			t := queue[0]
			queue = queue[1:]
			if seen[t] {
				continue
			}
			seen[t] = true
			if fields[t+"."+field] {
				return t + "." + field
			}
			queue = append(queue[:len(queue):len(queue)], supers[t]...)
		}
		return ""
	}
	for i := range all {
		f := &all[i]
		reads, ok := f.PropAny(propFieldReads).([]fieldRead)
		if !ok {
			continue
		}
		f.DelProp(propFieldReads)
		have := make(map[string]bool)
		for _, r := range f.Relations {
			if r.Kind == facts.RelNames {
				have[r.Target] = true
			}
		}
		for _, r := range reads {
			types := r.types
			if r.typ != "" {
				types = append(types[:len(types):len(types)], r.typ)
			}
			for _, t := range types {
				sym, ok := typeIndex[t]
				if !ok {
					continue
				}
				from := []string{sym}
				if r.above {
					from = supers[sym]
				}
				if to := declared(from, r.field); to != "" {
					if !have[to] {
						have[to] = true
						f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelNames, Target: to})
					}
					break
				}
			}
		}
	}
}

// walkInitializer walks a field declaration, an initializer block or an enum constant,
// whose lambda parameters and locals hide the type's fields inside it.
func (w *astWalker) walkInitializer(node *sitter.Node) {
	names := map[string]bool{}
	for i := range node.NamedChildCount() {
		// A field's own declarator is no local, and what is in its value may be.
		c := node.NamedChild(i)
		if kindOf(c) == "variable_declarator" {
			c = c.ChildByFieldName("value")
		}
		if c != nil {
			collectVariableNames(c, w.src, names)
		}
	}
	if len(names) > 0 {
		w.bodyTypes = append(w.bodyTypes, typeBody{names: names})
		defer func() { w.bodyTypes = w.bodyTypes[:len(w.bodyTypes)-1] }()
	}
	w.walkForCalls(node)
}

// bodyTypeOf returns the type a class body without a declaration extends.
func (w *astWalker) bodyTypeOf(body *sitter.Node) string {
	p := body.Parent()
	if p == nil {
		return ""
	}
	if kindOf(p) == "object_creation_expression" {
		return w.targetForType(p.ChildByFieldName("type"))
	}
	return w.fqn(w.enclosingType()) // an enum constant's
}
