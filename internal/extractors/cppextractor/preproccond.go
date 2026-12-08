package cppextractor

import (
	"bytes"

	sitter "github.com/enola-labs/enola/internal/treesitter"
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
	ifZero     bool // the directive is `#if 0`
	cont       bool // a continuation line of the directive before it
	opens      int
	closes     int
	dip        int  // the lowest the line's own running count goes, <= 0
	first      byte // first significant byte of the code, 0 when none
	last       byte // last significant byte of the code, 0 when none
	externC    bool // the line opens an extern "C" block
	stmtHead   bool // the code starts with for, while, if, else or switch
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

// scanCondLines reads src's lines. It runs over every file with a conditional,
// so it allocates its slice once and no string for a directive it knows.
func scanCondLines(src []byte) []condLine {
	lines := make([]condLine, 0, bytes.Count(src, []byte("\n"))+1)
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
			l.ifZero = word == "if" && string(bytes.TrimSpace(rest)) == "0"
		default:
			startsInComment := inComment
			inComment = countBraces(line, inComment, &l)
			if !startsInComment && l.first != 0 {
				l.stmtHead = startsStatementHead(trimmed)
			}
		}
		prevDirectiveCont = (l.directive != "" || l.cont) && bytes.HasSuffix(bytes.TrimRight(line, " \t\r"), []byte("\\"))
		lines = append(lines, l)
		off = next
	}
	return lines
}

func condDirective(s []byte) (string, []byte) {
	s = bytes.TrimLeft(s, " \t")
	i := 0
	for i < len(s) && (s[i] >= 'a' && s[i] <= 'z') {
		i++
	}
	return directiveName(s[:i]), s[i:]
}

