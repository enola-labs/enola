package goextractor

import (
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strings"
)

// topicNames resolves a topic written as a name another file declares: a constant or a
// once-assigned variable of the same package, or of an imported package of the repository.
type topicNames struct {
	pkgs     map[string]*parsedPkg
	mods     goModules
	pkgNames map[string]string
	read     map[string]map[string]string
	written  map[string]map[string]bool
}

func newTopicNames(pkgs map[string]*parsedPkg, mods goModules, pkgNames map[string]string) *topicNames {
	return &topicNames{pkgs: pkgs, mods: mods, pkgNames: pkgNames, read: map[string]map[string]string{}, written: map[string]map[string]bool{}}
}

// envTopic marks a bound string that is what an environment variable falls back to. No
// string a source writes in a topic's place holds the byte.
const envTopic = "\x00env"

// A function that returns an environment variable or a literal is bound like a name:
// "getTopic()" to its literal, and "getEnv(,)" when the literal is its second parameter.
const (
	callNoArgs   = "()"
	callFallback = "(,)"
)

// inFile returns the strings a file of pkg that uses a Kafka client may name: the
// package's own, and the exported ones of the packages it imports, as `alias.Name`.
func (t *topicNames) inFile(pkg string, f *ast.File) map[string]string {
	if t == nil || !importsKafkaClient(f) {
		return map[string]string{}
	}
	out := maps.Clone(t.of(pkg))
	for alias, path := range buildFileImports(f, t.mods, t.pkgNames) {
		if t.pkgs[path] == nil || path == pkg {
			continue
		}
		for name, value := range t.of(path) {
			if ast.IsExported(name) && !t.writtenElsewhere(path)[name] {
				out[alias+"."+name] = value
			}
		}
	}
	return out
}

// writtenElsewhere are the variables of a package that another package writes or takes the
// address of.
func (t *topicNames) writtenElsewhere(pkg string) map[string]bool {
	if out, ok := t.written[pkg]; ok {
		return out
	}
	out := map[string]bool{}
	t.written[pkg] = out
	for _, pp := range t.pkgs {
		for rel, f := range pp.fileMap {
			if f == nil || isGoTestFile(rel) || !slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool { return strings.Trim(i.Path.Value, `"`) == pkg }) {
				continue
			}
			for alias, path := range buildFileImports(f, t.mods, t.pkgNames) {
				if path != pkg {
					continue
				}
				for _, name := range reassigned(f) {
					if of, name, ok := strings.Cut(name, "."); ok && of == alias {
						out[name] = true
					}
				}
			}
		}
	}
	return out
}

// of returns the strings a package declares.
func (t *topicNames) of(pkg string) map[string]string {
	if out, ok := t.read[pkg]; ok {
		return out
	}
	out := map[string]string{}
	t.read[pkg] = out
	pp := t.pkgs[pkg]
	if pp == nil {
		return out
	}
	var files []*ast.File
	for _, rel := range pp.relFiles {
		if f := pp.fileMap[rel]; f != nil && !isGoTestFile(rel) {
			files = append(files, f)
		}
	}
	for _, f := range files {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if form, value, ok := envFallback(fn); ok {
					out[fn.Name.Name+form] = value
				}
			}
		}
	}
	// Twice: a declaration may name one of a later file.
	for range 2 {
		for _, f := range files {
			maps.Copy(out, packageStrings(f, out))
		}
	}
	for _, f := range files {
		for _, name := range reassigned(f) {
			delete(out, name)
		}
	}
	return out
}

func packageStrings(f *ast.File, known map[string]string) map[string]string {
	out := maps.Clone(known)
	for _, decl := range f.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok {
			for _, spec := range gen.Specs {
				if values, ok := spec.(*ast.ValueSpec); ok {
					collectKafkaValueSpec(values, out)
				}
			}
		}
	}
	return out
}

