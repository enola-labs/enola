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
// through.
func tsLocalTypes(kinds *tsutil.KindTable, fn, body *sitter.Node, src []byte, dir string, importMap map[string]string, names *typeNameCache, methodReturns, roots map[string]string) map[string]string {
	out := map[string]string{}
	conflict := map[string]bool{}
	declared := names.of(kinds, body, src)
	set := func(name, typ string) {
		if name == "" || typ == "" || conflict[name] {
			return
		}
		q := qualifyTSType(typ, dir, importMap, declared)
		if q == "" {
			return
		}
		if prior, ok := out[name]; ok && prior != q {
			delete(out, name)
			conflict[name] = true
			return
		}
		out[name] = q
	}
	if fn != nil {
		if params := fn.ChildByFieldName("parameters"); params != nil {
			for i := range params.NamedChildCount() {
				p := params.NamedChild(i)
				pat := p.ChildByFieldName("pattern")
				if pat == nil || kindOf(kinds, pat) != "identifier" {
					continue
				}
				set(nodeText(pat, src), declaredTypeName(kinds, p, src))
			}
		}
	}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		if kindOf(kinds, n) == "variable_declarator" {
			name := n.ChildByFieldName("name")
			if name != nil && kindOf(kinds, name) == "identifier" {
				typ := declaredTypeName(kinds, n, src)
				if typ == "" {
					if v := n.ChildByFieldName("value"); v != nil {
						if kindOf(kinds, v) == "await_expression" {
							v = v.NamedChild(0)
						}
						if v != nil && kindOf(kinds, v) == "new_expression" {
							if ctor := v.ChildByFieldName("constructor"); ctor != nil && kindOf(kinds, ctor) == "identifier" {
								typ = nodeText(ctor, src)
							}
						}
						// `const engine = await getEngine()`: what a function of another
						// file, or a method, returns, deferred (factoryreturns.go).
						if typ == "" {
							if t := factoryResultType(kinds, n.ChildByFieldName("value"), src, dir, importMap, withLocalRoots(roots, out), declared); t != "" {
								local := nodeText(name, src)
								if prior, seen := out[local]; seen && prior != t {
									delete(out, local)
									conflict[local] = true
								} else if !conflict[local] {
									out[local] = t
								}
							}
						}
						// `const host = this.getHost(id)`: the method's return type,
						// already qualified.
						if m := thisMethodCall(kinds, v, src); m != "" {
							if q, ok := methodReturns[m]; ok {
								if prior, seen := out[nodeText(name, src)]; seen && prior != q {
									delete(out, nodeText(name, src))
									conflict[nodeText(name, src)] = true
								} else if !conflict[nodeText(name, src)] {
									out[nodeText(name, src)] = q
								}
							}
						}
					}
				}
				set(nodeText(name, src), typ)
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
	return out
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
	classes map[string]bool // the classes among them
}

func (c *typeNameCache) of(kinds *tsutil.KindTable, n *sitter.Node, src []byte) map[string]bool {
	if c.names == nil {
		c.names, c.classes = fileTypeNames(kinds, n, src)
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
		return qualifyTSType(text, s.dir, s.importMap, declared)
	} else if s.typeNames.classes[text] {
		return s.dir + "." + text
	}
	return ""
}

// fileTypeNames returns the classes and interfaces declared at the top level of the
// file a node belongs to, and the classes alone.
func fileTypeNames(kinds *tsutil.KindTable, n *sitter.Node, src []byte) (names, classes map[string]bool) {
	root := n
	for root != nil && root.Parent() != nil {
		root = root.Parent()
	}
	names, classes = map[string]bool{}, map[string]bool{}
	if root == nil {
		return names, classes
	}
	for i := range root.ChildCount() {
		stmt := root.Child(i)
		if kindOf(kinds, stmt) == "export_statement" {
			if d := stmt.ChildByFieldName("declaration"); d != nil {
				stmt = d
			}
		}
		switch kindOf(kinds, stmt) {
		case "class_declaration", "abstract_class_declaration", "interface_declaration":
			if name := stmt.ChildByFieldName("name"); name != nil {
				names[nodeText(name, src)] = true
				if kindOf(kinds, stmt) != "interface_declaration" {
					classes[nodeText(name, src)] = true
				}
			}
		}
	}
	return names, classes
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
