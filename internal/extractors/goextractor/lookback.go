package goextractor

import (
	"go/ast"
	"go/token"
	"strconv"
)

// A scanner that, at some byte, walks back over the run of bytes before it:
//
//	for i := 0; i < len(src); i++ {
//	        switch {
//	        case src[i] == '}' && …:
//	                j := i - 1
//	                for j >= 0 && (src[j] == ' ' || src[j] == '\t') {
//	                        j--
//	                }
//
// The inner loop has its own index, so goForSharesOuterCursor does not reach it, and
// lexically it is a second level. It is not a second factor of n: it stops at the
// first byte outside the class, and the branch it runs in requires src[i] to be
// outside the class too, so the run it walks ends at i and begins after the previous
// such position. Runs before different positions do not overlap, and across the scan
// the look-back touches each byte at most once more.
//
// Every part of that is checked, and the rule fails closed:
//
//   - the enclosing loop's cursor only moves forward (`i++`, `i += <n>`, or a range key);
//   - `j := i - 1` is the first statement of an `if` body or `case` clause whose
//     condition has `src[i] == <literal>` as a conjunct, so i is the guarded position;
//   - the loop after it has no init, steps only `j--`, and its condition is
//     `j >= 0 && <tests of src[j] for equality with literals, or'ed>`;
//   - the guard's literal is not one of the class's literals.
//
// Without the guard (`for i …{ j := i - 1; for j >= 0 && src[j] == ' ' { j-- } }`)
// a run of spaces is walked again from every position in it, which is quadratic.

// lookBackRunLoops returns the for loops in body that walk back over a run, as above.
func lookBackRunLoops(body ast.Node) map[*ast.ForStmt]bool {
	var found map[*ast.ForStmt]bool
	// outer are the enclosing loops' forward-only cursors, innermost last.
	var outer []string
	var ends []token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		for len(ends) > 0 && n.Pos() >= ends[len(ends)-1] {
			ends, outer = ends[:len(ends)-1], outer[:len(outer)-1]
		}
		var list []ast.Stmt
		var guard ast.Expr
		switch x := n.(type) {
		case *ast.ForStmt:
			c := forCursor(x)
			if c != "" && !cursorOnlyAdvances(x.Body, c) {
				c = ""
			}
			ends, outer = append(ends, x.End()), append(outer, c)
			return true
		case *ast.RangeStmt:
			c := ""
			if k, ok := identNameOf(x.Key); ok && x.Tok == token.DEFINE && k != "_" && !writesName(x.Body, k) && cursorOnlyAdvances(x.Body, k) {
				c = k
			}
			ends, outer = append(ends, x.End()), append(outer, c)
			return true
		case *ast.IfStmt:
			list, guard = x.Body.List, x.Cond
		case *ast.CaseClause:
			if len(x.List) == 1 && isTaglessCase(x, body) {
				list, guard = x.Body, x.List[0]
			}
		}
		if len(list) < 2 || len(outer) == 0 {
			return true
		}
		loop, ok := list[1].(*ast.ForStmt)
		if !ok {
			return true
		}
		j, cursor, ok := stepBackFrom(list[0])
		if !ok || !isCursor(outer, cursor) {
			return true
		}
		slice, class, ok := lookBackCond(loop, j)
		if !ok {
			return true
		}
		if at, ok := guardLiteral(guard, slice, cursor); ok && !class[at] {
			if found == nil {
				found = map[*ast.ForStmt]bool{}
			}
			found[loop] = true
		}
		return true
	})
	return found
}

// isCursor reports whether name is the cursor of an enclosing loop.
func isCursor(outer []string, name string) bool {
	for _, c := range outer {
		if c != "" && c == name {
			return true
		}
	}
	return false
}

// isTaglessCase reports whether c belongs to a `switch { … }` with no tag, whose
// case expressions are conditions.
func isTaglessCase(c *ast.CaseClause, body ast.Node) bool {
	tagless := false
	ast.Inspect(body, func(n ast.Node) bool {
		if tagless {
			return false
		}
		if sw, ok := n.(*ast.SwitchStmt); ok && sw.Tag == nil && sw.Init == nil {
			for _, s := range sw.Body.List {
				if s == c {
					tagless = true
					return false
				}
			}
		}
		return true
	})
	return tagless
}

// stepBackFrom matches `j := i - 1` and returns j and i.
func stepBackFrom(s ast.Stmt) (string, string, bool) {
	as, ok := s.(*ast.AssignStmt)
	if !ok || as.Tok != token.DEFINE || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
		return "", "", false
	}
	j, ok := identNameOf(as.Lhs[0])
	if !ok {
		return "", "", false
	}
	sub, ok := as.Rhs[0].(*ast.BinaryExpr)
	if !ok || sub.Op != token.SUB {
		return "", "", false
	}
	i, ok := identNameOf(sub.X)
	if !ok || !isIntLit(sub.Y, "1") {
		return "", "", false
	}
	return j, i, true
}

