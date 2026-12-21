package pythonextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a call returns, where the source says so.
//
//	class GCSHook(GoogleBaseHook):
//	    def get_conn(self) -> storage.Client: ...
//
//	    def delete(self, bucket_name, object_name):
//	        client = self.get_conn()               # a storage.Client
//	        client.bucket(bucket_name)             # storage.Client.bucket
//	        self.get_conn().delete_blob(…)         # storage.Client.delete_blob
//
// A hook reaches its client through an accessor, and the accessor is where the
// client's type is written. Calls on its result named nothing, so the method
// that makes the request carried no I/O, and neither did anything that calls it.
//
// Only declarations are read. The accessor is a method of the same class or a
// function of the same file, and its type is its return annotation. A method the
// class inherits is not followed, and an unannotated one says nothing. A local
// takes a type only when every binding of that name in the function gives it the
// same one.

// pyValueType reduces a return annotation to the name of the type a returned
// value has, or "" when the annotation does not name one: `S3Client | None` and
// `Optional[S3Client]` are an S3Client, `Queue[Job]` is a Queue, and `list[Job]`,
// `Awaitable[Job]` and `A | B` are none.
func pyValueType(ann string) string {
	ann = strings.TrimSpace(ann)
	ann = strings.Trim(ann, `"'`)
	if ann == "" {
		return ""
	}
	if i := strings.IndexByte(ann, '['); i >= 0 {
		if !strings.HasSuffix(ann, "]") {
			return ""
		}
		base, inner := strings.TrimSpace(ann[:i]), ann[i+1:len(ann)-1]
		if lastComponent(base) == "Optional" {
			return pyValueType(inner)
		}
		if pyBuiltinTypes[lastComponent(base)] {
			return ""
		}
		return base
	}
	if strings.Contains(ann, "|") {
		var only string
		for _, part := range strings.Split(ann, "|") {
			part = strings.TrimSpace(part)
			if part == "None" || part == "" {
				continue
			}
			if only != "" {
				return ""
			}
			only = part
		}
		return pyValueType(only)
	}
	if pyBuiltinTypes[ann] {
		return ""
	}
	return ann
}

// pyReturnAnnotation returns the text of a function's return annotation.
func pyReturnAnnotation(fn *sitter.Node, src []byte) string {
	ret := fn.ChildByFieldName("return_type")
	if ret == nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(pyText(ret, src)), "->"))
}

// pyDefinition unwraps a decorated definition.
func pyDefinition(n *sitter.Node) *sitter.Node {
	if n != nil && kindOf(n) == "decorated_definition" {
		return n.ChildByFieldName("definition")
	}
	return n
}

// collectMethodReturnTypes maps the methods a class body defines to the types
// their return annotations name. A method that returns an instance of the class
// it is called on (see collectMethodReturns) maps to self, the class's name.
func collectMethodReturnTypes(body *sitter.Node, src []byte, importMap map[string]string, module, self string) map[string]string {
	out, _ := collectMethodReturns(body, src, importMap, module, self)
	return out
}

// collectMethodReturns is collectMethodReturnTypes, and also the set of methods
// that return an instance of the class they are called on rather than of the
// class that declares them: annotated `-> Self`, or unannotated and returning
// `self`, `cls(…)` or the like (see selfReturning).
//
//	class RepositoryBase:
//	    @classmethod
//	    def from_session(cls, session) -> Self: ...
//
//	repo = AccountRepository.from_session(session)   # an AccountRepository
//
// Within the class body they map to self; a caller of the method through a
// subclass reads the subclass (returnResolver.returnOf).
func collectMethodReturns(body *sitter.Node, src []byte, importMap map[string]string, module, self string) (map[string]string, map[string]bool) {
	out := make(map[string]string)
	receiver := make(map[string]bool)
	if body == nil {
		return out, receiver
	}
	unannotated := make(map[string]*sitter.Node)
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := pyDefinition(body.NamedChild(i))
		if member == nil || kindOf(member) != "function_definition" {
			continue
		}
		ann := pyReturnAnnotation(member, src)
		if t := pyValueType(ann); t != "" {
			if pySelfType(t) {
				if self != "" {
					out[pyFuncName(member, src)] = self
					receiver[pyFuncName(member, src)] = true
				}
				continue
			}
			if resolved := resolveTypeNamePy(t, module, importMap); resolved != "" {
				out[pyFuncName(member, src)] = resolved
			}
			continue
		}
		if ann == "" {
			unannotated[pyFuncName(member, src)] = member
		}
	}
	if self != "" {
		for name := range selfReturning(unannotated, out, self, src) {
			out[name] = self
			receiver[name] = true
		}
	}
	return out, receiver
}

