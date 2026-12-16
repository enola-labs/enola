package swiftextractor

import (
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// propDataHolder marks a type that carries state and no behaviour. The
// package-metrics explainer counts such types as value carriers and spares a package
// made of them the "rigid: extract interfaces" advice, which only makes sense for
// types with behaviour to abstract. Kotlin and Java say so with a construct (data
// class, record), C#, Dart and Scala by the same structure as here.
//
// A Swift enum needs no mark: it carries `enum`, which the explainer already leaves
// out of the types it counts. A class is not marked: it is a reference, and its
// identity is behaviour of a kind a value's is not.
const propDataHolder = "data_holder"

// isSwiftDataHolderBody reports whether a struct body declares stored state and no
// behaviour: at least one stored property, and no method, subscript or operator.
// An init only sets the state up, and a computed property only reads it, so neither
// counts as behaviour; nor does a nested type, whose members are its own. The one
// computed property that is behaviour is `body`: SwiftUI's View, Scene, App and
// Commands render through it, so a view's state is the input to that, not a value.
func isSwiftDataHolderBody(body *sitter.Node, src []byte) bool {
	if body == nil {
		return false
	}
	hasState := false
	for i := uint(0); i < body.ChildCount(); i++ {
		switch c := body.Child(i); kindOf(c) {
		case "function_declaration", "subscript_declaration", "operator_declaration":
			return false
		case "property_declaration":
			if findChildByKind(c, "computed_property") == nil {
				hasState = true
			} else if swiftPropertyName(c, src) == "body" {
				return false
			}
		}
	}
	return hasState
}

// unmarkExtendedDataHolders takes the mark off a type that an extension, in any
// file, gives a method: its behaviour lives there, as Swift usually writes it.
// Types are matched by simple name, so a method on another type of the same name
// unmarks it too, which errs toward the advice the mark spares.
func unmarkExtendedDataHolders(allFacts []facts.Fact) {
	withMethods := map[string]bool{}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolMethod || isInitName(lastDotComponent(f.Name)) {
			continue
		}
		if r := f.PropString("receiver"); r != "" {
			withMethods[lastDotComponent(r)] = true
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		if v, _ := f.PropAny(propDataHolder).(bool); v && withMethods[lastDotComponent(f.Name)] {
			f.DelProp(propDataHolder)
		}
	}
}

// swiftPropertyName is the name a property_declaration binds, or "".
func swiftPropertyName(decl *sitter.Node, src []byte) string {
	pat := decl.ChildByFieldName("name")
	if pat == nil {
		return ""
	}
	if id := pat.ChildByFieldName("bound_identifier"); id != nil {
		return nodeText(id, src)
	}
	return ""
}
