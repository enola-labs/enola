package facts

import "strings"

// signatureLimit caps a signature. One longer than this has a default value or a type
// written out at length, and its opening says which declaration it is.
const signatureLimit = 2 << 10

// Signature returns the text of the declaration on lines start..end of src up to its
// body, on one line. python says the body opens with a colon, not a brace. A trailing
// comma before a closing bracket, left by a list broken across lines, is dropped.
//
// It reads text, not a tree. It skips leading annotation lines, then reads on while the
// declaration is open: inside brackets, or into a next line that continues it (`throws`,
// `where`, `->`, an opening brace). It stops at the body's opener outside brackets: a
// brace, `=>`, a ` = ` after the parameters, or for Python a colon after them. A brace
// inside a return type written out as an object type stops it early. It returns ""
// when the span is not inside src.
func Signature(src []byte, start, end int, python bool) string {
	if end >= start+maxSignatureLines {
		end = start + maxSignatureLines - 1
	}
	lines, ok := NormalizedLines(src, start, end)
	if !ok || len(lines) == 0 {
		return ""
	}
	first := 0
	for first < len(lines)-1 && isAnnotationLine(lines[first]) {
		// An annotation whose arguments run on is one annotation until they close.
		for depth := bracketDepth(lines[first]); depth > 0 && first < len(lines)-1; depth += bracketDepth(lines[first]) {
			first++
		}
		first++
	}
	if first >= len(lines) {
		return ""
	}
	var joined string
	depth := 0
	for i := first; i < len(lines); i++ {
		line := lines[i]
		if joined == "" {
			joined = line
		} else {
			joined += " " + line
		}
		if cut := cutBody(joined, python); len(cut) < len(joined) {
			return tidySignature(cut)
		}
		depth += bracketDepth(line)
		if depth > 0 {
			continue
		}
		if strings.HasSuffix(line, ";") || i+1 == len(lines) || !continues(joined, line, lines[i+1]) {
			break
		}
	}
	return tidySignature(joined)
}

// continueWords open a line that carries on the declaration above it.
var continueWords = []string{"{", "=>", "=", ":", "->", ")", "]", ",", ".", "|", "&", "throws ", "where", "extends ", "implements ", "with ", "requires "}

// continueEnds close a line that the next one carries on.
var continueEnds = []string{",", "(", "[", "->", ":", "=>", "=", "|", "&", "+", "where"}

// continues reports whether next carries on a declaration that, as far as line, is
// complete: it starts with a word or an opener that continues one, line ends with a
// token that wants more, or no parameters have been seen yet and next brings them (a C
// return type on its own line).
func continues(joined, line, next string) bool {
	for _, w := range continueWords {
		if strings.HasPrefix(next, w) {
			return true
		}
	}
	for _, e := range continueEnds {
		if strings.HasSuffix(line, e) {
			return true
		}
	}
	return !strings.Contains(joined, "(") && strings.Contains(next, "(")
}

// bracketDepth is how many more parentheses and brackets line opens than it closes.
func bracketDepth(line string) int {
	n := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '(', '[':
			n++
		case ')', ']':
			n--
		}
	}
	return n
}

// cutBody cuts a joined signature at the opener of its body, outside parentheses and
// brackets: the first brace, `=>`, or ` = ` after the parameters; for Python the first
// colon after the parameters.
func cutBody(sig string, python bool) string {
	depth, params := 0, false
	for i := 0; i < len(sig); i++ {
		switch c := sig[i]; c {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
			if depth == 0 && c == ')' {
				params = true
			}
		case '{':
			if depth == 0 && !python {
				return sig[:i]
			}
		case '=':
			if depth != 0 || python {
				break
			}
			if strings.HasPrefix(sig[i:], "=>") {
				return sig[:i]
			}
			// A lone `=` after the parameters: `fun f() = x`, `T F() => x` has gone by.
			if params && i > 0 && sig[i-1] == ' ' && i+1 < len(sig) && sig[i+1] == ' ' {
				return sig[:i]
			}
		case ':':
			// `class A:` has no parameters; a colon in `->` or `:=` is no opener.
			if depth == 0 && python && (params || strings.HasPrefix(sig, "class ")) {
				return sig[:i]
			}
		}
	}
	return sig
}

// tidySignature drops the opener's leftovers from the end of a signature, closes the
// gaps that joining lines left inside brackets, and caps its length.
func tidySignature(sig string) string {
	sig = strings.TrimSpace(sig)
	for {
		trimmed := sig
		for _, end := range []string{"{", ":", ";", "=>", "=", ","} {
			trimmed = strings.TrimSpace(strings.TrimSuffix(trimmed, end))
		}
		if trimmed == sig {
			break
		}
		sig = trimmed
	}
	sig = strings.Join(strings.Fields(sig), " ")
	for _, gap := range [][2]string{{"( ", "("}, {" )", ")"}, {"[ ", "["}, {" ]", "]"}, {",)", ")"}, {",]", "]"}} {
		sig = strings.ReplaceAll(sig, gap[0], gap[1])
	}
	if len(sig) <= signatureLimit {
		return sig
	}
	cut := strings.LastIndexByte(sig[:signatureLimit+1], ' ')
	if cut <= 0 {
		cut = signatureLimit
		for cut > 0 && sig[cut]&0xC0 == 0x80 {
			cut--
		}
	}
	return strings.TrimRight(sig[:cut], " ") + "..."
}