// pySelfType reports whether a return type, as pyValueType reduced it, is
// typing's Self: `Self`, `typing.Self` or `typing_extensions.Self`.
func pySelfType(t string) bool {
	switch t {
	case "Self", "typing.Self", "typing_extensions.Self":
		return true
	}
	return false
}

// selfReturning finds the unannotated methods that return an instance of their
// own class: every return statement returns a value, and each is `self`,
// `self.__class__(…)`, `type(self)(…)`, `cls(…)`, a call of a method of the
// class that returns one, or a local every assignment of which binds one of those.
//
//	def _copy(self):
//	    c = self.__class__(model=self.model)
//	    return c
//
//	def _derive(self):
//	    obj = self._copy()        # a method of the class that returns one
//	    return obj
//
// A copy or builder method is how such a class hands itself on, and a local bound
// to its result held nothing a call could resolve on. Methods are decided
// together, until no more are found, since they return one another.
func selfReturning(methods map[string]*sitter.Node, declared map[string]string, self string, src []byte) map[string]bool {
	found := make(map[string]bool)
	isSelfCall := func(n *sitter.Node) bool {
		n = pyUnwrapValue(n)
		if n == nil || kindOf(n) != "call" {
			return false
		}
		fn := n.ChildByFieldName("function")
		switch {
		case fn == nil:
			return false
		case kindOf(fn) == "attribute" && pyText(fn, src) == "self.__class__":
			return true
		case kindOf(fn) == "call" && pyText(fn, src) == "type(self)":
			return true
		case kindOf(fn) == "identifier" && pyText(fn, src) == "cls":
			return true
		}
		if name := selfAttrName(fn, src); name != "" {
			return found[name] || declared[name] == self
		}
		return false
	}
	returnsSelf := func(fn *sitter.Node) bool {
		body := fn.ChildByFieldName("body")
		var returns []*sitter.Node
		bound := make(map[string][]*sitter.Node)
		ok := true
		var walk func(n *sitter.Node)
		walk = func(n *sitter.Node) {
			if n == nil || !ok {
				return
			}
			switch kindOf(n) {
			case "function_definition", "class_definition", "lambda":
				return
			case "return_statement":
				v := n.NamedChild(0)
				if v == nil {
					ok = false
					return
				}
				returns = append(returns, v)
			case "assignment":
				if left := n.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
					bound[pyText(left, src)] = append(bound[pyText(left, src)], n.ChildByFieldName("right"))
				}
			}
			for i := uint(0); i < n.NamedChildCount(); i++ {
				walk(n.NamedChild(i))
			}
		}
		walk(body)
		if !ok || len(returns) == 0 {
			return false
		}
		for _, v := range returns {
			v = pyUnwrapValue(v)
			if v == nil {
				return false
			}
			if kindOf(v) == "identifier" {
				name := pyText(v, src)
				if name == "self" {
					continue
				}
				values := bound[name]
				if len(values) == 0 {
					return false
				}
				for _, bv := range values {
					if bv = pyUnwrapValue(bv); bv == nil || (pyText(bv, src) != "self" && !isSelfCall(bv)) {
						return false
					}
				}
				continue
			}
			if !isSelfCall(v) {
				return false
			}
		}
		return true
	}
	for changed := true; changed; {
		changed = false
		for name, fn := range methods {
			if !found[name] && returnsSelf(fn) {
				found[name] = true
				changed = true
			}
		}
	}
	return found
}

