package pythonextractor

import (
	"bytes"
	"strconv"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Loops whose trip count is fixed where the code is written. A literal collection
// and range(<int>) were the only forms recognised. The rest of what is fixed is
// fixed by NAME:
//
//	for prefix in RESERVED_URL_PREFIXES: …    an ALL_CAPS module constant
//	for name, d in RESOURCE_MAP.items(): …    a view of one
//	for state in DagRunState: …               a class, which only an Enum lets you iterate
//	for i in range(MAX_RETRIES): …            a constant bound
//	attrs = ("a", "b"); for a in attrs: …     a local that is a literal and stays one
//	for s in create_slices(tbl): …            a function of the module whose every
//	                                          return is a literal (fixedLiteralFunctions)
//
// Each is a syntactic proof and fails closed: a name that merely looks constant
// (lower case, a parameter, a local that is appended to) keeps counting.

// pyScreaming reports whether name is SCREAMING_SNAKE_CASE with at least two
// characters.
func pyScreaming(name string) bool {
	if len(name) < 2 {
		return false
	}
	hasLetter := false
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return hasLetter
}

// pyClassName reports whether name is CapWords: an initial capital and at least
// one lower-case letter, which sets it apart from a constant.
func pyClassName(name string) bool {
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return false
	}
	return strings.ContainsAny(name, "abcdefghijklmnopqrstuvwxyz")
}

// pyConstViews return a view of their argument or receiver, as many elements as
// it has.
var (
	pyConstViewFuncs   = map[string]bool{"sorted": true, "list": true, "tuple": true, "set": true, "reversed": true, "enumerate": true, "iter": true}
	pyConstViewMethods = map[string]bool{"items": true, "values": true, "keys": true}
)

// pyConstantIterable reports whether it is a collection with a fixed number of
// elements. consts are the local names proven to be literal collections.
func pyConstantIterable(it *sitter.Node, src []byte, consts map[string]bool) bool {
	if it == nil {
		return false
	}
	switch kindOf(it) {
	case "list", "tuple", "set", "dictionary":
		return true
	case "parenthesized_expression":
		return it.NamedChildCount() > 0 && pyConstantIterable(it.NamedChild(0), src, consts)
	case "identifier":
		name := pyText(it, src)
		return pyScreaming(name) || pyClassName(name) || consts[name]
	case "attribute":
		// `settings.STOP_WORDS`, `models.DagRunState`: the trailing name decides.
		if attr := it.ChildByFieldName("attribute"); attr != nil {
			name := pyText(attr, src)
			return pyScreaming(name) || pyClassName(name)
		}
	case "call":
		fn := it.ChildByFieldName("function")
		args := it.ChildByFieldName("arguments")
		if fn == nil || args == nil {
			return false
		}
		switch kindOf(fn) {
		case "identifier":
			name := pyText(fn, src)
			if consts[name+pyCallMark] {
				// A function of this module that returns only literals.
				return true
			}
			if name == "range" {
				return pyConstantRange(args, src)
			}
			return pyConstViewFuncs[name] && args.NamedChildCount() > 0 && pyConstantIterable(args.NamedChild(0), src, consts)
		case "attribute":
			attr := fn.ChildByFieldName("attribute")
			return attr != nil && pyConstViewMethods[pyText(attr, src)] && args.NamedChildCount() == 0 &&
				pyConstantIterable(fn.ChildByFieldName("object"), src, consts)
		}
	}
	return false
}

