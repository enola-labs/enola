package tsextractor

import (
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
)

// superCall returns the method a call written `super.method()` runs on the parent of
// the class being walked, or "".
func (w *tsBodyWalker) superCall(call *sitter.Node) string {
	fn := call.ChildByFieldName("function")
	if fn == nil || kindOf(w.kinds, fn) != "member_expression" {
		return ""
	}
	object, property := fn.ChildByFieldName("object"), fn.ChildByFieldName("property")
	if object == nil || kindOf(w.kinds, object) != "super" || kindOf(w.kinds, property) != "property_identifier" {
		return ""
	}
	// `super` is the parent of the nearest class, or an object literal's prototype.
	for n := call.Parent(); n != nil; n = n.Parent() {
		switch kindOf(w.kinds, n) {
		case "method_definition":
			if kindOf(w.kinds, n.Parent()) == "object" {
				return ""
			}
		case "class_declaration", "abstract_class_declaration", "class":
			// A class expression may have no name; one inside another class is not the
			// class being walked.
			if name := n.ChildByFieldName("name"); name != nil && nodeText(name, w.src) == w.className ||
				!insideClass(w.kinds, n) {
				return nodeText(property, w.src)
			}
			return ""
		}
	}
	return ""
}

func insideClass(kinds *tsutil.KindTable, n *sitter.Node) bool {
	for n = n.Parent(); n != nil; n = n.Parent() {
		if kindOf(kinds, n) == "class_body" {
			return true
		}
	}
	return false
}

// superBase names the class a class extends, for supercalls.Bind: the declaration the
// file sees under that name, else what the source writes, which names no fact.
func (c *extractCtx) superBase(kinds *tsutil.KindTable, node *sitter.Node) string {
	value := tsExtendsValue(kinds, node)
	if value == nil {
		return ""
	}
	name := nodeText(value, c.src)
	switch kindOf(kinds, value) {
	case "identifier":
		if t := c.values[name]; t != "" {
			return t
		}
		if t := c.importMap[name]; t != "" {
			return t
		}
		if c.typeNames == nil {
			c.typeNames = &typeNameCache{}
		}
		if c.typeNames.of(kinds, node, c.src)[name] {
			return c.dir + "." + name
		}
	case "member_expression": // `extends ns.Base`, on `import * as ns`
		object, property := value.ChildByFieldName("object"), value.ChildByFieldName("property")
		if object != nil && property != nil && kindOf(kinds, object) == "identifier" {
			if root := c.memberRoots[nodeText(object, c.src)]; root != "" {
				return root + "." + nodeText(property, c.src)
			}
		}
	}
	return name
}

// bindBases gives a class an implements relation to the class it extends, once every
// file is read. The name in the extends clause identifies nothing by itself, so only a
// base that resolves to a class of the repository gets one.
func bindBases(all []facts.Fact, barrels map[string]string) {
	isClass := func(f *facts.Fact) bool {
		return f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolClass
	}
	classes := map[string]bool{}
	for i := range all {
		if isClass(&all[i]) {
			classes[all[i].Name] = true
		}
	}
	for i := range all {
		f := &all[i]
		if !isClass(f) {
			continue
		}
		base := f.PropString(facts.PropSuperBase)
		if !classes[base] {
			base = barrels[base]
		}
		if classes[base] && base != f.Name && !f.HasRelation(facts.RelImplements, base) {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImplements, Target: base})
		}
	}
}
