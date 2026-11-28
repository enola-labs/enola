package swiftextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Inlining, binary-interface and specialization attributes, recorded on the
// declaration they are written on, as @MainActor is (main_actor). Each widens what
// a change to the declaration touches:
//
//	@inlinable                 the body is part of the module's interface: clients
//	                           compile it in, so a change to it reaches them
//	@usableFromInline          internal in source, part of the binary interface:
//	                           @inlinable bodies may reference it (abi_public)
//	@inline(__always|never)    the optimizer's directive
//	@_alwaysEmitIntoClient     compiled into every client; the module emits no symbol
//	@frozen                    a struct's layout or an enum's cases are committed
//	@_specialize(where T == X) a specialized copy is emitted, one per clause
const (
	propInlinable            = "inlinable"
	propUsableFromInline     = "usable_from_inline"
	propABIPublic            = "abi_public"
	propInline               = "inline"
	propAlwaysEmitIntoClient = "always_emit_into_client"
	propFrozen               = "frozen"
	propSpecialize           = "specialize"
)

// applyAttributes sets the props of the attributes the modifiers write on f.
func applyAttributes(f *facts.Fact, modifiers *sitter.Node, src []byte) {
	if modifiers == nil {
		return
	}
	var specialize []string
	for i := uint(0); i < uint(modifiers.ChildCount()); i++ {
		c := modifiers.Child(i)
		if kindOf(c) != "attribute" {
			continue
		}
		name, args := splitAttribute(attributeSource(c, src))
		switch name {
		case "inlinable":
			f.SetProp(propInlinable, true)
		case "usableFromInline":
			f.SetProp(propUsableFromInline, true)
			f.SetProp(propABIPublic, true)
		case "inline":
			switch args {
			case "__always":
				f.SetProp(propInline, "always")
			case "never":
				f.SetProp(propInline, "never")
			}
		case "_alwaysEmitIntoClient":
			f.SetProp(propAlwaysEmitIntoClient, true)
		case "frozen":
			f.SetProp(propFrozen, true)
		case "_specialize":
			if clause := specializeClause(args); clause != "" {
				specialize = append(specialize, clause)
			}
		}
	}
	if len(specialize) > 0 {
		f.SetProp(propSpecialize, specialize)
	}
}

// attributeSource is the attribute as written, its arguments through the balanced
// closing parenthesis read from the source: the grammar parses some argument lists
// (`@_specialize(where T == Int)`) into error nodes that need not span them.
func attributeSource(attr *sitter.Node, src []byte) string {
	start := int(attr.StartByte())
	end := int(attr.EndByte())
	i := start
	for i < len(src) && (src[i] == '@' || src[i] == '_' || src[i] >= 'a' && src[i] <= 'z' || src[i] >= 'A' && src[i] <= 'Z' || src[i] >= '0' && src[i] <= '9') {
		i++
	}
	if i >= len(src) || src[i] != '(' {
		return string(src[start:end])
	}
	depth := 0
	for j := i; j < len(src); j++ {
		switch src[j] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return string(src[start : j+1])
			}
		case '\n', '{':
			return string(src[start:end])
		}
	}
	return string(src[start:end])
}

// splitAttribute reads `@inline(__always)` as ("inline", "__always").
func splitAttribute(text string) (name, args string) {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "@"))
	name, rest, ok := strings.Cut(text, "(")
	if !ok {
		return strings.TrimSpace(text), ""
	}
	return strings.TrimSpace(name), strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ")"))
}

// specializeClause is the where clause of `@_specialize(exported: true, where T == Int)`,
// "T == Int", with its whitespace collapsed.
func specializeClause(args string) string {
	_, clause, ok := strings.Cut(args, "where ")
	if !ok {
		return ""
	}
	return strings.Join(strings.Fields(clause), " ")
}
