package pythonextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// What an imported factory returns.
//
//	from cognee.infrastructure.databases.graph import get_graph_engine
//
//	async def add_data_points(...):
//	    graph_engine = await get_graph_engine()     # -> GraphDBInterface
//	    await graph_engine.add_nodes(nodes)
//
// returntypes.go types a local by the return annotation of a function of the same
// file. A factory is nearly always imported, and its annotation is in a file this
// one's walk does not see, so `graph_engine.add_nodes` named nothing and a flow
// through the function ended at the factory.
//
// The walk cannot answer it, so it says what it knows: the local holds what
// `cognee.….get_graph_engine` returns, written as that path with pyCallMark after
// it. A call on the local is recorded as `<path>().add_nodes`. Once every file is
// merged, each file has contributed the return annotations of its functions and
// of its classes' methods (returns, keyed by the symbol), and resolveCallTargetsWith
// replaces the mark by the declared type, resolved from the factory's own file:
// `GraphDBInterface.add_nodes`, and the implementor calls a typed receiver gets.
// A mark that names no function with a declared type is dropped with its edge,
// which is what the walk recorded before.
//
// Chains read the same way: `make_client().session().get()` is
// `<make_client>().session().get`, each step typed by the previous one's return.

// pyCallMark follows the path of a call whose result a receiver is: `pkg.mod.f()`.
// No identifier or module path contains it.
const pyCallMark = "()"

// pyReturn is a declared return type and the directory of the file that declares
// it, which a relative or same-package name in it is resolved from.
type pyReturn struct {
	typ string
	dir string
	// constructed says typ is the capitalized name every return statement of an
	// unannotated function calls, which is its type only if it names a class.
	constructed bool
}

// isCallMarked reports whether a call target goes through a call's result, or
// through an attribute whose declared type is read once every file is merged
// (see receivertypes.go).
func isCallMarked(target string) bool {
	return strings.Contains(target, pyCallMark+".") || strings.Contains(target, pyAttrMark+".")
}

// collectReturnTypes maps the top-level functions of a module and the methods of
// its top-level classes to the types their return annotations name, keyed as
// their symbols are (`pkg/mod.f`, `pkg/mod.Cls.m`). importMap must be complete.
func collectReturnTypes(root *sitter.Node, src []byte, module, dir string, importMap map[string]string) map[string]pyReturn {
	out := make(map[string]pyReturn)
	for name, ann := range collectFuncReturnAnnotations(root, src) {
		if t := resolveTypeNamePy(ann, module, importMap); t != "" {
			out[module+"."+name] = pyReturn{typ: t, dir: dir}
		}
	}
	for name, ctor := range collectConstructorReturns(root, src) {
		if _, ok := out[module+"."+name]; ok {
			continue
		}
		if t := resolveTypeNamePy(ctor, module, importMap); t != "" {
			out[module+"."+name] = pyReturn{typ: t, dir: dir, constructed: true}
		}
	}
	for i := uint(0); i < root.NamedChildCount(); i++ {
		def := pyDefinition(root.NamedChild(i))
		if def == nil || kindOf(def) != "class_definition" {
			continue
		}
		nameNode := def.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		qual := module + "." + pyText(nameNode, src)
		for m, t := range collectMethodReturnTypes(def.ChildByFieldName("body"), src, importMap, module, qual) {
			out[qual+"."+m] = pyReturn{typ: t, dir: dir}
		}
	}
	return out
}

// returnResolver answers marked targets against the merged return types, and
// the declared types of class attributes and module globals.
type returnResolver struct {
	returns   map[string]pyReturn
	symbols   map[string]bool
	classes   map[string]bool
	fileIdx   suffixIndex
	topPkgs   map[string]bool
	reexports reexportIndex
	// fields maps a class symbol to its attributes' declared types
	// (facts.PropFieldTypes), resolved from the class's file.
	fields map[string]pyFields
	// globals is pySymbolIndex.globals.
	globals map[string]string
}

// pyFields is what a class declares its attributes hold, and the directory of its
// file.
type pyFields struct {
	types map[string]string
	dir   string
}

// symbol resolves a name written from a file in importerDir to a symbol of the
// repository, or "".
func (r *returnResolver) symbol(name, importerDir string) string {
	if !isDottedCallTarget(name) {
		if r.symbols[name] {
			return name
		}
		return ""
	}
	resolved, keep := resolveDottedTarget(name, r.fileIdx, r.topPkgs, importerDir, r.reexports, r.symbols)
	if !keep || !r.symbols[resolved] {
		return ""
	}
	return resolved
}

