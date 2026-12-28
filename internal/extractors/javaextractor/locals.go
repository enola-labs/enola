package javaextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// The variables of a method body and what they hold.
//
//	for (var link : links) link.close();          // links: List<Link>
//	try (var lease = pool.acquire()) { lease.renew(); }
//	var mapper = strict ? STRICT : LENIENT;
//
// A variable is bound at its declaration, for the block, loop, try or lambda that
// declares it, and also when its type is not known: it then hides a field of its name,
// which is not what the call is made on. A lambda parameter is the exception (bindUntyped).
//
// A collection's elements are recorded beside it, under its name with elementMark, and
// `h.getLinks()[]` names the elements of another type's field or method as
// factoryreturns.go names their type. A map's values are recorded so with valueMark.

// localBinding is what a name held before a declaration.
type localBinding struct {
	name, typ string
	had       bool
}

// isLocalScope reports whether a declaration in a node of this kind ends with it.
func isLocalScope(kind string) bool {
	switch kind {
	case "block", "constructor_body", "for_statement", "enhanced_for_statement", "try_with_resources_statement",
		"lambda_expression", "catch_clause", "switch_block_statement_group",
		"method_declaration": // of an anonymous class or an enum constant's body
		return true
	}
	return false
}

// isVar reports whether a declaration leaves its type to its initializer.
func (w *astWalker) isVar(typeNode *sitter.Node) bool {
	return typeNode != nil && string(w.src[typeNode.StartByte():typeNode.EndByte()]) == "var"
}

func (w *astWalker) bindLocal(name, typ string, held holding) {
	w.setLocal(name, typ)
	if _, had := w.localTypes[name+manyMark]; had {
		w.setLocal(name+manyMark, "") // a new variable of the name (reactive.go)
	}
	w.setHeld(name+elementMark, held.elem)
	w.setHeld(name+valueMark, held.value)
}

// setHeld binds what a variable holds, or hides what another of its name does.
func (w *astWalker) setHeld(key, typ string) {
	if _, had := w.localTypes[key]; had || typ != "" || w.enclosingField(key) != "" {
		w.setLocal(key, typ)
	}
}

// bindUntyped binds a lambda parameter without a written type. Its type is what the
// method it is passed to says, which is not read, and a name is kept for one thing:
// the parameter has the type of the variable the method last declared by that name,
// else of the field, `links.forEach(link -> link.close())` after `for (Link link : …)`.
func (w *astWalker) bindUntyped(name string) {
	if t, ok := w.lastTypes[name]; ok {
		w.bindLocal(name, t, holding{})
	}
}

func (w *astWalker) setLocal(name, typ string) {
	if typ != "" {
		if w.lastTypes == nil {
			w.lastTypes = make(map[string]string)
		}
		w.lastTypes[name] = typ
	}
	prev, had := w.localTypes[name]
	w.localUndo = append(w.localUndo, localBinding{name, prev, had})
	w.localTypes[name] = typ
}

// restoreLocals drops the bindings made since the undo log was mark long.
func (w *astWalker) restoreLocals(mark int) {
	for i := len(w.localUndo) - 1; i >= mark; i-- {
		if b := w.localUndo[i]; b.had {
			w.localTypes[b.name] = b.typ
		} else {
			delete(w.localTypes, b.name)
		}
	}
	w.localUndo = w.localUndo[:mark]
}

// bindParameters binds a parameter list: a method's, a constructor's or a lambda's.
func (w *astWalker) bindParameters(params *sitter.Node) {
	if params == nil {
		return
	}
	if kindOf(params) == "identifier" { // `x -> …`
		w.bindUntyped(nodeText(params, w.src))
		return
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		switch kindOf(p) {
		case "identifier": // `(x, y) -> …`
			w.bindUntyped(nodeText(p, w.src))
		case "formal_parameter":
			if name := p.ChildByFieldName("name"); name != nil {
				typ := p.ChildByFieldName("type")
				w.bindLocal(nodeText(name, w.src), w.receiverTypeOf(typ), w.holdingType(typ))
			}
		case "spread_parameter": // `Link... links`
			var typ, name *sitter.Node
			for j := uint(0); j < p.NamedChildCount(); j++ {
				switch c := p.NamedChild(j); kindOf(c) {
				case "modifiers", "annotation", "marker_annotation":
				case "variable_declarator":
					name = c.ChildByFieldName("name")
				default:
					typ = c
				}
			}
			if name != nil {
				w.bindLocal(nodeText(name, w.src), "", holding{elem: w.receiverTypeOf(typ)})
			}
		}
	}
}