// collectFuncReturnAnnotations maps a file's top-level functions to their return
// annotations, unresolved: a name in one may be imported further down the file.
func collectFuncReturnAnnotations(root *sitter.Node, src []byte) map[string]string {
	out := make(map[string]string)
	for i := uint(0); i < root.NamedChildCount(); i++ {
		def := pyDefinition(root.NamedChild(i))
		if def == nil || kindOf(def) != "function_definition" {
			continue
		}
		if t := pyValueType(pyReturnAnnotation(def, src)); t != "" {
			out[pyFuncName(def, src)] = t
		}
	}
	return out
}

// pyUnwrapValue strips what stands between an expression and the value it
// yields: parentheses and `await`.
func pyUnwrapValue(n *sitter.Node) *sitter.Node {
	for n != nil {
		switch kindOf(n) {
		case "parenthesized_expression", "await":
			n = n.NamedChild(0)
		default:
			return n
		}
	}
	return nil
}

// callResultType returns the declared type of what a call expression yields:
// `self.get_conn()` by the method's return annotation, `make_client()` by the
// function's. Anything else, and a name the function rebinds, is "".
func (w *pyWalker) callResultType(n *sitter.Node) string {
	n = pyUnwrapValue(n)
	if n == nil || kindOf(n) != "call" {
		return ""
	}
	fn := n.ChildByFieldName("function")
	if fn == nil {
		return ""
	}
	switch kindOf(fn) {
	case "attribute":
		if name := selfAttrName(fn, w.src); name != "" {
			if len(w.returnTypes) > 0 {
				return w.returnTypes[len(w.returnTypes)-1][name]
			}
			return ""
		}
		// `mod.make()`, `Cls.create()`, `client.session()`: a function or method of
		// what the receiver names, typed once every file is merged.
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if obj == nil || attr == nil {
			return ""
		}
		var recv string
		switch kindOf(obj) {
		case "identifier":
			if name := pyText(obj, w.src); name != "self" && name != "cls" {
				recv = w.resolveVarType(name)
			}
		case "call", "await", "parenthesized_expression":
			recv = w.callResultType(obj)
		}
		if recv != "" {
			return recv + "." + pyText(attr, w.src) + pyCallMark
		}
	case "identifier":
		name := pyText(fn, w.src)
		if w.localBound[name] {
			return ""
		}
		if ann, ok := w.funcReturns[name]; ok {
			return resolveTypeNamePy(ann, w.module, w.typeNames())
		}
		// An imported function. A capitalized name is a class, whose call is a
		// construction and typed as one (collectLocalTypes).
		if target, _ := w.imported(name); target != "" && !pyCapitalized(name) {
			return target + pyCallMark
		}
	}
	return ""
}

// valueType returns the declared type of an expression a local is bound to: a
// call (see callResultType) or an attribute of self.
func (w *pyWalker) valueType(n *sitter.Node) string {
	n = pyUnwrapValue(n)
	if n == nil {
		return ""
	}
	if kindOf(n) == "call" {
		return w.callResultType(n)
	}
	return w.selfAttrType(n)
}

