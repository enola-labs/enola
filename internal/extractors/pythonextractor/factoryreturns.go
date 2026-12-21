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
	// receiver: the method returns an instance of the class it is called on
	// (`-> Self`, `return cls(…)`), which typ names only when that is the class
	// that declares it.
	receiver bool
}

// isCallMarked reports whether a call target goes through a call's result.
func isCallMarked(target string) bool {
	return strings.Contains(target, pyCallMark+".")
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
		types, receiver := collectMethodReturns(def.ChildByFieldName("body"), src, importMap, module, qual)
		for m, t := range types {
			out[qual+"."+m] = pyReturn{typ: t, dir: dir, receiver: receiver[m]}
		}
	}
	return out
}

// returnResolver answers marked targets against the merged return types.
type returnResolver struct {
	returns   map[string]pyReturn
	symbols   map[string]bool
	fileIdx   suffixIndex
	topPkgs   map[string]bool
	reexports reexportIndex
	// bases maps each class of the repository to the classes it derives from that
	// are, in the order written (see pyClassBases).
	bases map[string][]string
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
// a symbol, or "". A method the class inherits is its nearest base's, and one that
// returns an instance of the class it is called on (`-> Self`) returns the class
// fn names: `Repo.from_session` is a Repo, though Base declares it.
func (r *returnResolver) returnOf(fn, importerDir string) string {
	sym := r.symbol(fn, importerDir)
	cls := ""
	if sym != "" {
		if dot := strings.LastIndexByte(sym, '.'); dot > 0 {
			cls = sym[:dot]
		}
	} else {
		dot := strings.LastIndexByte(fn, '.')
		if dot <= 0 {
			return ""
		}
		cls = r.symbol(fn[:dot], importerDir)
		if sym = r.inherited(cls, fn[dot+1:]); sym == "" {
			return ""
		}
	}
	ret, ok := r.returns[sym]
	if !ok {
		return ""
	}
	if ret.receiver {
		if _, isClass := r.bases[cls]; isClass {
			return cls
		}
		return ""
	}
	return r.symbol(ret.typ, ret.dir)
}

// inherited is the method a class inherits under the given name, as a symbol, or
// "": the first definition found walking its bases depth first, left to right.
func (r *returnResolver) inherited(cls, method string) string {
	if _, isClass := r.bases[cls]; !isClass {
		return ""
	}
	seen := map[string]bool{cls: true}
	var walk func(c string) string
	walk = func(c string) string {
		for _, b := range r.bases[c] {
			if seen[b] {
				continue
			}
			seen[b] = true
			if r.symbols[b+"."+method] {
				return b + "." + method
			}
			if m := walk(b); m != "" {
				return m
			}
		}
		return ""
	}
	return walk(cls)
}

// pyClassBases maps each class of the repository to the bases it names that are
// classes of the repository. The bases are read as the source writes them, before
// resolveImplementsTargets rewrites them: a dotted path, a name the file imports,
// or a class of the same module.
func pyClassBases(allFacts []facts.Fact, symbols map[string]bool, fileIdx suffixIndex, topPkgs map[string]bool, reexports reexportIndex) map[string][]string {
	imported := make(map[string]map[string]string) // file → local name → imported path
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency || f.PropAny("from") != true {
			continue
		}
		var module string
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelImports {
				module = rel.Target
				break
			}
		}
		if module == "" {
			continue
		}
		if imported[f.File] == nil {
			imported[f.File] = make(map[string]string)
		}
		for local, name := range stringMapProp(f.Props, "bindings") {
			target := module + "." + name
			if prev, ok := imported[f.File][local]; ok && prev != target {
				target = ""
			}
			imported[f.File][local] = target
		}
	}
	out := make(map[string][]string)
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolClass {
			continue
		}
		dir := fileDir(f.File)
		module := strings.TrimSuffix(f.File, ".py")
		var bases []string
		for _, rel := range f.Relations {
			if rel.Kind != facts.RelImplements {
				continue
			}
			base := ""
			switch t := rel.Target; {
			case symbols[t]:
				base = t
			case imported[f.File][t] != "":
				base = reexports.follow(imported[f.File][t], symbols)
				if !symbols[base] {
					if resolved, keep := resolveDottedTarget(imported[f.File][t], fileIdx, topPkgs, dir, reexports, symbols); keep {
						base = resolved
					}
				}
			case strings.ContainsRune(t, '.'):
				if resolved, keep := resolveDottedTarget(t, fileIdx, topPkgs, dir, reexports, symbols); keep {
					base = resolved
				}
			default:
				base = module + "." + t
			}
			if symbols[base] {
				bases = append(bases, base)
			}
		}
		out[f.Name] = bases
	}
	return out
}

// resolve rewrites a marked target to the method of the type the chain ends in,
// returning that type and the method, or ok=false.
func (r *returnResolver) resolve(target, importerDir string) (typ, method string, ok bool) {
	if r == nil {
		return "", "", false
	}
	parts := strings.Split(target, pyCallMark+".")
	last := parts[len(parts)-1]
	if last == "" || strings.Contains(last, pyCallMark) {
		return "", "", false
	}
	typ = r.returnOf(parts[0], importerDir)
	for _, step := range parts[1 : len(parts)-1] {
		if typ == "" {
			return "", "", false
		}
		typ = r.returnOf(typ+"."+step, importerDir)
	}
	if typ == "" {
		return "", "", false
	}
	return typ, last, true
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
