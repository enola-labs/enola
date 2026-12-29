package tsextractor

import (
	"maps"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Locals with a known class.
//
// `const creator = new LocalVideoCreator({...}); await creator.create()` calls
// LocalVideoCreator.create, and so does `svc.create()` in `function f(svc:
// VideoService)`. The call resolver named a method on a receiver only through a
// field's stated type or an import, so a local holding an instance was a receiver of
// unknown type and its calls named nothing: the flow of Peertube's upload stopped at
// the object that does the upload.
//
// The type is read where the source states it: the class a `new` constructs, or a
// type annotation that names one class. A name declared twice with different
// types is left out, since a function's locals are one map without scopes.

// tsLocalTypes returns the parameters of fn and the locals of body whose class the
// source states, each mapped to the qualified name a method call on it resolves
// through, and the types of the bindings copytypes.go reads.
func (s callScope) tsLocalTypes(fn, body *sitter.Node) (map[string]string, map[int32]string) {
	kinds, src, dir, importMap, names := s.kinds, s.src, s.dir, s.importMap, s.typeNames
	out := map[string]string{}
	conflict := map[string]bool{}
	declared := names.of(kinds, body, src)
	setType := func(name, q string) {
		if name == "" || q == "" || conflict[name] {
			return
		}
		if prior, ok := out[name]; ok && prior != q {
			delete(out, name)
			conflict[name] = true
			return
		}
		out[name] = q
	}
	set := func(name, typ string) { setType(name, qualifyTSType(typ, dir, importMap, declared)) }
	values := &valueTyper{kinds: kinds, src: src, dir: dir, importMap: importMap, names: names, declared: declared,
		roots: s.memberRoots, methods: s.methodReturns, locals: out}
	bindings := &bindingTyper{scope: s, values: values, out: map[int32]*bindingType{}}
	if fn != nil {
		if params := fn.ChildByFieldName("parameters"); params != nil {
			for i := range params.NamedChildCount() {
				p := params.NamedChild(i)
				pat := p.ChildByFieldName("pattern")
				if pat == nil || kindOf(kinds, pat) != "identifier" {
					continue
				}
				typ := declaredTypeName(kinds, p, src)
				set(nodeText(pat, src), typ)
				bindings.known(pat, qualifyTSType(typ, dir, importMap, declared))
			}
		}
	}
	bindings.params(fn)
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		switch kindOf(kinds, n) {
		case "variable_declarator":
			name := n.ChildByFieldName("name")
			if name == nil {
				break
			}
			value, got := n.ChildByFieldName("value"), ""
			if kindOf(kinds, name) == "identifier" {
				typ := declaredTypeName(kinds, n, src)
				if typ == "" {
					// What the value builds, or a function of another file or a method
					// returns (`const engine = await getEngine()`), already qualified.
					got = values.typeOf(value)
					setType(nodeText(name, src), got)
				} else {
					got = qualifyTSType(typ, dir, importMap, declared)
				}
				set(nodeText(name, src), typ)
			}
			if got != "" {
				bindings.known(name, got)
			} else if !bindings.annotated(name, n.ChildByFieldName("type")) && value != nil {
				if typ, element, empty := bindings.typeOf(value); !empty {
					bindings.bind(name, typ, element, false)
				}
			}
		case "assignment_expression":
			bindings.assigned(n)
		case "arrow_function", "function_expression", "function_declaration", "method_definition", "generator_function", "generator_function_declaration":
			bindings.params(n)
		case "call_expression":
			bindings.callback(n)
		case "for_in_statement":
			// `for (const a of [new Svc(), new Svc()])`
			left, op := n.ChildByFieldName("left"), n.ChildByFieldName("operator")
			if left == nil || op == nil || nodeText(op, src) != "of" {
				break
			}
			got := ""
			if kindOf(kinds, left) == "identifier" {
				got = values.elementType(n.ChildByFieldName("right"))
				setType(nodeText(left, src), got)
			}
			if got != "" {
				bindings.known(left, got)
			} else {
				bindings.bind(left, bindings.elementOf(n.ChildByFieldName("right")), "", false)
			}
		}
		for i := range n.ChildCount() {
			walk(n.Child(i))
		}
	}
	walk(body)
	// A name bound by destructuring a typed parameter, deferred (membertypes.go).
	for name, t := range destructuredParamTypes(kinds, fn, src, dir, importMap, declared) {
		if _, typed := out[name]; !typed && !conflict[name] {
			out[name] = t
		}
	}
	return out, bindings.copies(out)
}

