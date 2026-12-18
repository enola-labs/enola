package cppextractor

import (
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Overloads share one name, and so one id, as they do in every other extractor:
// the id is (repo, kind, name, file), and facts.PropDeclHash (set by the store, from
// the declaration's own lines) says which declaration of a shared id is meant. The
// signature below is not part of any name. It decides only whether a prototype and a
// definition are one declaration (dedupeSymbols).

// callableSignature records the parameter types and trailing qualifiers of a callable
// and its parameter count.
func (w *astWalker) callableSignature(f *facts.Fact, node, declarator *sitter.Node) {
	params := declarator.ChildByFieldName("parameters")
	if params == nil {
		return
	}
	var types []string
	variadic := false
	optional := 0
	for i := range params.ChildCount() {
		if nodeText(params.Child(i), w.src) == "..." {
			variadic = true
		}
	}
	packRecorded := false
	for i := range params.NamedChildCount() {
		p := params.NamedChild(i)
		if kindOf(w.kinds, p) == "comment" {
			continue
		}
		text := nodeText(p, w.src)
		if strings.Contains(text, "...") {
			packRecorded = true
		}
		if d := p.ChildByFieldName("default_value"); d != nil {
			optional++
			text = string(w.src[p.StartByte():d.StartByte()])
			text = strings.TrimSuffix(strings.TrimSpace(text), "=")
		}
		if d := p.ChildByFieldName("declarator"); d != nil {
			if leaf := declaratorLeafName(w.kinds, d, w.src); leaf != "" {
				// Remove the parameter identifier, retaining pointer/reference/array
				// declarators. An unnamed parameter already consists of its type.
				text = removeCppParameterName(text, leaf)
			}
		}
		text = normalizeCppSignature(text)
		if text == "void" && params.NamedChildCount() == 1 {
			continue
		}
		types = append(types, text)
	}
	if variadic && !packRecorded {
		types = append(types, "...")
	}
	trailing := string(w.src[params.EndByte():declarator.EndByte()])
	words := strings.Fields(trailing)
	kept := words[:0]
	for _, word := range words {
		if word != "override" && word != "final" {
			kept = append(kept, word)
		}
	}
	signature := "(" + strings.Join(types, ",") + ")" + normalizeCppSignature(strings.Join(kept, " "))
	if parent := node.Parent(); parent != nil && kindOf(w.kinds, parent) == "template_declaration" {
		if p := findChildByKind(w.kinds, parent, "template_parameter_list"); p != nil {
			signature += normalizeCppSignature(nodeText(p, w.src))
		}
	}
	f.SetProp("signature", signature)
	f.SetProp("parameter_count", len(types))
	// The fewest arguments a call can pass, where that is not parameter_count: some
	// have defaults, or the list ends in `...` or a pack, which also takes any more.
	// The analyzer matches an in-loop call to an overload by its argument count.
	required := len(types) - optional
	if variadic || packRecorded {
		required--
		f.SetProp("parameter_variadic", true)
	}
	if required != len(types) {
		f.SetProp("parameter_min", max(required, 0))
	}
}

// normalizeCppSignature collapses runs of whitespace to one space and drops the
// space beside `* & , < > ( ) [ ]` and `::`, in one pass.
func normalizeCppSignature(s string) string {
	// punct reports whether the byte at i is one of those tokens; a colon only as
	// half of `::`.
	punct := func(i int) bool {
		switch s[i] {
		case '*', '&', ',', '<', '>', '(', ')', '[', ']':
			return true
		case ':':
			return i+1 < len(s) && s[i+1] == ':' || i > 0 && s[i-1] == ':'
		}
		return false
	}
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' }
	out := make([]byte, 0, len(s))
	pending, lastPunct := false, false
	for i := 0; i < len(s); i++ {
		if space(s[i]) {
			pending = len(out) > 0
			continue
		}
		p := punct(i)
		if pending && !p && !lastPunct {
			out = append(out, ' ')
		}
		pending = false
		out = append(out, s[i])
		lastPunct = p
	}
	return string(out)
}

func removeCppParameterName(text, name string) string {
	// Names are tokens, so `n` cannot be removed from a type such as `unsigned`.
	for end := len(text); end > 0; {
		i := strings.LastIndex(text[:end], name)
		if i < 0 {
			break
		}
		identifier := func(c byte) bool {
			return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		}
		if (i == 0 || !identifier(text[i-1])) && (i+len(name) == len(text) || !identifier(text[i+len(name)])) {
			return text[:i] + text[i+len(name):]
		}
		end = i
	}
	return text
}

func cppCallable(f facts.Fact) bool {
	return f.Kind == facts.KindSymbol && (f.PropString("symbol_kind") == facts.SymbolFunc || f.PropString("symbol_kind") == facts.SymbolMethod)
}

// cppInternalName reports a name file-qualified for internal linkage
// (internallinkage.go): its identity is already one file's.
func cppInternalName(name string) bool {
	_, ok := splitInternal(name)
	return ok
}

// cppMacroShape is what a macro written as a parameter looks like. The spelling is
// no evidence of one: ID may be a struct, so a name counts as a macro only where the
// caller knows the project defines it and declares no type of that name (isMacro).
var cppMacroShape = regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)

// cppSignatureParts splits "(a,b<c,d>)const" into its parameters and what follows.
func cppSignatureParts(signature string) (params []string, rest string) {
	if !strings.HasPrefix(signature, "(") {
		return nil, signature
	}
	depth, start := 0, 1
	for i := 0; i < len(signature); i++ {
		switch signature[i] {
		case '(', '<', '[':
			depth++
		case '>', ']':
			depth--
		case ')':
			depth--
			if depth == 0 {
				if i > start || len(params) > 0 {
					params = append(params, signature[start:i])
				}
				return params, signature[i+1:]
			}
		case ',':
			if depth == 1 {
				params = append(params, signature[start:i])
				start = i + 1
			}
		}
	}
	return params, ""
}

// cppSignaturesCompatible reports whether a prototype and a definition can be one
// declaration though their parameters are spelled differently: an alias, a tag
// (`struct Element` for `Element`), or a macro that stands for the parameter list or
// one parameter, on evidence that it is one (isMacro). Two builtin or otherwise
// distinct types never are: f(int) and f(double) are overloads whatever else they
// share, and so are f(ID) and f(double) where ID is a declared struct.
func cppSignaturesCompatible(a, b string, isMacro func(string) bool) bool {
	macro := func(p string) bool { return cppMacroShape.MatchString(p) && isMacro(p) }
	pa, ra := cppSignatureParts(a)
	pb, rb := cppSignatureParts(b)
	if len(pa) == 1 && macro(pa[0]) || len(pb) == 1 && macro(pb[0]) {
		return true // a macro expands to the whole list, and to any number of parameters
	}
	if len(pa) != len(pb) || ra != rb {
		return false
	}
	canon := func(p string) string {
		for _, tag := range []string{"struct ", "class ", "enum ", "union ", "typename "} {
			p = strings.ReplaceAll(p, tag, "")
		}
		return p
	}
	for i := range pa {
		if canon(pa[i]) == canon(pb[i]) || macro(pa[i]) || macro(pb[i]) {
			continue
		}
		return false
	}
	return true
}
