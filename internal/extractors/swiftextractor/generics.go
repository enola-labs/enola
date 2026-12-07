package swiftextractor

import sitter "github.com/enola-labs/enola/internal/treesitter"

// A value typed by a generic parameter, `func f<T: Store>(_ s: T)` or a stored
// `let authenticator: AuthenticatorType` of `class Interceptor<AuthenticatorType:
// Authenticator>`, is a value of a type conforming to the parameter's constraint, so
// a call on it binds as a call on a value typed by the constraint: to the one
// conforming type's method, or to the protocol's requirement. The bound is read from
// the parameter list (`<T: Store>`, the first protocol of `<T: A & B>`) and from a
// where clause (`where T: Store`, or `where T == Solo`, whose values are Solos); the
// innermost declaration's parameters shadow the outer ones.

// genericBounds reads the constraint of each generic parameter decl declares.
func genericBounds(decl *sitter.Node, src []byte) map[string]string {
	if decl == nil {
		return nil
	}
	var out map[string]string
	set := func(name, bound string) {
		if name == "" || bound == "" {
			return
		}
		if out == nil {
			out = map[string]string{}
		}
		if _, ok := out[name]; !ok {
			out[name] = bound
		}
	}
	for i := uint(0); i < decl.ChildCount(); i++ {
		c := decl.Child(i)
		switch kindOf(c) {
		case "type_parameters":
			for j := uint(0); j < c.ChildCount(); j++ {
				p := c.Child(j)
				if kindOf(p) != "type_parameter" {
					continue
				}
				nameNode := findChildByKind(p, "type_identifier")
				set(nodeText(nameNode, src), constraintName(p.ChildByFieldName("name"), src))
			}
		case "type_constraints":
			for j := uint(0); j < c.ChildCount(); j++ {
				tc := c.Child(j)
				if kindOf(tc) != "type_constraint" {
					continue
				}
				if ic := findChildByKind(tc, "inheritance_constraint"); ic != nil {
					set(nodeText(ic.ChildByFieldName("constrained_type"), src), constraintName(ic.ChildByFieldName("name"), src))
				} else if ec := findChildByKind(tc, "equality_constraint"); ec != nil {
					// `where T == Solo`: a value of T is a Solo.
					set(nodeText(ec.ChildByFieldName("constrained_type"), src), constraintName(ec.ChildByFieldName("name"), src))
				}
			}
		}
	}
	return out
}

// constraintName is the protocol a constraint names: a type, or the first of a
// composition.
func constraintName(n *sitter.Node, src []byte) string {
	if n == nil {
		return ""
	}
	if kindOf(n) == "protocol_composition_type" {
		n = findChildByKind(n, "user_type")
	}
	if name := simpleTypeName(n, src); isTypeName(name) {
		return name
	}
	return ""
}

// pushGenerics enters decl's generic parameters and returns what leaves them.
func (w *astWalker) pushGenerics(decl *sitter.Node) func() {
	b := genericBounds(decl, w.src)
	if b == nil {
		return func() {}
	}
	w.generics = append(w.generics, b)
	return func() { w.generics = w.generics[:len(w.generics)-1] }
}

// boundOf is the constraint of the generic parameter t names, innermost first, or
// t itself.
func (w *astWalker) boundOf(t string) string {
	for i := len(w.generics) - 1; i >= 0; i-- {
		if b, ok := w.generics[i][t]; ok {
			return b
		}
	}
	return t
}
