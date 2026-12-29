package cppextractor

import (
	"bytes"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
)

// A loop whose counter indexes a fixed-size local array on every iteration runs at
// most the array's length times, whatever its condition reads:
//
//	double sf[1256];
//	getShapeFunctions(u, v, w, sf);
//	for(int j = 0; j < getNumShapeFunctions(); j++) {
//	        x += sf[j] * getShapeFunctionNode(j)->x();
//	}
//
// The bound is a call, so the for rule reads it as scaling, but an iteration past the
// array's end would read outside it, which C and C++ leave undefined. A per-element
// routine over its shape functions or vertices is this shape; read as scaling, every
// caller looping over elements became a nest.
//
// Each part is a syntactic proof, and the rule fails closed:
//
//   - the array is a local declared once in the function, as `T name[N]` with N a
//     number, in a block that holds the loop. A parameter `T name[N]` is a pointer and
//     bounds nothing;
//   - the loop body indexes it with the bare counter in a statement of the body's own
//     block, outside any branch, nested loop, lambda or the right side of `&&`/`||`,
//     and the body has no `continue` of its own that could skip the statement;
//   - the counter starts at a number and the loop steps it forward exactly once per
//     iteration, as cppCountsOncePerIteration checks. The counter may be handed to a
//     call, as an index usually is; a call to a function this file declares with a
//     non-const reference parameter could write it, and is refused.

// cppArrayBoundedLoop reports whether a loop's counter indexes a fixed local array on
// every iteration.
func cppArrayBoundedLoop(kinds *tsutil.KindTable, loop, fnBody *sitter.Node, src []byte, refWriters *cppRefWriters) bool {
	if loop == nil || fnBody == nil || fnBody.EndByte() > uint(len(src)) || !cppWithin(loop, fnBody) {
		return false
	}
	body := loop.ChildByFieldName("body")
	if body == nil {
		return false
	}
	stmts := []*sitter.Node{body}
	if kindOf(kinds, body) == "compound_statement" {
		if cppHasOwnContinue(kinds, body) {
			return false
		}
		stmts = stmts[:0]
		for i := uint(0); i < body.NamedChildCount(); i++ {
			stmts = append(stmts, body.NamedChild(i))
		}
	}
	var writers map[string]bool
	for _, s := range stmts {
		for _, ix := range cppUnconditionalIndexes(kinds, s, src) {
			if !cppFixedLocalArray(kinds, fnBody, loop, ix.array, src) {
				continue
			}
			scope := fnBody
			if cppForDeclares(kinds, loop, ix.counter, src) {
				// A copy: the walk below leaks its root, and loop is the caller's
				// by-value node, which would then move to the heap on every call.
				own := *loop
				scope = &own
			}
			argRead := func(u cppNameUse) bool {
				if kindOf(kinds, u.parent) != "argument_list" {
					return false
				}
				call := u.parent.Parent()
				if call == nil || kindOf(kinds, call) != "call_expression" {
					return false
				}
				fn := call.ChildByFieldName("function")
				if fn == nil {
					return false
				}
				if writers == nil {
					writers = refWriters.of(kinds, fnBody, src)
				}
				return !writers[cppLastName(kinds, fn, src)]
			}
			if cppCountsOncePerIteration(kinds, loop, scope, ix.counter, src, argRead) {
				return true
			}
		}
	}
	return false
}

// cppIndex is a subscript `array[counter]` with both plain names.
type cppIndex struct{ array, counter string }

