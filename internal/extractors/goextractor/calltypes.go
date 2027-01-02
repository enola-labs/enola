package goextractor

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"
)

// This file is the part of call resolution that needs to know what TYPE a value
// has. The extractor parses and does not type-check, so a type is known here only
// where the source states it: a parameter's declared type, a function's declared
// results, a type assertion, a composite literal. Everything else stays unknown, and
// a call on a value of unknown type is left as it was, unresolved or unrecorded. A
// missing edge beats a wrong one.

// callTypeTables are the module-wide tables call resolution reads besides field types.
type callTypeTables struct {
	returns map[string][]string // "pkgDir.Func" / "pkgDir.Type.Method" → declared result types
	aliases map[string]string   // "pkgDir.Alias" → the type it is an alias of
	// implementers maps an interface to the types asserted to implement it
	// (`var _ I = (*T)(nil)`), module-wide. See collectInterfaceAssertions.
	implementers map[string][]string
	// embeds maps a struct type to the types it embeds, whose methods it promotes.
	embeds map[string][]string
	// funcs holds "pkgDir.Func" for every top-level function in the module, so a
	// function handed to another package as a value (`mustInit(svg.Init)`) can be
	// told from a variable, constant or type of the same name. See funcvalues.go.
	funcs map[string]bool
	// methods holds "pkgDir.Type.Method" for every method declared in the module, named
	// as its symbol is, so a method handed somewhere as a value (`srv.Use(s.auth)`) can
	// be told from a field of the same name. See funcvalues.go.
	methods map[string]bool
	// vars holds "pkgDir.Var" for every package-level variable of the module, named as
	// its symbol is. See varrefs.go.
	vars map[string]bool
	// elems is what indexing a collection yields. See collectElemTypes.
	elems elemTypes
	// registries holds "pkgDir.Type.field" for the registry fields. See registry.go.
	registries map[string]bool
	// funcTypes holds "pkgDir.Type" for every named type of the module whose
	// underlying type is a function type (`type Source[K, V] func(...)`). A value of
	// one is a function value. See funcflow.go.
	funcTypes map[string]bool
	// readerIters holds "pkgDir.Type.Method" for every method returning an iterator
	// that moves its receiver on. See readeriter.go.
	readerIters map[string]bool
}

// elemTypes holds the element type of the collections the source declares, so an
// index expression (`t[i].root`, `byID[id]`) has a type. byType is keyed by a named
// collection type ("pkgDir.methodTrees" from `type methodTrees []methodTree`),
// byField by a struct field declared as a collection ("pkgDir.Engine.handlers").
// Only an element of a named type is recorded.
type elemTypes struct {
	byType  map[string]string
	byField map[string]string
}

// collectElemTypes records the element type of every slice, array and map a
// package declares as a named type or as a struct field. A map yields its value.
func collectElemTypes(files []*ast.File, pkgDir string, mods goModules, pkgNames, aliases map[string]string, into elemTypes) {
	for _, f := range files {
		ctx := resolveCtx{pkgDir: pkgDir, imports: buildFileImports(f, mods, pkgNames), aliases: aliases}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.TypeParams != nil {
					continue
				}
				if elem := collectionElem(ts.Type, ctx, nil); elem != "" {
					into.byType[pkgDir+"."+ts.Name.Name] = elem
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				for _, field := range st.Fields.List {
					elem := collectionElem(field.Type, ctx, nil)
					if elem == "" {
						continue
					}
					for _, name := range field.Names {
						into.byField[pkgDir+"."+ts.Name.Name+"."+name.Name] = elem
					}
				}
			}
		}
	}
}

// collectionElem is the named element type of a slice, array or map type
// expression, or "". A variadic parameter is a slice.
func collectionElem(expr ast.Expr, ctx resolveCtx, typeParams map[string]bool) string {
	switch t := expr.(type) {
	case *ast.ArrayType:
		return declaredType(t.Elt, ctx, typeParams)
	case *ast.MapType:
		return declaredType(t.Value, ctx, typeParams)
	case *ast.Ellipsis:
		return declaredType(t.Elt, ctx, typeParams)
	}
	return ""
}

