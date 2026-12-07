package cppextractor

import (
	"bytes"
	"strings"
)

// The grammar parses an #if group as a node of its own, so a group whose text is
// not a whole construct breaks the parse around it. condLine and condGroup model a
// file's conditional groups for the rewrites below, which keep every line where it
// was: a rewrite only turns bytes into spaces.

// condLine is one physical line: a directive (with its continuation lines), or
// code with its braces counted outside comments, strings and character literals.
type condLine struct {
	start, end int // byte offsets, end excluding the newline
	directive  string
	cond       string // the directive's argument, for #if
	cont       bool   // a continuation line of the directive before it
	opens      int
	closes     int
	first      byte // first significant byte of the code, 0 when none
	last       byte // last significant byte of the code, 0 when none
	externC    bool // the line opens an extern "C" block
}

// condGroup is an #if/#ifdef/#ifndef group: the line of each branch's directive,
// the #endif line, and the groups nested in each branch.
type condGroup struct {
	dirs   []int // directive line of each branch
	endif  int
	nested [][]*condGroup
}

// branch returns the content line range [from, to) of branch b.
func (g *condGroup) branch(b int) (int, int) {
	to := g.endif
	if b+1 < len(g.dirs) {
		to = g.dirs[b+1]
	}
	return g.dirs[b] + 1, to
}

func scanCondLines(src []byte) []condLine {
	var lines []condLine
	inComment := false
	prevDirectiveCont := false
	for off := 0; off < len(src); {
		end := bytes.IndexByte(src[off:], '\n')
		next := len(src)
		if end < 0 {
			end = len(src)
		} else {
			end += off
			next = end + 1
		}
		line := src[off:end]
		l := condLine{start: off, end: end}
		trimmed := bytes.TrimSpace(line)
		switch {
		case prevDirectiveCont:
			l.cont = true
		case !inComment && len(trimmed) > 0 && trimmed[0] == '#':
			word, rest := condDirective(trimmed[1:])
			l.directive = word
			l.cond = strings.TrimSpace(rest)
		default:
			inComment = countBraces(line, inComment, &l)
		}
		prevDirectiveCont = (l.directive != "" || l.cont) && bytes.HasSuffix(bytes.TrimRight(line, " \t\r"), []byte("\\"))
		lines = append(lines, l)
		off = next
	}
	return lines
}

func condDirective(s []byte) (string, string) {
	s = bytes.TrimLeft(s, " \t")
	i := 0
	for i < len(s) && (s[i] >= 'a' && s[i] <= 'z') {
		i++
	}
	return string(s[:i]), string(s[i:])
}

// countBraces counts l's braces outside comments and literals and records its
// first and last significant bytes. It returns whether a block comment is open at
// the end of the line.
func countBraces(line []byte, inComment bool, l *condLine) bool {
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inComment {
			if c == '*' && i+1 < len(line) && line[i+1] == '/' {
				inComment = false
				i++
			}
			continue
		}
		switch {
		case c == '/' && i+1 < len(line) && line[i+1] == '/':
			return false
		case c == '/' && i+1 < len(line) && line[i+1] == '*':
			inComment = true
			i++
			continue
		case c == '"' || c == '\'':
			for i++; i < len(line) && line[i] != c; i++ {
				if line[i] == '\\' {
					i++
				}
			}
		case c == ' ' || c == '\t' || c == '\r':
			continue
		case c == '{':
			l.opens++
			if bytes.Contains(line[:i], []byte(`extern "C"`)) {
				l.externC = true
			}
		case c == '}':
			l.closes++
		}
		if l.first == 0 {
			l.first = c
		}
		l.last = c
	}
	return inComment
}

