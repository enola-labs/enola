package goextractor

import (
	"go/ast"
	"go/token"
)

// A function used as a VALUE is a reference to it, and until now the extractor saw
// none of them. analyzeBody walks a function body looking for CallExpr, so it records
// `readGoMod(rc, f)` and misses `"go.mod": readGoMod` — the dispatch-table entry that
// is the only thing keeping that parser reachable. Package-level initializers were
// worse off still: nothing walked them at all, so `var repoRoot = findRepoRoot()` was
// invisible even though it is a plain call.
//
// Both shapes read as dead code at HIGH confidence, the tier documented as the safest
// to delete. On this repository 23 of 27 first-party high-confidence findings were one
// of these two, every one of them false. It is the same failure as the predeclared-
// identifier shadowing in resolveChain: a missing edge does not merely lose a fact, it
// manufactures a confident wrong answer about the symbol on the other end.
//
// Resolution is deliberately narrow. A bare identifier must name one of THIS
// package's top-level functions. A selector `alias.Foo` counts only when `alias` is
// an import of the file that nothing in scope shadows, and `Foo` is a top-level
// function of the in-repository package that import names: `mustInit(svg.Init)` and
// a handler registered as `m.Post("/cancel", repo.CancelStopwatch)` are references to
// those functions, and without them an orphan check that matches functions by package
// path reports both as dead.
//
// A method value, `srv.AddReceivingMiddleware(s.restoreMiddleware)`, is resolved the
// way the call `s.restoreMiddleware(next)` would be, through the receiver's or the
// variable's known type, and counts only when that names a method the module declares:
// a field of the same name, a value of a type nobody declared, or a receiver whose
// type is not known stays unrecorded. Every middleware of this repository's MCP server
// read as dead code before. A variable, constant or type of the same name, and
// anything in a package outside the repository, stay unrecorded too. A missing edge
// beats a wrong one.

// funcValueRefs returns qualified names for this package's top-level functions that
// appear in n as a value rather than as the thing being called. Calls are already
// recorded by analyzeBody, so counting them here would double-count.
func funcValueRefs(n ast.Node, ctx resolveCtx) []string {
	return packageFuncRefs(n, ctx, true)
}

// packageLevelFuncRefs returns qualified names for this package's top-level functions
// referenced anywhere in n, called or not. It is used for package-level var and const
// initializers, which no body walk reaches, so here a call is a reference too.
func packageLevelFuncRefs(n ast.Node, ctx resolveCtx) []string {
	return packageFuncRefs(n, ctx, false)
}

func packageFuncRefs(n ast.Node, ctx resolveCtx, valueOnly bool) []string {
	if n == nil || (len(ctx.pkgFuncs) == 0 && len(ctx.moduleFuncs) == 0 && len(ctx.moduleMethods) == 0) {
		return nil
	}

	sc := scanRefScope(n, ctx, valueOnly)
	skip, shadowed, called := sc.skip, sc.shadowed, sc.called

	var out []string
	seen := make(map[string]bool)
	add := func(q string) {
		if !seen[q] {
			seen[q] = true
			out = append(out, q)
		}
	}
	ast.Inspect(n, func(node ast.Node) bool {
		if sel, ok := node.(*ast.SelectorExpr); ok {
			if valueOnly && called[sel] {
				return true
			}
			if q, ok := importedFuncRef(sel, ctx, shadowed); ok {
				add(q)
			} else if q, ok := methodValueRef(sel, ctx); ok {
				add(q)
			}
			return true
		}
		id, ok := node.(*ast.Ident)
		if !ok || skip[id] || shadowed[id.Name] || !ctx.pkgFuncs[id.Name] {
			return true
		}
		// Same qualification resolveChain gives a bare same-package call, so a value
		// reference and a call to one function land on the same node.
		add(ctx.pkgDir + "." + id.Name)
		return true
	})
	return out
}

// importedFuncRef resolves `alias.Foo` to the top-level function it names in another
// package of the repository, with the same qualification resolveChain gives a call to
// it (`dir.Foo`), so a value reference and a call land on one node. It refuses a
// shadowed alias (a local or parameter of that name holds some other value), an alias
// that is not an import of this file, and a name that is not a function of that
// package — a variable, constant, type or a package outside the repository.
func importedFuncRef(sel *ast.SelectorExpr, ctx resolveCtx, shadowed map[string]bool) (string, bool) {
	if ctx.moduleFuncs == nil {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || shadowed[id.Name] {
		return "", false
	}
	dir, ok := ctx.imports[id.Name]
	if !ok {
		return "", false
	}
	q := dir + "." + sel.Sel.Name
	return q, ctx.moduleFuncs[q]
}

// methodValueRef resolves `x.Method` used as a value to the method it names, with the
// qualification resolveChain gives the call `x.Method()`, so the value and a call land
// on one node. It answers only when that is a method the module declares.
func methodValueRef(sel *ast.SelectorExpr, ctx resolveCtx) (string, bool) {
	if ctx.moduleMethods == nil {
		return "", false
	}
	chain := flattenSelector(sel)
	if len(chain) < 2 {
		return "", false
	}
	q := resolveChain(chain, rootIsLocal(sel, ctx), ctx)
	return q, q != "" && ctx.moduleMethods[q]
}

// packageLevelRefs collects the function references in a file's package-level var and
// const initializers. Nothing else walks them: extractValueSpec emits a symbol for the
// exported ones and reads no expression, so a dispatch table's contents were unseen
// whether or not the table itself was exported.
func packageLevelRefs(f *ast.File, ctx resolveCtx) []string {
	var out []string
	seen := make(map[string]bool)
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, val := range vs.Values {
				for _, ref := range packageLevelFuncRefs(val, ctx) {
					if !seen[ref] {
						seen[ref] = true
						out = append(out, ref)
					}
				}
			}
		}
	}
	return out
}

