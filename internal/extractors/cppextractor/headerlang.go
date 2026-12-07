package cppextractor

import (
	"bytes"
	"path/filepath"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
)

// The language of a bare .h header that its directory does not settle.
//
// buildHeaderLangIndex reads a .h as C unless a C++ source lies in its directory or
// above it, so a header-only C++ library is read as C, and a template's members as
// loose functions. Such a header shows what it is: a line only C++ can have, outside
// comments and directives (a template, a namespace, a class body or an access
// specifier). A header that asks which language reads it (`#ifdef __cplusplus`, a
// shader's `__METAL_VERSION__`) is written for C too, and stays C whatever it holds.

// undecidedHeader reports whether relFile is a bare header whose directory says
// nothing of its language (hdrLang: buildHeaderLangIndex).
func undecidedHeader(relFile string, hdrLang map[string]string) bool {
	return strings.ToLower(filepath.Ext(relFile)) == ".h" && hdrLang[factpath.Dir(relFile)] == ""
}

// cppOnlyWords start the lines cppOnlyLine accepts.
var cppOnlyWords = [...][]byte{[]byte("template"), []byte("namespace"), []byte("class"),
	[]byte("public:"), []byte("private:"), []byte("protected:")}

// readsAsCpp reports whether the header src is C++ by its content.
func readsAsCpp(src []byte) bool {
	candidate := false
	for _, w := range cppOnlyWords {
		candidate = candidate || bytes.Contains(src, w)
	}
	if !candidate {
		return false
	}
	isCpp, inComment := false, false
	for off := 0; off < len(src); {
		line, next := physicalLine(src, off)
		off = next
		if inComment {
			_, after, ends := bytes.Cut(line, []byte("*/"))
			if !ends {
				continue
			}
			line, inComment = after, false
		}
		line = bytes.TrimLeft(line, " \t")
		for bytes.HasPrefix(line, []byte("/*")) && !inComment {
			_, after, ends := bytes.Cut(line[2:], []byte("*/"))
			line, inComment = bytes.TrimLeft(after, " \t"), !ends
		}
		switch {
		case len(line) == 0 || inComment:
			continue
		case line[0] == '#':
			if asksLanguage(line) {
				return false
			}
			for len(line) > 0 && line[len(line)-1] == '\\' && off < len(src) {
				line, off = physicalLine(src, off)
			}
		case !isCpp:
			isCpp = cppOnlyLine(line, src[off:])
		}
		code, _, _ := bytes.Cut(line, []byte("//"))
		start := bytes.LastIndex(code, []byte("/*"))
		inComment = start >= 0 && !bytes.Contains(code[start:], []byte("*/"))
	}
	return isCpp
}

// asksLanguage reports whether a directive is a conditional on the language reading
// the header. A comparison of __cplusplus with a standard is none: only C++ makes it.
func asksLanguage(directive []byte) bool {
	word := directiveWord(directive)
	if word != "if" && word != "ifdef" && word != "ifndef" && word != "elif" {
		return false
	}
	if bytes.Contains(directive, []byte("__METAL_")) {
		return true
	}
	_, after, found := bytes.Cut(directive, []byte("__cplusplus"))
	return found && (word == "ifdef" || word == "ifndef" ||
		bytes.Contains(directive, []byte("defined")) && !bytes.ContainsAny(after, "<>"))
}

// cppOnlyLine reports whether a line of code, with rest after it, opens a template, a
// namespace or a class body, or is an access specifier.
func cppOnlyLine(line, rest []byte) bool {
	n := 0
	for n < len(line) && isIdentPart(line[n]) {
		n++
	}
	after := line[n:]
	switch string(line[:n]) {
	case "template":
		return bytes.HasPrefix(bytes.TrimLeft(after, " \t"), []byte("<"))
	case "public", "private", "protected":
		return len(after) > 0 && after[0] == ':' && !bytes.HasPrefix(after, []byte("::")) &&
			(len(after) == 1 || after[1] == ' ' || after[1] == '\t' || after[1] == '/')
	case "inline":
		return bytes.HasPrefix(bytes.TrimLeft(after, " \t"), []byte("namespace")) &&
			cppOnlyLine(bytes.TrimLeft(after, " \t"), rest)
	case "namespace":
		return opensBody(after, rest, func(c byte) bool { return c == ':' })
	case "class":
		return len(after) > 0 && (after[0] == ' ' || after[0] == '\t') &&
			opensBody(after, rest, func(c byte) bool { return bytes.IndexByte([]byte(":,<>()"), c) >= 0 })
	}
	return false
}

