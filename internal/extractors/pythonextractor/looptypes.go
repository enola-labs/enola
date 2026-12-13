package pythonextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a loop variable holds, where the source says so.
//
//	TI = TaskInstance
//
//	def enqueue(task_instances: list[TI]) -> None:
//	    task_instances = [ti for ti in task_instances if ti.ready]
//	    for ti in task_instances:
//	        ti.set_state(None)                 # TaskInstance.set_state
//
// A loop over a list the signature declares runs one call per element, and the
// element's type is written in the annotation. The loop variable takes it when
// the iterable is a plain name whose every binding in the function gives the same
// element type: the annotation, a comprehension that yields its own loop variable
// over such a name (a filter), or `list(…)`, `sorted(…)`, `set(…)`,
// `reversed(…)`, `tuple(…)` of one. A union element (`list[A | B]`) has no type,
// and the loop variable keeps the rule every local follows: a type only when
// every binding agrees.
//
// A module-level `Alias = Class` makes Alias a name for Class in annotations,
// when the module binds it once and defines nothing under it.

// pyElemContainers are the generic types whose one argument is the type of
// what a for loop over them yields.
var pyElemContainers = map[string]bool{
	"list": true, "List": true, "Sequence": true, "MutableSequence": true,
	"Iterable": true, "Iterator": true, "Collection": true, "Reversible": true,
	"set": true, "Set": true, "frozenset": true, "FrozenSet": true,
	"AbstractSet": true, "MutableSet": true, "deque": true, "Deque": true,
}

// pyElemCopies are the builtins whose result yields what their one argument does.
var pyElemCopies = map[string]bool{
	"list": true, "sorted": true, "set": true, "reversed": true, "tuple": true, "frozenset": true,
}

// pyElemType returns the qualified type of an element of a container annotation
// (`list[Job]`, `Sequence[Job] | None`, `tuple[Job, ...]`), or "".
func pyElemType(ann, module string, importMap map[string]string) string {
	ann = pyOnlyPart(unquotePyType(ann))
	base, args, ok := splitGenericPy(ann)
	if !ok {
		return ""
	}
	switch b := lastComponent(base); {
	case b == "Optional" && len(args) == 1:
		return pyElemType(args[0], module, importMap)
	case b == "tuple" || b == "Tuple":
		if len(args) != 2 || strings.TrimSpace(args[1]) != "..." {
			return ""
		}
	case !pyElemContainers[b] || len(args) != 1:
		return ""
	}
	elem := pyOnlyPart(unquotePyType(args[0]))
	if elem == "" || strings.ContainsAny(elem, "[") {
		return ""
	}
	return resolveTypeNamePy(elem, module, importMap)
}

// pyOnlyPart is the one part of a union that is not None, or "" when there are
// several. A non-union is itself.
func pyOnlyPart(s string) string {
	only := ""
	for _, p := range splitTopLevelPy(s, '|') {
		if p = unquotePyType(p); p == "" || p == "None" {
			continue
		}
		if only != "" {
			return ""
		}
		only = p
	}
	return only
}

