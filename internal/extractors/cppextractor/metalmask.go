package cppextractor

import (
	"bytes"
	"regexp"
	"strings"
)

// metalMark is a function the source gives a stage or a host name.
type metalMark struct {
	name     string // the function's simple name
	line     int    // 1-based line of the name
	stage    string
	hostName string // set on an explicit instantiation of a template
	args     []string
}

// metalAddressSpaces qualify a type or a method and mean nothing to the call graph.
var metalAddressSpaces = map[string]bool{
	"device": true, "constant": true, "thread": true, "threadgroup": true,
	"threadgroup_imageblock": true, "ray_data": true, "object_data": true,
}

// metalStageWords are the stages written as a keyword before the function.
var metalStageWords = map[string]bool{"kernel": true, "vertex": true, "fragment": true}

// metalStageAttrs are the stages written as an attribute.
var metalStageAttrs = map[string]bool{
	"kernel": true, "vertex": true, "fragment": true, "mesh": true, "object": true,
	"stitchable": true, "visible": true, "intersection": true,
}

var metalHostName = regexp.MustCompile(`\bhost_name\s*\(\s*"([^"]*)"\s*\)`)

// maskMetal blanks what C++ has no grammar for, the address-space and stage keywords
// and the attributes, with spaces, so every position stays what it was, and returns
// the functions that carried a stage.
func maskMetal(src []byte) ([]byte, []metalMark) {
	m := &metalScanner{src: src, out: bytes.Clone(src), line: 1}
	for m.pos < len(src) {
		m.next()
	}
	return m.out, m.marks
}

// metalScanner reads a Metal source token by token, as far as masking needs.
type metalScanner struct {
	src, out []byte
	pos      int
	line     int
	marks    []metalMark

	prev     byte   // last significant byte before this token, '\n' after a directive
	prevWord string // the word it ended, "" when it was not one

	parens int            // parentheses open
	want   *metalMark     // a stage or host name whose function's name is not read yet
	depth  int            // parentheses open since it
	named  *metalNameWord // the candidate for that name
}

type metalNameWord struct {
	text string
	line int
}

// next masks or skips the token at pos.
func (m *metalScanner) next() {
	c := m.src[m.pos]
	switch {
	case isBlankByte(c):
		m.advance(m.pos + 1)
	case c == '/' && m.skipComment():
	case c == '"' || c == '\'':
		m.advance(skipQuoted(m.src, m.pos))
		m.saw(c, "")
	case c == '#' && lineStart(m.src, m.pos):
		m.directive()
	case c == '[' && m.attribute():
	case isWordByte(c):
		m.word()
	default:
		m.punctuation(c)
		m.saw(c, "")
		m.advance(m.pos + 1)
	}
}

// advance moves to a later offset, counting the lines passed.
func (m *metalScanner) advance(to int) {
	m.line += bytes.Count(m.src[m.pos:to], []byte("\n"))
	m.pos = to
}

func (m *metalScanner) saw(c byte, word string) { m.prev, m.prevWord = c, word }

func (m *metalScanner) blank(from, to int) { blankBytes(m.out, from, to) }

// skipComment passes the comment at pos, and reports whether there is one.
func (m *metalScanner) skipComment() bool {
	rest := m.src[m.pos:]
	var end int
	switch {
	case bytes.HasPrefix(rest, []byte("//")):
		end = bytes.IndexByte(rest, '\n')
	case bytes.HasPrefix(rest, []byte("/*")):
		if end = bytes.Index(rest[2:], []byte("*/")); end >= 0 {
			end += 4
		}
	default:
		return false
	}
	if end < 0 {
		end = len(rest)
	}
	m.advance(m.pos + end)
	return true
}

