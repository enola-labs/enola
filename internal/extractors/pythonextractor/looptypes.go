package pythonextractor

import (
	"slices"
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
	// A literal's element type holds only while nothing else goes into it.
	mutated := make(map[string]bool)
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
				if kindOf(left) == "subscript" {
					if obj := left.ChildByFieldName("value"); obj != nil && kindOf(obj) == "identifier" {
						mutated[pyText(obj, w.src)] = true
					}
				}
			}
		case "call":
			if fn := n.ChildByFieldName("function"); fn != nil && kindOf(fn) == "attribute" {
				obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
				if obj != nil && attr != nil && kindOf(obj) == "identifier" && pyListMutators[pyText(attr, w.src)] {
					mutated[pyText(obj, w.src)] = true
				}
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
		name := pyText(a[0], w.src)
		if v := pyUnwrapValue(a[1]); v != nil && pyLiteralKinds[kindOf(v)] && mutated[name] {
			unknown[name] = true
			continue
		}
		note(name, w.elemOfValue(a[1], got, unknown))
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
	case "list", "tuple", "set", "expression_list":
		return w.literalElemType(v)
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
// what it iterates (see iterElemType).
func (w *pyWalker) forTargetType(n *sitter.Node, elems map[string]string) string {
	return w.iterElemType(n.ChildByFieldName("right"), elems)
}

// iterElemType is the type of what iterating right yields: a plain name over a
// declared list or a copy of one (`sorted(items)`), or a literal of instances.
func (w *pyWalker) iterElemType(right *sitter.Node, elems map[string]string) string {
	if right == nil {
		return ""
	}
	switch kindOf(right) {
	case "identifier":
		return elems[pyText(right, w.src)]
	case "call":
		return w.elemOfValue(right, elems, nil)
	case "list", "tuple", "set", "expression_list", "parenthesized_expression":
		return w.literalElemType(right)
	}
	return ""
}

// pyLiteralKinds are the literals whose elements a loop over them yields.
var pyLiteralKinds = map[string]bool{"list": true, "tuple": true, "set": true, "expression_list": true}

// literalElemType is the class every element of a list, tuple or set literal is
// constructed as: `[Repo(), Repo(x)]` yields Repos. A literal with any other
// element, or none, has no element type.
//
//	for r in [Primary(), Replica()]:    # mixed: no type
//	    r.ping()
func (w *pyWalker) literalElemType(v *sitter.Node) string {
	v = pyUnwrapValue(v)
	if v == nil || !pyLiteralKinds[kindOf(v)] || v.NamedChildCount() == 0 {
		return ""
	}
	typ := ""
	for i := uint(0); i < v.NamedChildCount(); i++ {
		e := pyUnwrapValue(v.NamedChild(i))
		if e == nil || kindOf(e) != "call" {
			return ""
		}
		fn := e.ChildByFieldName("function")
		if fn == nil || kindOf(fn) != "identifier" {
			return ""
		}
		t := w.constructedClass(e)
		if t == "" || (typ != "" && t != typ) {
			return ""
		}
		typ = t
	}
	return typ
}

// pyListMutators are the methods that put an element into a list or set in place.
var pyListMutators = map[string]bool{"append": true, "extend": true, "insert": true, "add": true, "update": true}

// collectTypeAliases maps each module-level `Alias = Class` to the class's name as
// written: an alias the module binds once, to a capitalized name or dotted name, and
// defines nothing under. Any other binding of the alias (an import, a del, a tuple or
// conditional target, a match capture, a global write) drops it, and so does a class
// name that a function writes as a global or that more than one statement binds before
// the alias: the alias may hold something else, and a link to the class would then be
// false.
func collectTypeAliases(root *sitter.Node, src []byte, defined map[string]bool) map[string]string {
	out := make(map[string]string)
	at := make(map[string]int)
	for i := uint(0); i < root.NamedChildCount(); i++ {
		st := root.NamedChild(i)
		if kindOf(st) != "expression_statement" || st.NamedChild(0) == nil || kindOf(st.NamedChild(0)) != "assignment" {
			continue
		}
		as := st.NamedChild(0)
		left, right := as.ChildByFieldName("left"), as.ChildByFieldName("right")
		if left == nil || kindOf(left) != "identifier" || as.ChildByFieldName("type") != nil || right == nil {
			continue
		}
		if k := kindOf(right); k != "identifier" && k != "attribute" {
			continue
		}
		name, rhs := pyText(left, src), pyText(right, src)
		if !isPyDottedName(rhs) || !pyCapitalized(lastComponent(rhs)) || !pyCapitalized(name) {
			continue
		}
		out[name], at[name] = rhs, int(i)
	}
	if len(out) == 0 {
		return out
	}
	b := pyModuleBindings(root, src)
	for name, rhs := range out {
		if len(b.at[name]) != 1 || defined[name] || b.global[name] || b.global[firstSeg(rhs)] || b.wildcardAfter(at[name]) {
			delete(out, name)
			continue
		}
		before, last := 0, -1
		for _, i := range b.at[firstSeg(rhs)] {
			if i < at[name] {
				before, last = before+1, i
			}
		}
		switch {
		case before > 1, b.wildcardBetween(last, at[name]):
			delete(out, name) // rebound before the alias: it may hold something else
		case before == 0 && len(b.at[firstSeg(rhs)]) > 0:
			delete(out, name) // bound only after the alias, which names nothing yet
		}
	}
	return out
}

// exportedAliases are the `Alias = Class` names another module can import: those of
// collectTypeAliases, and those of an `if TYPE_CHECKING:` block, which say what the module's
// __getattr__ hands out. Only a bare class name is kept.
func exportedAliases(root *sitter.Node, src []byte, defined map[string]bool) map[string]string {
	out := collectTypeAliases(root, src, defined)
	for i := uint(0); i < root.NamedChildCount(); i++ {
		st := root.NamedChild(i)
		if kindOf(st) != "if_statement" || !isTypeCheckingGuard(st, src) {
			continue
		}
		found := collectTypeAliases(st.ChildByFieldName("consequence"), src, defined)
		if len(found) == 0 {
			continue
		}
		module := pyModuleBindings(root, src)
		for name, class := range found {
			if len(module.at[name]) == 1 && !module.global[name] && !module.global[firstSeg(class)] {
				out[name] = class
			}
		}
	}
	for name, class := range out {
		if strings.Contains(class, ".") {
			delete(out, name)
		}
	}
	return out
}

// pyBindings are the names a module binds at module level: at holds, per name, the
// index of the top-level statement of each binding, wildcard the statements of each
// `from m import *`, and global the names a function or method declares global and may
// bind. everyScope reads function and class bodies like the module's own statements.
type pyBindings struct {
	at         map[string][]int
	wildcard   []int
	global     map[string]bool
	everyScope bool
}

func (b pyBindings) wildcardAfter(stmt int) bool {
	return slices.ContainsFunc(b.wildcard, func(i int) bool { return i > stmt })
}

func (b pyBindings) wildcardBetween(from, to int) bool {
	return slices.ContainsFunc(b.wildcard, func(i int) bool { return i > from && i < to })
}

// pyModuleBindings records every module-level binding: assignment, augmented and
// walrus targets, for, with and except targets, match captures, imports, del, and def
// and class names, including those inside module-level if, try, for, while and with
// blocks. Function and class bodies bind their own scope and are walked only for
// `global`; the defaults, annotations and bases of their headers run in the module's.
func pyModuleBindings(root *sitter.Node, src []byte) pyBindings {
	b := pyBindings{at: map[string][]int{}, global: map[string]bool{}}
	for i := uint(0); i < root.NamedChildCount(); i++ {
		b.walk(root.NamedChild(i), src, int(i))
	}
	return b
}

func (b *pyBindings) bind(n *sitter.Node, src []byte, stmt int) {
	if n == nil {
		return
	}
	switch kindOf(n) {
	case "identifier":
		name := pyText(n, src)
		b.at[name] = append(b.at[name], stmt)
	case "pattern_list", "tuple_pattern", "list_pattern", "list_splat_pattern", "expression_list",
		"tuple", "list", "parenthesized_expression", "list_splat", "as_pattern_target":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			b.bind(n.NamedChild(i), src, stmt)
		}
	}
}

