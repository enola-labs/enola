package cppextractor

import (
	"bytes"
	"regexp"
	"slices"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A function the parser flattened.
//
// A preprocessor conditional inside an expression (`if (a || #if X b || #endif c)`),
// or an `else if` behind one, cannot be parsed. When a file-scope macro call or a
// later definition then keeps recovery from closing the function, it gives up on the
// definition: from the function's specifiers to the end of the file is one ERROR node
// that holds the declarator, a bare `{` and the statements as siblings. The function
// has no symbol, and file-scope code after it reads as the error's debris.
//
// Both halves parse when they are apart. The function's own text alone gives a
// function_definition, since nothing follows it to recover into, and the file with
// that text blanked parses as if the function were not there. recoverFlattened does
// that split. It takes only text that is a whole function: its `{` opens a block at
// file scope (fileBlocks) which no line starting with `}` closes earlier, and its
// text alone parses as that one definition, or does with each conditional's first
// branch only.

// maxFlattenedRounds bounds how often a file is parsed again: blanking one function
// may show another that its error region hid.
const maxFlattenedRounds = 4

// recoveredTree is a parse of src with everything blanked but one function.
type recoveredTree struct {
	tree *sitter.Tree
	def  *sitter.Node
}

// recoverFlattened takes the functions of tree that the parser flattened out of it:
// the tree to walk for the rest of the file, each function's own parse, and what that
// tree lost of the type declarations an earlier one held (keptTypes). All keep src's
// offsets. A tree that another replaces is closed unless a type is kept in it.
func (w *astWalker) recoverFlattened(parser *sitter.Parser, tree *sitter.Tree) (*sitter.Tree, []recoveredTree, []keptTypes) {
	var out []recoveredTree
	var kept []keptTypes
	var blocks map[uint]uint
	src := w.src
	for range maxFlattenedRounds {
		root := tree.RootNode()
		if !root.HasError() {
			break
		}
		var found []flattenedFunction
		if kindOf(w.kinds, root) == "ERROR" {
			found = w.flattenedIn(root, childrenOf(root), found)
		}
		found = w.flattenedFunctions(root, found)
		if len(found) == 0 {
			break
		}
		if blocks == nil {
			blocks = fileBlocks(w.src, w.lang)
		}
		rest := src
		var round []recoveredTree
		for _, f := range found {
			end, ok := blocks[f.brace]
			if !ok || closesEarlier(w.src[f.brace:end]) {
				continue
			}
			only := blank(w.src, 0, f.comments)
			copy(only[end+1:], blank(w.src, end+1, uint(len(w.src)))[end+1:])
			r, ok := w.parseSole(parser, only, f.start, end+1)
			if !ok {
				keepFirstBranches(only[f.start : end+1])
				r, ok = w.parseSole(parser, only, f.start, end+1)
			}
			if !ok {
				continue
			}
			round = append(round, r)
			rest = blank(rest, f.start, end+1)
		}
		if len(round) == 0 {
			break
		}
		out = append(out, round...)
		next := parser.Parse(rest, nil)
		if next == nil {
			break
		}
		if w.definitions(next.RootNode(), nil) < w.definitions(root, round) {
			next.Close() // recovery took another turn and lost some of the rest
			break
		}
		if lost := w.lostTypes(root, next.RootNode(), round); len(lost) > 0 {
			kept = append(kept, keptTypes{tree, lost})
		} else {
			tree.Close()
		}
		tree, src = next, rest
	}
	return tree, out, kept
}

// keptTypes are the type declarations of a tree that the tree parsed next lost:
// blanking a function can turn the code beside it into an error's debris.
type keptTypes struct {
	tree  *sitter.Tree
	nodes []sitter.Node
}

// lostTypes lists the type declarations at file scope in before, outside the
// functions taken out of it, whose name after declares no type by. One the parser had
// to recover inside is left out.
func (w *astWalker) lostTypes(before, after *sitter.Node, without []recoveredTree) []sitter.Node {
	var lost []sitter.Node
	var names map[string]bool
	w.fileTypeDecls(before, false, func(n *sitter.Node, name string) {
		if n.HasError() || slices.ContainsFunc(without, func(r recoveredTree) bool {
			return r.def.StartByte() <= n.StartByte() && n.StartByte() < r.def.EndByte()
		}) {
			return
		}
		if names == nil {
			names = map[string]bool{}
			w.fileTypeDecls(after, false, func(_ *sitter.Node, name string) { names[name] = true })
		}
		if !names[name] {
			lost = append(lost, *n)
		}
	})
	return lost
}

// fileTypeDecls calls visit for the typedefs, aliases and defined classes, structs,
// unions and enums that walkDecl would reach under node without entering a namespace.
func (w *astWalker) fileTypeDecls(node *sitter.Node, debris bool, visit func(n *sitter.Node, name string)) {
	children := childrenOf(node)
	for i := range children {
		child := &children[i]
		switch kind := kindOf(w.kinds, child); kind {
		case "type_definition":
			if !debris {
				visit(child, declaratorLeafName(w.kinds, child.ChildByFieldName("declarator"), w.src))
			}
		case "alias_declaration", "class_specifier", "struct_specifier", "union_specifier", "enum_specifier":
			name := child.ChildByFieldName("name")
			if name != nil && (kind == "alias_declaration" && !debris || child.ChildByFieldName("body") != nil) {
				visit(child, simpleTypeName(name, w.src))
			}
		case "declaration":
			if !debris {
				if typ := child.ChildByFieldName("type"); typ != nil && typ.ChildByFieldName("body") != nil {
					w.fileTypeDecls(child, false, visit)
				}
			}
		case "ERROR":
			w.fileTypeDecls(child, true, visit)
		case "preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_elifdef":
			w.fileTypeDecls(child, debris, visit)
		case "linkage_specification":
			w.fileTypeDecls(findChildByKind(w.kinds, child, "declaration_list"), false, visit)
		}
	}
}

// definitions counts the function definitions under node that walkDecl would reach at
// file scope, without those that lie in one of the functions taken out of it.
func (w *astWalker) definitions(node *sitter.Node, without []recoveredTree) int {
	n := 0
	children := childrenOf(node)
	for i := range children {
		child := &children[i]
		switch kindOf(w.kinds, child) {
		case "function_definition":
			taken := slices.ContainsFunc(without, func(r recoveredTree) bool {
				return r.def.StartByte() <= child.StartByte() && child.StartByte() < r.def.EndByte()
			})
			if !taken && !w.isMisreadStatement(child, false) {
				n++
			}
		case "ERROR", "preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_elifdef",
			"linkage_specification", "declaration_list", "namespace_definition":
			n += w.definitions(child, without)
		}
	}
	return n
}

// flattenedFunction is one candidate: where its first specifier and the comment run
// above it start, and its `{`.
type flattenedFunction struct{ comments, start, brace uint }

// flattenedFunctions finds the function declarators that an ERROR node at file scope
// (a preprocessor guard or an extern "C" block included) holds directly before a `{`.
func (w *astWalker) flattenedFunctions(node *sitter.Node, out []flattenedFunction) []flattenedFunction {
	children := childrenOf(node)
	for i := range children {
		child := &children[i]
		switch kindOf(w.kinds, child) {
		case "ERROR":
			out = w.flattenedIn(child, childrenOf(child), out)
			out = w.flattenedFunctions(child, out)
		case "preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_elifdef",
			"linkage_specification":
			if child.HasError() {
				out = w.flattenedFunctions(child, out)
			}
		case "declaration_list":
			if kindOf(w.kinds, node) == "linkage_specification" && child.HasError() {
				out = w.flattenedFunctions(child, out)
			}
		}
	}
	return out
}

// childrenOf lists node's children. Child(i) counts from the first one, which is
// quadratic over the hundreds of thousands an ERROR node of table data holds.
func childrenOf(node *sitter.Node) []sitter.Node {
	if node == nil || node.ChildCount() == 0 {
		return nil
	}
	cursor := node.Walk()
	defer cursor.Close()
	return node.Children(cursor)
}

func (w *astWalker) flattenedIn(node *sitter.Node, children []sitter.Node, out []flattenedFunction) []flattenedFunction {
	for i := 1; i+1 < len(children); i++ {
		if kindOf(w.kinds, findDeclarator(w, &children[i])) != "function_declarator" {
			continue
		}
		open := i + 1
		for open < len(children) && kindOf(w.kinds, &children[open]) == "comment" {
			open++
		}
		if open >= len(children) || kindOf(w.kinds, &children[open]) != "{" {
			continue
		}
		first := w.firstSpecifier(children, i)
		if first == i {
			continue
		}
		f := flattenedFunction{start: children[first].StartByte(), brace: children[open].StartByte()}
		above := node.PrevSibling()
		if first > 0 {
			above = &children[first-1]
		}
		f.comments = f.start
		for above != nil && kindOf(w.kinds, above) == "comment" {
			before := above.PrevSibling()
			if before != nil && kindOf(w.kinds, before) != "comment" && before.EndPosition().Row == above.StartPosition().Row {
				break // trails the code before it
			}
			f.comments = above.StartByte()
			above = before
		}
		out = append(out, f)
	}
	return out
}

// firstSpecifier is the index of the first of the specifiers written before
// children[i], their declarator, or i when no type is among them.
func (w *astWalker) firstSpecifier(children []sitter.Node, i int) int {
	first, typed := i, false
	for first > 0 {
		switch child := &children[first-1]; kindOf(w.kinds, child) {
		case "primitive_type", "type_identifier", "sized_type_specifier", "struct_specifier",
			"union_specifier", "enum_specifier", "macro_type_specifier", "qualified_identifier", "template_type":
			typed = true
		case "storage_class_specifier", "type_qualifier", "attribute_specifier":
		case "ERROR": // an attribute macro between the specifiers: `static int __init f()`
			if child.ChildCount() != 1 || kindOf(w.kinds, child.Child(0)) != "identifier" {
				return specifiersFrom(first, i, typed)
			}
		default:
			return specifiersFrom(first, i, typed)
		}
		first--
	}
	return specifiersFrom(first, i, typed)
}

func specifiersFrom(first, i int, typed bool) int {
	if !typed {
		return i
	}
	return first
}

// findDeclarator steps from a pointer or reference declarator to what it declares.
func findDeclarator(w *astWalker, node *sitter.Node) *sitter.Node {
	for node != nil {
		switch kindOf(w.kinds, node) {
		case "pointer_declarator":
			node = node.ChildByFieldName("declarator")
		case "reference_declarator":
			node = referencedDeclarator(w.kinds, node)
		default:
			return node
		}
	}
	return nil
}

// parseSole parses src, which holds only the function from start to end.
func (w *astWalker) parseSole(parser *sitter.Parser, src []byte, start, end uint) (recoveredTree, bool) {
	tree := parser.Parse(src, nil)
	if tree == nil {
		return recoveredTree{}, false
	}
	if def := w.soleDefinition(tree.RootNode(), start, end); def != nil {
		return recoveredTree{tree, def}, true
	}
	tree.Close()
	return recoveredTree{}, false
}

// keepFirstBranches blanks, in place, the conditional directives of text and every
// branch but the first of each (the second of an `#if 0`): one configuration, for a
// function that none of the branches together parse as.
func keepFirstBranches(text []byte) {
	type cond struct{ outer, taken bool } // outer: the code around it is kept
	var conds []cond
	keep := true
	for off := 0; off < len(text); {
		start := off
		line, next := physicalLine(text, off)
		off = next
		directive := startsDirective(line)
		for directive && len(line) > 0 && line[len(line)-1] == '\\' && off < len(text) {
			line, off = physicalLine(text, off)
		}
		if directive {
			head := bytes.TrimSpace(text[start:off])
			switch directiveWord(head) {
			case "if", "ifdef", "ifndef":
				conds = append(conds, cond{keep, !bytes.Equal(bytes.Join(bytes.Fields(head), nil), []byte("#if0"))})
				keep = keep && conds[len(conds)-1].taken
			case "else", "elif", "elifdef", "elifndef":
				if n := len(conds); n > 0 {
					keep = conds[n-1].outer && !conds[n-1].taken
					conds[n-1].taken = true
				}
			case "endif":
				if n := len(conds); n > 0 {
					keep = conds[n-1].outer
					conds = conds[:n-1]
				}
			default:
				directive = false // a #define or the like stays
			}
		}
		if !directive && keep {
			continue
		}
		for i := start; i < off; i++ {
			if text[i] != '\n' {
				text[i] = ' '
			}
		}
	}
}

// soleDefinition is the function definition that is all of root from start to end,
// or nil when the text is anything else.
func (w *astWalker) soleDefinition(root *sitter.Node, start, end uint) *sitter.Node {
	var def *sitter.Node
	for i := uint(0); i < root.ChildCount(); i++ {
		child := root.Child(i)
		switch kindOf(w.kinds, child) {
		case "comment":
		case "function_definition":
			if def != nil {
				return nil
			}
			def = child
		default:
			return nil
		}
	}
	if def == nil || def.StartByte() != start || def.EndByte() != end ||
		findFunctionDeclarator(w.kinds, def.ChildByFieldName("declarator")) == nil || w.isMisreadStatement(def, false) {
		return nil
	}
	return def
}

// blank copies src with the bytes from start to end made spaces, newlines kept.
func blank(src []byte, start, end uint) []byte {
	out := bytes.Clone(src)
	for i := start; i < end; i++ {
		if out[i] != '\n' {
			out[i] = ' '
		}
	}
	return out
}

// closesEarlier reports whether a line of block, which runs from its `{` to just
// before its `}`, starts with `}`: the braces the scan counted are not the ones the
// source means.
func closesEarlier(block []byte) bool { return bytes.Contains(block, []byte("\n}")) }

var (
	cplusplusGuard = regexp.MustCompile(`^#[ \t]*if(def[ \t]+|[ \t]+defined[ \t]*\(?[ \t]*)__cplusplus`)
	externLinkage  = regexp.MustCompile(`extern[ \t]*"[^"]*"[ \t\r\n]*$`)
)

// fileBlocks maps the `{` of each brace block at file scope to its `}`. The branches
// of a preprocessor conditional each start at the depth its #if was reached at, and
// the code after it goes on from where the first branch ended. The braces of an
// `extern "C"` block do not count, nor in C anything under __cplusplus.
func fileBlocks(src []byte, lang string) map[uint]uint {
	type branch struct {
		depth, after int
		skip         bool
	}
	out := map[uint]uint{}
	var conds []branch
	var open []uint // the `{` at file scope not closed yet, one per branch that has one
	depth, transparent, skipping := 0, 0, 0
	lineStart := true
	for i := 0; i < len(src); {
		switch c := src[i]; {
		case c == '\n':
			lineStart = true
			i++
			continue
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			i++
			continue
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := bytes.Index(src[i+2:], []byte("*/"))
			if end < 0 {
				return out
			}
			i += end + 4
			continue
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			_, i = physicalLine(src, i)
			lineStart = true
			continue
		case c == '#' && lineStart:
			start := i
			for {
				line, next := physicalLine(src, i)
				i = next
				if len(line) == 0 || line[len(line)-1] != '\\' || i >= len(src) {
					break
				}
			}
			directive := src[start:i]
			switch word := directiveWord(directive); word {
			case "if", "ifdef", "ifndef":
				b := branch{depth: depth, skip: lang == langC && cplusplusGuard.Match(directive)}
				if b.skip {
					skipping++
				}
				conds = append(conds, b)
			case "else", "elif", "elifdef", "elifndef":
				if len(conds) == 0 {
					break
				}
				b := &conds[len(conds)-1]
				if b.skip {
					b.skip = false
					skipping--
				} else if b.after == 0 {
					b.after = depth + 1
				}
				depth = b.depth
			case "endif":
				if len(conds) == 0 {
					break
				}
				b := conds[len(conds)-1]
				conds = conds[:len(conds)-1]
				if b.skip {
					skipping--
				}
				if b.after > 0 {
					depth = b.after - 1
				}
			}
			lineStart = true
			continue
		case c == '"' || c == '\'':
			lineStart = false
			if c == '\'' && i > 0 && isIdentPart(src[i-1]) && src[i-1] != 'L' && src[i-1] != 'u' && src[i-1] != 'U' {
				i++ // a digit separator
				continue
			}
			j := i + 1
			for j < len(src) && src[j] != c && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			i = j + 1
			continue
		case skipping > 0:
		case c == '{':
			if depth == 0 && externLinkage.Match(src[max(0, i-40):i]) {
				transparent++
				break
			}
			if depth == 0 {
				open = append(open, uint(i))
			}
			depth++
		case c == '}':
			if depth == 0 {
				if transparent > 0 {
					transparent--
				}
				break
			}
			if depth--; depth == 0 {
				for _, o := range open {
					out[o] = uint(i)
				}
				open = open[:0]
			}
		}
		lineStart = false
		i++
	}
	return out
}

// directiveWord is the name of the preprocessor directive that line holds.
func directiveWord(line []byte) string {
	word := bytes.TrimLeft(line[1:], " \t")
	n := 0
	for n < len(word) && isIdentPart(word[n]) {
		n++
	}
	return string(word[:n])
}