// packageLevelInitRefs collects every function reference in a package's var and const
// initializers, across all of its files. Imports are per file, so each file gets its
// own resolveCtx.
func packageLevelInitRefs(pp *parsedPkg, pkgDir string, mods goModules, pkgNames map[string]string, pkgFuncs, moduleFuncs map[string]bool) []string {
	var out []string
	seen := make(map[string]bool)
	for _, relFile := range pp.relFiles {
		f, ok := pp.fileMap[relFile]
		if !ok {
			continue
		}
		ctx := resolveCtx{
			pkgDir:      pkgDir,
			mods:        mods,
			imports:     buildFileImports(f, mods, pkgNames),
			pkgFuncs:    pkgFuncs,
			moduleFuncs: moduleFuncs,
		}
		for _, ref := range packageLevelRefs(f, ctx) {
			if !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
	}
	return out
}

// refScope is what one walk of n learns before references in it are resolved.
type refScope struct {
	// Identifiers in a position where a name that matches a top-level declaration is
	// not a reference to it: a field key, a selector's member, an import alias, a
	// declared name, a label.
	skip map[*ast.Ident]bool
	// Names something in n assigns or declares, which may hold another value.
	shadowed map[string]bool
	// Names something in n declares: a parameter, a `:=`, a var, a range variable.
	// Unlike shadowed, a plain `x = ...` is not here: it writes the package's x.
	defined map[string]bool
	// Selectors that are the callee of a call, collected in value-only mode.
	called map[*ast.SelectorExpr]bool
}

func scanRefScope(n ast.Node, ctx resolveCtx, valueOnly bool) refScope {
	// Positions where an identifier that happens to match a function name is not a
	// reference to it, and names that something in n redeclares.
	skip := make(map[*ast.Ident]bool)
	shadowed := make(map[string]bool)
	defined := make(map[string]bool)
	// Selectors that are the callee of a call. A call is already an edge, so in
	// value-only mode it is not counted again.
	called := make(map[*ast.SelectorExpr]bool)

	note := func(id *ast.Ident) {
		if id != nil {
			skip[id] = true
			shadowed[id.Name] = true
		}
	}

	ast.Inspect(n, func(node ast.Node) bool {
		switch e := node.(type) {
		case *ast.CallExpr:
			// The callee itself, when only values are wanted. Arguments are still
			// walked: `rc.lock(relFile, "yarn.lock", yarnLock)` is the whole point.
			if valueOnly {
				switch fun := e.Fun.(type) {
				case *ast.Ident:
					skip[fun] = true
				case *ast.SelectorExpr:
					called[fun] = true
				}
			}
		case *ast.KeyValueExpr:
			// In a struct literal the key is a FIELD name — `Side: sourceSide` must
			// credit sourceSide and not a same-named function called Side. A map
			// literal keyed by a function value loses its edge to this rule, which is
			// the trade the package doc describes.
			if id, ok := e.Key.(*ast.Ident); ok {
				skip[id] = true
			}
		case *ast.SelectorExpr:
			// x.Foo is a field or method on some other value, never a bare reference
			// to this package's top-level Foo. The import alias in `pkg.Foo` is not a
			// reference to a same-named local function either.
			skip[e.Sel] = true
			if id, ok := e.X.(*ast.Ident); ok {
				if _, isImport := ctx.imports[id.Name]; isImport {
					skip[id] = true
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range e.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					note(id)
					if e.Tok == token.DEFINE {
						defined[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range e.Names {
				note(name)
				defined[name.Name] = true
			}
		case *ast.Field:
			for _, name := range e.Names {
				note(name)
				defined[name.Name] = true
			}
		case *ast.RangeStmt:
			if e.Tok == token.DEFINE {
				for _, x := range []ast.Expr{e.Key, e.Value} {
					if id, ok := x.(*ast.Ident); ok {
						defined[id.Name] = true
					}
				}
			}
		case *ast.FuncDecl:
			skip[e.Name] = true
		case *ast.LabeledStmt:
			skip[e.Label] = true
		}
		return true
	})

	return refScope{skip: skip, shadowed: shadowed, defined: defined, called: called}
}
