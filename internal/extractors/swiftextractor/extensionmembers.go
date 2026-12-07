package swiftextractor

import (
	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// Calls on a stored property from an extension in another declaration.
//
//	public struct AlamofireExtension<ExtendedType> {
//	    public private(set) var type: ExtendedType
//	}
//	extension AlamofireExtension where ExtendedType: Bundle {
//	    func paths(forResourcesOfTypes types: [String]) -> [String] {
//	        types.flatMap { type.paths(forResourcesOfType: $0, inDirectory: nil) }
//	    }
//	}
//
// The walker types a stored property from the body it walks (memberTypesOf), and an
// extension's body declares none, so `type` had no type and its call bound by name,
// here to the calling method itself. The walker now notes such a call with the
// property's name and the generic bounds in scope; resolveTypedCalls takes the type
// from the property's declaration, the bound the extension's where clause gives a
// generic parameter first, and binds it as a call on a value of that type. A name the
// declaration does not type, or that two declarations of the name type differently,
// keeps the bare edge as before.

// propMemberTypes holds, on a type's fact, the stated types of the properties its
// body declares, for resolveTypedCalls.
const propMemberTypes = "swift_member_types"

// swiftMemberType is one property's stated type: a type, or the generic parameter
// param of the declaring type, whose bound typ is then (possibly "").
type swiftMemberType struct{ typ, param string }

// noteDeclaredMemberTypes records on the type fact at idx the stated types of the
// properties the declaration's body declares.
func (w *astWalker) noteDeclaredMemberTypes(idx int, decl, body *sitter.Node) {
	if body == nil {
		return
	}
	stated := w.memberTypesOf(body)
	if len(stated) == 0 {
		return
	}
	params := genericParamNames(decl, w.src)
	bounds := genericBounds(decl, w.src)
	out := make(map[string]swiftMemberType, len(stated))
	for name, t := range stated {
		if params[t] {
			out[name] = swiftMemberType{typ: bounds[t], param: t}
		} else {
			out[name] = swiftMemberType{typ: t}
		}
	}
	w.out[idx].SetProp(propMemberTypes, out)
}

// genericParamNames returns the names of the generic parameters decl declares.
func genericParamNames(decl *sitter.Node, src []byte) map[string]bool {
	tp := findChildByKind(decl, "type_parameters")
	if tp == nil {
		return nil
	}
	out := map[string]bool{}
	for i := uint(0); i < tp.ChildCount(); i++ {
		if c := tp.Child(i); kindOf(c) == "type_parameter" {
			if name := typeParameterName(c, src); name != "" {
				out[name] = true
			}
		}
	}
	return out
}

// noteExtendedMemberCall notes a member call, in an extension, on a name or a member
// of self the walk could not type, as a call on a property the extended type may
// declare elsewhere. It reports whether it noted the call, which then has no bare
// edge of the walker's: resolveTypedCalls writes it when the property is not typed.
// A name the enclosing declaration binds (a parameter, closure parameter or local)
// is not the property.
func (w *astWalker) noteExtendedMemberCall(callee *sitter.Node, method string) bool {
	if w.extendedType == "" || w.localTypes == nil || method == "" || isCapitalized(method) {
		return false
	}
	target := callee.ChildByFieldName("target")
	if target == nil {
		target = firstNamedChild(callee)
	}
	prop := ""
	switch kindOf(target) {
	case "simple_identifier":
		name := nodeText(target, w.src)
		if _, local := w.localTypes[name]; local || w.boundInScope(target, name) {
			return false
		}
		prop = name
	case "navigation_expression":
		inner := target.ChildByFieldName("target")
		if inner == nil {
			inner = firstNamedChild(target)
		}
		if inner == nil || kindOf(inner) != "self_expression" && nodeText(inner, w.src) != "self" {
			return false
		}
		prop = swiftNavigationMember(target, w.src)
	}
	if prop == "" {
		return false
	}
	if _, own := w.memberTypes[prop]; own {
		return false
	}
	idx := w.currentOwner()
	if idx < 0 {
		return false
	}
	bare := !w.typedReceiversOnly && !swiftBuiltins[method] && !swiftIterators[method] && !swiftCheapMethods[method]
	if bare {
		w.noteCallCondition(idx, method)
	}
	var bounds map[string]string
	for _, level := range w.generics {
		for k, v := range level {
			if bounds == nil {
				bounds = map[string]string{}
			}
			bounds[k] = v
		}
	}
	notes, _ := w.out[idx].PropAny(propTypedCalls).([]swiftTypedCall)
	w.out[idx].SetProp(propTypedCalls, append(notes, swiftTypedCall{
		method: method, stated: true, bare: bare,
		owner: w.extendedType, prop: prop, bounds: bounds,
	}))
	return true
}

// swiftMemberTypeIndex maps a type's simple name to the stated types of the
// properties its declarations' bodies declare. A property two declarations of the
// name type differently is left untyped.
type swiftMemberTypeIndex map[string]map[string]swiftMemberType

// collectMemberTypes builds the index from the walker's notes and drops them.
func collectMemberTypes(allFacts []facts.Fact) swiftMemberTypeIndex {
	out := swiftMemberTypeIndex{}
	for i := range allFacts {
		f := &allFacts[i]
		mt, ok := f.PropAny(propMemberTypes).(map[string]swiftMemberType)
		if !ok {
			continue
		}
		f.DelProp(propMemberTypes)
		owner := lastDotComponent(f.Name)
		props := out[owner]
		if props == nil {
			props = map[string]swiftMemberType{}
			out[owner] = props
		}
		for name, t := range mt {
			if prev, seen := props[name]; seen && prev != t {
				t = swiftMemberType{}
			}
			props[name] = t
		}
	}
	return out
}

// typeOf is the type of the property a note names: its stated type, or for a
// generic parameter the bound the extension gives it, else the declaration's.
func (ix swiftMemberTypeIndex) typeOf(n swiftTypedCall) string {
	t, ok := ix[n.owner][n.prop]
	if !ok {
		return ""
	}
	if t.param != "" {
		if b := n.bounds[t.param]; b != "" {
			return b
		}
	}
	return t.typ
}