// pyConstantRange reports whether every argument of a range() call is an integer
// literal or an ALL_CAPS constant.
func pyConstantRange(args *sitter.Node, src []byte) bool {
	if args.NamedChildCount() == 0 {
		return false
	}
	for i := uint(0); i < uint(args.NamedChildCount()); i++ {
		a := args.NamedChild(i)
		switch kindOf(a) {
		case "integer":
		case "identifier":
			if !pyScreaming(pyText(a, src)) {
				return false
			}
		case "attribute":
			attr := a.ChildByFieldName("attribute")
			if attr == nil || !pyScreaming(pyText(attr, src)) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// pyMutators are the methods that change how many elements a list, set or dict
// holds.
var pyMutators = []string{".append(", ".extend(", ".insert(", ".add(", ".update(", ".pop(", ".remove(", ".discard(", ".setdefault(", ".clear("}

// pyNameFollowedBy reports whether text uses name, as a whole name, followed by
// suffix: `slices.add(` in `slices.add(x)`, not in `misc_dash_slices.add(x)`, whose
// set is another one. An attribute `obj.slices.add(` is not the local either.
func pyNameFollowedBy(text, name, suffix string) bool {
	needle := name + suffix
	for from := 0; ; {
		i := strings.Index(text[from:], needle)
		if i < 0 {
			return false
		}
		i += from
		if i == 0 || !pyNameByte(text[i-1]) && text[i-1] != '.' {
			return true
		}
		from = i + 1
	}
}

// pyNameByte reports a byte that can continue a Python identifier.
func pyNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

// pyConstLiteralLocals returns the names a function body assigns exactly once, to
// a list, tuple, set or dict literal or to a call of one of fixed (the module's
// functions that return only literals), and never grows: no mutating call on the
// name, no element or slice assignment, no del of an element, no augmented
// assignment. Each of fixed the body does not rebind is in the result too, as the
// name followed by pyCallMark, so a loop over the call itself reads as fixed.
//
// The mutating-call test is textual and so errs towards refusing.
func pyConstLiteralLocals(body *sitter.Node, src []byte, fixed map[string]bool) map[string]bool {
	// Only a loop reads the result, so a body without one skips the walks.
	if body == nil || !bytes.Contains(src[body.StartByte():body.EndByte()], []byte("for")) {
		return nil
	}
	assigned := map[string]int{}
	literal := map[string]bool{}
	// boundTo is the function a local is bound to the call of, checked after the
	// walk because the body may rebind that function's name.
	boundTo := map[string]string{}
	indexed := map[string]bool{}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		switch kindOf(n) {
		case "assignment", "augmented_assignment":
			if left := n.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
				name := pyText(left, src)
				assigned[name]++
				if right := n.ChildByFieldName("right"); kindOf(n) == "assignment" && right != nil {
					switch kindOf(right) {
					case "list", "tuple", "set", "dictionary":
						literal[name] = true
					case "call":
						if fn := right.ChildByFieldName("function"); fn != nil && kindOf(fn) == "identifier" && fixed[pyText(fn, src)] {
							literal[name] = true
							boundTo[name] = pyText(fn, src)
						}
					}
				}
			}
			pySubscriptWrites(n.ChildByFieldName("left"), src, indexed)
		case "delete_statement":
			for i := uint(0); i < uint(n.NamedChildCount()); i++ {
				pySubscriptWrites(n.NamedChild(i), src, indexed)
			}
		case "for_statement", "for_in_clause":
			// A loop target is rebound every iteration.
			var sc pyLoopScope
			pyBindTargetNames(n.ChildByFieldName("left"), src, &sc)
			for name := range sc.vars {
				assigned[name] += 2
			}
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(body)
	var out map[string]bool
	text := string(src[body.StartByte():body.EndByte()])
	pyReachingFixedLoops(body, src, fixed, assigned, &out)
	for fn := range fixed {
		if assigned[fn] == 0 {
			if out == nil {
				out = make(map[string]bool)
			}
			out[fn+pyCallMark] = true
		}
	}
	for name := range literal {
		if assigned[name] != 1 || indexed[name] {
			continue
		}
		if fn, ok := boundTo[name]; ok && assigned[fn] != 0 {
			continue
		}
		grows := false
		for _, m := range pyMutators {
			grows = grows || pyNameFollowedBy(text, name, m)
		}
		if grows {
			continue
		}
		if out == nil {
			out = make(map[string]bool)
		}
		out[name] = true
	}
	return out
}

// pySubscriptWrites records the names whose elements or slices a target writes:
// `xs[0] = …`, `xs[1:2] = …`, `a, xs[i] = …`, `del xs[k]`.
func pySubscriptWrites(target *sitter.Node, src []byte, into map[string]bool) {
	if target == nil {
		return
	}
	switch kindOf(target) {
	case "subscript":
		if v := target.ChildByFieldName("value"); v != nil && kindOf(v) == "identifier" {
			into[pyText(v, src)] = true
		}
		return
	case "pattern_list", "tuple_pattern", "list_pattern", "expression_list", "tuple", "list", "parenthesized_expression":
		for i := uint(0); i < uint(target.NamedChildCount()); i++ {
			pySubscriptWrites(target.NamedChild(i), src, into)
		}
	}
}

// fixedLiteralFunctions returns the module-level functions whose every return is a
// list, tuple or set literal with no `*` spread, called by a plain name the module
// binds only once. A generator, a decorated function, a function with no return
// and a name the module binds again (a second def, an assignment, an import) are
// left out: what such a call returns is not written in one place.
func fixedLiteralFunctions(root *sitter.Node, src []byte) map[string]bool {
	if root == nil {
		return nil
	}
	bound := map[string]int{}
	candidates := map[string]*sitter.Node{}
	var bind func(n *sitter.Node)
	bind = func(n *sitter.Node) {
		switch kindOf(n) {
		case "function_definition", "class_definition":
			if name := n.ChildByFieldName("name"); name != nil {
				bound[pyText(name, src)]++
			}
			return
		case "decorated_definition":
			if d := n.ChildByFieldName("definition"); d != nil {
				if name := d.ChildByFieldName("name"); name != nil {
					bound[pyText(name, src)] += 2
				}
			}
			return
		case "assignment", "augmented_assignment":
			var sc pyLoopScope
			pyBindTargetNames(n.ChildByFieldName("left"), src, &sc)
			for name := range sc.vars {
				bound[name]++
			}
		case "import_statement", "import_from_statement", "future_import_statement":
			for i := uint(0); i < uint(n.NamedChildCount()); i++ {
				c := n.NamedChild(i)
				if c == n.ChildByFieldName("module_name") {
					continue
				}
				switch kindOf(c) {
				case "aliased_import":
					if a := c.ChildByFieldName("alias"); a != nil {
						bound[pyText(a, src)]++
					}
				case "dotted_name":
					t := pyText(c, src)
					if i := strings.LastIndexByte(t, '.'); i >= 0 {
						t = t[i+1:]
					}
					bound[t]++
				}
			}
			return
		case "lambda":
			return
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			bind(n.Child(i))
		}
	}
	for i := uint(0); i < uint(root.ChildCount()); i++ {
		c := root.Child(i)
		if kindOf(c) == "function_definition" {
			if name := c.ChildByFieldName("name"); name != nil {
				candidates[pyText(name, src)] = c
			}
		}
		bind(c)
	}
	var out map[string]bool
	for name, fn := range candidates {
		if bound[name] != 1 || !pyReturnsOnlyLiterals(fn.ChildByFieldName("body")) {
			continue
		}
		if out == nil {
			out = make(map[string]bool)
		}
		out[name] = true
	}
	return out
}

// pyReturnsOnlyLiterals reports whether a function body never yields, every return
// in it (not in a nested function or class) returns a list, tuple or set literal with
// no spread element, and at least one of them is not empty. A function that only ever
// returns `[]` is a placeholder far more often than a fixed collection: a stub that
// tests or a subclass replace, or the shape of a query not written yet.
func pyReturnsOnlyLiterals(body *sitter.Node) bool {
	if body == nil {
		return false
	}
	nonEmpty, ok := false, true
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if !ok {
			return
		}
		switch kindOf(n) {
		case "function_definition", "class_definition", "lambda", "decorated_definition":
			return
		case "yield":
			ok = false
			return
		case "return_statement":
			if n.NamedChildCount() != 1 || !pyFixedLiteral(n.NamedChild(0)) {
				ok = false
				return
			}
			nonEmpty = nonEmpty || pyLiteralSize(n.NamedChild(0)) > 0
			return
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(body)
	return ok && nonEmpty
}

// pyLiteralSize is the number of elements a literal writes down.
func pyLiteralSize(n *sitter.Node) uint {
	for kindOf(n) == "parenthesized_expression" && n.NamedChildCount() == 1 {
		n = n.NamedChild(0)
	}
	return uint(n.NamedChildCount())
}

// pyFixedLiteral reports a list, tuple or set literal, or a bare `return a, b`,
// none of whose elements is spread.
func pyFixedLiteral(n *sitter.Node) bool {
	for kindOf(n) == "parenthesized_expression" && n.NamedChildCount() == 1 {
		n = n.NamedChild(0)
	}
	switch kindOf(n) {
	case "list", "tuple", "set", "expression_list":
	default:
		return false
	}
	for i := uint(0); i < uint(n.NamedChildCount()); i++ {
		switch kindOf(n.NamedChild(i)) {
		case "list_splat", "dictionary_splat", "parenthesized_list_splat":
			return false
		}
	}
	return true
}

// pyLoopKey names a for statement in the map pyConstLiteralLocals returns, for a loop
// whose iterable is fixed where it runs (pyReachingFixedLoops).
func pyLoopKey(loop *sitter.Node) string {
	return "for@" + strconv.FormatUint(uint64(loop.StartByte()), 10)
}

// pyReachingFixedLoops records the loops over a local whose binding that reaches the
// loop is a literal collection or a call of one of fixed, even when the function binds
// the name again elsewhere:
//
//	slices = create_slices(tbl)
//	misc_dash_slices.add(slices[-1].slice_name)
//	for slc in slices: …
//	…
//	slices = update_slice_ids(pos)
//
// The binding must be the nearest statement of the loop's own block to assign the
// name, as a plain `name = …`, and nothing from there to the end of the loop may
// write the name, grow it, or hand it to a call that could.
func pyReachingFixedLoops(body *sitter.Node, src []byte, fixed map[string]bool, assigned map[string]int, out *map[string]bool) {
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		switch kindOf(n) {
		case "function_definition", "class_definition", "lambda", "decorated_definition":
			if n != body {
				return
			}
		}
		if kindOf(n) == "block" {
			for i := uint(0); i < uint(n.NamedChildCount()); i++ {
				loop := n.NamedChild(i)
				if kindOf(loop) != "for_statement" {
					continue
				}
				it := loop.ChildByFieldName("right")
				if it == nil || kindOf(it) != "identifier" {
					continue
				}
				if pyFixedBindingReaches(n, i, pyText(it, src), src, fixed, assigned) {
					if *out == nil {
						*out = make(map[string]bool)
					}
					(*out)[pyLoopKey(loop)] = true
				}
			}
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(body)
}

// pyFixedBindingReaches reports whether the nearest statement before block's child at
// loopAt that writes name is `name = <fixed literal or call>`, with nothing after it
// up to the end of the loop writing name.
func pyFixedBindingReaches(block *sitter.Node, loopAt uint, name string, src []byte, fixed map[string]bool, assigned map[string]int) bool {
	loop := block.NamedChild(loopAt)
	if pyMayWrite(loop.ChildByFieldName("body"), name, src) {
		return false
	}
	for j := int(loopAt) - 1; j >= 0; j-- {
		st := block.NamedChild(uint(j))
		if !pyMayWrite(st, name, src) {
			continue
		}
		if kindOf(st) != "expression_statement" || st.NamedChildCount() != 1 {
			return false
		}
		as := st.NamedChild(0)
		if kindOf(as) != "assignment" {
			return false
		}
		left, right := as.ChildByFieldName("left"), as.ChildByFieldName("right")
		if left == nil || right == nil || kindOf(left) != "identifier" || pyText(left, src) != name || pyMayWrite(right, name, src) {
			return false
		}
		switch kindOf(right) {
		case "list", "tuple", "set", "dictionary":
			return true
		case "call":
			fn := right.ChildByFieldName("function")
			return fn != nil && kindOf(fn) == "identifier" && fixed[pyText(fn, src)] && assigned[pyText(fn, src)] == 0
		}
		return false
	}
	return false
}

// pyMayWrite reports whether n could change what name holds or how many elements it
// has: binding it (assignment, loop or with target, walrus, del, global), writing an
// element or slice of it, calling a mutating method on it, or handing it to a call.
func pyMayWrite(n *sitter.Node, name string, src []byte) bool {
	if n == nil {
		return false
	}
	text := string(src[n.StartByte():n.EndByte()])
	if !strings.Contains(text, name) {
		return false
	}
	for _, m := range pyMutators {
		if pyNameFollowedBy(text, name, m) {
			return true
		}
	}
	found := false
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil || found {
			return
		}
		switch kindOf(n) {
		case "assignment", "augmented_assignment", "for_statement", "for_in_clause":
			var sc pyLoopScope
			pyBindTargetNames(n.ChildByFieldName("left"), src, &sc)
			idx := map[string]bool{}
			pySubscriptWrites(n.ChildByFieldName("left"), src, idx)
			if sc.vars[name] || idx[name] {
				found = true
				return
			}
		case "delete_statement", "global_statement", "nonlocal_statement":
			if pyNamesIdentifier(n, name, src) {
				found = true
				return
			}
		case "as_pattern", "named_expression":
			if pyNamesIdentifier(n.ChildByFieldName("alias"), name, src) || pyNamesIdentifier(n.ChildByFieldName("name"), name, src) {
				found = true
				return
			}
		case "argument_list":
			for i := uint(0); i < uint(n.NamedChildCount()); i++ {
				a := n.NamedChild(i)
				if kindOf(a) == "keyword_argument" {
					a = a.ChildByFieldName("value")
				}
				if a != nil && kindOf(a) == "identifier" && pyText(a, src) == name {
					found = true
					return
				}
			}
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(n)
	return found
}

// pyNamesIdentifier reports whether n is, or contains, the identifier name.
func pyNamesIdentifier(n *sitter.Node, name string, src []byte) bool {
	if n == nil {
		return false
	}
	if kindOf(n) == "identifier" {
		return pyText(n, src) == name
	}
	for i := uint(0); i < uint(n.NamedChildCount()); i++ {
		if pyNamesIdentifier(n.NamedChild(i), name, src) {
			return true
		}
	}
	return false
}
