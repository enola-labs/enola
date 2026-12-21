package pythonextractor

import (
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a receiver holds when it is not a name the function types.
//
//	registry = Repo()                       # a module global, typed by collectGlobalTypes
//
//	def a():        return registry.get_one()          # in its own module
//	def b():        return base.registry.get_one()     # through the module
//	def c(h: Holder): return h.client.fetch()          # an attribute of a typed value
//	def d(h: Holder): return h.repo.get_one()          # a property of one
//	def e():        return Repo().get_one()            # a construction
//
// The types are declared, but in files this walk does not see: Holder's
// attributes are in its class, a global's type in its module. As for a call's
// result (factoryreturns.go), the walk writes down the path to the value and the
// type is read once every file is merged. A step through an attribute is marked
// with pyAttrMark: `app.base.Holder.client` + pyAttrMark + `.fetch` is the
// method fetch of whatever type Holder declares its client to be, and
// `app.base.registry` + pyAttrMark the type the module declares registry to be.
// A construction is a call (pyCallMark) of the class, whose result is an instance
// of it; a capitalized function is typed by its return annotation, not its name.
// A step whose type nothing declares drops the edge, which is what the walk
// recorded before.

// pyAttrMark follows the path of an attribute whose declared type a receiver is.
// No identifier or module path contains it.
const pyAttrMark = "\x01"

// pyMaxAttrSteps bounds how many attributes a receiver chain is followed through.
const pyMaxAttrSteps = 3

// receiverChainType returns, for the receiver of a method call that neither a
// local nor `self` types, the marked path of its value (see above), or "".
func (w *pyWalker) receiverChainType(n *sitter.Node) string {
	return w.chainType(n, 0)
}

func (w *pyWalker) chainType(n *sitter.Node, depth int) string {
	n = pyUnwrapValue(n)
	if n == nil {
		return ""
	}
	switch kindOf(n) {
	case "identifier":
		return w.moduleGlobalPath(pyText(n, w.src))
	case "call":
		if t := w.constructionType(n); t != "" {
			return t
		}
		return w.callResultType(n)
	case "attribute":
		if depth >= pyMaxAttrSteps {
			return ""
		}
		obj, attr := n.ChildByFieldName("object"), n.ChildByFieldName("attribute")
		if obj == nil || attr == nil {
			return ""
		}
		var base string
		if kindOf(obj) == "identifier" {
			name := pyText(obj, w.src)
			switch {
			case name == "self" || name == "cls":
				return "" // selfAttrType's, and a class attribute is not an instance's
			case w.localTypes[name] != "":
				base = w.localTypes[name]
			case w.localBound[name]:
				return ""
			case w.boundModuleName(name):
				// `base.registry`: a global of an imported module.
				base = w.importMap[name]
			default:
				if target, ok := w.imported(name); ok {
					// `holder.client`: an attribute of an imported global. An
					// imported class is no global, and reads as none.
					if target != "" {
						base = target + pyAttrMark
					}
					break
				}
				base = w.moduleGlobalPath(name)
			}
		} else {
			base = w.selfAttrType(obj)
			if base == "" {
				base = w.chainType(obj, depth+1)
			}
		}
		if base == "" {
			return ""
		}
		return base + "." + pyText(attr, w.src) + pyAttrMark
	}
	return ""
}

// moduleGlobalPath is the marked path of name as a global of this module: a name
// no local, import, def or class of the module binds otherwise. Whether the
// module declares its type is known once every file is read.
func (w *pyWalker) moduleGlobalPath(name string) string {
	if name == "self" || name == "cls" || w.localBound[name] || w.localTypes[name] != "" || w.moduleNames[name] || pyBuiltins[name] {
		return ""
	}
	if _, ok := w.imported(name); ok {
		return ""
	}
	return w.module + "." + name + pyAttrMark
}

// constructionType is the marked path of a construction used as a receiver,
// `Repo()` or `models.Repo()`: the capitalized name called, as an import or a
// definition of this module binds it. Whether it is a class is known once every
// file is read.
func (w *pyWalker) constructionType(call *sitter.Node) string {
	fn := call.ChildByFieldName("function")
	if fn == nil {
		return ""
	}
	switch kindOf(fn) {
	case "identifier":
		name := pyText(fn, w.src)
		if !pyCapitalized(name) || pyBuiltins[name] || w.localBound[name] {
			return ""
		}
		target, ok := w.imported(name)
		if !ok && w.idx != nil && w.idx.moduleDefs[w.module][name] {
			target = w.module + "." + name
		}
		if target == "" {
			return ""
		}
		return target + pyCallMark
	case "attribute":
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if obj == nil || attr == nil || kindOf(obj) != "identifier" || !pyCapitalized(pyText(attr, w.src)) {
			return ""
		}
		if name := pyText(obj, w.src); !w.localBound[name] && w.boundModuleName(name) {
			return w.importMap[name] + "." + pyText(attr, w.src) + pyCallMark
		}
	}
	return ""
}

// pyGlobalRebinds returns the module-level names bound other than by a
// top-level `name = …` statement: in a block, by a loop, a with, a tuple, an
// import, a def or class, and the names a function declares `global`.
func pyGlobalRebinds(root *sitter.Node, src []byte) map[string]bool {
	out := make(map[string]bool)
	for i := uint(0); i < root.NamedChildCount(); i++ {
		st := root.NamedChild(i)
		switch kindOf(st) {
		case "expression_statement":
			if a := st.NamedChild(0); a != nil && kindOf(a) == "assignment" {
				if left := a.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
					if right := a.ChildByFieldName("right"); right != nil {
						// `a = b = X()`: the inner names are bound too.
						walkLocalBoundNames(right, src, out)
					}
					continue
				}
			}
		case "import_statement", "import_from_statement", "future_import_statement":
			pyImportBoundNames(st, src, out)
			continue
		}
		walkLocalBoundNames(st, src, out)
		pyImportsIn(st, src, out)
	}
	pyGlobalDeclared(root, src, out)
	return out
}