func (b *pyBindings) walk(n *sitter.Node, src []byte, stmt int) {
	if n == nil {
		return
	}
	switch kindOf(n) {
	case "function_definition", "class_definition":
		b.bind(n.ChildByFieldName("name"), src, stmt)
		if b.everyScope {
			break
		}
		b.walk(n.ChildByFieldName("parameters"), src, stmt)
		b.walk(n.ChildByFieldName("return_type"), src, stmt)
		b.walk(n.ChildByFieldName("superclasses"), src, stmt)
		b.globals(n.ChildByFieldName("body"), src)
		return
	case "lambda":
		if b.everyScope {
			break
		}
		b.walk(n.ChildByFieldName("parameters"), src, stmt)
		return
	case "case_pattern":
		b.captures(n, src, stmt)
		return
	case "import_statement", "import_from_statement", "future_import_statement":
		for name := range importedNames(n, src) {
			b.at[name] = append(b.at[name], stmt)
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if kindOf(n.NamedChild(i)) == "wildcard_import" {
				b.wildcard = append(b.wildcard, stmt)
			}
		}
		return
	case "assignment", "augmented_assignment", "for_statement":
		// `Alias: type` declares a type and binds nothing. The annotation still runs.
		if kindOf(n) != "assignment" || n.ChildByFieldName("right") != nil {
			b.bind(n.ChildByFieldName("left"), src, stmt)
		}
	case "named_expression":
		b.bind(n.ChildByFieldName("name"), src, stmt)
	case "as_pattern":
		b.bind(n.ChildByFieldName("alias"), src, stmt)
	case "delete_statement":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			b.bind(n.NamedChild(i), src, stmt)
		}
		return
	case "type_alias_statement":
		if l := n.ChildByFieldName("left"); l != nil && kindOf(l) != "identifier" {
			b.bind(l.NamedChild(0), src, stmt)
		} else {
			b.bind(l, src, stmt)
		}
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		b.walk(n.NamedChild(i), src, stmt)
	}
}