// reassigned lists the names a file's functions write or take the address of, a flag's
// variable among them. One of another package is `alias.Name`.
func reassigned(f *ast.File) []string {
	var out []string
	note := func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.Ident:
			out = append(out, e.Name)
		case *ast.SelectorExpr:
			if of, ok := e.X.(*ast.Ident); ok {
				out = append(out, of.Name+"."+e.Sel.Name)
			}
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.AssignStmt:
				if node.Tok != token.DEFINE {
					for _, lhs := range node.Lhs {
						note(lhs)
					}
				}
			case *ast.UnaryExpr:
				if node.Op == token.AND {
					note(node.X)
				}
			}
			return true
		})
	}
	return out
}

// envFallback reads a function that returns an environment variable, or a literal when it
// is not set. Every return is one or the other, and only one literal is returned.
func envFallback(fn *ast.FuncDecl) (form, value string, ok bool) {
	if fn.Recv != nil || fn.Body == nil {
		return "", "", false
	}
	var params []string
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			params = append(params, name.Name)
		}
	}
	if len(params) != 0 && len(params) != 2 {
		return "", "", false
	}
	reads, other, returned, fallback := 0, false, false, map[string]bool{}
	fromEnv := map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if call, ok := node.Rhs[0].(*ast.CallExpr); ok && readsEnv(call) {
				if id, ok := node.Lhs[0].(*ast.Ident); ok {
					fromEnv[id.Name] = true
				}
			}
		case *ast.CallExpr:
			if readsEnv(node) {
				reads++
			}
		case *ast.ReturnStmt:
			if len(node.Results) != 1 {
				other = true
				return false
			}
			switch result := node.Results[0].(type) {
			case *ast.BasicLit:
				if text, ok := stringLitValue(result); ok {
					fallback[text] = true
				}
			case *ast.Ident:
				switch {
				case fromEnv[result.Name]:
					returned = true
				case len(params) == 2 && result.Name == params[1]:
					fallback[callFallback] = true
				default:
					other = true
				}
			case *ast.CallExpr:
				returned = returned || readsEnv(result)
				other = other || !readsEnv(result)
			default:
				other = true
			}
		}
		return true
	})
	if reads != 1 || other || !returned || len(fallback) != 1 {
		return "", "", false
	}
	for text := range fallback {
		value = text
	}
	switch {
	case len(params) == 2:
		return callFallback, callFallback, value == callFallback
	default:
		return callNoArgs, value + envTopic, plausibleKafkaTopic(value)
	}
}

func readsEnv(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "os"
}

// callTopic is the topic a call gives: the fallback of a function envFallback reads, or of
// `cmp.Or(os.Getenv("TOPIC"), "orders")`.
func callTopic(call *ast.CallExpr, bindings map[string]string) string {
	name := typeExprToString(call.Fun)
	if name == "" {
		return ""
	}
	switch len(call.Args) {
	case 0:
		return bindings[name+callNoArgs]
	case 2:
		text, ok := stringLitValue(call.Args[1])
		if !ok {
			return ""
		}
		first, isCall := call.Args[0].(*ast.CallExpr)
		if bindings[name+callFallback] != "" || name == "cmp.Or" && isCall && readsEnv(first) {
			return text + envTopic
		}
	}
	return ""
}

// shadow removes the names a function's parameters hide.
func shadow(bindings map[string]string, fn *ast.FuncDecl) {
	for _, list := range []*ast.FieldList{fn.Recv, fn.Type.Params, fn.Type.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				delete(bindings, name.Name)
				for known := range bindings {
					if strings.HasPrefix(known, name.Name+".") {
						delete(bindings, known)
					}
				}
			}
		}
	}
}

// kafkaFuncs calls visit for each function of a file, with the strings its body may name.
func kafkaFuncs(f *ast.File, pkgDir string, names map[string]string, visit func(fn *ast.FuncDecl, symbol string, bindings map[string]string)) {
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		bindings := maps.Clone(names)
		shadow(bindings, fn)
		collectKafkaStringBindings(fn.Body, bindings)
		symbol := pkgDir + "." + fn.Name.Name
		if recv := receiverType(fn); recv != "" {
			symbol = pkgDir + "." + recv + "." + fn.Name.Name
		}
		visit(fn, symbol, bindings)
	}
}

func receiverType(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	return typeExprToString(fn.Recv.List[0].Type)
}