// opensBody reports whether head, then rest, reaches a `{` through nothing but names,
// space, line comments and the characters allowed.
func opensBody(head, rest []byte, allowed func(byte) bool) bool {
	for _, part := range [...][]byte{head, []byte("\n"), rest} {
		for i := 0; i < len(part); i++ {
			c := part[i]
			switch {
			case c == '{':
				return true
			case c == '/' && i+1 < len(part) && part[i+1] == '/':
				for i+1 < len(part) && part[i+1] != '\n' {
					i++
				}
			case isIdentPart(c) || c == ' ' || c == '\t' || c == '\r' || c == '\n' || allowed(c):
			default:
				return false
			}
		}
	}
	return false
}

// blankClassMacros blanks the export macro of each class a header names behind one
// (`class DLL_API Name {`, `struct LIB_EXPORT Name : Base`), which the grammar
// otherwise reads as a function returning `class DLL_API` whose body is the class's
// members, so they leak out as free functions or vanish. A macro is blanked only
// when it is in capitals and macros holds it as object-like; spaces replace it, so
// every line and column stays where it was.
//
// It is applied to the headers read as C++ by their content only. A header its
// directory makes C++ keeps the reading it had: elsewhere the declarations it holds
// were matched with definitions read in the same way, and reading one side only
// right splits them.
func blankClassMacros(src []byte, macros macroTable) []byte {
	var out []byte
	for off := 0; off < len(src); {
		line, next := physicalLine(src, off)
		for _, span := range classMacroSpans(line, macros) {
			if out == nil {
				out = bytes.Clone(src)
			}
			for i := off + span[0]; i < off+span[1]; i++ {
				out[i] = ' '
			}
		}
		off = next
	}
	if out == nil {
		return src
	}
	return out
}

// classMacroSpans returns the byte spans of the macros between a class key and the
// class's name on a line that opens a class (its name followed by a base list, a
// body, `final` or the end of the line).
func classMacroSpans(line []byte, macros macroTable) [][2]int {
	i := skipBlank(line, 0)
	key, i := identAt(line, i)
	if key != "class" && key != "struct" && key != "union" {
		return nil
	}
	var spans [][2]int
	for {
		start := skipBlank(line, i)
		if start == i {
			return nil
		}
		word, end := identAt(line, start)
		if word == "" {
			return nil
		}
		after := skipBlank(line, end)
		next, _ := identAt(line, after)
		if next == "" || next == "final" {
			if len(spans) == 0 || !opensClass(line[after:]) {
				return nil
			}
			return spans
		}
		if def, ok := macros[word]; !ok || def.params != nil || !isAllCapsConst(word) {
			return nil
		}
		spans = append(spans, [2]int{start, end})
		i = end
	}
}

// opensClass reports whether rest, what follows a class's name, opens its body or
// its base list: `{`, a single `:`, `final`, or nothing before the line ends.
func opensClass(rest []byte) bool {
	rest = bytes.TrimLeft(rest, " \t")
	if f, end := identAt(rest, 0); f == "final" {
		rest = bytes.TrimLeft(rest[end:], " \t")
	}
	switch {
	case len(rest) == 0, bytes.HasPrefix(rest, []byte("//")), bytes.HasPrefix(rest, []byte("/*")):
		return true
	case rest[0] == '{':
		return true
	case rest[0] == ':':
		return len(rest) == 1 || rest[1] != ':'
	}
	return false
}