// directive masks a preprocessor line: its words like any other, or the whole of it
// inside a parameter list, where the grammar takes none. A declaration can follow.
func (m *metalScanner) directive() {
	end := directiveEnd(m.src, m.pos)
	if m.parens > 0 {
		m.blank(m.pos, end)
	} else {
		maskDirective(m.src, m.out, m.pos, end)
	}
	m.advance(end)
	m.saw('\n', "")
}

// attribute masks the [[...]] at pos, and reports whether there is one. The position
// it stands in stays what it was.
func (m *metalScanner) attribute() bool {
	if m.pos+1 >= len(m.src) || m.src[m.pos+1] != '[' {
		return false
	}
	end := attributeEnd(m.src, m.pos)
	if end < 0 {
		return false
	}
	attr := string(m.src[m.pos+2 : end-2])
	if m.depth == 0 && m.parens == 0 {
		for _, name := range metalAttrNames(attr) {
			if metalStageAttrs[name] {
				m.pending().stage = name
			}
		}
		if host := metalHostName.FindStringSubmatch(attr); host != nil {
			m.pending().hostName = host[1]
		}
	}
	m.blank(m.pos, end)
	m.advance(end)
	return true
}

// pending is the mark being read, begun when there is none.
func (m *metalScanner) pending() *metalMark {
	if m.want == nil {
		m.want, m.named, m.depth = &metalMark{}, nil, 0
	}
	return m.want
}

// word masks a qualifier, and reads any other word as the name a mark may be of.
func (m *metalScanner) word() {
	end := m.pos
	for end < len(m.src) && isWordByte(m.src[end]) {
		end++
	}
	w := string(m.src[m.pos:end])
	follows := nextSignificant(m.src, end)
	switch {
	case m.isStageKeyword(w, follows):
		m.pending().stage = w
		m.blank(m.pos, end)
		m.advance(end)
		return
	case metalAddressSpaces[w] && m.prev != '.' && (qualifies(follows) || follows == '{'):
		m.blank(m.pos, end)
		m.advance(end)
		return
	}
	if m.want != nil && m.want.hostName != "" && m.named != nil {
		m.want.args = append(m.want.args, w)
	}
	if m.canName(w, follows) {
		m.named = &metalNameWord{text: w, line: m.line}
	}
	m.saw(m.src[end-1], w)
	m.advance(end)
}

// isStageKeyword reports whether w, followed by a byte, gives a function its stage.
func (m *metalScanner) isStageKeyword(w string, follows byte) bool {
	if !metalStageWords[w] || !isWordByte(follows) && follows != '[' {
		return false
	}
	return m.declStart() || m.want != nil && m.want.stage == ""
}

// declStart reports whether a token here can begin a declaration.
func (m *metalScanner) declStart() bool {
	switch m.prevWord {
	case "static", "inline", "constexpr", "template":
		return true
	case "":
	default:
		return false
	}
	return m.prev == 0 || strings.IndexByte("}{;>]\n", m.prev) >= 0
}

// canName reports whether w, followed by a byte, can be the name of the function a
// mark is of. An instantiation's name is its first template-id: the arguments of
// `kernel t name<fn<impl<float>>>` are template-ids too.
func (m *metalScanner) canName(w string, follows byte) bool {
	if m.want == nil || m.depth > 0 || w == "decltype" || follows != '(' && follows != '<' {
		return false
	}
	return m.want.hostName == "" || m.named == nil
}

// punctuation tracks where the function of a mark is named and its declaration ends.
func (m *metalScanner) punctuation(c byte) {
	switch c {
	case '(':
		m.parens++
		if m.want == nil {
			return
		}
		// `name(`, or `name<args>(`.
		if m.depth == 0 && m.named != nil && (m.prev == '>' || m.prevWord == m.named.text) {
			m.finish()
			return
		}
		m.depth++
	case ')':
		m.parens = max(m.parens-1, 0)
		m.depth = max(m.depth-1, 0)
	case ';':
		// `template [[host_name("x")]] kernel t name<float>;` ends here.
		if m.want != nil && m.depth == 0 && m.want.hostName != "" {
			m.finish()
		}
		m.want = nil
	case '{', '}':
		m.want, m.depth, m.parens = nil, 0, 0
	}
}

