package pythonextractor

import (
	"maps"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a class holds in `self`.
//
//	class Transfer(BaseOperator):
//	    client: S3Client                          # declared on the class
//
//	    def __init__(self, hook: S3Hook):
//	        self.hook = hook                      # a typed parameter, kept
//	        self.store = GCSHook()                # constructed
//	        self.log: Logger = get_logger()       # annotated
//
//	    @cached_property
//	    def dest(self) -> GCSHook: ...            # a property, by its return type
//
// A call was resolved on a local or a parameter whose type is written and never
// on `self.x`, so `self.hook.load_file(…)` named nothing: the method it reaches
// had one caller fewer than it has, and the I/O behind a hook stopped at the
// operator that holds it. Python keeps its collaborators in attributes, so this
// was most of what a class calls.
//
// Only statements are read, never values: an attribute's type is the annotation
// on it, the constructor it is assigned from, the annotation of the parameter it
// is assigned from, or the return annotation of the property of that name. A
// fallback, `p or Ctor()` or `p if p is not None else Ctor()`, gives the type of
// whichever operand declares one: the parameter's annotation or the constructor;
// `None` and an unannotated parameter give nothing, and the condition of the
// conditional form is not read. An
// attribute assigned anything else has no declared type and is not resolved, and
// one assigned two different types keeps neither.

// collectSelfAttrTypes maps the attributes of a class to their declared types.
// methodImports gives the names a method's own imports bind, which the method's
// assignments resolve through before the file's.
func collectSelfAttrTypes(body *sitter.Node, src []byte, importMap map[string]string, module string, methodImports func(*sitter.Node) map[string]string) map[string]string {
	out := make(map[string]string)
	if body == nil {
		return out
	}
	conflict := make(map[string]bool)
	set := func(name, typ string) {
		if name == "" || typ == "" || conflict[name] {
			return
		}
		if prev, ok := out[name]; ok && prev != typ {
			conflict[name] = true
			delete(out, name)
			return
		}
		out[name] = typ
	}
	resolve := func(n *sitter.Node) string {
		if n == nil {
			return ""
		}
		return resolveTypeNamePy(pyText(n, src), module, importMap)
	}

	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		var decorators []string
		if kindOf(member) == "decorated_definition" {
			for j := uint(0); j < member.NamedChildCount(); j++ {
				if d := member.NamedChild(j); kindOf(d) == "decorator" {
					decorators = append(decorators, pyText(d, src))
				}
			}
			member = member.ChildByFieldName("definition")
			if member == nil {
				continue
			}
		}
		switch kindOf(member) {
		case "expression_statement":
			// `client: S3Client` in the class body.
			if st := member.NamedChild(0); st != nil && kindOf(st) == "assignment" {
				left, typ := st.ChildByFieldName("left"), st.ChildByFieldName("type")
				if left != nil && kindOf(left) == "identifier" && typ != nil {
					set(pyText(left, src), resolve(typ))
				}
			}
		case "function_definition":
			name := pyFuncName(member, src)
			if isPropertyDecorated(decorators) {
				set(name, resolve(member.ChildByFieldName("return_type")))
				continue
			}
			names := importMap
			if methodImports != nil {
				if local := methodImports(member.ChildByFieldName("body")); len(local) > 0 {
					names = maps.Clone(importMap)
					if names == nil {
						names = make(map[string]string, len(local))
					}
					maps.Copy(names, local)
				}
			}
			params := collectParamTypes(member.ChildByFieldName("parameters"), src, names, module)
			collectSelfAssignments(member.ChildByFieldName("body"), src, names, module, params, set)
		}
	}
	return out
}