// directiveName returns the directive's name, without allocating for the ones a
// file is made of.
func directiveName(b []byte) string {
	switch string(b) {
	case "":
		return ""
	case "if":
		return "if"
	case "ifdef":
		return "ifdef"
	case "ifndef":
		return "ifndef"
	case "elif":
		return "elif"
	case "elifdef":
		return "elifdef"
	case "elifndef":
		return "elifndef"
	case "else":
		return "else"
	case "endif":
		return "endif"
	case "define":
		return "define"
	case "undef":
		return "undef"
	case "include":
		return "include"
	case "pragma":
		return "pragma"
	case "error":
		return "error"
	}
	return string(b)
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
			l.dip = min(l.dip, l.opens-l.closes)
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
//
// It also returns the lines of what it returns, for rewriteUnbalancedGroups: nil
// when src has no conditional.
func blankDeclarationBodyConditionals(src []byte) ([]byte, []condLine) {
	if !bytes.Contains(src, []byte("#if")) {
		return src, nil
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
		return src, lines
	}
	return out, scanCondLines(out)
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

// rewriteUnbalancedGroups rewrites each conditional group inside a brace
// block whose branches do not each balance their braces:
//
//	#ifdef MPI
//	  for (int p = 0; p < size; ++p) {
//	    for (int i = lo; i < hi; ++i) {
//	#else
//	  for (int i = 0; i < n; ++i) {
//	#endif
//
// The grammar parses a group as a unit, so a group that opens or closes a block
// breaks the parse of the function around it, and the statements after the break
// are read as declarations of their own: a local becomes a symbol. The first branch
// of every such group is kept (of `#if 0`, the next one), as the configuration that
// defines each condition compiles it, and the directives and the other branches are
// blanked; every line stays where it was. A group outside any brace block, an
// `extern "C" {` guard and a declaration a configuration picks, is left as it is.
//
// It also returns the byte ranges of the branches it blanked that some
// configuration compiles (not the body of an #if 0): their calls are still the
// function's.
//
// lines are src's, as scanCondLines reads them; nil when src has no conditional.
func rewriteUnbalancedGroups(src []byte, lines []condLine) ([]byte, [][2]uint) {
	if lines == nil {
		return src, nil
	}
	r := condRewrite{src: src, lines: lines}
	groups := parseCondGroups(r.lines)
	r.walk(0, len(r.lines), groups, 0)
	if r.out == nil {
		return src, nil
	}
	return r.out, r.dropped
}

type condRewrite struct {
	src     []byte
	lines   []condLine
	out     []byte
	dropped [][2]uint
}

// chosen is the branch the rewrite keeps: the first, or after `#if 0` the next
// one; -1 when `#if 0` has none.
func (r *condRewrite) chosen(g *condGroup) int {
	if r.lines[g.dirs[0]].ifZero {
		if len(g.dirs) > 1 {
			return 1
		}
		return -1
	}
	return 0
}

// branchDelta is the net braces branch b of g opens, each nested group counted by
// its chosen branch, and the lowest it goes on the way: below zero, the branch
// closes a block it did not open.
func (r *condRewrite) branchDelta(g *condGroup, b int) (net, low int) {
	from, to := g.branch(b)
	nested := g.nested[b]
	for i := from; i < to; i++ {
		if len(nested) > 0 && i == nested[0].dirs[0] {
			d, l := r.delta(nested[0])
			low = min(low, net+l)
			net += d
			i = nested[0].endif
			nested = nested[1:]
			continue
		}
		low = min(low, net+r.lines[i].dip)
		net += r.lines[i].opens - r.lines[i].closes
	}
	return net, low
}

func (r *condRewrite) delta(g *condGroup) (int, int) {
	c := r.chosen(g)
	if c < 0 {
		return 0, 0
	}
	return r.branchDelta(g, c)
}

// unbalanced reports whether a branch of g opens or closes a block of the code
// around it, or ends in the head of a statement whose body follows the group.
func (r *condRewrite) unbalanced(g *condGroup) bool {
	for b := range g.dirs {
		if net, low := r.branchDelta(g, b); net != 0 || low < 0 || r.endsInHead(g, b) {
			return true
		}
	}
	return false
}

// endsInHead reports whether branch b of g ends in a for, while, if, else or
// switch head with its body still to come. The head may run over several lines:
// its statement starts after the last line that ends one.
func (r *condRewrite) endsInHead(g *condGroup, b int) bool {
	from, to := g.branch(b)
	last := r.lastCode(from, to)
	if last < 0 || endsStatement(r.lines[last].last) {
		return false
	}
	start := last
	for {
		prev := r.lastCode(from, start)
		if prev < 0 || endsStatement(r.lines[prev].last) || r.lines[prev].last == ':' {
			break
		}
		start = prev
	}
	return r.lines[start].stmtHead
}

// startsStatementHead reports whether code starts with the keyword of a for,
// while, if, else or switch statement.
func startsStatementHead(code []byte) bool {
	if len(code) == 0 || !isIdentStart(code[0]) {
		return false
	}
	end := 0
	for end < len(code) && isIdentPart(code[end]) {
		end++
	}
	switch string(code[:end]) {
	case "for", "while", "if", "else", "switch":
		return true
	}
	return false
}

// lastCode is the last code line in lines[from:to], or -1 when there is none
// before a directive (a nested group ends the branch).
func (r *condRewrite) lastCode(from, to int) int {
	for i := to - 1; i >= from; i-- {
		l := r.lines[i]
		if l.directive != "" || l.cont {
			return -1
		}
		if l.first != 0 {
			return i
		}
	}
	return -1
}

func endsStatement(c byte) bool {
	return c == ';' || c == '{' || c == '}'
}

// walk follows lines[from:to], whose top-level groups are groups, from brace depth
// depth, and returns the depth after them.
func (r *condRewrite) walk(from, to int, groups []*condGroup, depth int) int {
	for i := from; i < to; i++ {
		if len(groups) > 0 && i == groups[0].dirs[0] {
			g := groups[0]
			groups = groups[1:]
			depth = r.group(g, depth)
			i = g.endif
			continue
		}
		l := r.lines[i]
		if l.directive != "" || l.cont {
			continue
		}
		if !l.externC {
			depth += l.opens
		}
		depth -= l.closes
		if depth < 0 {
			depth = 0
		}
	}
	return depth
}

func (r *condRewrite) group(g *condGroup, depth int) int {
	c := r.chosen(g)
	if depth > 0 && r.unbalanced(g) {
		if r.out == nil {
			r.out = bytes.Clone(r.src)
		}
		for b := range g.dirs {
			r.blankDirective(g.dirs[b])
			if b != c {
				from, to := g.branch(b)
				blankLines(r.out, r.lines, from, to)
				dead := b == 0 && r.lines[g.dirs[0]].ifZero
				if from < to && !dead {
					r.dropped = append(r.dropped, [2]uint{uint(r.lines[from].start), uint(r.lines[to-1].end)})
				}
			}
		}
		r.blankDirective(g.endif)
		if c < 0 {
			return depth
		}
		from, to := g.branch(c)
		return r.walk(from, to, g.nested[c], depth)
	}
	after := depth
	for b := range g.dirs {
		from, to := g.branch(b)
		d := r.walk(from, to, g.nested[b], depth)
		if b == c {
			after = d
		}
	}
	return after
}

// blankDirective blanks the directive on line i and its continuation lines.
func (r *condRewrite) blankDirective(i int) {
	end := i + 1
	for end < len(r.lines) && r.lines[end].cont {
		end++
	}
	blankLines(r.out, r.lines, i, end)
}

// errorBytes is how much of the source under n the grammar could not parse: the
// bytes of its ERROR nodes, and one for each node it had to assume missing.
func errorBytes(n *sitter.Node) uint {
	if !n.HasError() {
		return 0
	}
	if n.IsError() {
		return n.EndByte() - n.StartByte()
	}
	if n.IsMissing() {
		return 1
	}
	total := uint(0)
	for i := uint(0); i < n.ChildCount(); i++ {
		total += errorBytes(n.Child(i))
	}
	return total
}

// assumesClosingBrace reports whether the grammar had to assume a } under n: a
// block it closed where the source does not, so what follows is read in the
// wrong scope, a function's locals as file-scope declarations.
func assumesClosingBrace(n *sitter.Node) bool {
	if !n.HasError() {
		return false
	}
	if n.IsMissing() {
		return n.Kind() == "}"
	}
	for i := uint(0); i < n.ChildCount(); i++ {
		if assumesClosingBrace(n.Child(i)) {
			return true
		}
	}
	return false
}