// returnOf is the declared type of what the named function or method returns, as
// a symbol, or "". A class called returns an instance of itself.
func (r *returnResolver) returnOf(fn, importerDir string) string {
	sym := r.symbol(fn, importerDir)
	if sym == "" {
		return ""
	}
	if r.classes[sym] {
		return sym
	}
	ret, ok := r.returns[sym]
	if !ok {
		return ""
	}
	typ := r.symbol(ret.typ, ret.dir)
	if ret.constructed && !r.classes[typ] {
		return "" // a capitalized function, not a class
	}
	return typ
}

// attrOf is the declared type of the named attribute, as a symbol, or "": an
// attribute of a class (`pkg.mod.Cls.attr`), by what the class declares it holds,
// or a global of a module (`pkg.mod.name`, `pkg/mod.name`), by what the module
// declares.
func (r *returnResolver) attrOf(path, importerDir string) string {
	dot := strings.LastIndexByte(path, '.')
	if dot <= 0 {
		return ""
	}
	holder, attr := path[:dot], path[dot+1:]
	if cls := r.symbol(holder, importerDir); cls != "" {
		if !r.classes[cls] {
			return ""
		}
		f, ok := r.fields[cls]
		if !ok || f.types[attr] == "" {
			return ""
		}
		return r.symbol(f.types[attr], f.dir)
	}
	if len(r.globals) == 0 {
		return ""
	}
	if !isDottedCallTarget(holder) {
		// A global of the caller's own module.
		if typ, ok := r.globals[path]; ok {
			return r.symbol(typ, fileDir(holder))
		}
		return ""
	}
	typed := methodOfGlobal(path+".x", r.globals, r.fileIdx, r.topPkgs, importerDir, r.reexports)
	if typed == "" {
		return ""
	}
	return r.symbol(typed[:len(typed)-len(".x")], importerDir)
}

// resolve rewrites a marked target to the method of the type the chain ends in,
// returning that type and the method, or ok=false. Each step is a call
// (pyCallMark), typed by what it returns, or an attribute (pyAttrMark), typed by
// what is declared to be held there.
func (r *returnResolver) resolve(target, importerDir string) (typ, method string, ok bool) {
	if r == nil {
		return "", "", false
	}
	rest := target
	for {
		ci := strings.Index(rest, pyCallMark+".")
		ai := strings.Index(rest, pyAttrMark+".")
		if ci < 0 && ai < 0 {
			break
		}
		attr := ci < 0 || (ai >= 0 && ai < ci)
		i, mark := ci, pyCallMark
		if attr {
			i, mark = ai, pyAttrMark
		}
		name := rest[:i]
		if typ != "" {
			name = typ + "." + name
		}
		if attr {
			typ = r.attrOf(name, importerDir)
		} else {
			typ = r.returnOf(name, importerDir)
		}
		if typ == "" {
			return "", "", false
		}
		rest = rest[i+len(mark)+1:]
	}
	if typ == "" || rest == "" || strings.Contains(rest, pyCallMark) || strings.Contains(rest, pyAttrMark) {
		return "", "", false
	}
	return typ, rest, true
}

// resolveMarkedRelations replaces the marked call targets of a fact by the
// method of the declared type, with the implementor calls a typed receiver gets,
// and drops the ones that name no declared type.
func resolveMarkedRelations(f *facts.Fact, r *returnResolver, idx *pySymbolIndex) {
	var marked bool
	for _, rel := range f.Relations {
		if isCallMarked(rel.Target) {
			marked = true
			break
		}
	}
	if !marked {
		return
	}
	importerDir := fileDir(f.File)
	out := f.Relations[:0]
	type implCall struct{ method, typ string }
	var impls []implCall
	for _, rel := range f.Relations {
		if !isCallMarked(rel.Target) {
			out = append(out, rel)
			continue
		}
		typ, method, ok := r.resolve(rel.Target, importerDir)
		if !ok {
			continue
		}
		rel.Target = typ + "." + method
		out = append(out, rel)
		if rel.Kind == facts.RelCalls {
			impls = append(impls, implCall{method, typ})
		}
	}
	f.Relations = out
	if idx == nil || idx.implMap == nil {
		return
	}
	for _, c := range impls {
		addImplementorCalls(f, c.method, c.typ, idx)
	}
}