// inferLocalTypes adds to localTypes the locals bound to a value whose type is
// declared, the targets of `with … as` (see enteredType), and the variables of
// loops and comprehensions over a declared list or a literal of instances (see
// elemTypes). A name bound more than once keeps a type only when every binding
// gives the same one, and a name that already has a type keeps it.
func (w *pyWalker) inferLocalTypes(paramsNode, body *sitter.Node) {
	inferred := make(map[string]string)
	unknown := make(map[string]bool)
	elems := w.elemTypes(paramsNode, body)
	params := make(map[string]bool)
	pyParamBoundNames(paramsNode, w.src, params)
	var comps [][2]*sitter.Node // comprehension variables and what they iterate
	bindType := func(target *sitter.Node, typ string) {
		if target == nil {
			return
		}
		if kindOf(target) != "identifier" {
			// `a, b = …` binds each name to a part of the value.
			pyBindTargets(target, w.src, unknown)
			return
		}
		name := pyText(target, w.src)
		if prev, seen := inferred[name]; typ == "" || (seen && prev != typ) {
			unknown[name] = true
			return
		}
		inferred[name] = typ
	}
	bind := func(target, value *sitter.Node) {
		typ := ""
		if value != nil && target != nil && kindOf(target) == "identifier" {
			typ = w.valueType(value)
		}
		bindType(target, typ)
	}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		switch kindOf(n) {
		case "function_definition", "class_definition", "lambda":
			return // another scope
		case "assignment":
			// An annotated assignment states its own type and is collectLocalTypes'.
			if n.ChildByFieldName("type") == nil {
				bind(n.ChildByFieldName("left"), n.ChildByFieldName("right"))
			}
		case "augmented_assignment":
			bind(n.ChildByFieldName("left"), nil)
		case "for_statement":
			// A loop over a name declared as a list of T binds its variable to a T.
			bindType(n.ChildByFieldName("left"), w.forTargetType(n, elems))
		case "named_expression":
			bind(n.ChildByFieldName("name"), n.ChildByFieldName("value"))
		case "with_item":
			if v := n.ChildByFieldName("value"); v != nil && kindOf(v) == "as_pattern" {
				if alias := v.ChildByFieldName("alias"); alias != nil {
					if typ := w.enteredType(n, v.NamedChild(0)); typ != "" {
						bindType(alias.NamedChild(0), typ)
					} else {
						bind(alias.NamedChild(0), v.NamedChild(0))
					}
				}
			}
		case "for_in_clause":
			// A comprehension's variable, as a loop's (decided after the walk).
			if left := n.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
				comps = append(comps, [2]*sitter.Node{left, n.ChildByFieldName("right")})
			}
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(body)
	// A comprehension's variable is the comprehension's own, and calls on it are
	// read under its name like any local's. So it is typed only when no statement
	// of the function binds the name (a loop variable keeps its own type), it is
	// not a parameter's, and every comprehension that binds it gives it the same
	// type.
	compTypes := make(map[string]string)
	compUnknown := make(map[string]bool)
	var compNodes []*sitter.Node
	for _, c := range comps {
		name := pyText(c[0], w.src)
		typ := w.iterElemType(c[1], elems)
		if prev, seen := compTypes[name]; typ == "" || params[name] || (seen && prev != typ) {
			compUnknown[name] = true
			continue
		}
		if _, seen := compTypes[name]; !seen {
			compNodes = append(compNodes, c[0])
		}
		compTypes[name] = typ
	}
	for _, left := range compNodes {
		name := pyText(left, w.src)
		if _, bound := inferred[name]; bound || unknown[name] {
			continue
		}
		if !compUnknown[name] {
			bindType(left, compTypes[name])
		}
	}
	for name, typ := range inferred {
		if unknown[name] {
			continue
		}
		if _, typed := w.localTypes[name]; !typed {
			w.localTypes[name] = typ
		}
	}
}

// What `with` binds.
//
//	with Client() as c:          # what Client.__enter__ returns
//	    c.fetch()
//	async with Pool() as p:      # what Pool.__aenter__ returns
//
// The target of a `with` is what the manager's __enter__ returns, not the manager,
// and only the declaration says what that is: an annotation (`-> Self`, `->
// "Client"`), or an unannotated method that returns self. The target of a
// constructed manager is typed by that method, through the same mark a call's
// result is (factoryreturns.go), and has no type when the class declares none.
// Any other manager keeps the type of its own value.