// cppUnconditionalIndexes lists the plain-name subscripts a statement evaluates every
// time it runs: not inside a branch, a loop, a lambda, a conditional expression or the
// right side of a short-circuit operator.
func cppUnconditionalIndexes(kinds *tsutil.KindTable, s *sitter.Node, src []byte) []cppIndex {
	var out []cppIndex
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		switch kindOf(kinds, n) {
		case "if_statement", "switch_statement", "for_statement", "while_statement", "do_statement",
			"for_range_loop", "lambda_expression", "conditional_expression", "try_statement":
			return
		case "binary_expression":
			if op := cppOperator(n, src); op == "&&" || op == "||" {
				walk(n.ChildByFieldName("left"))
				return
			}
		case "subscript_expression":
			if ix, ok := cppPlainIndex(kinds, n, src); ok {
				out = append(out, ix)
			}
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(s)
	return out
}

// cppPlainIndex matches `a[c]` with a and c plain names. The C grammar puts the index
// in an `index` field, the C++ one in a subscript_argument_list.
func cppPlainIndex(kinds *tsutil.KindTable, n *sitter.Node, src []byte) (cppIndex, bool) {
	a := n.ChildByFieldName("argument")
	if a == nil || kindOf(kinds, a) != "identifier" {
		return cppIndex{}, false
	}
	idx := n.ChildByFieldName("index")
	if idx == nil {
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c := n.NamedChild(i); kindOf(kinds, c) == "subscript_argument_list" {
				if c.NamedChildCount() != 1 {
					return cppIndex{}, false
				}
				idx = c.NamedChild(0)
			}
		}
	}
	if idx == nil || kindOf(kinds, idx) != "identifier" {
		return cppIndex{}, false
	}
	return cppIndex{array: nodeText(a, src), counter: nodeText(idx, src)}, true
}

// cppFixedLocalArray reports whether name is declared exactly once in the function, as
// a local array with a number for its first dimension, before loop and in a block that
// holds it.
func cppFixedLocalArray(kinds *tsutil.KindTable, fnBody, loop *sitter.Node, name string, src []byte) bool {
	// Walking the body allocates a node per child, once per subscript of every scaling
	// loop. The declaration has to be written `name[<digit>` between the function's start
	// and the loop, so a scan of those bytes rules out most subscripts without the walk.
	if loop.StartByte() < fnBody.StartByte() || !cppSizedArrayText(src[fnBody.StartByte():loop.StartByte()], name) {
		return false
	}
	var decls []*sitter.Node
	var walk func(n, parent *sitter.Node)
	walk = func(n, parent *sitter.Node) {
		if n == nil {
			return
		}
		if parent != nil && kindOf(kinds, n) == "identifier" && nodeText(n, src) == name {
			switch k := kindOf(kinds, parent); k {
			case "declaration", "init_declarator", "array_declarator", "pointer_declarator",
				"reference_declarator", "parameter_declaration", "function_declarator":
				if d := parent.ChildByFieldName("declarator"); k == "declaration" || (d != nil && d.StartByte() == n.StartByte()) {
					decls = append(decls, n)
				}
			}
			return
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i), n)
		}
	}
	walk(fnBody, nil)
	if len(decls) != 1 {
		return false
	}
	arr := decls[0].Parent()
	if arr == nil || kindOf(kinds, arr) != "array_declarator" {
		return false
	}
	if size := arr.ChildByFieldName("size"); size == nil || kindOf(kinds, size) != "number_literal" {
		return false
	}
	// Up through further dimensions and an initialiser to the declaration itself.
	d := arr.Parent()
	for d != nil && (kindOf(kinds, d) == "array_declarator" || kindOf(kinds, d) == "init_declarator") {
		d = d.Parent()
	}
	if d == nil || kindOf(kinds, d) != "declaration" || d.EndByte() > loop.StartByte() {
		return false
	}
	block := d.Parent()
	return block != nil && kindOf(kinds, block) == "compound_statement" && cppWithin(loop, block)
}

// cppForDeclares reports whether a for statement's initialiser declares name, so the
// name's scope is the loop.
func cppForDeclares(kinds *tsutil.KindTable, loop *sitter.Node, name string, src []byte) bool {
	if kindOf(kinds, loop) != "for_statement" {
		return false
	}
	in := loop.ChildByFieldName("initializer")
	if in == nil || kindOf(kinds, in) != "declaration" {
		return false
	}
	for i := uint(0); i < in.NamedChildCount(); i++ {
		c := in.NamedChild(i)
		if kindOf(kinds, c) != "init_declarator" {
			continue
		}
		if d := c.ChildByFieldName("declarator"); d != nil && kindOf(kinds, d) == "identifier" && nodeText(d, src) == name {
			return true
		}
	}
	return false
}