// noteDeclaration binds the variables a node declares, as the walk reaches it.
func (w *astWalker) noteDeclaration(node *sitter.Node, kind string) {
	if w.localTypes == nil {
		return
	}
	switch kind {
	case "local_variable_declaration":
		w.bindDeclared(node.ChildByFieldName("type"), node, w.bindLocal)
		w.markPerElementLocals(node)
	case "enhanced_for_statement", "resource":
		// `for (T x : xs)`, `try (T x = …)`. A resource may also be a variable
		// declared before, which has no name here.
		name, typ := node.ChildByFieldName("name"), node.ChildByFieldName("type")
		if name == nil || typ == nil {
			return
		}
		t, held := w.receiverTypeOf(typ), w.holdingType(typ)
		if w.isVar(typ) {
			if value := node.ChildByFieldName("value"); kind == "resource" {
				t = w.receiverType(value)
			} else {
				t, held.value = w.heldOf(value, elementMark), w.entryValue(value)
			}
		}
		w.bindLocal(nodeText(name, w.src), t, held)
	case "lambda_expression", "method_declaration":
		w.bindParameters(node.ChildByFieldName("parameters"))
	case "catch_formal_parameter":
		if name := node.ChildByFieldName("name"); name != nil {
			t := ""
			if types := findChildByKind(node, "catch_type"); types != nil && types.NamedChildCount() == 1 {
				t = w.receiverTypeOf(types.NamedChild(0))
			}
			w.bindLocal(nodeText(name, w.src), t, holding{})
		}
	}
}

// iterableTypes are the library types a for-each draws elements of their one type
// argument from.
var iterableTypes = map[string]bool{
	"Iterable": true, "Collection": true, "List": true, "Set": true, "Queue": true, "Deque": true,
	"SortedSet": true, "NavigableSet": true, "ArrayList": true, "LinkedList": true, "HashSet": true,
	"LinkedHashSet": true, "TreeSet": true, "ArrayDeque": true, "PriorityQueue": true, "Vector": true,
	"Stack": true, "BlockingQueue": true, "BlockingDeque": true, "ConcurrentLinkedQueue": true,
	"ConcurrentLinkedDeque": true, "LinkedBlockingQueue": true, "LinkedBlockingDeque": true,
	"ArrayBlockingQueue": true, "PriorityBlockingQueue": true, "CopyOnWriteArrayList": true,
	"CopyOnWriteArraySet": true, "ConcurrentSkipListSet": true,
}

// elementType returns the type of the elements a written type holds: `Link` of
// `Link[]` and of `List<Link>`. "" for any other type.
func (w *astWalker) elementType(typeNode *sitter.Node) string {
	if typeNode == nil {
		return ""
	}
	switch kindOf(typeNode) {
	case "annotated_type":
		return w.elementType(lastNamedChild(typeNode))
	case "array_type":
		if d := typeNode.ChildByFieldName("dimensions"); d != nil && strings.Count(nodeText(d, w.src), "[") == 1 {
			return w.receiverTypeOf(typeNode.ChildByFieldName("element"))
		}
	case "generic_type":
		base := lastTypeComponent(typeFullName(typeNode, w.src))
		if q := w.importMap[base]; !iterableTypes[base] || (q != "" && !strings.HasPrefix(q, "java.util.")) {
			return ""
		}
		return w.lastArgument(typeNode, 1)
	}
	return ""
}

