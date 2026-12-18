package swiftextractor

import (
	"strings"

	swift "github.com/enola-labs/enola/internal/extractors/swiftextractor/grammar"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// endpointScope is the property declarations one type declares in a file, the
// type's own body and every extension of it in that file together, joined in
// source order. The endpoint idiom pairs a type's path property with its own method
// and prefix properties, so each scope is read on its own.
type endpointScope struct {
	text   string
	starts []int // byte offset in the file of each joined declaration
	ends   []int // byte offset in text where each joined declaration ends
}

// fileOffset maps a byte offset in the scope's text to one in the file.
func (s endpointScope) fileOffset(i int) int {
	from := 0
	for k, end := range s.ends {
		if i < end {
			return s.starts[k] + i - from
		}
		from = end + 1 // the "\n" joining two declarations
	}
	return 0
}

// endpointScopes returns the endpoint scopes of a Swift file, one per type in the
// order the type first appears, keyed by its name qualified through the types
// that enclose it, so an extension `A.B` joins the type B declared inside A.
// Protocols are skipped: their requirements are not an endpoint's properties.
// Properties outside every type (at file scope, or in a declaration the grammar
// could not read) form one scope of their own, as the whole file did before. A file
// the grammar cannot parse is that one scope.
func endpointScopes(src []byte) []endpointScope {
	whole := []endpointScope{{text: string(src), starts: []int{0}, ends: []int{len(src)}}}
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(swift.Language())); err != nil {
		return whole
	}
	tree := parseRecovered(parser, src)
	if tree == nil {
		return whole
	}
	defer tree.Close()

	byKey := map[string]int{}
	var out []endpointScope
	add := func(key string, decl *sitter.Node) {
		i, ok := byKey[key]
		if !ok {
			i = len(out)
			byKey[key] = i
			out = append(out, endpointScope{})
		}
		s := &out[i]
		if s.text != "" {
			s.text += "\n"
		}
		s.text += string(src[decl.StartByte():decl.EndByte()])
		s.starts = append(s.starts, int(decl.StartByte()))
		s.ends = append(s.ends, len(s.text))
	}
	var walk func(n *sitter.Node, key string)
	walk = func(n *sitter.Node, key string) {
		for i := uint(0); i < n.ChildCount(); i++ {
			c := n.Child(i)
			switch kindOf(c) {
			case "protocol_declaration", "function_declaration", "init_declaration",
				"deinit_declaration", "subscript_declaration", "lambda_literal":
				continue
			case "property_declaration":
				add(key, c)
				continue
			case "class_declaration":
				nameNode := c.ChildByFieldName("name")
				if nameNode == nil {
					break
				}
				name := strings.Join(strings.Fields(nodeText(nameNode, src)), "")
				if declKeyword(c, src) != "extension" && key != "" {
					name = key + "." + name
				}
				walk(c, name)
				continue
			}
			walk(c, key)
		}
	}
	walk(tree.RootNode(), "")
	return out
}
