package kotlinextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Kotlin's modifiers are soft keywords: `open`, `private`, `override`, `inline` and
// the rest are valid names for a local or a property. The grammar reads one that
// starts a statement as a modifier with nothing to modify:
//
//	val open = mutableMapOf<String, Segment>()
//	open[c] = Segment(c, c)
//
// parses as `(ERROR (inheritance_modifier))` and an assignment to the collection
// literal `[c]`, and the error reaches back to the enclosing class, which loses its
// body. A stray keyword is a modifier node, or an anonymous keyword token, directly
// under an ERROR node and followed by something no modifier is followed by: an
// operator, a bracket, a dot. Writing identifier bytes of the same length over it
// keeps every offset, and the walk reads the name from the original source.

// maxStrayKeywordRounds bounds the rewrite-and-reparse rounds: each round can expose
// another stray keyword the previous error hid.
const maxStrayKeywordRounds = 8

// strayKeywords are the soft keywords the grammar has as anonymous tokens and may
// leave under an ERROR when one is used as a name. The modifier keywords are matched
// through their `*_modifier` node instead.
var strayKeywords = map[string]bool{
	"get": true, "set": true, "dynamic": true, "suspend": true,
}

// reparseStrayKeywords rewrites the stray keywords of tree's parse of src as names
// and parses again, round by round, until a round finds none: fixing one can expose
// the next, as `val suspend = …` does the `suspend.size` after it, with the same
// count of errors in between. The last parse is kept only when it has fewer errors
// than tree. It returns the tree kept and the source it parsed; the other trees are
// closed.
func reparseStrayKeywords(parser *sitter.Parser, src []byte, tree *sitter.Tree) (*sitter.Tree, []byte) {
	cur, curSrc := tree, src
	for round := 0; round < maxStrayKeywordRounds && cur.RootNode().HasError(); round++ {
		fixed, changed := renameStrayKeywords(cur.RootNode(), curSrc)
		if !changed {
			break
		}
		again := parser.Parse(fixed, nil)
		if again == nil {
			break
		}
		if cur != tree {
			cur.Close()
		}
		cur, curSrc = again, fixed
	}
	if cur == tree {
		return tree, src
	}
	if errorNodes(cur.RootNode()) < errorNodes(tree.RootNode()) {
		tree.Close()
		return cur, curSrc
	}
	cur.Close()
	return tree, src
}

// renameStrayKeywords returns src with each stray keyword under root written over
// with `z`s, and whether there was one.
func renameStrayKeywords(root *sitter.Node, src []byte) ([]byte, bool) {
	var spans [][2]uint
	var visit func(n *sitter.Node)
	visit = func(n *sitter.Node) {
		if !n.HasError() {
			return
		}
		if n.IsError() {
			for i := uint(0); i < n.ChildCount(); i++ {
				if c := n.Child(i); strayKeyword(c, src) {
					spans = append(spans, [2]uint{c.StartByte(), c.EndByte()})
				}
			}
		}
		for i := uint(0); i < n.ChildCount(); i++ {
			visit(n.Child(i))
		}
	}
	visit(root)
	if len(spans) == 0 {
		return src, false
	}
	out := make([]byte, len(src))
	copy(out, src)
	for _, s := range spans {
		for i := s[0]; i < s[1]; i++ {
			out[i] = 'z'
		}
	}
	return out, true
}

// strayKeyword reports whether n, a child of an ERROR node, is a soft keyword the
// grammar refused as a name: a single word, a modifier node or one of
// strayKeywords, followed by a character that cannot follow a modifier.
func strayKeyword(n *sitter.Node, src []byte) bool {
	text := string(src[n.StartByte():n.EndByte()])
	if !isWord(text) {
		return false
	}
	switch kind := n.Kind(); {
	case n.IsNamed() && strings.HasSuffix(kind, "_modifier"):
	case !n.IsNamed() && kind == text && strayKeywords[text]:
	default:
		return false
	}
	return followsName(src, n.EndByte(), text)
}

func isWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// followsName reports whether the code after a keyword ending at end reads it as a
// name: an index, a member access, an assignment or other operator, a call, or the
// end of an argument. A modifier is followed by another word or an annotation, which
// this never accepts. `suspend (`, `get(` and `set(` begin a function type and
// accessors, so a call is accepted only for the other keywords.
func followsName(src []byte, end uint, keyword string) bool {
	i := int(end)
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	if i >= len(src) {
		return false
	}
	if src[i] == '/' && i+1 < len(src) && (src[i+1] == '/' || src[i+1] == '*') {
		return false // a comment, which a modifier may stand before
	}
	switch src[i] {
	case '[', '.', '=', '+', '-', '*', '/', '%', '?', '!', ')', ',', ';':
		return true
	case '(':
		return keyword != "suspend" && keyword != "get" && keyword != "set"
	}
	return false
}