// cppRefWriters keeps the functions cppReferenceParamFunctions found in one tree, so
// a file with many loops is walked once. A walker reads more than one tree where it
// recovers flattened code, and each declares its own functions.
type cppRefWriters struct {
	root  uintptr
	names map[string]bool
}

func (c *cppRefWriters) of(kinds *tsutil.KindTable, n *sitter.Node, src []byte) map[string]bool {
	root := n
	for p := root.Parent(); p != nil; p = p.Parent() {
		root = p
	}
	if c.names == nil || c.root != root.Id() {
		c.root, c.names = root.Id(), cppReferenceParamFunctions(kinds, root, src)
	}
	return c.names
}

// cppReferenceParamFunctions names the functions a tree declares with a parameter
// that is a reference to something not const: a call to one could write an argument.
func cppReferenceParamFunctions(kinds *tsutil.KindTable, root *sitter.Node, src []byte) map[string]bool {
	out := map[string]bool{}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		if kindOf(kinds, n) == "function_declarator" {
			if params := n.ChildByFieldName("parameters"); params != nil && cppHasWritableReference(kinds, params, src) {
				if d := n.ChildByFieldName("declarator"); d != nil {
					out[cppLastName(kinds, d, src)] = true
				}
			}
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return out
}

// cppHasWritableReference reports whether a parameter list holds a `T &` that is not
// `const T &`.
func cppHasWritableReference(kinds *tsutil.KindTable, params *sitter.Node, src []byte) bool {
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if kindOf(kinds, p) != "parameter_declaration" {
			continue
		}
		d := p.ChildByFieldName("declarator")
		if d == nil || kindOf(kinds, d) != "reference_declarator" {
			continue
		}
		isConst := false
		for j := uint(0); j < p.NamedChildCount(); j++ {
			if c := p.NamedChild(j); kindOf(kinds, c) == "type_qualifier" && nodeText(c, src) == "const" {
				isConst = true
			}
		}
		if !isConst {
			return true
		}
	}
	return false
}

// cppLastName is the last name a callee or declarator spells: `run` for `run`,
// `obj.run`, `obj->run` and `A::B::run`.
func cppLastName(kinds *tsutil.KindTable, n *sitter.Node, src []byte) string {
	for {
		switch kindOf(kinds, n) {
		case "field_expression":
			if f := n.ChildByFieldName("field"); f != nil {
				n = f
				continue
			}
		case "qualified_identifier":
			if f := n.ChildByFieldName("name"); f != nil {
				n = f
				continue
			}
		case "template_function", "template_method":
			if f := n.ChildByFieldName("name"); f != nil {
				n = f
				continue
			}
		}
		return nodeText(n, src)
	}
}

// cppSizedArrayText reports whether text holds name as a whole word followed by `[`
// and a digit, spaces allowed between them: what a fixed-size array declaration needs.
func cppSizedArrayText(text []byte, name string) bool {
	word := func(b byte) bool {
		return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
	}
	space := func(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
	for i := 0; ; {
		j := bytes.Index(text[i:], []byte(name))
		if j < 0 {
			return false
		}
		start, k := i+j, i+j+len(name)
		i = start + 1
		if (start > 0 && word(text[start-1])) || (k < len(text) && word(text[k])) {
			continue
		}
		for k < len(text) && space(text[k]) {
			k++
		}
		if k >= len(text) || text[k] != '[' {
			continue
		}
		k++
		for k < len(text) && space(text[k]) {
			k++
		}
		if k < len(text) && text[k] >= '0' && text[k] <= '9' {
			return true
		}
	}
}