// pyImportsIn adds the names the imports nested in n (in a try or an if) bind.
func pyImportsIn(n *sitter.Node, src []byte, out map[string]bool) {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		switch kindOf(c) {
		case "import_statement", "import_from_statement":
			pyImportBoundNames(c, src, out)
		case "function_definition", "class_definition", "decorated_definition", "lambda":
		default:
			pyImportsIn(c, src, out)
		}
	}
}

// pyImportBoundNames adds the names an import statement binds: the alias, the
// imported name, or the first segment of an imported module.
func pyImportBoundNames(st *sitter.Node, src []byte, out map[string]bool) {
	module := st.ChildByFieldName("module_name")
	for i := uint(0); i < st.NamedChildCount(); i++ {
		c := st.NamedChild(i)
		if module != nil && c.StartByte() == module.StartByte() {
			continue
		}
		switch kindOf(c) {
		case "aliased_import":
			if alias := c.ChildByFieldName("alias"); alias != nil {
				out[pyText(alias, src)] = true
			}
		case "dotted_name":
			name := pyText(c, src)
			if kindOf(st) == "import_statement" {
				name = firstSeg(name)
			} else {
				name = lastComponent(name)
			}
			out[name] = true
		}
	}
}

// pyGlobalDeclared adds the names a function under n declares `global` and
// binds: a `global` that only reads the name rebinds nothing.
func pyGlobalDeclared(n *sitter.Node, src []byte, out map[string]bool) {
	if kindOf(n) == "function_definition" {
		if body := n.ChildByFieldName("body"); body != nil {
			declared := make(map[string]bool)
			pyGlobalNames(body, src, declared)
			if len(declared) > 0 {
				bound := make(map[string]bool)
				walkLocalBoundNames(body, src, bound)
				for name := range declared {
					if bound[name] {
						out[name] = true
					}
				}
			}
		}
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		pyGlobalDeclared(n.NamedChild(i), src, out)
	}
}

// pyGlobalNames adds the names the `global` statements of one function body
// declare, not those of the functions nested in it.
func pyGlobalNames(n *sitter.Node, src []byte, out map[string]bool) {
	switch kindOf(n) {
	case "function_definition", "class_definition", "lambda":
		return
	case "global_statement":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c := n.NamedChild(i); kindOf(c) == "identifier" {
				out[pyText(c, src)] = true
			}
		}
		return
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		pyGlobalNames(n.NamedChild(i), src, out)
	}
}

// collectConstructorReturns maps the unannotated top-level functions of a file
// whose every return statement returns a construction of one capitalized name,
// `return AllRepositories(session)`, to that name as written. A factory is how a
// module hands out its service, and the name is its type once it is known to be a
// class (returnResolver.returnOf). A generator, a bare return, or a name the
// function binds itself returns no such type.
func collectConstructorReturns(root *sitter.Node, src []byte) map[string]string {
	out := make(map[string]string)
	for i := uint(0); i < root.NamedChildCount(); i++ {
		def := pyDefinition(root.NamedChild(i))
		if def == nil || kindOf(def) != "function_definition" || def.ChildByFieldName("return_type") != nil {
			continue
		}
		body := def.ChildByFieldName("body")
		if body == nil {
			continue
		}
		var ctor string
		ok, returns := true, 0
		var walk func(n *sitter.Node)
		walk = func(n *sitter.Node) {
			if n == nil || !ok {
				return
			}
			switch kindOf(n) {
			case "function_definition", "class_definition", "lambda":
				return
			case "yield":
				ok = false
				return
			case "return_statement":
				returns++
				name := pyConstructionName(n.NamedChild(0), src)
				if name == "" || (ctor != "" && name != ctor) {
					ok = false
					return
				}
				ctor = name
			}
			for j := uint(0); j < n.NamedChildCount(); j++ {
				walk(n.NamedChild(j))
			}
		}
		walk(body)
		if !ok || returns == 0 || ctor == "" {
			continue
		}
		bound := collectLocalBoundNames(def.ChildByFieldName("parameters"), body, src)
		if bound[firstSeg(ctor)] {
			continue
		}
		out[pyFuncName(def, src)] = ctor
	}
	return out
}

// pyConstructionName returns the name a construction calls, `Repo` in
// `Repo(…)` and `models.Repo` in `models.Repo(…)`, or "" for any other value.
func pyConstructionName(n *sitter.Node, src []byte) string {
	n = pyUnwrapValue(n)
	if n == nil || kindOf(n) != "call" {
		return ""
	}
	fn := n.ChildByFieldName("function")
	if fn == nil {
		return ""
	}
	switch kindOf(fn) {
	case "identifier":
		if name := pyText(fn, src); pyCapitalized(name) && !pyBuiltins[name] {
			return name
		}
	case "attribute":
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if obj != nil && attr != nil && kindOf(obj) == "identifier" && pyCapitalized(pyText(attr, src)) {
			return pyText(fn, src)
		}
	}
	return ""
}