// lastArgument returns the last of a generic type's type arguments, which are to be n.
func (w *astWalker) lastArgument(typeNode *sitter.Node, n uint) string {
	args := findChildByKind(typeNode, "type_arguments")
	if args == nil || args.NamedChildCount() != n {
		return ""
	}
	arg := args.NamedChild(n - 1)
	if kindOf(arg) == "wildcard" {
		// `? extends Link` holds Links; `? super Link` holds anything above.
		if findChildByKind(arg, "super") != nil || arg.NamedChildCount() == 0 {
			return ""
		}
		arg = lastNamedChild(arg)
	}
	return w.receiverTypeOf(arg)
}

// heldOf returns the type of what a collection or map an expression names holds, by
// mark, as receiverType returns the type of the expression itself.
func (w *astWalker) heldOf(expr *sitter.Node, mark string) string {
	if expr == nil {
		return ""
	}
	switch kindOf(expr) {
	case "identifier":
		name := nodeText(expr, w.src)
		if _, local := w.localTypes[name]; local {
			return w.localTypes[name+mark]
		}
		return w.enclosingField(name + mark)
	case "field_access":
		o, f := expr.ChildByFieldName("object"), expr.ChildByFieldName("field")
		if o == nil || f == nil {
			return ""
		}
		if kindOf(o) == "this" {
			return w.enclosingField(nodeText(f, w.src) + mark)
		}
		if recv := w.receiverType(o); recv != "" {
			return recv + fieldMark + nodeText(f, w.src) + mark
		}
	case "method_invocation":
		o, name := expr.ChildByFieldName("object"), expr.ChildByFieldName("name")
		if name == nil {
			return ""
		}
		if o == nil || kindOf(o) == "this" {
			return w.enclosingField(nodeText(name, w.src) + callMark + mark)
		}
		if mark == elementMark && nodeText(name, w.src) == "values" {
			if v := w.mapValue(o); v != "" {
				return v
			}
		}
		if recv := w.receiverType(o); recv != "" {
			return recv + "." + nodeText(name, w.src) + callMark + mark
		}
	case "object_creation_expression", "cast_expression":
		return w.heldType(expr.ChildByFieldName("type"), mark)
	case "array_creation_expression":
		if d := findChildByKind(expr, "dimensions"); mark == elementMark && d != nil && strings.Count(nodeText(d, w.src), "[") == 1 && findChildByKind(expr, "dimensions_expr") == nil {
			return w.receiverTypeOf(expr.ChildByFieldName("type"))
		}
	case "parenthesized_expression":
		if expr.NamedChildCount() == 1 {
			return w.heldOf(expr.NamedChild(0), mark)
		}
	}
	return ""
}

// enclosingField reads a key from the innermost enclosing type that has it.
func (w *astWalker) enclosingField(key string) string {
	for i := len(w.fieldTypes) - 1; i >= 0; i-- {
		if t, ok := w.fieldTypes[i][key]; ok {
			return t
		}
	}
	return ""
}

// conditionalType returns the type of `c ? a : b`: a branch's when the other is null or
// of the same type. Two that are written differently may still be one type
// (`c ? local() : remote()`), which resolveCallMarks decides.
func (w *astWalker) conditionalType(cond *sitter.Node) string {
	yes, no := cond.ChildByFieldName("consequence"), cond.ChildByFieldName("alternative")
	if yes == nil || no == nil {
		return ""
	}
	if kindOf(yes) == "null_literal" {
		return w.receiverType(no)
	}
	a := w.receiverType(yes)
	if a == "" || kindOf(no) == "null_literal" {
		return a
	}
	b := w.receiverType(no)
	switch b {
	case "":
		return ""
	case a:
		return a
	}
	return "(" + a + ":" + b + ")"
}

// cutConditional splits the type conditionalType wrote for two branches.
func cutConditional(t string) (a, b string, ok bool) {
	if !strings.HasPrefix(t, "(") {
		return "", "", false
	}
	depth, colon := 0, -1
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				// `(a:b).make()` is a call on a conditional, not one.
				if i != len(t)-1 || colon < 0 {
					return "", "", false
				}
				return t[1:colon], t[colon+1 : i], true
			}
		case ':':
			if depth == 1 {
				colon = i
			}
		}
	}
	return "", "", false
}
