package pythonextractor

import (
	"bytes"
	"unicode"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A class registry is a dict literal whose values are all classes, picked from at
// runtime and called:
//
//	table = {Kind.a: AMigrator, Kind.b: BMigrator}
//	ctor = table.get(kind)          # or table[kind]
//	obj = ctor(**args)              # or table[kind](...), table.get(kind)(...)
//	obj.migrate()
//
// Which class runs is decided by the key, so the construction instantiates each
// class the dict holds and the method call reaches each class's method; a method a
// class inherits is found through its bases, as for any typed receiver. The binding
// is narrow on purpose: the dict is a literal assigned once, in the function or at
// module level, every value is a class (one value that is not, or a `**spread`,
// binds nothing), and every local in the chain is assigned once.

// pyRegClass is one class a registry holds: the target its name resolves to, and
// its bare name.
type pyRegClass struct {
	qual string
	bare string
}

// pyRegistryLocals are the locals of one function body that are a registry
// (dicts), hold a class picked from one (ctors), or an instance of one (insts).
type pyRegistryLocals struct {
	dicts map[string][]pyRegClass
	ctors map[string][]pyRegClass
	insts map[string][]pyRegClass
	// fdicts are the body's dict locals that may be dispatch tables of functions,
	// and fpicks the locals holding a function picked from one (dispatchtable.go).
	fdicts map[string]*pyDispatchDict
	fpicks map[string]pyDispatchPick
}

// collectModuleRegistries records the module-level `NAME = {...}` dict literals of a
// file, by name, for names the module assigns exactly once. Their values are
// resolved when a function reads them, once every import of the file is bound.
func collectModuleRegistries(root *sitter.Node, src []byte) map[string]*sitter.Node {
	var out map[string]*sitter.Node
	var assigned map[string]int
	for pass := 0; pass < 2; pass++ {
		for i := uint(0); i < uint(root.ChildCount()); i++ {
			stmt := root.Child(i)
			if kindOf(stmt) != "expression_statement" || stmt.NamedChildCount() != 1 {
				continue
			}
			asg := stmt.NamedChild(0)
			left := asg.ChildByFieldName("left")
			if kindOf(asg) != "assignment" || kindOf(left) != "identifier" {
				continue
			}
			if pass == 0 {
				if right := pyUnparen(asg.ChildByFieldName("right")); kindOf(right) == "dictionary" {
					if out == nil {
						out = map[string]*sitter.Node{}
					}
					out[pyText(left, src)] = right
				}
				continue
			}
			assigned[pyText(left, src)]++
		}
		if out == nil {
			return nil // no dict literal: the common file skips the count
		}
		if assigned == nil {
			assigned = make(map[string]int, len(out))
		}
	}
	for name := range out {
		if assigned[name] != 1 {
			delete(out, name)
		}
	}
	return out
}

// collectRegistryLocals reads a function body, in source order and without
// crossing into nested scopes, for the locals a class registry flows through.
func (w *pyWalker) collectRegistryLocals(body *sitter.Node) pyRegistryLocals {
	var r pyRegistryLocals
	if body == nil || !w.assignsDict(body) && !w.mentionsModuleRegistry(body) && !w.mentionsInstanceTable(body) {
		return r
	}
	assigned := map[string]int{}
	pyEachScopeAssignment(body, func(n *sitter.Node) {
		if left := n.ChildByFieldName("left"); kindOf(left) == "identifier" {
			assigned[pyText(left, w.src)]++
		}
	})
	pyEachScopeAssignment(body, func(n *sitter.Node) {
		left, right := n.ChildByFieldName("left"), pyUnparen(n.ChildByFieldName("right"))
		if kindOf(n) != "assignment" || kindOf(left) != "identifier" || right == nil {
			return
		}
		name := pyText(left, w.src)
		if assigned[name] != 1 {
			return
		}
		if kindOf(right) == "dictionary" {
			if classes := w.registryClasses(right); classes != nil {
				r.dicts = pyRegPut(r.dicts, name, classes)
			} else if d := w.dispatchDict(name, right, pyDispatchScope{}); d != nil {
				if r.fdicts == nil {
					r.fdicts = map[string]*pyDispatchDict{}
				}
				r.fdicts[name] = d
			}
			return
		}
		if classes := w.registryPick(right, r.dicts); classes != nil {
			r.ctors = pyRegPut(r.ctors, name, classes)
			return
		}
		if p, ok := w.dispatchPick(right, r.fdicts); ok {
			if r.fpicks == nil {
				r.fpicks = map[string]pyDispatchPick{}
			}
			r.fpicks[name] = p
			return
		}
		if classes := w.registryConstruct(right, r.dicts, r.ctors); classes != nil {
			r.insts = pyRegPut(r.insts, name, classes)
		}
	})
	return r
}

func pyRegPut(m map[string][]pyRegClass, name string, classes []pyRegClass) map[string][]pyRegClass {
	if m == nil {
		m = map[string][]pyRegClass{}
	}
	m[name] = classes
	return m
}

// pyEachScopeAssignment calls fn on every assignment of a body, in source order,
// without crossing into nested scopes.
func pyEachScopeAssignment(n *sitter.Node, fn func(*sitter.Node)) {
	switch kindOf(n) {
	case "function_definition", "class_definition", "decorated_definition", "lambda":
		return
	case "assignment", "augmented_assignment":
		fn(n)
	}
	for i := uint(0); i < uint(n.ChildCount()); i++ {
		pyEachScopeAssignment(n.Child(i), fn)
	}
}

// mentionsModuleRegistry says whether a body names one of the file's module-level
// dict literals, without allocating: most bodies do not, and skip the pass.
func (w *pyWalker) mentionsModuleRegistry(n *sitter.Node) bool {
	if len(w.moduleRegistries) == 0 {
		return false
	}
	if kindOf(n) == "identifier" {
		_, ok := w.moduleRegistries[string(w.src[n.StartByte():n.EndByte()])]
		return ok
	}
	for i := uint(0); i < uint(n.ChildCount()); i++ {
		if w.mentionsModuleRegistry(n.Child(i)) {
			return true
		}
	}
	return false
}

// assignsDict is pyHasDictAssignment behind a byte check: a dict literal needs a `{`.
func (w *pyWalker) assignsDict(body *sitter.Node) bool {
	return bytes.IndexByte(w.src[body.StartByte():body.EndByte()], '{') >= 0 && pyHasDictAssignment(body)
}

// pyHasDictAssignment says whether a body assigns a dict literal anywhere in its
// own scope, so a body with none skips the registry pass without allocating.
func pyHasDictAssignment(n *sitter.Node) bool {
	switch kindOf(n) {
	case "function_definition", "class_definition", "decorated_definition", "lambda":
		return false
	case "assignment":
		if kindOf(pyUnparen(n.ChildByFieldName("right"))) == "dictionary" {
			return true
		}
	}
	for i := uint(0); i < uint(n.ChildCount()); i++ {
		if pyHasDictAssignment(n.Child(i)) {
			return true
		}
	}
	return false
}

// registryNamed is the registry a name reads: a dict local of the body, or, when no
// local binds the name, a module-level one.
func (w *pyWalker) registryNamed(name string, local map[string][]pyRegClass) []pyRegClass {
	if classes, ok := local[name]; ok {
		return classes
	}
	if w.localBound[name] {
		return nil
	}
	if dict := w.moduleRegistries[name]; dict != nil {
		return w.registryClasses(dict)
	}
	return nil
}

// registryPick is the classes `R.get(k)` or `R[k]` may give, R a registry; nil for
// any other expression. A `.get` default must be None or a class of its own.
func (w *pyWalker) registryPick(n *sitter.Node, local map[string][]pyRegClass) []pyRegClass {
	switch kindOf(n) {
	case "subscript":
		value := n.ChildByFieldName("value")
		if kindOf(value) != "identifier" {
			return nil
		}
		return w.registryNamed(pyText(value, w.src), local)
	case "call":
		fn := n.ChildByFieldName("function")
		if kindOf(fn) != "attribute" {
			return nil
		}
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if kindOf(obj) != "identifier" || pyText(attr, w.src) != "get" {
			return nil
		}
		classes := w.registryNamed(pyText(obj, w.src), local)
		if classes == nil {
			return nil
		}
		args := n.ChildByFieldName("arguments")
		if args == nil || args.NamedChildCount() == 0 || args.NamedChildCount() > 2 {
			return nil
		}
		if args.NamedChildCount() == 2 {
			def := args.NamedChild(1)
			if kindOf(def) == "none" {
				return classes
			}
			c, ok := w.registryClass(def)
			if !ok {
				return nil
			}
			return append(classes[:len(classes):len(classes)], c)
		}
		return classes
	}
	return nil
}

// registryConstruct is the classes a construction `C(...)` may build, C a local
// holding a class picked from a registry, or a pick called in place
// (`R[k](...)`, `R.get(k)(...)`); nil for any other expression.
func (w *pyWalker) registryConstruct(n *sitter.Node, local, ctors map[string][]pyRegClass) []pyRegClass {
	if kindOf(n) != "call" {
		return nil
	}
	fn := n.ChildByFieldName("function")
	if kindOf(fn) == "identifier" {
		return ctors[pyText(fn, w.src)]
	}
	return w.registryPick(fn, local)
}

// registryClasses resolves the values of a dict literal, all of which must name a
// class; nil when one does not.
func (w *pyWalker) registryClasses(dict *sitter.Node) []pyRegClass {
	var out []pyRegClass
	for i := uint(0); i < uint(dict.NamedChildCount()); i++ {
		pair := dict.NamedChild(i)
		if kindOf(pair) == "comment" {
			continue
		}
		if kindOf(pair) != "pair" {
			return nil // a **spread, or a comprehension
		}
		c, ok := w.registryClass(pair.ChildByFieldName("value"))
		if !ok {
			return nil
		}
		out = append(out, c)
	}
	if len(out) < 2 {
		return nil // one value is a constant choice, not a registry
	}
	return out
}

// registryClass resolves a dict value written as a class name: an imported name,
// a class of this module, or `mod.Cls` through an imported module. Whether the name
// is a class is checked once every file is indexed (applyRegistryCall).
func (w *pyWalker) registryClass(v *sitter.Node) (pyRegClass, bool) {
	switch kindOf(v) {
	case "identifier":
		name := pyText(v, w.src)
		if !pyClassLikeName(name) || pyBuiltins[name] || w.localBound[name] {
			return pyRegClass{}, false
		}
		if t, ok := w.imported(name); ok {
			if t == "" {
				return pyRegClass{}, false
			}
			return pyRegClass{qual: t, bare: name}, true
		}
		if w.idx != nil && w.idx.moduleDefs[w.module][name] {
			return pyRegClass{qual: w.module + "." + name, bare: name}, true
		}
	case "attribute":
		text := pyText(v, w.src)
		bare := lastComponent(text)
		if !pyClassLikeName(bare) {
			return pyRegClass{}, false
		}
		if t := w.importedModulePath(text); t != "" {
			return pyRegClass{qual: t, bare: bare}, true
		}
	}
	return pyRegClass{}, false
}

// pyClassLikeName reads a name as a class's: capitalized and not all capitals, which
// is how a constant is written.
func pyClassLikeName(s string) bool {
	if !pyCapitalized(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsLower(r) {
			return true
		}
	}
	return false
}

// registryCallee is the classes a call's callee constructs: a local holding a
// picked class, or a pick called in place.
func (w *pyWalker) registryCallee(fn *sitter.Node) []pyRegClass {
	if kindOf(fn) == "identifier" {
		return w.regLocals.ctors[pyText(fn, w.src)]
	}
	return w.registryPick(fn, w.regLocals.dicts)
}

// registryReceiver is the classes a method call's receiver is an instance of: a
// local built from a registry, or a construction from one written in place.
func (w *pyWalker) registryReceiver(obj *sitter.Node) []pyRegClass {
	if kindOf(obj) == "identifier" {
		name := pyText(obj, w.src)
		if _, typed := w.localTypes[name]; typed {
			return nil
		}
		return w.regLocals.insts[name]
	}
	return w.registryConstruct(obj, w.regLocals.dicts, w.regLocals.ctors)
}

// emitRegistryCall binds a construction (method "") or a method call to every class
// of a registry, once the classes are confirmed.
func (w *pyWalker) emitRegistryCall(classes []pyRegClass, method string) {
	ownerIdx := w.currentOwnerIdx()
	if ownerIdx < 0 {
		return
	}
	call := pyImplCall{owner: ownerIdx, method: method, registry: classes}
	if w.deferImplementors {
		w.pendingImpl = append(w.pendingImpl, call)
		return
	}
	if w.idx != nil {
		applyRegistryCall(&w.out[ownerIdx], call, w.idx)
	}
}

// applyRegistryCall adds the edges of a registry binding when every class of the
// registry is a class of the repository: by its resolved name when it is one of
// the file's own, else by its bare name, which is as far as the merged index can
// tell before imports are resolved. A registry with one value that is no class
// binds nothing.
func applyRegistryCall(owner *facts.Fact, call pyImplCall, idx *pySymbolIndex) {
	if idx.bareClasses == nil {
		idx.bareClasses = make(map[string]bool, len(idx.classes))
		for qual := range idx.classes {
			idx.bareClasses[lastComponent(qual)] = true
		}
	}
	for _, c := range call.registry {
		if _, ok := idx.classes[c.qual]; !ok && !idx.bareClasses[c.bare] {
			return
		}
	}
	for _, c := range call.registry {
		if call.method == "" {
			owner.Relations = append(owner.Relations, facts.Relation{Kind: facts.RelInstantiates, Target: c.qual + pyConstructedMark + c.bare})
			continue
		}
		owner.Relations = append(owner.Relations, facts.Relation{Kind: facts.RelCalls, Target: c.qual + "." + call.method})
	}
}