// bodyImportNames is what the imports written in a function body bind, read
// without registering them: `from io import StringIO` in `__init__` makes
// `StringIO()` the standard library's class, not one of the file's. The body is
// walked later and registers them for its own calls; reading them here first
// must leave the walker as it was (no facts, no recorded body imports). Nested
// functions and classes are other scopes. An import in an except arm is the
// fallback of a dual import and does not replace the binding of the try arm.
func (w *pyWalker) bodyImportNames(body *sitter.Node) map[string]string {
	var out map[string]string
	bind := func(local, target string, fallback bool) {
		if local == "" || local == "*" {
			return
		}
		if out == nil {
			out = make(map[string]string)
		}
		if _, ok := out[local]; ok && fallback {
			return
		}
		out[local] = target
	}
	var walk func(n *sitter.Node, fallback bool)
	walk = func(n *sitter.Node, fallback bool) {
		if n == nil {
			return
		}
		switch kindOf(n) {
		case "function_definition", "class_definition", "decorated_definition", "lambda":
			return
		case "except_clause":
			fallback = true
		case "import_statement":
			// `import a as b` binds b to a, and `import a` binds a. A dotted
			// `import a.b` names no constructor a call can be read through here.
			for i := uint(0); i < n.NamedChildCount(); i++ {
				c := n.NamedChild(i)
				switch kindOf(c) {
				case "aliased_import":
					if name, alias := c.ChildByFieldName("name"), c.ChildByFieldName("alias"); name != nil && alias != nil {
						bind(pyText(alias, w.src), pyText(name, w.src), fallback)
					}
				case "dotted_name":
					if name := pyText(c, w.src); !strings.Contains(name, ".") {
						bind(name, name, fallback)
					}
				}
			}
			return
		case "import_from_statement":
			moduleNode := n.ChildByFieldName("module_name")
			if moduleNode == nil {
				return
			}
			moduleName := pyText(moduleNode, w.src)
			relative := strings.HasPrefix(moduleName, ".")
			for i := uint(0); i < n.NamedChildCount(); i++ {
				c := n.NamedChild(i)
				if c.StartByte() == moduleNode.StartByte() {
					continue
				}
				var local, imported string
				switch kindOf(c) {
				case "aliased_import":
					name := c.ChildByFieldName("name")
					if name == nil {
						continue
					}
					imported, local = pyText(name, w.src), pyText(name, w.src)
					if alias := c.ChildByFieldName("alias"); alias != nil {
						local = pyText(alias, w.src)
					}
				case "dotted_name", "identifier":
					imported, local = pyText(c, w.src), pyText(c, w.src)
				default:
					continue
				}
				if relative {
					bind(local, w.relativeImportTarget(moduleName, imported), fallback)
				} else {
					bind(local, moduleName+"."+imported, fallback)
				}
			}
			return
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i), fallback)
		}
	}
	walk(body, false)
	return out
}

func isPropertyDecorated(decorators []string) bool {
	for _, d := range decorators {
		d = strings.TrimPrefix(strings.TrimSpace(d), "@")
		if i := strings.IndexByte(d, '('); i >= 0 {
			d = d[:i]
		}
		switch lastComponent(d) {
		case "property", "cached_property":
			return true
		}
	}
	return false
}

// collectSelfAssignments reads the `self.x = …` statements of a method body.
func collectSelfAssignments(node *sitter.Node, src []byte, importMap map[string]string, module string, params map[string]string, set func(name, typ string)) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "function_definition", "class_definition", "lambda":
		return // another scope
	case "assignment":
		left := node.ChildByFieldName("left")
		name := selfAttrName(left, src)
		if name == "" {
			return
		}
		if typ := node.ChildByFieldName("type"); typ != nil {
			set(name, resolveTypeNamePy(pyText(typ, src), module, importMap))
			return
		}
		// Black wraps a long value in parentheses; they change nothing.
		right := pyUnparen(node.ChildByFieldName("right"))
		if right == nil {
			return
		}
		// `self.query = query or sql.Query(model)`: a fallback to a constructor
		// when the parameter is not passed.
		if kindOf(right) == "boolean_operator" && pyText(right.ChildByFieldName("operator"), src) == "or" {
			if l := pyUnparen(right.ChildByFieldName("left")); l != nil && kindOf(l) == "identifier" {
				if t := params[pyText(l, src)]; t != "" {
					set(name, t)
					return
				}
				right = pyUnparen(right.ChildByFieldName("right"))
			}
		}
		switch kindOf(right) {
		case "identifier":
			set(name, params[pyText(right, src)])
		case "call":
			set(name, pyConstructedType(right, src, importMap, module))
		case "conditional_expression":
			// `self.c = c if c is not None else Default()`: the same fallback
			// as `or`, which keeps a falsy injected object. Each branch is read
			// as a whole right-hand side; two different types keep neither.
			if types, ok := pyConditionalBranchTypes(right, src, importMap, module, params); ok {
				for _, t := range types {
					set(name, t)
				}
			}
		}
		return
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		collectSelfAssignments(node.NamedChild(i), src, importMap, module, params, set)
	}
}

