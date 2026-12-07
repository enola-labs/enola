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