// elemKey is the key resolveCtx.localTypes holds a local's element type under, beside
// the local's own type: "xs[]" for xs, which no identifier can be. Every parameter and
// variable of the body has one, "" when its elements have no one known type.
func elemKey(name string) string { return name + "[]" }

// collectionResult marks a declared result of an unnamed collection type: "[]app.Item"
// for a []Item, [4]Item or map[string]Item.
const collectionResult = "[]"

// splitResult splits a declared result into the type it names and, for an unnamed
// collection, the type of its elements. At most one is not "".
func splitResult(result string) (named, elem string) {
	if elem, ok := strings.CutPrefix(result, collectionResult); ok {
		return "", elem
	}
	return result, ""
}

// indexType is the type of x[i]: for a local, the element its declarations agree on, and
// for another value of an unnamed collection type, the element its literal or the
// function returning it states. Else see elemOf.
func indexType(x ast.Expr, ctx resolveCtx) string {
	elem := ""
	switch e := ast.Unparen(x).(type) {
	case *ast.StarExpr:
		return indexType(e.X, ctx)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return indexType(e.X, ctx)
		}
	case *ast.Ident:
		// "" is an answer too: elemOf would read the type one of several declarations gives.
		if declared, ok := ctx.localTypes[elemKey(e.Name)]; ok {
			return declared
		}
	case *ast.CompositeLit:
		elem = collectionElem(e.Type, ctx, ctx.typeParams)
	case *ast.CallExpr:
		if fn, ok := e.Fun.(*ast.Ident); ok && fn.Name == "make" && len(e.Args) > 0 {
			elem = collectionElem(e.Args[0], ctx, ctx.typeParams)
		} else if rt := callResultTypes(e, ctx); len(rt) == 1 {
			_, elem = splitResult(rt[0])
		}
	}
	if elem != "" {
		return elem
	}
	return elemOf(x, ctx)
}

// elemOf is the element type of the collection x: of x's declared collection type,
// or of the struct field x selects when that field is declared as a collection.
func elemOf(x ast.Expr, ctx resolveCtx) string {
	if sel, ok := x.(*ast.SelectorExpr); ok {
		if owner := exprType(sel.X, ctx); owner != "" {
			if elem, ok := ctx.elemTypes.byField[owner+"."+sel.Sel.Name]; ok {
				return elem
			}
		}
	}
	if owner := exprType(x, ctx); owner != "" {
		return ctx.elemTypes.byType[owner]
	}
	return ""
}

// collectAliases maps each alias a package declares (`type Store = facts.Store`) to
// the type it names. An alias is another name for a type, so a value declared under
// it has that type's methods, and those are declared, and named in the graph, under
// the type itself. A defined type (`type Store facts.Store`, no `=`) is a new type
// with none of them, and is not collected.
func collectAliases(files []*ast.File, pkgDir string, mods goModules, pkgNames map[string]string) map[string]string {
	m := make(map[string]string)
	// A name the package also declares as a type of its own is not followed. Files
	// are read without evaluating build constraints, so `type Signature =
	// object.Signature` under one tag and `type Signature struct{…}` with methods
	// under another are both here, and the methods are real: they are declared, and
	// named in the graph, under the package's own name.
	defined := make(map[string]bool)
	for _, f := range files {
		ctx := resolveCtx{pkgDir: pkgDir, imports: buildFileImports(f, mods, pkgNames)}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if !ts.Assign.IsValid() {
					defined[ts.Name.Name] = true
					continue
				}
				if ts.TypeParams != nil {
					continue
				}
				if target := declaredType(ts.Type, ctx, nil); target != "" && target != pkgDir+"."+ts.Name.Name {
					m[pkgDir+"."+ts.Name.Name] = target
				}
			}
		}
	}
	for name := range defined {
		delete(m, pkgDir+"."+name)
	}
	return m
}

// aliasTarget follows qualified through the alias table to the type it finally
// names. Aliases chain (`type A = B; type B = c.C`); the hop limit is only there so
// a cycle the compiler would reject cannot loop here.
func aliasTarget(qualified string, aliases map[string]string) string {
	for range 8 {
		next, ok := aliases[qualified]
		if !ok {
			break
		}
		qualified = next
	}
	return qualified
}