// declaredTypeName returns the class a declaration or parameter is annotated with
// (see annotatedTypeName), or "".
func declaredTypeName(kinds *tsutil.KindTable, n *sitter.Node, src []byte) string {
	ann := n.ChildByFieldName("type")
	if ann == nil {
		ann = findChildByKind(kinds, n, "type_annotation")
	}
	return annotatedTypeName(kinds, ann, src)
}

// qualifyTSType names a class written in a file: its import, or a class or interface
// the file declares. Any other name is a global or ambient type, `Response` or
// `HTMLElement`, which names no fact of the repository.
func qualifyTSType(name, dir string, importMap map[string]string, declared map[string]bool) string {
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return ""
	}
	if q, ok := importMap[name]; ok {
		return q
	}
	if declared[name] {
		return dir + "." + name
	}
	return ""
}

// typeNameCache holds a file's top-level type names, found on first use.
type typeNameCache struct {
	names   map[string]bool
	classes map[string]bool   // the classes among them
	aliases map[string]string // `const Alias = Svc`: Alias -> Svc
}

func (c *typeNameCache) of(kinds *tsutil.KindTable, n *sitter.Node, src []byte) map[string]bool {
	if c.names == nil {
		c.names, c.classes, c.aliases = fileTypeNames(kinds, n, src)
	}
	return c.names
}

// writtenClass returns the class a call's receiver spells out, qualified, or "": C for
// `C.make()` on a class the file declares, and for `new C().run()` on one it declares or
// imports. An interface is no value, so `C` never reads as one.
func (s callScope) writtenClass(recv *sitter.Node) string {
	for kindOf(s.kinds, recv) == "parenthesized_expression" && recv.NamedChildCount() == 1 {
		recv = recv.NamedChild(0)
	}
	name := recv
	if kindOf(s.kinds, recv) == "new_expression" {
		name = recv.ChildByFieldName("constructor")
	}
	if s.typeNames == nil || name == nil || kindOf(s.kinds, name) != "identifier" {
		return ""
	}
	if _, bound := s.bound.call(name); bound {
		return ""
	}
	declared := s.typeNames.of(s.kinds, recv, s.src)
	if text := nodeText(name, s.src); recv != name {
		return qualifyTSType(s.typeNames.class(text), s.dir, s.importMap, declared)
	} else if s.typeNames.classes[text] {
		return s.dir + "." + text
	}
	return ""
}

// fileTypeNames returns the classes and interfaces declared at the top level of the
// file a node belongs to, the classes alone, and the constants that rename a class.
func fileTypeNames(kinds *tsutil.KindTable, n *sitter.Node, src []byte) (names, classes map[string]bool, aliases map[string]string) {
	root := n
	for root != nil && root.Parent() != nil {
		root = root.Parent()
	}
	names, classes, aliases = map[string]bool{}, map[string]bool{}, map[string]string{}
	if root == nil {
		return names, classes, aliases
	}
	for i := range root.ChildCount() {
		stmt := root.Child(i)
		if kindOf(kinds, stmt) == "export_statement" {
			if d := stmt.ChildByFieldName("declaration"); d != nil {
				stmt = d
			}
		}
		switch kindOf(kinds, stmt) {
		case "lexical_declaration":
			if k := stmt.ChildByFieldName("kind"); k == nil || nodeText(k, src) != "const" {
				continue
			}
			for j := range stmt.NamedChildCount() {
				d := stmt.NamedChild(j)
				name, value := d.ChildByFieldName("name"), d.ChildByFieldName("value")
				if name != nil && value != nil && kindOf(kinds, name) == "identifier" && kindOf(kinds, value) == "identifier" {
					aliases[nodeText(name, src)] = nodeText(value, src)
				}
			}
		case "class_declaration", "abstract_class_declaration", "interface_declaration":
			if name := stmt.ChildByFieldName("name"); name != nil {
				names[nodeText(name, src)] = true
				if kindOf(kinds, stmt) != "interface_declaration" {
					classes[nodeText(name, src)] = true
				}
			}
		}
	}
	return names, classes, aliases
}

// withLocalRoots returns the member roots a body's calls resolve through: the file's,
// with the body's typed locals over them.
func withLocalRoots(roots, locals map[string]string) map[string]string {
	if len(locals) == 0 {
		return roots
	}
	out := make(map[string]string, len(roots)+len(locals))
	maps.Copy(out, roots)
	maps.Copy(out, locals)
	return out
}
