package tsextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// The class of a value an expression builds.
//
//	const a = (new Svc());                         // parentheses
//	const b = x ? new Svc() : new Svc();           // a conditional
//	this.s = s ?? new Svc();                       // a fallback, s declared a Svc
//	for (const c of [new Svc(), new Svc()]) { … }  // the elements of an array literal
//	const Alias = Svc; new Alias();                // another name for the class
//
// A value has a type only when every branch or element gives the same one. A branch of
// null or undefined says nothing: a call on it does not run.

// valueTyper types expressions of one file.
type valueTyper struct {
	kinds     *tsutil.KindTable
	src       []byte
	dir       string
	importMap map[string]string
	names     *typeNameCache
	declared  map[string]bool
	roots     map[string]string // memberCallRoots, for a factory called on one
	methods   map[string]string // the class's methods' return types
	locals    map[string]string // names already typed
}

// typeOf returns the qualified, or deferred, type of what an expression gives, or "".
func (t *valueTyper) typeOf(v *sitter.Node) string {
	typ, _ := t.branch(v, false)
	return typ
}

// branch types one expression. empty is set for null and undefined. A bare name is
// read only as part of a larger expression (nested).
func (t *valueTyper) branch(v *sitter.Node, nested bool) (typ string, empty bool) {
	scope := callScope{kinds: t.kinds}
	if v = scope.unwrapped(v); v == nil {
		return "", false
	}
	switch kindOf(t.kinds, v) {
	case "null", "undefined":
		return "", true
	case "new_expression":
		return qualifyTSType(t.names.constructed(t.kinds, v, t.src), t.dir, t.importMap, t.declared), false
	case "await_expression":
		switch inner := scope.unwrapped(v.NamedChild(0)); kindOf(t.kinds, inner) {
		case "new_expression":
			return t.branch(inner, nested)
		case "call_expression":
			return t.called(v, inner), false
		}
	case "call_expression":
		return t.called(v, v), false
	case "ternary_expression":
		return t.either(v.ChildByFieldName("consequence"), v.ChildByFieldName("alternative"))
	case "binary_expression":
		if op := v.ChildByFieldName("operator"); op != nil && (nodeText(op, t.src) == "??" || nodeText(op, t.src) == "||") {
			return t.either(v.ChildByFieldName("left"), v.ChildByFieldName("right"))
		}
	case "identifier":
		if nested {
			return t.locals[nodeText(v, t.src)], false
		}
	}
	return "", false
}

// called types a call's result: of a function or method of another type, deferred
// (factoryreturns.go), or of a method of the class.
func (t *valueTyper) called(value, call *sitter.Node) string {
	if typ := factoryResultType(t.kinds, value, t.src, t.dir, t.importMap, withLocalRoots(t.roots, t.locals), t.declared); typ != "" {
		return typ
	}
	return t.methods[thisMethodCall(t.kinds, call, t.src)]
}

func (t *valueTyper) either(a, b *sitter.Node) (string, bool) {
	left, noLeft := t.branch(a, true)
	right, noRight := t.branch(b, true)
	switch {
	case noLeft:
		return right, noRight
	case noRight, left == right:
		return left, false
	}
	return "", false
}

// elementType returns the type of every element of an array literal, or "".
func (t *valueTyper) elementType(array *sitter.Node) string {
	if array = (callScope{kinds: t.kinds}).unwrapped(array); array == nil || kindOf(t.kinds, array) != "array" {
		return ""
	}
	typ := ""
	for i := range array.NamedChildCount() {
		e := array.NamedChild(i)
		if kindOf(t.kinds, e) == "comment" {
			continue
		}
		got, empty := t.branch(e, true)
		if empty {
			continue
		}
		if got == "" || typ != "" && got != typ {
			return ""
		}
		typ = got
	}
	return typ
}

// constructed returns the class a `new X()` constructs, as the file names it, with a
// `const Alias = Svc` of the file followed to Svc.
func (c *typeNameCache) constructed(kinds *tsutil.KindTable, construction *sitter.Node, src []byte) string {
	ctor := construction.ChildByFieldName("constructor")
	if ctor == nil || kindOf(kinds, ctor) != "identifier" {
		return ""
	}
	c.of(kinds, construction, src)
	return c.class(nodeText(ctor, src))
}