// declaredType returns the qualified name of the named type expr spells, as fact
// names carry it ("internal/auth.Service"), or "" when expr names none this
// extractor can stand behind: a predeclared type, a type parameter, or a composite
// type (slice, map, func, channel, anonymous struct or interface).
func declaredType(expr ast.Expr, ctx resolveCtx, typeParams map[string]bool) string {
	typeStr := typeExprToString(expr)
	if typeStr == "" {
		return ""
	}
	if id, bare := stripPointer(expr).(*ast.Ident); bare {
		// `error`, `string`, `any`: not symbols. And T in func F[T any](x T) is no type
		// at all outside the function.
		if typeParams[id.Name] || types.Universe.Lookup(id.Name) != nil {
			return ""
		}
	}
	return resolveTypeName(typeStr, ctx)
}

func stripPointer(expr ast.Expr) ast.Expr {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr: // Box[T]
			expr = e.X
		case *ast.IndexListExpr: // Pair[K, V]
			expr = e.X
		default:
			return expr
		}
	}
}

// typeParamNames collects the type parameters in scope of a function: its own and,
// for a method, the names its receiver binds (`func (b *Box[T]) Get() T`).
func typeParamNames(recv *ast.FieldList, ft *ast.FuncType) map[string]bool {
	var names map[string]bool
	add := func(name string) {
		if names == nil {
			names = make(map[string]bool)
		}
		names[name] = true
	}
	if ft != nil && ft.TypeParams != nil {
		for _, field := range ft.TypeParams.List {
			for _, n := range field.Names {
				add(n.Name)
			}
		}
	}
	if recv != nil && len(recv.List) > 0 {
		t := recv.List[0].Type
		if star, ok := t.(*ast.StarExpr); ok {
			t = star.X
		}
		var args []ast.Expr
		switch x := t.(type) {
		case *ast.IndexExpr:
			args = []ast.Expr{x.Index}
		case *ast.IndexListExpr:
			args = x.Indices
		}
		for _, a := range args {
			if id, ok := a.(*ast.Ident); ok {
				add(id.Name)
			}
		}
	}
	return names
}

// resultTypes returns one entry per result of ft, "" where the result has no
// nameable type. The count is exact, so a caller can tell `x := f()` from
// `x, err := f()`. An entry for an unnamed collection is read with splitResult.
func resultTypes(ft *ast.FuncType, ctx resolveCtx, typeParams map[string]bool) []string {
	if ft == nil || ft.Results == nil {
		return nil
	}
	var out []string
	for _, field := range ft.Results.List {
		t := declaredType(field.Type, ctx, typeParams)
		if elem := collectionElem(field.Type, ctx, typeParams); elem != "" {
			t = collectionResult + elem
		}
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		for range n {
			out = append(out, t)
		}
	}
	return out
}

// collectReturnTypes maps every function, method and interface method a package
// declares, by the name its fact carries, to its result types. Built for the whole
// module before any package is extracted, the way field types are, so a call into
// another package knows what it gets back.
func collectReturnTypes(files []*ast.File, pkgDir string, mods goModules, pkgNames map[string]string, aliases map[string]string) map[string][]string {
	m := make(map[string][]string)
	for _, f := range files {
		ctx := resolveCtx{pkgDir: pkgDir, imports: buildFileImports(f, mods, pkgNames), aliases: aliases}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				name := d.Name.Name
				if d.Recv != nil && len(d.Recv.List) > 0 {
					recv := typeExprToString(d.Recv.List[0].Type)
					if recv == "" {
						continue
					}
					name = recv + "." + name
				}
				if rt := resultTypes(d.Type, ctx, typeParamNames(d.Recv, d.Type)); len(rt) > 0 {
					m[pkgDir+"."+name] = rt
				}
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					iface, ok := ts.Type.(*ast.InterfaceType)
					if !ok || iface.Methods == nil {
						continue
					}
					var typeParams map[string]bool
					if ts.TypeParams != nil {
						typeParams = make(map[string]bool)
						for _, field := range ts.TypeParams.List {
							for _, n := range field.Names {
								typeParams[n.Name] = true
							}
						}
					}
					for _, method := range iface.Methods.List {
						ft, ok := method.Type.(*ast.FuncType)
						if !ok {
							continue // an embedded interface
						}
						for _, n := range method.Names {
							if rt := resultTypes(ft, ctx, typeParams); len(rt) > 0 {
								m[pkgDir+"."+ts.Name.Name+"."+n.Name] = rt
							}
						}
					}
				}
			}
		}
	}
	return m
}

