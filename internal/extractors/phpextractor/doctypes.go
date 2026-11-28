package phpextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What an untyped property or parameter holds, where the source says it exactly.
//
//	/** @var Mailer */ protected $mailer;          // a docblock names the class
//	/** @param Order $order */ function f($order)  // the same for a parameter
//	private $cache;  … $this->cache = new Cache();   // the one thing ever assigned
//
// A call or a relation read on such a value named nothing, because the value had
// no declared type. A docblock type is read only when it names one class (`Foo`,
// `?Foo`, `Foo|null`): a union, an array or generic form, a scalar and `$this`
// name none. A parameter the body assigns keeps no docblock type, as it keeps no
// caller's (paramcallers.go). An untyped property with no docblock takes a type
// from its assignments only when it is private to a class, so no other code
// writes it, and every write to it in the class assigns an object created of one
// class or a parameter declared as one class; a null default or a null
// assignment changes nothing, any other write leaves it untyped.

// docBlock returns the `/** */` comment directly above a declaration, "" when there
// is none.
func docBlock(n *sitter.Node, src []byte) string {
	comments := tsutil.PrecedingComments(n, src, kindOf, func(k string) bool { return k == "comment" })
	if len(comments) == 0 {
		return ""
	}
	if c := strings.TrimSpace(comments[len(comments)-1]); strings.HasPrefix(c, "/**") {
		return c
	}
	return ""
}

// docTagType returns the type a docblock's tag (`@param`, `@var`) gives the
// variable name, "" when no tag does or two disagree. A `@var` naming no variable
// applies to the declaration it documents; a `@param` must name its parameter.
func docTagType(block, tag, name string) string {
	found := ""
	for _, line := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(block, "/**"), "*/"), "\n") {
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "*"))
		if len(fields) < 2 || fields[0] != tag {
			continue
		}
		switch {
		case len(fields) > 2 && strings.HasPrefix(fields[2], "$"):
			if fields[2] != "$"+name {
				continue
			}
		case tag != "@var":
			continue
		}
		if found != "" && found != fields[1] {
			return ""
		}
		found = fields[1]
	}
	return found
}

