package goextractor

import (
	"go/ast"
	"go/token"
	"strings"
)

// Batch loops: a loop that takes the input a batch at a time.
//
//	for left > 0 {                                   // one round per chunk of IDs
//	    rows, err := db.In("id", ids[:limit]).Rows() // ONE query for the chunk
//	    for rows.Next() { … }                        // drained here
//	    left -= limit
//	}
//
//	for {                                            // one round per page
//	    page, resp, err := client.List(ctx, opts)
//	    for _, item := range page { … }
//	    if resp.NextPage == 0 { break }
//	}
//
// Read as ordinary nesting this is a quadratic loop with a query in it, and the
// advice attached to that finding is to batch the query. It is the batching. Each
// row is visited once, and the number of round trips is the row count divided by
// the batch size.
//
// Two things follow for a batch loop. The loop that drains what a round fetched
// adds no factor of n: it is the hierarchical rule, with the batch as the element.
// And a call made at the batch loop's own level, once per round, is not an N+1
// candidate. A call inside the drain loop still runs once per row and still is.
//
// The shape is syntactic. The outer loop has to be a condition loop (`for cond {}`,
// `for {}`) or a stepped one (`i += size`), and its body has to BOTH bind a local
// from a call or a slice AND loop over that local. A condition that advances a
// cursor (`for rows.Next()`) is not one: that loop takes an element a round, and
// what its body fetches it fetches per row. A `for {}` that only walks a
// chain (`for { id = parent(id) }`) has no drain loop and is not one: its calls stay
// candidates, a query per level.

// goBatchLoop reports whether x is a batch loop and, when it is, the locals each
// round binds to what it fetched or sliced off.
//
// walk is set instead of ok for a loop of the same shape whose condition advances
// a cursor (`for rows.Next()`). That loop takes an element a round: its fetch is
// a fetch per row and stays an N+1 candidate. What the fetch returned still
// belongs to the row, so the loop that drains it is as hierarchical as it would
// be under a batch loop, and pageVars is returned for that.
func goBatchLoop(x *ast.ForStmt) (pageVars []string, ok, walk bool) {
	if x.Body == nil {
		return nil, false, false
	}
	condition := x.Init == nil && x.Post == nil
	stepped := false
	if as, isAssign := x.Post.(*ast.AssignStmt); isAssign && as.Tok == token.ADD_ASSIGN {
		stepped = true
	}
	if !condition && !stepped {
		return nil, false, false
	}
	walk = condition && goTakesElement(x.Cond)
	bound := map[string]bool{}
	affected := map[string]bool{} // locals holding a write's RowsAffected()
	for _, st := range x.Body.List {
		as, isAssign := st.(*ast.AssignStmt)
		if !isAssign || len(as.Rhs) != 1 {
			continue
		}
		if call, isCall := as.Rhs[0].(*ast.CallExpr); isCall {
			if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "RowsAffected" {
				if id, isIdent := as.Lhs[0].(*ast.Ident); isIdent {
					affected[id.Name] = true
				}
			}
		}
		switch as.Rhs[0].(type) {
		case *ast.CallExpr, *ast.SliceExpr:
		default:
			continue
		}
		for _, lhs := range as.Lhs {
			if id, isIdent := lhs.(*ast.Ident); isIdent && id.Name != "_" && id.Name != "err" {
				bound[id.Name] = true
			}
		}
	}
	// A round may fetch into a response it declares and passes by address
	// (`var resp page; if err := c.call(ctx, &resp); err != nil {…}`): the call
	// binds it as an assignment from the call would.
	for name := range filledByAddress(x.Body) {
		bound[name] = true
	}
	// A write loop that updates or deletes a limited batch a round and stops
	// when a round touches fewer rows than the limit is batching too.
	if condition && !walk && len(affected) > 0 && endsOnEmpty(x.Body, affected, false) {
		return nil, true, false
	}
	if len(bound) == 0 {
		return nil, false, false
	}
	drained := false
	for _, st := range x.Body.List {
		var source ast.Expr
		switch inner := st.(type) {
		case *ast.RangeStmt:
			source = inner.X
		case *ast.ForStmt:
			source = inner.Cond // `for rows.Next()`
		}
		if name, isRooted := drainRoot(source); isRooted && bound[name] {
			drained = true
			break
		}
	}
	// A pager that hands each page on whole (`insert(ctx, rows)`) drains it in
	// the callee. What says it pages is the stop: the loop ends when a fetch
	// comes back empty.
	if !drained && !walk && endsOnEmpty(x.Body, bound, true) {
		drained = true
	}
	if !drained {
		return nil, false, false
	}
	for name := range bound {
		pageVars = append(pageVars, name)
	}
	return pageVars, !walk, walk
}