// parseCondGroups builds the group tree over lines[from:to]. Unbalanced directives
// leave the groups that are complete.
func parseCondGroups(lines []condLine) []*condGroup {
	var top []*condGroup
	var stack []*condGroup
	for i, l := range lines {
		switch l.directive {
		case "if", "ifdef", "ifndef":
			g := &condGroup{dirs: []int{i}, endif: -1, nested: [][]*condGroup{nil}}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.nested[len(p.nested)-1] = append(p.nested[len(p.nested)-1], g)
			} else {
				top = append(top, g)
			}
			stack = append(stack, g)
		case "elif", "else", "elifdef", "elifndef":
			if len(stack) > 0 {
				g := stack[len(stack)-1]
				g.dirs = append(g.dirs, i)
				g.nested = append(g.nested, nil)
			}
		case "endif":
			if len(stack) > 0 {
				stack[len(stack)-1].endif = i
				stack = stack[:len(stack)-1]
			}
		}
	}
	if len(stack) > 0 { // an unterminated group: drop it and what it holds
		return completeGroups(top)
	}
	return top
}

func completeGroups(gs []*condGroup) []*condGroup {
	var out []*condGroup
	for _, g := range gs {
		if g.endif >= 0 {
			out = append(out, g)
		}
	}
	return out
}

func blankLines(out []byte, lines []condLine, from, to int) {
	for i := from; i < to; i++ {
		for j := lines[i].start; j < lines[i].end; j++ {
			if out[j] != '\r' {
				out[j] = ' '
			}
		}
	}
}

// blankDeclarationBodyConditionals blanks a group that holds only the body of the
// member declared on the line before it, with the declaration's `;` after it:
//
//	bool invert()
//	#if !defined(HAVE_LAPACK)
//	  { stub(); return false; }
//	#endif
//	  ;
//
// The grammar cannot read a declaration cut by a directive and reads the rest of
// the class as free functions; blanked, it is the declaration the configuration
// with the library compiles, whose definitions live elsewhere.
func blankDeclarationBodyConditionals(src []byte) []byte {
	if !bytes.Contains(src, []byte("#if")) {
		return src
	}
	lines := scanCondLines(src)
	var out []byte
	var visit func(gs []*condGroup)
	visit = func(gs []*condGroup) {
		for _, g := range gs {
			if declarationBody(lines, g) {
				if out == nil {
					out = bytes.Clone(src)
				}
				blankLines(out, lines, g.dirs[0], g.endif+1)
				continue
			}
			for _, n := range g.nested {
				visit(n)
			}
		}
	}
	visit(parseCondGroups(lines))
	if out == nil {
		return src
	}
	return out
}

// declarationBody reports whether g is one branch holding one brace block, cut
// out of a declaration: the code before it does not end a statement or block, and
// the code after it starts with the declaration's `;`.
func declarationBody(lines []condLine, g *condGroup) bool {
	if len(g.dirs) != 1 || len(g.nested[0]) != 0 {
		return false
	}
	prev := g.dirs[0] - 1
	for prev >= 0 && lines[prev].directive == "" && !lines[prev].cont && lines[prev].first == 0 {
		prev--
	}
	if prev < 0 || lines[prev].directive != "" || lines[prev].cont {
		return false
	}
	switch lines[prev].last {
	case ';', '{', '}', ':', ',', 0:
		return false
	}
	next := g.endif + 1
	for next < len(lines) && lines[next].directive == "" && !lines[next].cont && lines[next].first == 0 {
		next++
	}
	if next >= len(lines) || lines[next].directive != "" || lines[next].first != ';' {
		return false
	}
	from, to := g.branch(0)
	depth, blocks, seen := 0, 0, false
	for i := from; i < to; i++ {
		l := lines[i]
		if l.directive != "" || l.cont {
			return false
		}
		if l.first == 0 {
			continue
		}
		if !seen && l.first != '{' {
			return false
		}
		seen = true
		if depth == 0 && blocks == 1 {
			return false // code after the block
		}
		depth += l.opens - l.closes
		if depth < 0 {
			return false
		}
		if depth == 0 {
			blocks++
		}
	}
	return seen && depth == 0 && blocks == 1
}