// docClass returns the class a docblock type names, fully qualified, "" when it
// names no single class.
func (w *phpWalker) docClass(raw string) string {
	raw = strings.TrimPrefix(raw, "?")
	one := ""
	for _, part := range strings.Split(raw, "|") {
		if strings.EqualFold(part, "null") {
			continue
		}
		if one != "" {
			return ""
		}
		one = part
	}
	name := strings.TrimPrefix(one, `\`)
	if name == "" || docScalars[strings.ToLower(name)] || typeKeywords[strings.ToLower(name)] {
		return ""
	}
	for _, seg := range strings.Split(name, `\`) {
		if !isIdentifier(seg) {
			return ""
		}
	}
	return w.className(one)
}

// docScalars are the docblock type names that are no class.
var docScalars = map[string]bool{"int": true, "integer": true, "float": true, "double": true, "string": true,
	"bool": true, "boolean": true, "array": true, "resource": true, "scalar": true, "numeric": true,
	"list": true, "non-empty-string": true, "positive-int": true, "class-string": true}

// docParamTypes types each untyped parameter a callable's docblock names one class
// for, unless the body assigns it.
func (w *phpWalker) docParamTypes(decl *sitter.Node) {
	params := decl.ChildByFieldName("parameters")
	if params == nil {
		return
	}
	block := docBlock(decl, w.src)
	if !strings.Contains(block, "@param") {
		return
	}
	var assigned map[string]bool
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if kindOf(p) != "simple_parameter" || p.ChildByFieldName("type") != nil {
			continue
		}
		name := variableName(p.ChildByFieldName("name"), w.src)
		if name == "" || w.paramTypes[name] != "" {
			continue
		}
		class := w.docClass(docTagType(block, "@param", name))
		if class == "" {
			continue
		}
		if assigned == nil {
			assigned = map[string]bool{}
			w.assignedNames(decl.ChildByFieldName("body"), assigned)
		}
		if !assigned[name] {
			w.paramTypes[name] = class
		}
	}
}

// docPropertyType is the class a property declaration's `@var` names, for a
// declaration of one property.
func (w *phpWalker) docPropertyType(decl *sitter.Node) (string, string) {
	var el *sitter.Node
	for j := uint(0); j < decl.NamedChildCount(); j++ {
		if c := decl.NamedChild(j); kindOf(c) == "property_element" {
			if el != nil {
				return "", ""
			}
			el = c
		}
	}
	if el == nil {
		return "", ""
	}
	name := variableName(el.ChildByFieldName("name"), w.src)
	block := docBlock(decl, w.src)
	if name == "" || !strings.Contains(block, "@var") {
		return "", ""
	}
	return name, w.docClass(docTagType(block, "@var", name))
}

// writtenTypes types the untyped properties of a class body from what the class
// writes them (see the top of this file). A `@var` type stands unless the class
// assigns the property an object of another class; a private property with no
// `@var` takes the one class every write assigns. isClass is false for a trait,
// whose private properties the using class writes too.
func (w *phpWalker) writtenTypes(body *sitter.Node, props map[string]string, isClass bool) {
	doc := map[string]string{}
	watched := map[string]bool{}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		if kindOf(member) != "property_declaration" || member.ChildByFieldName("type") != nil ||
			hasModifier(member, "static_modifier") {
			continue
		}
		if name, typ := w.docPropertyType(member); typ != "" && props[name] == "" {
			doc[name], watched[name] = typ, true
			continue
		}
		if !isClass || modifierVisibility(member, w.src) != "private" {
			continue
		}
		for j := uint(0); j < member.NamedChildCount(); j++ {
			el := member.NamedChild(j)
			if kindOf(el) != "property_element" {
				continue
			}
			name := variableName(el.ChildByFieldName("name"), w.src)
			if name == "" || props[name] != "" {
				continue
			}
			if v := el.ChildByFieldName("default_value"); v != nil {
				if kindOf(v) == "property_initializer" && v.NamedChildCount() > 0 {
					v = v.NamedChild(0)
				}
				if kindOf(v) != "null" {
					continue
				}
			}
			watched[name] = true
		}
	}
	if len(watched) == 0 {
		return
	}
	writes := map[string]map[string]bool{}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		if kindOf(member) != "method_declaration" {
			continue
		}
		params := w.parameterTypes(member.ChildByFieldName("parameters"), nil)
		w.propertyWrites(member.ChildByFieldName("body"), params, watched, writes)
	}
	for name := range watched {
		if typ, ok := doc[name]; ok {
			for class := range writes[name] {
				if class != "" && class != typ {
					typ = ""
				}
			}
			if typ != "" {
				props[name] = typ
			}
			continue
		}
		if len(writes[name]) == 1 {
			for class := range writes[name] {
				if class != "" {
					props[name] = class
				}
			}
		}
	}
}

// propertyWrites records, for each write to a watched property under node, the
// class of what is assigned, "" for anything it cannot name. Another class's
// body, where `$this` is that class, is not read.
func (w *phpWalker) propertyWrites(node *sitter.Node, params map[string]string, watched map[string]bool, writes map[string]map[string]bool) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "class_declaration", "anonymous_class", "function_definition":
		return
	case "assignment_expression":
		left, right := node.ChildByFieldName("left"), node.ChildByFieldName("right")
		if prop := thisProperty(left, w.src); watched[prop] {
			if kindOf(right) != "null" {
				noteWrite(writes, prop, w.assignedClass(right, params))
			}
			w.propertyWrites(right, params, watched, writes)
			return
		}
		w.unknownWrites(left, watched, writes)
	case "reference_assignment_expression", "augmented_assignment_expression":
		w.unknownWrites(node.ChildByFieldName("left"), watched, writes)
		if kindOf(node) == "reference_assignment_expression" {
			w.unknownWrites(node.ChildByFieldName("right"), watched, writes)
		}
	case "by_ref", "unset_statement", "update_expression":
		w.unknownWrites(node, watched, writes)
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		w.propertyWrites(node.NamedChild(i), params, watched, writes)
	}
}

func noteWrite(writes map[string]map[string]bool, prop, class string) {
	if writes[prop] == nil {
		writes[prop] = map[string]bool{}
	}
	writes[prop][class] = true
}

// unknownWrites marks every candidate property a write target names as written
// with something of no known class: an element (`$this->p[] = …`), a list target,
// a reference.
func (w *phpWalker) unknownWrites(node *sitter.Node, watched map[string]bool, writes map[string]map[string]bool) {
	if node == nil {
		return
	}
	if prop := thisProperty(node, w.src); watched[prop] {
		noteWrite(writes, prop, "")
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		w.unknownWrites(node.NamedChild(i), watched, writes)
	}
}

// assignedClass is the class an assigned value is: an object created of a named
// class, or a parameter declared as one.
func (w *phpWalker) assignedClass(v *sitter.Node, params map[string]string) string {
	switch kindOf(v) {
	case "object_creation_expression":
		if name := w.creationClass(v); name != "" {
			return w.className(name)
		}
	case "variable_name":
		return params[variableName(v, w.src)]
	}
	return ""
}