// identAt returns the identifier starting at i and the offset after it, or "" and i.
func identAt(line []byte, i int) (string, int) {
	if i >= len(line) || !isIdentStart(line[i]) {
		return "", i
	}
	end := i
	for end < len(line) && isIdentPart(line[end]) {
		end++
	}
	return string(line[i:end]), end
}

// skipBlank returns the offset of the first byte at or after i that is no space or tab.
func skipBlank(line []byte, i int) int {
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i
}

// blankNamespaceMacros rewrites each line that is only a macro opening or closing
// a namespace (`RAPIDJSON_NAMESPACE_BEGIN` for `namespace rapidjson {`, its `}`).
// The grammar reads the bare name as the start of a declaration and loses the
// namespace after it and everything inside. The macro must be object-like and
// macros must define it as nothing but namespace openings, or nothing but closing
// braces. Its expansion replaces it, padded with spaces, so every line stays where
// it was and the declarations inside are named in their namespace. When one
// opening's expansion is longer than its name, every such line in the file is
// blanked instead, which keeps the braces balanced and reads the declarations
// without the namespace. Applied where blankClassMacros is.
func blankNamespaceMacros(src []byte, macros macroTable) []byte {
	type site struct {
		start, end int
		text       string
	}
	var sites []site
	fits := true
	for off := 0; off < len(src); {
		line, next := physicalLine(src, off)
		start := skipBlank(line, 0)
		word, end := identAt(line, start)
		rest := bytes.TrimSpace(line[end:])
		if word != "" && (len(rest) == 0 || bytes.HasPrefix(rest, []byte("//"))) {
			if text, ok := namespaceExpansion(macros, word); ok {
				sites = append(sites, site{off + start, off + end, text})
				fits = fits && len(text) <= end-start
			}
		}
		off = next
	}
	if len(sites) == 0 {
		return src
	}
	out := bytes.Clone(src)
	for _, st := range sites {
		for i := st.start; i < st.end; i++ {
			out[i] = ' '
		}
		if fits {
			copy(out[st.start:], st.text)
		}
	}
	return out
}

// namespaceMacro reports whether macros define name, object-like, as one or more
// namespace openings (`namespace a { namespace b {`) or one or more closing braces.
func namespaceMacro(macros macroTable, name string) bool {
	_, ok := namespaceExpansion(macros, name)
	return ok
}

// namespaceExpansion is the text a namespace macro stands for, with each namespace
// name that is itself an object-like macro of a qualified name replaced by it
// (`namespace RAPIDJSON_NAMESPACE {` is `namespace rapidjson {`).
func namespaceExpansion(macros macroTable, name string) (string, bool) {
	def, ok := macros[name]
	if !ok || def.params != nil || def.variadic {
		return "", false
	}
	body := strings.TrimSpace(def.body)
	if body == "" {
		return "", false
	}
	if strings.Trim(body, "} \t") == "" {
		return body, true
	}
	var text []string
	for body != "" {
		rest, ok := strings.CutPrefix(body, "namespace")
		if !ok || rest == "" || rest[0] != ' ' && rest[0] != '\t' {
			return "", false
		}
		ns, after, ok := strings.Cut(rest, "{")
		if !ok {
			return "", false
		}
		ns = strings.TrimSpace(ns)
		if inner, ok := macros[ns]; ok && inner.params == nil && !inner.variadic && qualifiedName(strings.TrimSpace(inner.body)) {
			ns = strings.TrimSpace(inner.body)
		}
		if !qualifiedName(ns) {
			return "", false
		}
		text = append(text, "namespace "+ns+" {")
		body = strings.TrimSpace(after)
	}
	return strings.Join(text, " "), true
}

// qualifiedName reports whether s is identifiers joined by `::`.
func qualifiedName(s string) bool {
	for _, part := range strings.Split(s, "::") {
		if word, end := identAt([]byte(part), 0); word == "" || end != len(part) {
			return false
		}
	}
	return true
}
