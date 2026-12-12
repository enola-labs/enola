package goextractor

import (
	"go/ast"
	"go/token"

	"github.com/enola-labs/enola/internal/facts"
)

// A package-level variable read or written by a function is a reference to it, and
// until v901 the extractor recorded none. The value behind a variable is code: a
// goldmark extension handed over as `common.FootnoteExtension`, a registry of
// providers a constructor reads. Without the edge, nothing reaches the variable, so
// a walk backwards from the code it holds stops there: test selection ran only the
// package that declares it, and impact missed every reader.
//
// The edge is RelNames, a reference and not a call: coupling metrics and the
// per-iteration lists ignore it, traversal and test selection follow it.
//
// Resolution is as narrow as for function values. A bare identifier must name one
// of this package's package-level variables, and nothing in the function may declare
// that name (a parameter, a `:=`, a local var or a range variable). A selector
// `alias.V` counts only when `alias` is an unshadowed import of an in-repository
// package that declares V. A struct literal's field key, a selector's member and a
// label are never references.

// packageVarRefs returns the qualified names of the package-level variables n reads
// or writes, in order of first use. declared holds the names the enclosing function
// declares outside n: its receiver, parameters and named results.
func packageVarRefs(n ast.Node, ctx resolveCtx, declared map[string]bool) []string {
	if n == nil || len(ctx.moduleVars) == 0 {
		return nil
	}
	sc := scanRefScope(n, ctx, false)
	var out []string
	seen := make(map[string]bool)
	add := func(q string) {
		if !seen[q] {
			seen[q] = true
			out = append(out, q)
		}
	}
	ast.Inspect(n, func(node ast.Node) bool {
		switch e := node.(type) {
		case *ast.SelectorExpr:
			id, ok := e.X.(*ast.Ident)
			if !ok || sc.shadowed[id.Name] || declared[id.Name] {
				return true
			}
			if dir, ok := ctx.imports[id.Name]; ok {
				if q := dir + "." + e.Sel.Name; ctx.moduleVars[q] {
					add(q)
				}
			}
		case *ast.Ident:
			if sc.skip[e] || sc.defined[e.Name] || declared[e.Name] {
				return true
			}
			if q := ctx.pkgDir + "." + e.Name; ctx.moduleVars[q] {
				add(q)
			}
		}
		return true
	})
	return out
}

// signatureNames returns the names fn declares in its signature: receiver,
// parameters and named results.
func signatureNames(fn *ast.FuncDecl) map[string]bool {
	out := funcParamNames(fn)
	if fn.Type != nil && fn.Type.Results != nil {
		for _, f := range fn.Type.Results.List {
			for _, n := range f.Names {
				if n.Name != "_" {
					out[n.Name] = true
				}
			}
		}
	}
	return out
}

// collectPackageVars returns the names of the package-level variables files declare.
func collectPackageVars(files []*ast.File) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					if name.Name != "_" {
						out[name.Name] = true
					}
				}
			}
		}
	}
	return out
}

// dropUndeclaredVarRefs removes the references to package-level variables that got
// no symbol: an unexported variable whose initializer names nothing is not emitted,
// and an edge to it would make a node out of nothing.
func dropUndeclaredVarRefs(all []facts.Fact, vars map[string]bool) {
	declared := make(map[string]bool)
	for i := range all {
		if all[i].Kind == facts.KindSymbol && vars[all[i].Name] && all[i].PropString("symbol_kind") == facts.SymbolVariable {
			declared[all[i].Name] = true
		}
	}
	for i := range all {
		rels := all[i].Relations
		kept := rels[:0]
		for _, r := range rels {
			if r.Kind == facts.RelNames && vars[r.Target] && !declared[r.Target] {
				continue
			}
			kept = append(kept, r)
		}
		all[i].Relations = kept
	}
}