// finish records the mark under the name read for it.
func (m *metalScanner) finish() {
	if m.want != nil && m.named != nil {
		m.want.name, m.want.line = m.named.text, m.named.line
		m.marks = append(m.marks, *m.want)
	}
	m.want, m.depth = nil, 0
}

// maskDirective blanks the qualifiers and attributes of a #define's body.
func maskDirective(src, out []byte, from, to int) {
	for i := from; i < to; {
		if src[i] == '"' || src[i] == '\'' {
			i = min(skipQuoted(src, i), to)
			continue
		}
		if src[i] == '[' && i+1 < to && src[i+1] == '[' {
			if end := attributeEnd(src, i); end > 0 && end <= to {
				blankBytes(out, i, end)
				i = end
				continue
			}
		}
		if isWordByte(src[i]) {
			j := i
			for j < to && isWordByte(src[j]) {
				j++
			}
			if (metalAddressSpaces[string(src[i:j])] || metalStageWords[string(src[i:j])]) && qualifies(nextSignificant(src, j)) {
				blankBytes(out, i, j)
			}
			i = j
			continue
		}
		i++
	}
}

// metalAttrNames are the attribute names of a [[a, b(c)]] list.
func metalAttrNames(attr string) []string {
	var names []string
	depth, start := 0, 0
	add := func(s string) {
		s = strings.TrimSpace(s)
		if i := strings.IndexByte(s, '('); i >= 0 {
			s = strings.TrimSpace(s[:i])
		}
		names = append(names, s)
	}
	for i := 0; i < len(attr); i++ {
		switch attr[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				add(attr[start:i])
				start = i + 1
			}
		}
	}
	add(attr[start:])
	return names
}

// attributeEnd is the offset past the ]] that closes the [[ at i, or -1.
func attributeEnd(src []byte, i int) int {
	depth := 0
	for j := i; j < len(src); j++ {
		switch src[j] {
		case '"':
			j = skipQuoted(src, j) - 1
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				if src[j-1] != ']' {
					return -1
				}
				return j + 1
			}
		case ';', '{', '}':
			return -1
		}
	}
	return -1
}

// directiveEnd is the offset of the newline that ends the directive at i.
func directiveEnd(src []byte, i int) int {
	for ; i < len(src); i++ {
		if src[i] == '\n' {
			k := i - 1
			if k >= 0 && src[k] == '\r' {
				k--
			}
			if k < 0 || src[k] != '\\' {
				return i
			}
		}
	}
	return len(src)
}

// lineStart reports whether only blanks precede i on its line.
func lineStart(src []byte, i int) bool {
	for i--; i >= 0 && src[i] != '\n'; i-- {
		if src[i] != ' ' && src[i] != '\t' {
			return false
		}
	}
	return true
}

// skipQuoted is the offset past the literal that opens at i.
func skipQuoted(src []byte, i int) int {
	q := src[i]
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case q:
			return j + 1
		case '\n':
			return j
		}
	}
	return len(src)
}

// nextSignificant is the first byte at or after i that is no blank, or 0.
func nextSignificant(src []byte, i int) byte {
	for ; i < len(src); i++ {
		if !isBlankByte(src[i]) {
			return src[i]
		}
	}
	return 0
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// qualifies reports whether a word followed by c can qualify the declaration c begins.
func qualifies(c byte) bool { return isWordByte(c) || c == '*' || c == '&' }

// isBlankByte reports white space, a line continuation's backslash included.
func isBlankByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\\'
}

// blankBytes overwrites a range with spaces, keeping its lines.
func blankBytes(out []byte, from, to int) {
	for i := from; i < to; i++ {
		if out[i] != '\n' && out[i] != '\r' && out[i] != '\\' {
			out[i] = ' '
		}
	}
}