// pyConditionalBranchTypes reads the two branches of `a if cond else b`, never
// the condition. A branch that is a parameter gives its annotation, a constructor
// call the type it builds, and `None`, an unannotated name or another call give
// nothing. Any other branch, an attribute or a subscript, could hold anything,
// so the expression gives no type at all (ok false).
func pyConditionalBranchTypes(cond *sitter.Node, src []byte, importMap map[string]string, module string, params map[string]string) ([]string, bool) {
	// The grammar names no fields: the branches are the expressions before
	// `if` and after `else`, read by those keywords so a comment cannot shift them.
	var branches []*sitter.Node
	seen := ""
	for i := uint(0); i < cond.ChildCount(); i++ {
		c := cond.Child(i)
		if c == nil {
			continue
		}
		if !c.IsNamed() {
			seen = kindOf(c)
			continue
		}
		if kindOf(c) == "comment" {
			continue
		}
		if seen == "" || seen == "else" {
			branches = append(branches, c)
		}
	}
	if len(branches) != 2 {
		return nil, false
	}
	var types []string
	for _, b := range branches {
		b = pyUnparen(b)
		switch kindOf(b) {
		case "none":
		case "identifier":
			types = append(types, params[pyText(b, src)])
		case "call":
			types = append(types, pyConstructedType(b, src, importMap, module))
		default:
			return nil, false
		}
	}
	return types, true
}

// pyConstructedType is the type a constructor call builds, `Store()` or
// `sql.Query()`, written with a capitalized name; "" for any other call.
func pyConstructedType(call *sitter.Node, src []byte, importMap map[string]string, module string) string {
	fn := call.ChildByFieldName("function")
	if fn == nil {
		return ""
	}
	switch kindOf(fn) {
	case "identifier":
		if ctor := pyText(fn, src); pyCapitalized(ctor) && !pyBuiltins[ctor] {
			return resolveTypeNamePy(ctor, module, importMap)
		}
	case "attribute":
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if obj != nil && attr != nil && kindOf(obj) == "identifier" && pyCapitalized(pyText(attr, src)) {
			return resolveTypeNamePy(pyText(fn, src), module, importMap)
		}
	}
	return ""
}

// pyUnparen strips the parentheses around an expression: `(c or Ctor())` is read as
// `c or Ctor()`. Only parentheses: `await Ctor()` is not a constructed instance.
func pyUnparen(n *sitter.Node) *sitter.Node {
	for n != nil && kindOf(n) == "parenthesized_expression" {
		var inner *sitter.Node
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c := n.NamedChild(i); kindOf(c) != "comment" {
				inner = c
				break
			}
		}
		n = inner
	}
	return n
}

// selfAttrName returns x for the expression `self.x`, and "" for anything else.
func selfAttrName(n *sitter.Node, src []byte) string {
	if n == nil || kindOf(n) != "attribute" {
		return ""
	}
	obj, attr := n.ChildByFieldName("object"), n.ChildByFieldName("attribute")
	if obj == nil || attr == nil || kindOf(obj) != "identifier" || pyText(obj, src) != "self" {
		return ""
	}
	return pyText(attr, src)
}

// selfAttrType returns the declared type of `self.x` in the innermost class.
func (w *pyWalker) selfAttrType(objNode *sitter.Node) string {
	if len(w.attrTypes) == 0 {
		return ""
	}
	if name := selfAttrName(objNode, w.src); name != "" {
		return w.attrTypes[len(w.attrTypes)-1][name]
	}
	return ""
}
