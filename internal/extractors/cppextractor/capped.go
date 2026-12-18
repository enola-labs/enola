package cppextractor

import (
	"strconv"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
)

// A loop that also stops when a counter reaches a fixed cap runs at most the cap's
// number of times, whatever its other conditions do:
//
//	int iter = 1, maxiter = 20;
//	while(error > tol && iter < maxiter) {
//	        …
//	        iter++;
//	}
//
// A Newton iteration or a bounded retry is this shape. Read as scaling, it made a
// per-element routine look like a loop over the input, and every caller looping over
// elements a nest.
//
// Each part is a syntactic proof, and the rule fails closed:
//
//   - the condition has another stop beside the cap: it is an `&&` at the top, and one
//     conjunct is `c < cap` or `c <= cap`, or the same written the other way round. A
//     plain counted loop (`for (i = 0; i < N; i++)`) is cppSyntacticLoopClass's to
//     decide, and it reads a number as the only fixed bound;
//   - cap is a number, or a local of the function initialised to a number that nothing
//     writes again. An ALL_CAPS name is not taken as one, as that rule does not take it;
//   - c is a local of the function that starts at a number, and the loop steps it
//     forward exactly once per iteration: in a for's update, or as a statement of the
//     body's own block with no `continue` before the next iteration that could skip it;
//   - nothing else in the function writes c or cap, takes their address or passes
//     them to a call, which could write them through a reference.

// cppCappedIteration reports whether a loop is bounded by a capped counter.
func cppCappedIteration(kinds *tsutil.KindTable, loop, fnBody *sitter.Node, src []byte) bool {
	// The body must be the one the loop is in, and read from the same source.
	if loop == nil || fnBody == nil || fnBody.EndByte() > uint(len(src)) || !cppWithin(loop, fnBody) {
		return false
	}
	cond := cppLoopCondition(kinds, loop)
	if cond == nil {
		return false
	}
	conjuncts := cppConjuncts(kinds, cond, src)
	if len(conjuncts) < 2 {
		return false
	}
	for _, c := range conjuncts {
		counter, cap, ok := cppCapComparison(kinds, c, src)
		if !ok {
			continue
		}
		if !cppFixedCap(kinds, cap, fnBody, src) {
			continue
		}
		if cppCountsOncePerIteration(kinds, loop, fnBody, counter, src, nil) {
			return true
		}
	}
	return false
}

// cppLoopCondition returns a loop's condition expression without its parentheses.
func cppLoopCondition(kinds *tsutil.KindTable, loop *sitter.Node) *sitter.Node {
	c := loop.ChildByFieldName("condition")
	for c != nil {
		switch kindOf(kinds, c) {
		case "condition_clause":
			if v := c.ChildByFieldName("value"); v != nil {
				c = v
				continue
			}
			if c.NamedChildCount() != 1 {
				return nil
			}
			c = c.NamedChild(0)
		case "parenthesized_expression":
			if c.NamedChildCount() != 1 {
				return nil
			}
			c = c.NamedChild(0)
		default:
			return c
		}
	}
	return nil
}

// cppConjuncts splits an expression at its top-level `&&`.
func cppConjuncts(kinds *tsutil.KindTable, e *sitter.Node, src []byte) []*sitter.Node {
	for kindOf(kinds, e) == "parenthesized_expression" && e.NamedChildCount() == 1 {
		e = e.NamedChild(0)
	}
	if kindOf(kinds, e) == "binary_expression" && cppOperator(e, src) == "&&" {
		return append(cppConjuncts(kinds, e.ChildByFieldName("left"), src), cppConjuncts(kinds, e.ChildByFieldName("right"), src)...)
	}
	return []*sitter.Node{e}
}

// cppOperator is a binary or update expression's operator.
func cppOperator(e *sitter.Node, src []byte) string {
	if op := e.ChildByFieldName("operator"); op != nil {
		return nodeText(op, src)
	}
	return ""
}

// cppCapComparison matches `c < cap`, `c <= cap`, `cap > c` or `cap >= c` with c a
// plain name, and returns c and the cap's node.
func cppCapComparison(kinds *tsutil.KindTable, e *sitter.Node, src []byte) (string, *sitter.Node, bool) {
	if e == nil || kindOf(kinds, e) != "binary_expression" {
		return "", nil, false
	}
	l, r := e.ChildByFieldName("left"), e.ChildByFieldName("right")
	if l == nil || r == nil {
		return "", nil, false
	}
	switch cppOperator(e, src) {
	case "<", "<=":
	case ">", ">=":
		l, r = r, l
	default:
		return "", nil, false
	}
	if kindOf(kinds, l) != "identifier" {
		return "", nil, false
	}
	return nodeText(l, src), r, true
}

// cppFixedCap reports whether cap is a number, or a local of the function initialised
// to a number and never written again.
func cppFixedCap(kinds *tsutil.KindTable, cap, fnBody *sitter.Node, src []byte) bool {
	switch kindOf(kinds, cap) {
	case "number_literal":
		return true
	case "identifier":
		uses := cppNameUses(kinds, fnBody, nodeText(cap, src), src)
		if len(uses.decls) != 1 || !cppNumberInit(kinds, uses.decls[0], src) {
			return false
		}
		return len(uses.other) == 0
	}
	return false
}

// cppNameUse is one occurrence of a name and the node that holds it.
type cppNameUse struct {
	id, parent *sitter.Node
}