// signatureTypes returns the declared types of a function's parameters and named
// results, by name. These are the surest types in a body: `func Analyze(r
// resolve.Resolver)` says outright what `r.NodeName(...)` is called on. Each name's
// element type is beside it under elemKey, "" when it is no collection of a named type.
func signatureTypes(ft *ast.FuncType, ctx resolveCtx, typeParams map[string]bool) map[string]string {
	if ft == nil {
		return nil
	}
	var out map[string]string
	for _, list := range []*ast.FieldList{ft.Params, ft.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			// "" for a variadic parameter, a slice of its element type and not a value of it.
			t := declaredType(field.Type, ctx, typeParams)
			elem := collectionElem(field.Type, ctx, typeParams)
			if elem == "" {
				elem = ctx.elemTypes.byType[t]
			}
			for _, n := range field.Names {
				if n.Name == "_" {
					continue
				}
				if out == nil {
					out = make(map[string]string)
				}
				out[elemKey(n.Name)] = elem
				if t != "" {
					out[n.Name] = t
				}
			}
		}
	}
	return out
}

// exprType returns the qualified type of an expression where the source states it,
// or "". It reads through the forms a call chain is built from: a call's declared
// result, a field, a type assertion, a literal.
func exprType(expr ast.Expr, ctx resolveCtx) string {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return exprType(e.X, ctx)
	case *ast.StarExpr:
		return exprType(e.X, ctx)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return exprType(e.X, ctx)
		}
	case *ast.CompositeLit:
		return compositeLitType(e, ctx)
	case *ast.TypeAssertExpr:
		if e.Type != nil { // nil in a type switch's x.(type)
			return declaredType(e.Type, ctx, nil)
		}
	case *ast.CallExpr:
		return callResultType(e, ctx)
	case *ast.IndexExpr:
		return indexType(e.X, ctx)
	case *ast.Ident:
		// Collected locals hold the receiver too, until the body declares its name again.
		if _, collected := ctx.localTypes[elemKey(e.Name)]; !collected && e.Name == ctx.recvVar && ctx.recvType != "" {
			return ctx.pkgDir + "." + ctx.recvType
		}
		return ctx.localTypes[e.Name]
	case *ast.SelectorExpr:
		// A field: the type of what it is selected from, then the field's own.
		if owner := exprType(e.X, ctx); owner != "" {
			if ft, ok := fieldType(owner, e.Sel.Name, ctx); ok {
				return ft
			}
		}
	}
	return ""
}

// promoteEmbeddedFields gives a struct the fields of the structs it embeds, as Go
// does: `c.helper.Work()` on a Concrete that embeds Base reads Base's helper. The
// nearest embedding wins and a struct's own field shadows any it would promote; at
// one depth, two embedded structs with a field of that name make it ambiguous, as
// the compiler says, and neither is promoted.
func promoteEmbeddedFields(fieldTypes map[string]string, embeds map[string][]string) {
	fields := make(map[string][]string) // type -> its own field names
	for k := range fieldTypes {
		if dot := strings.LastIndexByte(k, '.'); dot > 0 {
			fields[k[:dot]] = append(fields[k[:dot]], k[dot+1:])
		}
	}
	types := make([]string, 0, len(embeds))
	for t := range embeds {
		types = append(types, t)
	}
	sort.Strings(types)
	add := make(map[string]string)
	for _, t := range types {
		seen := map[string]bool{t: true}
		decided := map[string]bool{} // a field found at a shallower depth, promoted or ambiguous
		level := embeds[t]
		for depth := 0; len(level) > 0 && depth < 8; depth++ {
			found := map[string]string{}
			ambiguous := map[string]bool{}
			var next []string
			for _, e := range level {
				if seen[e] {
					continue
				}
				seen[e] = true
				for _, f := range fields[e] {
					if prev, ok := found[f]; ok && prev != fieldTypes[e+"."+f] {
						ambiguous[f] = true
					}
					found[f] = fieldTypes[e+"."+f]
				}
				next = append(next, embeds[e]...)
			}
			for f, ft := range found {
				k := t + "." + f
				if _, own := fieldTypes[k]; own || ambiguous[f] || decided[f] {
					decided[f] = true
					continue
				}
				decided[f] = true
				add[k] = ft
			}
			level = next
		}
	}
	for k, v := range add {
		fieldTypes[k] = v
	}
}

