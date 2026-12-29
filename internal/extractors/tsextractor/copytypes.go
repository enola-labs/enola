package tsextractor

import (
	"maps"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Names whose type is stated somewhere else than in their own declaration.
//
//	const s = this.svc;                            // a copy: what the field is
//	const { svc } = this;
//	const t = x as Svc;
//	function f(s: Svc | null) { s?.run() }         // null has no method to call
//	for (const s of this.items) { … }              // an element of a Svc[]
//	this.items.forEach((s) => s.run());
//
// tsLocalTypes keeps one type per name for a whole function. These names repeat in one
// function with other meanings (`s`, `item`), so each type is kept against the binding
// that has it (localnames.go).
//
// Each is followed as a member chain is (memberchain.go): the call becomes an edge only
// where the type declares the method, and otherwise keeps its text.

const (
	// elementStep ends the key a member's element type is recorded under: "items[]"
	// beside "items".
	elementStep = "[]"
	// sameStep is the step from a type to itself, which marks a call to resolve on it as
	// one to check.
	sameStep = ""
	// propClassAlias holds, on a constant that renames a class, that class. It does not
	// leave the extractor.
	propClassAlias = "ts_class_alias"
)

// collectionTypes are the generics whose first argument is what iterating them gives.
var collectionTypes = map[string]bool{"Array": true, "ReadonlyArray": true, "Set": true, "ReadonlySet": true}

// sameElements are the methods of an array that give an array of its elements.
var sameElements = map[string]bool{"filter": true, "slice": true, "sort": true, "toSorted": true, "reverse": true, "toReversed": true}

// statedType returns the class a type names, and the class of its elements where it is
// a collection: Svc for `Svc`, `Svc<T>` and `Svc | null`, and elements of Svc for
// `Svc[]`, `readonly Svc[]`, `Array<Svc>` and `Set<Svc>`.
func statedType(kinds *tsutil.KindTable, typ *sitter.Node, src []byte) (name, element string) {
	if typ == nil {
		return "", ""
	}
	switch kindOf(kinds, typ) {
	case "type_identifier":
		return nodeText(typ, src), ""
	case "generic_type":
		base := findChildByKind(kinds, typ, "type_identifier")
		if base == nil {
			return "", ""
		}
		name = nodeText(base, src)
		return name, collectionElement(kinds, name, findChildByKind(kinds, typ, "type_arguments"), src)
	case "array_type":
		element, _ = statedType(kinds, typ.NamedChild(0), src)
		return "", element
	case "type_annotation", "parenthesized_type", "readonly_type":
		return statedType(kinds, typ.NamedChild(0), src)
	case "union_type":
		found := false
		for i := range typ.NamedChildCount() {
			side := typ.NamedChild(i)
			if isNullType(kinds, side, src) {
				continue
			}
			if found {
				return "", ""
			}
			found = true
			name, element = statedType(kinds, side, src)
		}
		return name, element
	}
	return "", ""
}

// isNullType reports whether a type is null, undefined, or a union of the two.
func isNullType(kinds *tsutil.KindTable, typ *sitter.Node, src []byte) bool {
	switch kindOf(kinds, typ) {
	case "literal_type", "predefined_type":
		text := nodeText(typ, src)
		return text == "null" || text == "undefined"
	case "union_type":
		for i := range typ.NamedChildCount() {
			if !isNullType(kinds, typ.NamedChild(i), src) {
				return false
			}
		}
		return true
	}
	return false
}

func collectionElement(kinds *tsutil.KindTable, base string, args *sitter.Node, src []byte) string {
	if args == nil || args.NamedChildCount() != 1 || !collectionTypes[base] {
		return ""
	}
	element, _ := statedType(kinds, args.NamedChild(0), src)
	return element
}

// constructedElement returns Svc for `new Set<Svc>()` and `new Array<Svc>()`.
func constructedElement(kinds *tsutil.KindTable, v *sitter.Node, src []byte) string {
	if v == nil || kindOf(kinds, v) != "new_expression" {
		return ""
	}
	ctor := v.ChildByFieldName("constructor")
	if ctor == nil || kindOf(kinds, ctor) != "identifier" {
		return ""
	}
	return collectionElement(kinds, nodeText(ctor, src), findChildByKind(kinds, v, "type_arguments"), src)
}

// recordStated adds to a type's members what a member's declaration states and
// annotatedTypeName does not read.
func recordStated(out map[string]string, member, name, element string, qualify func(string) string) {
	if q := qualify(name); q != "" && out[member] == "" {
		out[member] = q
	}
	if q := qualify(element); q != "" {
		out[member+elementStep] = q
	}
}

// classStatedTypes returns fields with what the class states beside them: a nullable
// field's type, a getter's, and the elements of a collection. A call on `this.<field>`
// is not named by these directly, only where the type declares the method.
func classStatedTypes(kinds *tsutil.KindTable, classBody *sitter.Node, src []byte, dir string, importMap map[string]string, names *typeNameCache, fields map[string]string) map[string]string {
	if classBody == nil {
		return fields
	}
	declared := names.of(kinds, classBody, src)
	qualify := func(name string) string { return qualifyTSType(name, dir, importMap, declared) }
	out := map[string]string{}
	maps.Copy(out, fields)
	record := func(name, typ *sitter.Node) {
		if name != nil && typ != nil {
			t, element := statedType(kinds, typ, src)
			recordStated(out, nodeText(name, src), t, element, qualify)
		}
	}
	for i := range classBody.NamedChildCount() {
		member := classBody.NamedChild(i)
		switch kindOf(kinds, member) {
		case "public_field_definition":
			name := member.ChildByFieldName("name")
			if name == nil || kindOf(kinds, name) != "property_identifier" {
				continue
			}
			record(name, member.ChildByFieldName("type"))
			recordStated(out, nodeText(name, src), "", constructedElement(kinds, member.ChildByFieldName("value"), src), qualify)
		case "method_definition", "abstract_method_signature":
			name := member.ChildByFieldName("name")
			if name == nil {
				continue
			}
			if hasChildKind(kinds, member, "get") {
				record(name, member.ChildByFieldName("return_type"))
			}
			params := member.ChildByFieldName("parameters")
			if params == nil || nodeText(name, src) != "constructor" {
				continue
			}
			for j := range params.NamedChildCount() {
				if p := params.NamedChild(j); isParameterProperty(kinds, p, src) {
					record(findChildByKind(kinds, p, "identifier"), p.ChildByFieldName("type"))
				}
			}
		}
	}
	return out
}

// bindingType is what is known of one binding of a function.
type bindingType struct {
	name         string
	typ, element string
	// copied is set on a type tsLocalTypes does not give the name.
	copied bool
	// stated is set by an annotation, which no assignment changes; mixed once two
	// values differ.
	stated, mixed bool
}

// bindingTyper types the bindings of one function body.
type bindingTyper struct {
	scope  callScope
	values *valueTyper
	out    map[int32]*bindingType
}

func (t *bindingTyper) qualify(name string) string {
	return qualifyTSType(name, t.scope.dir, t.scope.importMap, t.values.declared)
}

// at returns the binding a name stands for, or nil at module scope.
func (t *bindingTyper) at(name *sitter.Node) *bindingType {
	i := t.scope.bound.binding(name)
	if i < 0 {
		return nil
	}
	b := t.out[i]
	if b == nil {
		b = &bindingType{name: nodeText(name, t.scope.src)}
		t.out[i] = b
	}
	return b
}

// known records the type tsLocalTypes gives a name, for its copies.
func (t *bindingTyper) known(name *sitter.Node, typ string) {
	if b := t.at(name); b != nil && typ != "" {
		b.typ, b.copied, b.stated = typ, false, true
	}
}

// annotated types a binding pattern by its annotation, and reports whether it has one.
func (t *bindingTyper) annotated(pattern, ann *sitter.Node) bool {
	if pattern == nil || ann == nil {
		return false
	}
	name, element := statedType(t.scope.kinds, ann, t.scope.src)
	t.bind(pattern, t.qualify(name), t.qualify(element), true)
	return true
}

// bind gives a name, or each name an object pattern takes off a value, its type.
func (t *bindingTyper) bind(pattern *sitter.Node, typ, element string, stated bool) {
	kinds, src := t.scope.kinds, t.scope.src
	switch kindOf(kinds, pattern) {
	case "identifier", "shorthand_property_identifier_pattern":
		b := t.at(pattern)
		if b == nil || b.stated || b.mixed {
			return
		}
		if (b.typ != "" || b.element != "") && (b.typ != typ || b.element != element) {
			*b = bindingType{name: b.name, mixed: true}
			return
		}
		b.typ, b.element, b.copied, b.stated = typ, element, true, stated
	case "object_pattern":
		if typ == "" {
			return
		}
		for i := range pattern.NamedChildCount() {
			c := pattern.NamedChild(i)
			key, value := c, c
			if kindOf(kinds, c) == "pair_pattern" {
				key, value = c.ChildByFieldName("key"), c.ChildByFieldName("value")
				if key == nil || value == nil || kindOf(kinds, key) != "property_identifier" {
					continue
				}
			} else if kindOf(kinds, c) != "shorthand_property_identifier_pattern" {
				continue
			}
			member := typ + memberSep + nodeText(key, src)
			t.bind(value, member, member+elementStep, stated)
		}
	}
}

// assigned reads `s = value` on a variable: a second value of another type, or of an
// unknown one, leaves it without a type.
func (t *bindingTyper) assigned(n *sitter.Node) {
	left := n.ChildByFieldName("left")
	if left == nil || kindOf(t.scope.kinds, left) != "identifier" {
		return
	}
	b := t.at(left)
	if b == nil || b.stated || b.mixed {
		return
	}
	typ, element, empty := t.typeOf(n.ChildByFieldName("right"))
	if empty {
		return
	}
	if typ == "" && element == "" {
		*b = bindingType{name: b.name, mixed: true}
		return
	}
	t.bind(left, typ, element, false)
}

// params types the annotated parameters of a function.
func (t *bindingTyper) params(fn *sitter.Node) {
	if fn == nil {
		return
	}
	params := fn.ChildByFieldName("parameters")
	if params == nil {
		return
	}
	for i := range params.NamedChildCount() {
		p := params.NamedChild(i)
		t.annotated(p.ChildByFieldName("pattern"), p.ChildByFieldName("type"))
	}
}

// callback types the parameter an iterating call hands each element to.
func (t *bindingTyper) callback(call *sitter.Node) {
	kinds, src := t.scope.kinds, t.scope.src
	cb := tsIteratorCallback(kinds, call, src)
	if cb == nil {
		return
	}
	element := t.elementOf(call.ChildByFieldName("function").ChildByFieldName("object"))
	if element == "" {
		return
	}
	at := uint(tsCallbackElementAt(kinds, call, src))
	if p := cb.ChildByFieldName("parameter"); p != nil {
		if at == 0 {
			t.bind(p, element, "", false)
		}
		return
	}
	if params := cb.ChildByFieldName("parameters"); params != nil && at < params.NamedChildCount() {
		if p := params.NamedChild(at); p.ChildByFieldName("type") == nil {
			if pattern := p.ChildByFieldName("pattern"); pattern != nil {
				t.bind(pattern, element, "", false)
			}
		}
	}
}

// typeOf returns the type of a value and of its elements. empty is set for null and
// undefined.
func (t *bindingTyper) typeOf(v *sitter.Node) (typ, element string, empty bool) {
	if v = t.scope.unwrapped(v); v == nil {
		return "", "", false
	}
	kinds, src := t.scope.kinds, t.scope.src
	switch kindOf(kinds, v) {
	case "this":
		if t.scope.className != "" {
			return t.scope.dir + "." + t.scope.className, "", false
		}
		return "", "", false
	case "identifier":
		if i := t.scope.bound.binding(v); i >= 0 && t.out[i] != nil {
			return t.out[i].typ, t.out[i].element, false
		}
		return "", "", false
	case "member_expression":
		member := v.ChildByFieldName("property")
		if member == nil || kindOf(kinds, member) != "property_identifier" {
			return "", "", false
		}
		owner, _, _ := t.typeOf(v.ChildByFieldName("object"))
		if owner == "" {
			return "", "", false
		}
		typ = owner + memberSep + nodeText(member, src)
		element = typ + elementStep
		if field := t.scope.fieldTypes[nodeText(member, src)]; field != "" && kindOf(kinds, t.scope.unwrapped(v.ChildByFieldName("object"))) == "this" {
			typ = field // the same type written the way a parameter's is
		}
		return typ, element, false
	case "as_expression":
		name, el := statedType(kinds, v.NamedChild(1), src)
		return t.qualify(name), t.qualify(el), false
	case "ternary_expression":
		return t.either(v.ChildByFieldName("consequence"), v.ChildByFieldName("alternative"))
	case "binary_expression":
		if op := v.ChildByFieldName("operator"); op != nil && (nodeText(op, src) == "??" || nodeText(op, src) == "||") {
			return t.either(v.ChildByFieldName("left"), v.ChildByFieldName("right"))
		}
		return "", "", false
	case "array":
		return "", t.elementsOfLiteral(v), false
	case "call_expression":
		if fn := v.ChildByFieldName("function"); fn != nil && kindOf(kinds, fn) == "member_expression" {
			if m := fn.ChildByFieldName("property"); m != nil && sameElements[nodeText(m, src)] {
				if el := t.elementOf(fn.ChildByFieldName("object")); el != "" {
					return "", el, false
				}
			}
		}
	}
	if typ, empty = t.values.branch(v, false); typ == "" && !empty {
		typ = t.ownResult(v)
	}
	return typ, t.qualify(constructedElement(kinds, v, src)), empty
}

// ownResult returns the type `this.m()` or `await this.m()` gives, deferred, where
// classMethodReturnTypes has none: a nullable one, or a base class's method.
func (t *bindingTyper) ownResult(v *sitter.Node) string {
	step := returnStep
	if kindOf(t.scope.kinds, v) == "await_expression" {
		step, v = awaitStep, t.scope.unwrapped(v.NamedChild(0))
	}
	m := thisMethodCall(t.scope.kinds, v, t.scope.src)
	if m == "" || t.scope.className == "" {
		return ""
	}
	return t.scope.dir + "." + t.scope.className + memberSep + m + step
}

func (t *bindingTyper) either(a, b *sitter.Node) (typ, element string, empty bool) {
	leftType, leftElement, noLeft := t.typeOf(a)
	rightType, rightElement, noRight := t.typeOf(b)
	switch {
	case noLeft:
		return rightType, rightElement, noRight
	case noRight:
		return leftType, leftElement, false
	}
	if leftType == rightType {
		typ = leftType
	}
	if leftElement == rightElement {
		element = leftElement
	}
	return typ, element, false
}

func (t *bindingTyper) elementOf(v *sitter.Node) string {
	_, element, _ := t.typeOf(v)
	return element
}

// elementsOfLiteral returns the type every element of an array literal has, a spread
// giving its own elements.
func (t *bindingTyper) elementsOfLiteral(array *sitter.Node) string {
	found := ""
	for i := range array.NamedChildCount() {
		e := array.NamedChild(i)
		var got string
		var empty bool
		switch kindOf(t.scope.kinds, e) {
		case "comment":
			continue
		case "spread_element":
			got = t.elementOf(e.NamedChild(0))
		default:
			got, _, empty = t.typeOf(e)
		}
		if empty {
			continue
		}
		if got == "" || found != "" && got != found {
			return ""
		}
		found = got
	}
	return found
}

// copies returns the bindings only this file types, nil when there are none. A name
// tsLocalTypes gives a type keeps that one.
func (t *bindingTyper) copies(named map[string]string) map[int32]string {
	var out map[int32]string
	for i, b := range t.out {
		if b.copied && b.typ != "" && named[b.name] == "" {
			if out == nil {
				out = map[int32]string{}
			}
			out[i] = b.typ
		}
	}
	return out
}

// copiedType returns the type of a name of a body's copies, or "".
func (s callScope) copiedType(name *sitter.Node) string {
	if len(s.copies) == 0 || kindOf(s.kinds, name) != "identifier" {
		return ""
	}
	return s.copies[s.bound.binding(name)]
}

// assertedType returns the type `(x as Svc)` states, or "".
func (s callScope) assertedType(v *sitter.Node) string {
	if s.typeNames == nil || kindOf(s.kinds, v) != "as_expression" {
		return ""
	}
	name, _ := statedType(s.kinds, v.NamedChild(1), s.src)
	return qualifyTSType(name, s.dir, s.importMap, s.typeNames.of(s.kinds, v, s.src))
}

// recordClassAlias notes on a constant that it is another name for a class: `export
// const Exported = Svc`. A `new Exported()` in another file makes a Svc.
func recordClassAlias(f *facts.Fact, kinds *tsutil.KindTable, decl *sitter.Node, ctx *extractCtx, name string) {
	if ctx.typeNames == nil {
		ctx.typeNames = &typeNameCache{}
	}
	declared := ctx.typeNames.of(kinds, decl, ctx.src)
	if class := ctx.typeNames.class(name); class != name {
		if q := qualifyTSType(class, ctx.dir, ctx.importMap, declared); q != "" {
			f.SetProp(propClassAlias, q)
		}
	}
}

// binding returns the index of the function binding a name stands for, or -1.
func (l *localNames) binding(name *sitter.Node) int32 {
	if l == nil {
		return -1
	}
	l.build()
	return l.innermost(l.src[name.StartByte():name.EndByte()], name.StartByte())
}