// cppUses sorts the occurrences of a local name in a function body: its declarators,
// the reads that cannot write it, and every other occurrence.
type cppUses struct {
	decls []*sitter.Node // init_declarator or bare declarator naming it
	other []cppNameUse   // anything that could write it, and every use not yet classified
}

// cppNameUses walks fnBody for the identifier name.
func cppNameUses(kinds *tsutil.KindTable, fnBody *sitter.Node, name string, src []byte) cppUses {
	var u cppUses
	var walk func(n, parent *sitter.Node)
	walk = func(n, parent *sitter.Node) {
		if n == nil {
			return
		}
		if kindOf(kinds, n) == "identifier" && nodeText(n, src) == name && parent != nil {
			switch kindOf(kinds, parent) {
			case "init_declarator":
				if d := parent.ChildByFieldName("declarator"); d != nil && d.StartByte() == n.StartByte() {
					u.decls = append(u.decls, parent)
					return
				}
			case "declaration":
				// `int it;`: a declarator with no initialiser.
				u.decls = append(u.decls, n)
				return
			case "binary_expression", "subscript_expression", "subscript_argument_list":
				// A read: a comparison, arithmetic, or an index.
				return
			}
			u.other = append(u.other, cppNameUse{id: n, parent: parent})
			return
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i), n)
		}
	}
	walk(fnBody, nil)
	return u
}

// cppNumberInit reports whether a declarator initialises its name to a number.
func cppNumberInit(kinds *tsutil.KindTable, decl *sitter.Node, src []byte) bool {
	if kindOf(kinds, decl) != "init_declarator" {
		return false
	}
	v := decl.ChildByFieldName("value")
	return v != nil && kindOf(kinds, v) == "number_literal"
}

// cppCountsOncePerIteration reports whether counter is a local that starts at a
// number and that loop steps forward once per iteration, with nothing else in scope
// writing it. scope is the function body, or the loop when its initialiser declares
// the counter; read, if set, accepts further uses as reads.
func cppCountsOncePerIteration(kinds *tsutil.KindTable, loop, scope *sitter.Node, counter string, src []byte, read func(cppNameUse) bool) bool {
	uses := cppNameUses(kinds, scope, counter, src)
	if len(uses.decls) != 1 {
		return false
	}
	startsAtNumber := cppNumberInit(kinds, uses.decls[0], src)
	var step *sitter.Node
	if kindOf(kinds, loop) == "for_statement" {
		if up := loop.ChildByFieldName("update"); up != nil && cppStepsForward(kinds, up, counter, src) {
			step = up
		}
	}
	if step == nil {
		body := loop.ChildByFieldName("body")
		if body == nil || kindOf(kinds, body) != "compound_statement" {
			return false
		}
		for i := uint(0); i < body.NamedChildCount(); i++ {
			s := body.NamedChild(i)
			if kindOf(kinds, s) != "expression_statement" || s.NamedChildCount() != 1 {
				continue
			}
			if e := s.NamedChild(0); cppStepsForward(kinds, e, counter, src) {
				if step != nil {
					return false
				}
				step = e
			}
		}
		if step == nil || cppHasOwnContinue(kinds, body) {
			return false
		}
	}
	// A for's initialiser may set the counter: `for (it = 0; …)`.
	var init *sitter.Node
	if kindOf(kinds, loop) == "for_statement" {
		if in := loop.ChildByFieldName("initializer"); in != nil && kindOf(kinds, in) == "assignment_expression" {
			if l, r := in.ChildByFieldName("left"), in.ChildByFieldName("right"); l != nil && r != nil &&
				nodeText(l, src) == counter && kindOf(kinds, r) == "number_literal" {
				init, startsAtNumber = in, true
			}
		}
	}
	if !startsAtNumber {
		return false
	}
	for _, o := range uses.other {
		if cppWithin(o.id, step) || (init != nil && cppWithin(o.id, init)) || (read != nil && read(o)) {
			continue
		}
		return false
	}
	return true
}

// cppStepsForward matches `c++`, `++c` and `c += <positive number>`.
func cppStepsForward(kinds *tsutil.KindTable, e *sitter.Node, counter string, src []byte) bool {
	switch kindOf(kinds, e) {
	case "update_expression":
		a := e.ChildByFieldName("argument")
		return a != nil && kindOf(kinds, a) == "identifier" && nodeText(a, src) == counter &&
			strings.Contains(nodeText(e, src), "++")
	case "assignment_expression":
		l, r := e.ChildByFieldName("left"), e.ChildByFieldName("right")
		if l == nil || r == nil || kindOf(kinds, l) != "identifier" || nodeText(l, src) != counter {
			return false
		}
		if cppOperator(e, src) != "+=" || kindOf(kinds, r) != "number_literal" {
			return false
		}
		v, err := strconv.ParseFloat(strings.TrimRight(nodeText(r, src), "uUlLfF"), 64)
		return err == nil && v > 0
	}
	return false
}

// cppHasOwnContinue reports whether a loop body holds a `continue` that belongs to
// that loop, not to a loop nested in it.
func cppHasOwnContinue(kinds *tsutil.KindTable, body *sitter.Node) bool {
	found := false
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil || found {
			return
		}
		switch kindOf(kinds, n) {
		case "continue_statement":
			found = true
			return
		case "for_statement", "while_statement", "do_statement", "for_range_loop", "lambda_expression":
			return
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		walk(body.NamedChild(i))
	}
	return found
}

// cppWithin reports whether n lies inside outer.
func cppWithin(n, outer *sitter.Node) bool {
	return outer != nil && n.StartByte() >= outer.StartByte() && n.EndByte() <= outer.EndByte()
}