// captures binds the names a case pattern captures. A dotted name is a value to compare
// with, and the first child of a class or keyword pattern is the class or the attribute.
func (b *pyBindings) captures(n *sitter.Node, src []byte, stmt int) {
	first := uint(0)
	switch kindOf(n) {
	case "identifier":
		b.bind(n, src, stmt)
		return
	case "dotted_name":
		if n.NamedChildCount() > 1 {
			return
		}
	case "class_pattern", "keyword_pattern":
		first = 1
	}
	for i := first; i < n.NamedChildCount(); i++ {
		b.captures(n.NamedChild(i), src, stmt)
	}
}

// globals records the names that the code under n declares global and binds somewhere: a
// function that only reads one leaves it alone. Which function binds it is not asked, so a
// local of the same name in another one counts too.
func (b *pyBindings) globals(n *sitter.Node, src []byte) {
	declared := declaredGlobal(n, src, nil)
	if len(declared) == 0 {
		return
	}
	in := pyBindings{at: map[string][]int{}, everyScope: true}
	in.walk(n, src, 0)
	for _, name := range declared {
		if len(in.at[name]) > 0 {
			b.global[name] = true
		}
	}
}

func declaredGlobal(n *sitter.Node, src []byte, out []string) []string {
	if n == nil {
		return out
	}
	named := kindOf(n) == "global_statement"
	for i := uint(0); i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		if named && kindOf(c) == "identifier" {
			out = append(out, pyText(c, src))
		} else if !named {
			out = declaredGlobal(c, src, out)
		}
	}
	return out
}
