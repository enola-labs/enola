package goextractor

import (
	"go/ast"
	"strings"
)

// Range-over-func readers.
//
// A stateful reader can hand out a document's parts as iterators: `r.object()` and
// `r.array()` return closures that advance one shared decoder. Nesting them,
//
//	for key := range r.object() {
//		for range r.array() { r.skip() }
//	}
//
// reads every token once. The inner range moves the reader the outer one is moving,
// the iterator form of goForSharesOuterCursor, so it adds no factor of n.
//
// The same syntax over an iterator that starts over each time is an all-pairs walk:
// `for a := range s.All() { for b := range s.All() { … } }`, where All ranges over a
// field and moves nothing. Nothing at the range site tells the two apart, so the rule
// reads the iterator: it must be a method on a pointer receiver whose returned closure
// moves that receiver on, by assigning to it or calling a method that does, and does
// not range over the receiver's own collections.

// collectReaderIters returns "pkgDir.Type.Method" for every method of the package
// that returns an iterator advancing its receiver.
func collectReaderIters(files []*ast.File, pkgDir string) map[string]bool {
	type method struct {
		recv, typ string
		fn        *ast.FuncDecl
	}
	var methods []method
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue // a value receiver's changes do not outlive the call
			}
			typ := recvTypeName(star.X)
			if typ == "" {
				continue
			}
			methods = append(methods, method{fn.Recv.List[0].Names[0].Name, typ, fn})
		}
	}

	// A method moves its receiver on when it assigns to it, or calls one that does.
	moves := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, m := range methods {
			key := m.typ + "." + m.fn.Name.Name
			if !moves[key] && advancesReceiver(m.fn.Body, m.recv, m.typ, moves) {
				moves[key] = true
				changed = true
			}
		}
	}

	out := map[string]bool{}
	for _, m := range methods {
		if !returnsIterator(m.fn.Type) {
			continue
		}
		for _, lit := range returnedFuncLits(m.fn.Body) {
			if advancesReceiver(lit.Body, m.recv, m.typ, moves) && !rangesOverReceiver(lit.Body, m.recv) {
				out[pkgDir+"."+m.typ+"."+m.fn.Name.Name] = true
				break
			}
		}
	}
	return out
}

// recvTypeName is a receiver's type name without type arguments.
func recvTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return recvTypeName(t.X)
	case *ast.IndexListExpr:
		return recvTypeName(t.X)
	}
	return ""
}

// returnsIterator reports whether a function's single result is an iter.Seq or
// iter.Seq2, or a function taking a yield function: the forms range-over-func takes.
func returnsIterator(ft *ast.FuncType) bool {
	if ft.Results == nil || len(ft.Results.List) != 1 {
		return false
	}
	res := ft.Results.List[0].Type
	if ix, ok := res.(*ast.IndexExpr); ok {
		res = ix.X
	} else if ix, ok := res.(*ast.IndexListExpr); ok {
		res = ix.X
	}
	if sel, ok := res.(*ast.SelectorExpr); ok {
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "iter" {
			return sel.Sel.Name == "Seq" || sel.Sel.Name == "Seq2"
		}
		return false
	}
	f, ok := res.(*ast.FuncType)
	if !ok || f.Params == nil || len(f.Params.List) != 1 {
		return false
	}
	_, ok = f.Params.List[0].Type.(*ast.FuncType)
	return ok
}

// returnedFuncLits are the function literals a body returns directly.
func returnedFuncLits(body *ast.BlockStmt) []*ast.FuncLit {
	var out []*ast.FuncLit
	ast.Inspect(body, func(n ast.Node) bool {
		if r, ok := n.(*ast.ReturnStmt); ok {
			for _, e := range r.Results {
				if lit, ok := e.(*ast.FuncLit); ok {
					out = append(out, lit)
				}
			}
		}
		_, lit := n.(*ast.FuncLit)
		return !lit
	})
	return out
}

// advancesReceiver reports whether code assigns to recv's state (`r.pos++`,
// `r.err = err`) or calls one of its methods that does.
func advancesReceiver(body ast.Node, recv, typ string, moves map[string]bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if rootedAt(l, recv) {
					found = true
				}
			}
		case *ast.IncDecStmt:
			found = rootedAt(x.X, recv)
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == recv && moves[typ+"."+sel.Sel.Name] {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// rootedAt reports whether an assignment target is a field of recv (`r.pos`,
// `r.state.depth`), not recv itself or a local.
func rootedAt(e ast.Expr, recv string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	for {
		switch x := sel.X.(type) {
		case *ast.Ident:
			return x.Name == recv
		case *ast.SelectorExpr:
			sel = x
		default:
			return false
		}
	}
}

// rangesOverReceiver reports whether code ranges over something reached through recv,
// the shape of an iterator that walks its own collection from the start each time.
func rangesOverReceiver(body ast.Node, recv string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if r, ok := n.(*ast.RangeStmt); ok {
			ast.Inspect(r.X, func(m ast.Node) bool {
				if id, ok := m.(*ast.Ident); ok && id.Name == recv {
					found = true
				}
				return !found
			})
		}
		return !found
	})
	return found
}

// readerRangeOf returns the variable a range loop reads through when its operand is a
// call of a reader iterator (`r.object()`), or "".
func readerRangeOf(x *ast.RangeStmt, ctx resolveCtx) string {
	call, ok := x.X.(*ast.CallExpr)
	if !ok || len(ctx.readerIters) == 0 {
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	typ := ""
	if id.Name == ctx.recvVar && ctx.recvType != "" {
		typ = ctx.pkgDir + "." + ctx.recvType
	} else if t := ctx.localTypes[id.Name]; t != "" {
		typ = strings.TrimPrefix(t, "*")
	}
	if typ != "" && ctx.readerIters[typ+"."+sel.Sel.Name] {
		return id.Name
	}
	return ""
}

// readsSharedReader reports whether an enclosing loop ranges over an iterator of the
// same reader.
func readsSharedReader(reader string, scopes []loopScope) bool {
	if reader == "" {
		return false
	}
	for _, s := range scopes {
		if s.reader == reader {
			return true
		}
	}
	return false
}