// elemTypes maps each name of a function whose every binding gives the same
// element type to that type: parameters and annotated locals by their
// annotation, other assignments by what their value yields (see elemOfValue).
func (w *pyWalker) elemTypes(params, body *sitter.Node) map[string]string {
	types := w.typeNames()
	got := make(map[string]string)
	unknown := make(map[string]bool)
	note := func(name, typ string) {
		if prev, seen := got[name]; typ == "" || (seen && prev != typ) {
			unknown[name] = true
			return
		}
		got[name] = typ
	}
	if params != nil {
		for i := uint(0); i < params.NamedChildCount(); i++ {
			c := params.NamedChild(i)
			var name *sitter.Node
			switch kindOf(c) {
			case "typed_parameter":
				name = c.NamedChild(0)
			case "typed_default_parameter":
				name = c.ChildByFieldName("name")
			default:
				continue
			}
			if name == nil || kindOf(name) != "identifier" {
				continue
			}
			if ann := c.ChildByFieldName("type"); ann != nil {
				note(pyText(name, w.src), pyElemType(pyText(ann, w.src), w.module, types))
			}
		}
	}
	var assigns [][2]*sitter.Node
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		switch kindOf(n) {
		case "function_definition", "class_definition", "lambda":
			return
		case "assignment":
			left := n.ChildByFieldName("left")
			if left != nil && kindOf(left) == "identifier" {
				if ann := n.ChildByFieldName("type"); ann != nil {
					note(pyText(left, w.src), pyElemType(pyText(ann, w.src), w.module, types))
				} else {
					assigns = append(assigns, [2]*sitter.Node{left, n.ChildByFieldName("right")})
				}
			} else if left != nil {
				pyBindTargets(left, w.src, unknown)
			}
		case "augmented_assignment", "for_statement":
			if left := n.ChildByFieldName("left"); left != nil {
				pyBindTargets(left, w.src, unknown)
			}
		case "named_expression":
			if name := n.ChildByFieldName("name"); name != nil {
				unknown[pyText(name, w.src)] = true
			}
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(body)
	// A value that copies or filters another name yields that name's elements, so
	// the declared names are read first and the copies after them.
	for _, a := range assigns {
		note(pyText(a[0], w.src), w.elemOfValue(a[1], got, unknown))
	}
	for name := range unknown {
		delete(got, name)
	}
	return got
}

// elemOfValue is the element type of a value that yields what a name with a known
// element type yields: `[x for x in xs if …]`, `{x for x in xs}`, `(x for x in
// xs)`, or `list(xs)` and the other copies.
func (w *pyWalker) elemOfValue(v *sitter.Node, elems map[string]string, unknown map[string]bool) string {
	v = pyUnwrapValue(v)
	if v == nil {
		return ""
	}
	of := func(n *sitter.Node) string {
		if n == nil || kindOf(n) != "identifier" {
			return ""
		}
		name := pyText(n, w.src)
		if unknown[name] {
			return ""
		}
		return elems[name]
	}
	switch kindOf(v) {
	case "list_comprehension", "set_comprehension", "generator_expression":
		body := v.ChildByFieldName("body")
		var clause *sitter.Node
		for i := uint(0); i < v.NamedChildCount(); i++ {
			c := v.NamedChild(i)
			if kindOf(c) != "for_in_clause" {
				continue
			}
			if clause != nil {
				return "" // a nested comprehension yields pairs, not elements
			}
			clause = c
		}
		if body == nil || clause == nil || kindOf(body) != "identifier" {
			return ""
		}
		left := clause.ChildByFieldName("left")
		if left == nil || kindOf(left) != "identifier" || pyText(left, w.src) != pyText(body, w.src) {
			return ""
		}
		return of(clause.ChildByFieldName("right"))
	case "call":
		fn := v.ChildByFieldName("function")
		args := v.ChildByFieldName("arguments")
		if fn == nil || kindOf(fn) != "identifier" || args == nil || !pyElemCopies[pyText(fn, w.src)] || w.localBound[pyText(fn, w.src)] {
			return ""
		}
		if args.NamedChildCount() != 1 {
			if kindOf(args) == "generator_expression" {
				return w.elemOfValue(args, elems, unknown)
			}
			return ""
		}
		return of(args.NamedChild(0))
	}
	return ""
}

// forTargetType is the type a for loop gives its variable: the element type of
// what it iterates, a plain name over a declared list or a copy of one
// (`sorted(items)`).
func (w *pyWalker) forTargetType(n *sitter.Node, elems map[string]string) string {
	right := n.ChildByFieldName("right")
	if right == nil {
		return ""
	}
	if kindOf(right) == "identifier" {
		return elems[pyText(right, w.src)]
	}
	if kindOf(right) == "call" {
		return w.elemOfValue(right, elems, nil)
	}
	return ""
}

// collectTypeAliases maps each module-level `Alias = Class` to the class's name as
// written: an alias the module assigns once, to a capitalized name or dotted
// name, and defines nothing under.
func collectTypeAliases(root *sitter.Node, src []byte, defined map[string]bool) map[string]string {
	out := make(map[string]string)
	seen := make(map[string]int)
	for i := uint(0); i < root.NamedChildCount(); i++ {
		st := root.NamedChild(i)
		if kindOf(st) != "expression_statement" || st.NamedChild(0) == nil || kindOf(st.NamedChild(0)) != "assignment" {
			continue
		}
		as := st.NamedChild(0)
		left, right := as.ChildByFieldName("left"), as.ChildByFieldName("right")
		if left == nil || kindOf(left) != "identifier" {
			continue
		}
		name := pyText(left, src)
		seen[name]++
		if as.ChildByFieldName("type") != nil || right == nil {
			continue
		}
		if k := kindOf(right); k != "identifier" && k != "attribute" {
			continue
		}
		rhs := pyText(right, src)
		if !isPyDottedName(rhs) || !pyCapitalized(lastComponent(rhs)) || !pyCapitalized(name) {
			continue
		}
		out[name] = rhs
	}
	for name := range out {
		if seen[name] != 1 || defined[name] {
			delete(out, name)
		}
	}
	return out
}