// enteredType is the type of the target of a with item whose manager value is a
// constructed class, written as a call of the class's __enter__ (__aenter__ in an
// `async with`), or "".
func (w *pyWalker) enteredType(item, value *sitter.Node) string {
	cls := w.constructedClass(value)
	if cls == "" {
		return ""
	}
	method := "__enter__"
	for p := item.Parent(); p != nil; p = p.Parent() {
		if kindOf(p) != "with_statement" {
			continue
		}
		if first := p.Child(0); first != nil && kindOf(first) == "async" {
			method = "__aenter__"
		}
		break
	}
	return cls + "." + method + pyCallMark
}

// constructedClass is the class a call constructs, `Client(…)` or
// `mod.Client(…)`, resolved as an annotation naming it would be, or "": a name that
// is not capitalized, a builtin, or a local is not read as a class.
func (w *pyWalker) constructedClass(v *sitter.Node) string {
	v = pyUnwrapValue(v)
	if v == nil || kindOf(v) != "call" {
		return ""
	}
	fn := v.ChildByFieldName("function")
	if fn == nil {
		return ""
	}
	name := pyText(fn, w.src)
	switch kindOf(fn) {
	case "identifier":
		if pyBuiltins[name] {
			return ""
		}
	case "attribute":
		if !isPyDottedName(name) {
			return ""
		}
	default:
		return ""
	}
	if !pyCapitalized(lastComponent(name)) || w.localBound[firstSeg(name)] {
		return ""
	}
	return resolveTypeNamePy(name, w.module, w.typeNames())
}

// What a module-level name holds, where the source says so.
//
//	security_manager: SecurityManager = LocalProxy(lambda: appbuilder.sm)
//	feature_flags = FeatureFlagManager()
//
// An application keeps its services in module globals and every other module
// imports them, so `security_manager.can_access(…)` is a call on a declared type
// that named nothing. As for a local, the type is the annotation or the
// constructor, and a name bound twice to different types has none.

// collectGlobalTypes maps the top-level names of a module to their declared
// types, keyed as a symbol of that module would be (`pkg/mod.name`). A package's
// __init__ is keyed under the package directory too, which is how an import of
// the package names it.
func collectGlobalTypes(root *sitter.Node, src []byte, module string, importMap map[string]string) map[string]string {
	types := make(map[string]string)
	conflict := make(map[string]bool)
	// A name bound anywhere else in the module (in a block, by a loop, an import,
	// a def, or a function's `global` write) may hold something else as well,
	// unless an annotation declares what it holds.
	rebound := pyGlobalRebinds(root, src)
	annotated := make(map[string]bool)
	for i := uint(0); i < root.NamedChildCount(); i++ {
		st := root.NamedChild(i)
		if kindOf(st) != "expression_statement" {
			continue
		}
		st = st.NamedChild(0)
		if st == nil || kindOf(st) != "assignment" {
			continue
		}
		left := st.ChildByFieldName("left")
		if left == nil || kindOf(left) != "identifier" {
			continue
		}
		name, typ := pyText(left, src), ""
		if ann := st.ChildByFieldName("type"); ann != nil {
			annotated[name] = true
			if t := pyValueType(pyText(ann, src)); t != "" {
				typ = resolveTypeNamePy(t, module, importMap)
			}
		} else if right := st.ChildByFieldName("right"); right != nil && kindOf(right) == "call" {
			if fn := right.ChildByFieldName("function"); fn != nil && kindOf(fn) == "identifier" {
				if ctor := pyText(fn, src); pyCapitalized(ctor) && !pyBuiltins[ctor] {
					typ = resolveTypeNamePy(ctor, module, importMap)
				}
			}
		}
		if prev, seen := types[name]; typ == "" || (seen && prev != typ) {
			conflict[name] = true
			continue
		}
		types[name] = typ
	}
	out := make(map[string]string, len(types))
	for name, typ := range types {
		if conflict[name] || rebound[name] && !annotated[name] {
			continue
		}
		out[module+"."+name] = typ
		if pkg, ok := strings.CutSuffix(module, "/__init__"); ok {
			out[pkg+"."+name] = typ
		}
	}
	return out
}