// lookBackCond matches a loop with no init that steps only `j--` and whose condition
// is `j >= 0 && <class test of slice[j]>`. It returns the slice and the class.
func lookBackCond(loop *ast.ForStmt, j string) (string, map[rune]bool, bool) {
	if loop.Init != nil || !stepsOnlyDown(loop, j) {
		return "", nil, false
	}
	and, ok := unparen(loop.Cond).(*ast.BinaryExpr)
	if !ok || and.Op != token.LAND {
		return "", nil, false
	}
	ge, ok := unparen(and.X).(*ast.BinaryExpr)
	if !ok || ge.Op != token.GEQ || !isIntLit(ge.Y, "0") {
		return "", nil, false
	}
	if n, ok := identNameOf(ge.X); !ok || n != j {
		return "", nil, false
	}
	class := map[rune]bool{}
	slice := ""
	var tests func(e ast.Expr) bool
	tests = func(e ast.Expr) bool {
		b, ok := unparen(e).(*ast.BinaryExpr)
		if !ok {
			return false
		}
		switch b.Op {
		case token.LOR:
			return tests(b.X) && tests(b.Y)
		case token.EQL:
			s, r, ok := indexedEquals(b, j)
			if !ok || (slice != "" && s != slice) {
				return false
			}
			slice, class[r] = s, true
			return true
		}
		return false
	}
	if !tests(and.Y) {
		return "", nil, false
	}
	return slice, class, true
}

// stepsOnlyDown reports whether the only thing the loop does to j is `j--`, as its
// post statement with an empty body or as its body's only statement with no post.
func stepsOnlyDown(loop *ast.ForStmt, j string) bool {
	dec := func(s ast.Stmt) bool {
		d, ok := s.(*ast.IncDecStmt)
		if !ok || d.Tok != token.DEC {
			return false
		}
		n, ok := identNameOf(d.X)
		return ok && n == j
	}
	if loop.Post != nil {
		return dec(loop.Post) && len(loop.Body.List) == 0
	}
	return len(loop.Body.List) == 1 && dec(loop.Body.List[0])
}

// guardLiteral finds a conjunct `slice[cursor] == <literal>` in cond.
func guardLiteral(cond ast.Expr, slice, cursor string) (rune, bool) {
	b, ok := unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return 0, false
	}
	switch b.Op {
	case token.LAND:
		if r, ok := guardLiteral(b.X, slice, cursor); ok {
			return r, true
		}
		return guardLiteral(b.Y, slice, cursor)
	case token.EQL:
		if s, r, ok := indexedEquals(b, cursor); ok && s == slice {
			return r, true
		}
	}
	return 0, false
}

// indexedEquals matches `s[idx] == <char or int literal>` and returns s and the value.
func indexedEquals(b *ast.BinaryExpr, idx string) (string, rune, bool) {
	ix, ok := unparen(b.X).(*ast.IndexExpr)
	if !ok {
		return "", 0, false
	}
	s, ok := identNameOf(ix.X)
	if !ok {
		return "", 0, false
	}
	if n, ok := identNameOf(ix.Index); !ok || n != idx {
		return "", 0, false
	}
	r, ok := literalRune(b.Y)
	return s, r, ok
}

// literalRune is the value of a character or integer literal.
func literalRune(e ast.Expr) (rune, bool) {
	lit, ok := unparen(e).(*ast.BasicLit)
	if !ok {
		return 0, false
	}
	switch lit.Kind {
	case token.CHAR:
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return 0, false
		}
		r := []rune(s)
		if len(r) != 1 {
			return 0, false
		}
		return r[0], true
	case token.INT:
		v, err := strconv.ParseInt(lit.Value, 0, 32)
		if err != nil {
			return 0, false
		}
		return rune(v), true
	}
	return 0, false
}

// cursorOnlyAdvances reports whether every write to name in body moves it forward:
// `name++` or `name += <positive integer literal>`.
func cursorOnlyAdvances(body ast.Node, name string) bool {
	ok := true
	ast.Inspect(body, func(n ast.Node) bool {
		if !ok {
			return false
		}
		switch s := n.(type) {
		case *ast.IncDecStmt:
			if id, isID := identNameOf(s.X); isID && id == name && s.Tok != token.INC {
				ok = false
			}
		case *ast.AssignStmt:
			for _, l := range s.Lhs {
				id, isID := identNameOf(l)
				if !isID || id != name {
					continue
				}
				if s.Tok != token.ADD_ASSIGN || len(s.Rhs) != 1 || !positiveIntLit(s.Rhs[0]) {
					ok = false
				}
			}
		case *ast.UnaryExpr:
			// &i hands the cursor to something that may write it.
			if id, isID := identNameOf(s.X); isID && id == name && s.Op == token.AND {
				ok = false
			}
		}
		return ok
	})
	return ok
}

// writesName reports whether body steps or assigns name.
func writesName(body ast.Node, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch s := n.(type) {
		case *ast.IncDecStmt:
			if id, ok := identNameOf(s.X); ok && id == name {
				found = true
			}
		case *ast.AssignStmt:
			for _, l := range s.Lhs {
				if id, ok := identNameOf(l); ok && id == name {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// isIntLit reports whether e is the integer literal v.
func isIntLit(e ast.Expr, v string) bool {
	lit, ok := unparen(e).(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == v
}

// positiveIntLit reports whether e is an integer literal greater than zero.
func positiveIntLit(e ast.Expr) bool {
	lit, ok := unparen(e).(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return false
	}
	v, err := strconv.ParseInt(lit.Value, 0, 64)
	return err == nil && v > 0
}

// unparen strips parentheses.
func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}