// filledByAddress returns the locals a loop body declares (`var resp T`) and then
// passes by address to a call at its top level: a call statement, an assignment
// from a call, or the init of an if (`if err := fetch(&resp); err != nil`).
func filledByAddress(body *ast.BlockStmt) map[string]bool {
	declared := map[string]bool{}
	for _, st := range body.List {
		ds, ok := st.(*ast.DeclStmt)
		if !ok {
			continue
		}
		gd, ok := ds.Decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Values) == 0 {
				for _, n := range vs.Names {
					declared[n.Name] = true
				}
			}
		}
	}
	if len(declared) == 0 {
		return nil
	}
	out := map[string]bool{}
	note := func(e ast.Expr) {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return
		}
		for _, a := range call.Args {
			if u, ok := a.(*ast.UnaryExpr); ok && u.Op == token.AND {
				if id, ok := u.X.(*ast.Ident); ok && declared[id.Name] {
					out[id.Name] = true
				}
			}
		}
	}
	stmt := func(st ast.Stmt) {
		switch s := st.(type) {
		case *ast.ExprStmt:
			note(s.X)
		case *ast.AssignStmt:
			if len(s.Rhs) == 1 {
				note(s.Rhs[0])
			}
		}
	}
	for _, st := range body.List {
		if ifs, ok := st.(*ast.IfStmt); ok && ifs.Init != nil {
			stmt(ifs.Init)
			continue
		}
		stmt(st)
	}
	return out
}

// endsOnEmpty reports a loop body that leaves the loop when a round came back
// short: `if len(rows) == 0 { break }`, `if len(ids) < size { break }` (or
// return), at the top level of the body. With byLen unset the locals are counts
// (`if affected < limit`), compared directly.
func endsOnEmpty(body *ast.BlockStmt, locals map[string]bool, byLen bool) bool {
	for _, st := range body.List {
		ifs, ok := st.(*ast.IfStmt)
		if !ok || !comesBackShort(ifs.Cond, locals, byLen) || len(ifs.Body.List) == 0 {
			continue
		}
		switch last := ifs.Body.List[len(ifs.Body.List)-1].(type) {
		case *ast.BranchStmt:
			if last.Tok == token.BREAK {
				return true
			}
		case *ast.ReturnStmt:
			return true
		}
	}
	return false
}

// comesBackShort matches `len(x) == 0` and `len(x) < n` for x among locals, or,
// with byLen unset, `x == 0` and `x < n`.
func comesBackShort(cond ast.Expr, locals map[string]bool, byLen bool) bool {
	b, ok := cond.(*ast.BinaryExpr)
	if !ok || (b.Op != token.EQL && b.Op != token.LSS && b.Op != token.LEQ) {
		return false
	}
	operand := b.X
	if byLen {
		call, isCall := b.X.(*ast.CallExpr)
		if !isCall || len(call.Args) != 1 {
			return false
		}
		if fn, isIdent := call.Fun.(*ast.Ident); !isIdent || fn.Name != "len" {
			return false
		}
		operand = call.Args[0]
	}
	arg, isIdent := operand.(*ast.Ident)
	if !isIdent || !locals[arg.Name] {
		return false
	}
	if b.Op == token.EQL {
		lit, isLit := b.Y.(*ast.BasicLit)
		return isLit && lit.Value == "0"
	}
	return true
}

// goChunkers are the functions that split a slice into batches: ranging over
// what they return visits a batch a round.
var goChunkers = map[string]bool{"Chunk": true, "Chunks": true, "ChunkSlice": true, "Batch": true, "Batches": true}

// rangesOverChunks reports `for batch := range slices.Chunk(ids, n)` and the
// like: a call made in its body is made once per batch.
func rangesOverChunks(x *ast.RangeStmt) bool {
	call, ok := x.X.(*ast.CallExpr)
	if !ok || len(call.Args) < 2 {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return goChunkers[fn.Sel.Name]
	case *ast.IndexExpr: // a generic call with an explicit type argument
		if sel, isSel := fn.X.(*ast.SelectorExpr); isSel {
			return goChunkers[sel.Sel.Name]
		}
	case *ast.Ident:
		return goChunkers[fn.Name] || goChunkers[strings.ToUpper(fn.Name[:1])+fn.Name[1:]]
	}
	return false
}

// goElementTakers are the methods a cursor is advanced by, one element a call.
var goElementTakers = map[string]bool{"Next": true, "Scan": true, "HasNext": true, "More": true}

// goTakesElement reports whether a loop condition advances a cursor: `rows.Next()`,
// `scanner.Scan()`, `dec.More()`, alone or negated.
func goTakesElement(cond ast.Expr) bool {
	for {
		switch x := cond.(type) {
		case *ast.ParenExpr:
			cond = x.X
			continue
		case *ast.UnaryExpr:
			cond = x.X
			continue
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			return ok && goElementTakers[sel.Sel.Name]
		}
		return false
	}
}

// drainRoot returns the variable a drain loop's source is reached through:
// `page`, `page.Items`, `rows.Next()`, `resp.Data[1:]`.
func drainRoot(e ast.Expr) (string, bool) {
	for e != nil {
		switch x := e.(type) {
		case *ast.CallExpr:
			e = x.Fun
		case *ast.SliceExpr:
			e = x.X
		default:
			return rootIdent(e)
		}
	}
	return "", false
}

// drainsBatch reports whether a for loop's condition reads a local an enclosing
// batch loop, or cursor walk, bound: `for rows.Next()` under the round that produced `rows`.
func drainsBatch(x *ast.ForStmt, scopes []loopScope) bool {
	name, ok := drainRoot(x.Cond)
	if !ok {
		return false
	}
	for _, s := range scopes {
		if !s.fetches {
			continue
		}
		for _, v := range s.vars {
			if v == name {
				return true
			}
		}
	}
	return false
}
