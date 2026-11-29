package cppextractor

import (
	sitter "github.com/enola-labs/enola/internal/treesitter"
	c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	cpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
)

// queryDeclarations returns the declaration nodes inside body, matched by
// tree-sitter rather than by a Go walk of the subtree. See tsutil.QueryNodes for
// why the walk it replaced was expensive.
func queryDeclarations(lang string, body *sitter.Node) []*sitter.Node {
	grammar := cpp.Language()
	if lang == langC {
		grammar = c.Language()
	}
	return tsutil.QueryNodes(lang, sitter.NewLanguage(grammar), "(declaration) @d", body)
}

// Error recovery can absorb the next class into a conditional member region.
// Bound that walk by the source's balanced class braces, ignoring literal,
// comment and macro-definition contents already identified by the grammar.
func (w *astWalker) classBodyEnd(body *sitter.Node) uint {
	if body == nil {
		return 0
	}
	if !body.HasError() {
		return body.EndByte()
	}
	grammar := cpp.Language()
	pattern := "[(comment) (string_literal) (char_literal) (preproc_def) (preproc_function_def) (raw_string_literal)] @opaque"
	if w.lang == langC {
		grammar = c.Language()
		pattern = "[(comment) (string_literal) (char_literal) (preproc_def) (preproc_function_def)] @opaque"
	}
	opaque := map[uint]uint{}
	for _, n := range tsutil.QueryNodes(w.lang, sitter.NewLanguage(grammar), pattern, body) {
		opaque[n.StartByte()] = n.EndByte()
	}
	depth := 0
	for i := body.StartByte(); i < body.EndByte(); i++ {
		if end := opaque[i]; end > i {
			i = end - 1
			continue
		}
		switch w.src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return body.EndByte()
}