func (c *typeNameCache) class(name string) string {
	for range 8 { // an alias of an alias; a cycle ends here
		to := c.aliases[name]
		if to == "" {
			break
		}
		name = to
	}
	return name
}

// assignedFieldTypes adds to a class's field types those of the fields it states no
// type for and sets in its constructor: every assignment to such a field, wherever the
// class makes it, must give the same type.
func assignedFieldTypes(kinds *tsutil.KindTable, classBody *sitter.Node, t *valueTyper, out map[string]string) {
	stated := map[string]bool{}
	var methods []*sitter.Node
	var constructor *sitter.Node
	for i := range classBody.NamedChildCount() {
		member := classBody.NamedChild(i)
		switch kindOf(kinds, member) {
		case "public_field_definition":
			// The type of a field that states one, or holds a value from the start, is
			// what classFieldTypes read, if anything.
			name, value := member.ChildByFieldName("name"), member.ChildByFieldName("value")
			if name == nil {
				continue
			}
			if _, empty := t.branch(value, false); member.ChildByFieldName("type") != nil || value != nil && !empty {
				stated[nodeText(name, t.src)] = true
			}
		case "method_definition":
			methods = append(methods, member)
			if name := member.ChildByFieldName("name"); name != nil && nodeText(name, t.src) == "constructor" {
				constructor = member
			}
		}
	}
	if constructor == nil || !strings.Contains(nodeText(constructor, t.src), "this") {
		return
	}
	found, mixed := map[string]string{}, map[string]bool{}
	read := func(method *sitter.Node, first bool) {
		t.locals = paramTypes(kinds, method, t)
		eachThisAssignment(kinds, method.ChildByFieldName("body"), t.src, func(field, op string, value *sitter.Node) {
			if stated[field] || out[field] != "" || mixed[field] {
				return
			}
			if !first && found[field] == "" {
				return
			}
			typ, empty := "", false
			if op == "=" || op == "??=" || op == "||=" {
				typ, empty = t.branch(value, true)
			}
			if empty {
				return
			}
			// A field whose type only a function of another file knows keeps its text: the
			// call may be a query, and is read by its name.
			if typ == "" || strings.Contains(typ, memberSep) || found[field] != "" && found[field] != typ {
				mixed[field] = true
				delete(found, field)
				return
			}
			found[field] = typ
		})
	}
	read(constructor, true)
	if len(found) == 0 {
		return
	}
	for _, m := range methods {
		if m != constructor {
			read(m, false)
		}
	}
	for field, typ := range found {
		out[field] = typ
	}
}

// paramTypes returns the types a function's parameters are annotated with.
func paramTypes(kinds *tsutil.KindTable, fn *sitter.Node, t *valueTyper) map[string]string {
	out := map[string]string{}
	params := fn.ChildByFieldName("parameters")
	if params == nil {
		return out
	}
	for i := range params.NamedChildCount() {
		p := params.NamedChild(i)
		pat := p.ChildByFieldName("pattern")
		if pat == nil || kindOf(kinds, pat) != "identifier" {
			continue
		}
		if q := qualifyTSType(declaredTypeName(kinds, p, t.src), t.dir, t.importMap, t.declared); q != "" {
			out[nodeText(pat, t.src)] = q
		}
	}
	return out
}

// eachThisAssignment visits `this.<field> = value` in a method's body, where `this` is
// the object the method runs on.
func eachThisAssignment(kinds *tsutil.KindTable, n *sitter.Node, src []byte, visit func(field, op string, value *sitter.Node)) {
	if n == nil {
		return
	}
	switch kindOf(kinds, n) {
	case "function_declaration", "function_expression", "generator_function", "generator_function_declaration",
		"class", "class_declaration", "method_definition":
		return // another `this`
	case "assignment_expression", "augmented_assignment_expression":
		left, op := n.ChildByFieldName("left"), "="
		if o := n.ChildByFieldName("operator"); o != nil {
			op = nodeText(o, src)
		}
		if left != nil && kindOf(kinds, left) == "member_expression" {
			obj, field := left.ChildByFieldName("object"), left.ChildByFieldName("property")
			if obj != nil && field != nil && kindOf(kinds, obj) == "this" {
				visit(nodeText(field, src), op, n.ChildByFieldName("right"))
			}
		}
	}
	for i := range n.NamedChildCount() {
		eachThisAssignment(kinds, n.NamedChild(i), src, visit)
	}
}
