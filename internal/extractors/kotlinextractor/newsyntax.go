package kotlinextractor

// Syntax newer than the grammar. Kotlin 2 added forms the grammar does not know, and
// one of them anywhere in a file can turn the whole file into one ERROR node, so
// every declaration in it is lost:
//
//	@Value($$"${server.port}") val port: Int   // a multi-dollar string (2.2)
//	val groups: Array<KClass<*>> = []          // an empty collection literal
//	fun save(m: Map<String, Dto,>)             // a trailing comma in type arguments
//	is Proxy if p.ready() -> p.load()          // a guard in a when entry (2.1)
//
// rewriteNewSyntax writes each such form over with one the grammar reads, keeping
// every byte offset, like the other recovery rewrites (sameline.go). The forms are
// rewritten together: a file holding two of them stays one ERROR node until both
// are gone, and a rewrite is kept only when it lowers the error count.

// rewriteNewSyntax applies every new-syntax rewrite to a copy of src.
func rewriteNewSyntax(src []byte) ([]byte, bool) {
	out := make([]byte, len(src))
	copy(out, src)
	changed := false
	scanKotlinCode(src, func(i int) int {
		if n := blankMultiDollarString(src, out, i); n > 0 {
			changed = true
			return n
		}
		if n := emptyCollectionLiteral(src, out, i); n > 0 {
			changed = true
			return n
		}
		if trailingTypeArgumentComma(src, i) {
			out[i] = ' '
			changed = true
		}
		if whenGuard(src, i) {
			out[i], out[i+1] = ',', ' '
			changed = true
			return 2
		}
		return 0
	})
	return out, changed
}

// scanKotlinCode calls at for each byte of src outside comments and string
// literals, in order. at returns how many bytes it consumed (0 for none), so it
// can take a string of its own; the scan resumes after them.
func scanKotlinCode(src []byte, at func(i int) int) {
	for i := 0; i < len(src); i++ {
		if n := at(i); n > 0 {
			i += n - 1
			continue
		}
		switch {
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '/':
			for i+1 < len(src) && src[i+1] != '\n' {
				i++
			}
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			i += 2
			for i+1 < len(src) && (src[i] != '*' || src[i+1] != '/') {
				i++
			}
			i++
		case src[i] == '"':
			i = kotlinStringEnd(src, i) - 1
		case src[i] == '\'':
			for i++; i < len(src) && src[i] != '\'' && src[i] != '\n'; i++ {
				if src[i] == '\\' {
					i++
				}
			}
		}
	}
}

// kotlinStringEnd returns the offset just past the string literal opening at i,
// raw (`"""`) or not.
func kotlinStringEnd(src []byte, i int) int {
	if i+2 < len(src) && src[i+1] == '"' && src[i+2] == '"' {
		j := i + 3
		for j+2 < len(src) && (src[j] != '"' || src[j+1] != '"' || src[j+2] != '"') {
			j++
		}
		// A raw string may end in more quotes than three: the last three close it.
		j += 3
		for j < len(src) && src[j] == '"' {
			j++
		}
		return min(j, len(src))
	}
	j := i + 1
	for j < len(src) && src[j] != '"' && src[j] != '\n' {
		if src[j] == '\\' {
			j++
		}
		j++
	}
	return min(j+1, len(src))
}

// blankMultiDollarString rewrites a multi-dollar string starting at i (`$$"…"`,
// `$$$"""…"""`) and returns how many bytes it spans, or 0 when none starts there.
// The prefix becomes blanks and every `$` inside the string a blank: in such a
// string `${x}` is text, which the grammar would read as an interpolation of an
// expression that may not parse. The literal stays a string literal.
func blankMultiDollarString(src, out []byte, i int) int {
	if src[i] != '$' || (i > 0 && (isKotlinIdentByte(src[i-1]) || src[i-1] == '$')) {
		return 0
	}
	j := i
	for j < len(src) && src[j] == '$' {
		j++
	}
	if j-i < 2 || j >= len(src) || src[j] != '"' {
		return 0
	}
	end := kotlinStringEnd(src, j)
	for k := i; k < end; k++ {
		if out[k] == '$' {
			out[k] = ' '
		}
	}
	return end - i
}

// emptyCollectionLiteral rewrites an empty collection literal at i (`[]`, `[ ]`)
// as an empty lambda, which the grammar reads as an expression, and returns its
// length, or 0 when none starts there. Only where an expression starts: after `=`,
// `(` or `,`; after anything else a `[` is an index.
func emptyCollectionLiteral(src, out []byte, i int) int {
	if src[i] != '[' {
		return 0
	}
	j := i + 1
	for j < len(src) && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
		j++
	}
	if j >= len(src) || src[j] != ']' {
		return 0
	}
	p := i - 1
	for p >= 0 && (src[p] == ' ' || src[p] == '\t' || src[p] == '\n' || src[p] == '\r') {
		p--
	}
	if p < 0 || (src[p] != '=' && src[p] != '(' && src[p] != ',') {
		return 0
	}
	out[i], out[j] = '{', '}'
	return j + 1 - i
}

// trailingTypeArgumentComma reports whether the `,` at i is the last thing before
// the `>` closing a type argument or parameter list, blanks and comments between.
// No expression puts `>` right after a comma; a lambda's trailing comma is followed
// by `->`, which starts with `-`.
func trailingTypeArgumentComma(src []byte, i int) bool {
	if src[i] != ',' {
		return false
	}
	j := i + 1
	for j < len(src) {
		switch {
		case src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r':
			j++
		case src[j] == '/' && j+1 < len(src) && src[j+1] == '/':
			for j < len(src) && src[j] != '\n' {
				j++
			}
		case src[j] == '/' && j+1 < len(src) && src[j+1] == '*':
			j += 2
			for j+1 < len(src) && (src[j] != '*' || src[j+1] != '/') {
				j++
			}
			j += 2
		default:
			return src[j] == '>'
		}
	}
	return false
}

// keywordsBeforeIf end a line's text before an `if` that opens an expression.
var keywordsBeforeIf = map[string]bool{"else": true, "return": true, "throw": true, "in": true, "is": true, "to": true}

// whenGuard reports whether the `if` at i guards a when entry: it follows the end
// of an expression on its line (a name, `)`, `]`, `>`, a quote) and an arrow
// follows it on the same line. An `if` opening an expression never comes right
// after one. The guard becomes a second condition of the entry, `is A, cond ->`,
// which keeps what it calls.
func whenGuard(src []byte, i int) bool {
	if i+2 >= len(src) || src[i] != 'i' || src[i+1] != 'f' || isKotlinIdentByte(src[i+2]) ||
		(i > 0 && isKotlinIdentByte(src[i-1])) {
		return false
	}
	p := i - 1
	for p >= 0 && (src[p] == ' ' || src[p] == '\t') {
		p--
	}
	if p < 0 || p == i-1 {
		return false
	}
	switch c := src[p]; {
	case c == ')' || c == ']' || c == '"':
	case c == '>' && (p == 0 || src[p-1] != '-'):
	case isKotlinIdentByte(c):
		w := p
		for w > 0 && isKotlinIdentByte(src[w-1]) {
			w--
		}
		if keywordsBeforeIf[string(src[w:p+1])] {
			return false
		}
	default:
		return false
	}
	eol := i
	for eol < len(src) && src[eol] != '\n' {
		eol++
	}
	for k := i + 2; k+1 < eol; k++ {
		if src[k] == '-' && src[k+1] == '>' {
			return true
		}
	}
	return false
}

func isKotlinIdentByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b >= 0x80
}