// fieldType is the qualified type of field name on owner. The field table keeps
// `Query string` or `Err error` qualified as the package's own "string" and
// "error"; a predeclared type has no methods of the package's, so it is not known.
func fieldType(owner, name string, ctx resolveCtx) (string, bool) {
	ft, ok := ctx.fieldTypes[owner+"."+name]
	if !ok || ft == funcFieldType {
		return "", false
	}
	if bare := ft[strings.LastIndexByte(ft, '.')+1:]; types.Universe.Lookup(bare) != nil {
		return "", false
	}
	return resolveTypeName(ft, ctx), true
}

// callTarget resolves the function a call expression calls to its fact name, or "".
// It is resolveChain for a callee that is a plain selector chain, and reads through
// a chain that passes over a call or an assertion: `s.resolver(store).NodeName(x)`
// is NodeName on whatever resolver is declared to return.
func callTarget(fun ast.Expr, ctx resolveCtx) string {
	// `r.byName[k].Resolve()`, `r.byName[k].field.Resolve()`: flattenSelector drops the
	// index, so the element's declared type is read first.
	if sel, ok := fun.(*ast.SelectorExpr); ok && selectsFromIndex(sel.X) {
		if owner := exprType(sel.X, ctx); owner != "" {
			return owner + "." + sel.Sel.Name
		}
	}
	if chain := flattenSelector(fun); chain != nil {
		return resolveChain(chain, rootIsLocal(fun, ctx), ctx)
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if owner := exprType(sel.X, ctx); owner != "" {
		return owner + "." + sel.Sel.Name
	}
	return ""
}

// selectsFromIndex reports whether x is an index expression or a field chain over one:
// `xs[i]`, `xs[i].in`.
func selectsFromIndex(x ast.Expr) bool {
	for {
		switch e := x.(type) {
		case *ast.IndexExpr:
			return true
		case *ast.SelectorExpr:
			x = e.X
		default:
			return false
		}
	}
}

// callResultTypes returns the declared result types of the function call calls, as
// resultTypes gives them, nil when that function is not one this module declares. They
// are empty, not nil, for a call of a parameter or variable, or of a method on one named
// like an import: it is no function of the package, whatever its name, and what it
// returns is not known.
func callResultTypes(call *ast.CallExpr, ctx resolveCtx) []string {
	callee := ast.Unparen(call.Fun)
	if sel, ok := callee.(*ast.SelectorExpr); ok {
		if x, ok := sel.X.(*ast.Ident); ok && ctx.imports[x.Name] != "" {
			callee = x
		}
	}
	if fn, ok := callee.(*ast.Ident); ok && rootIsLocal(fn, ctx) {
		return []string{}
	}
	target := callTarget(call.Fun, ctx)
	if target == "" {
		return nil
	}
	if rt, ok := ctx.returnTypes[target]; ok {
		return rt
	}
	if t := goFluentResult(target); t != "" {
		return []string{t}
	}
	return goLibraryResults[target]
}

// callResultType is the type of a call used as a single value. A declared result
// is exact. Where the callee is not declared in this module, the New<Type>
// convention is the one guess this extractor has always made.
func callResultType(call *ast.CallExpr, ctx resolveCtx) string {
	if rt := callResultTypes(call, ctx); rt != nil {
		if len(rt) == 1 {
			named, _ := splitResult(rt[0])
			return named
		}
		return ""
	}
	return constructorReturnType(call.Fun, ctx)
}
