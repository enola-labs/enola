package testselect

import (
	"bufio"

	"fmt"
	"github.com/enola-labs/enola/internal/locate"
	"regexp"
	"strconv"
	"strings"
)

// OldVersions rebuilds the files a unified diff changed as they were before it, by
// applying each file's hunks in reverse to its current content. read returns a file's
// current content by the path the diff's new side names. A file the diff adds has no
// old version and is left out; a file it deletes is rebuilt from its removed lines.
//
// A hunk whose new-side lines differ from the current content means the diff is not of
// this tree: that is an error, not a guess.
func OldVersions(diff string, read func(path string) ([]byte, bool)) (map[string][]byte, error) {
	files, err := parsePatch(diff)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, f := range files {
		switch {
		case f.oldPath == "":
			continue // added by the diff
		case f.newPath == "":
			var b strings.Builder
			for _, h := range f.hunks {
				for _, l := range h.old {
					b.WriteString(l)
				}
			}
			out[f.oldPath] = []byte(b.String())
			continue
		}
		cur, ok := read(f.newPath)
		if !ok {
			return nil, fmt.Errorf("%s: the diff changes it, and it cannot be read", f.newPath)
		}
		lines := splitLines(string(cur))
		for i := len(f.hunks) - 1; i >= 0; i-- {
			h := f.hunks[i]
			start := h.newStart - 1
			if h.newCount == 0 {
				start = h.newStart
			}
			end := start + h.newCount
			if start < 0 || end > len(lines) {
				return nil, fmt.Errorf("%s: hunk at line %d is outside the file", f.newPath, h.newStart)
			}
			for j, l := range h.new {
				if strings.TrimSuffix(lines[start+j], "\n") != strings.TrimSuffix(l, "\n") {
					return nil, fmt.Errorf("%s:%d: the diff does not match the working tree", f.newPath, start+j+1)
				}
			}
			rebuilt := append(append(append([]string{}, lines[:start]...), h.old...), lines[end:]...)
			lines = rebuilt
		}
		out[f.oldPath] = []byte(strings.Join(lines, ""))
	}
	return out, nil
}

type patchFile struct {
	oldPath, newPath string // "" for /dev/null
	hunks            []hunk
}

type hunk struct {
	oldStart, oldCount, newStart, newCount int
	old, new                               []string // lines with their newline
	lines                                  []patchLine
}

// patchLine is one line of a hunk in order: ' ' context, '-' removed, '+' added.
type patchLine struct {
	op   byte
	text string
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func parsePatch(diff string) ([]patchFile, error) {
	var files []patchFile
	var cur *patchFile
	var h *hunk
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(make([]byte, 1024*1024), 64*1024*1024)
	var prev string
	for sc.Scan() {
		line := sc.Text() + "\n"
		switch {
		case strings.HasPrefix(line, "--- ") && (h == nil || h.remaining() == 0):
			files = append(files, patchFile{oldPath: patchPath(line[4:])})
			cur, h = &files[len(files)-1], nil
		case strings.HasPrefix(line, "+++ ") && cur != nil && (h == nil || h.remaining() == 0):
			cur.newPath = patchPath(line[4:])
		case strings.HasPrefix(line, "@@ ") && cur != nil:
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				return nil, fmt.Errorf("unreadable hunk header %q", strings.TrimSpace(line))
			}
			cur.hunks = append(cur.hunks, hunk{
				oldStart: atoi(m[1]), oldCount: count(m[2]),
				newStart: atoi(m[3]), newCount: count(m[4]),
			})
			h = &cur.hunks[len(cur.hunks)-1]
		case h != nil && h.remaining() > 0 && (strings.HasPrefix(line, " ") || line == "\n"):
			body := line[1:]
			if line == "\n" {
				body = "\n" // a context line whose leading space an editor stripped
			}
			h.old = append(h.old, body)
			h.new = append(h.new, body)
			h.lines = append(h.lines, patchLine{' ', body})
		case h != nil && h.remaining() > 0 && strings.HasPrefix(line, "-"):
			h.old = append(h.old, line[1:])
			h.lines = append(h.lines, patchLine{'-', line[1:]})
		case h != nil && h.remaining() > 0 && strings.HasPrefix(line, "+"):
			h.new = append(h.new, line[1:])
			h.lines = append(h.lines, patchLine{'+', line[1:]})
		case strings.HasPrefix(line, `\ No newline at end of file`):
			// The previous line has no newline in the file it belongs to.
			if h != nil {
				trimLast(h, prev)
			}
		}
		prev = line
	}
	return files, sc.Err()
}

func (h *hunk) remaining() int {
	return (h.oldCount - len(h.old)) + (h.newCount - len(h.new))
}

func trimLast(h *hunk, prev string) {
	switch {
	case strings.HasPrefix(prev, "-"):
		h.old[len(h.old)-1] = strings.TrimSuffix(h.old[len(h.old)-1], "\n")
	case strings.HasPrefix(prev, "+"):
		h.new[len(h.new)-1] = strings.TrimSuffix(h.new[len(h.new)-1], "\n")
	default:
		h.old[len(h.old)-1] = strings.TrimSuffix(h.old[len(h.old)-1], "\n")
		h.new[len(h.new)-1] = strings.TrimSuffix(h.new[len(h.new)-1], "\n")
	}
}

// patchPath strips a diff path's a/ or b/ prefix and trailing timestamp; /dev/null is "".
func patchPath(s string) string {
	s = strings.TrimRight(s, "\n")
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if s == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(s, "a/") || strings.HasPrefix(s, "b/") {
		return s[2:]
	}
	return s
}

func splitLines(s string) []string {
	var out []string
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func count(s string) int {
	if s == "" {
		return 1
	}
	return atoi(s)
}

// substantiveOutside counts, per file the diff changed (by its new path, or its old
// one when deleted), the changed lines that fall in no declaration and are not blank
// or an ordinary comment. Outside its declarations a Go file holds only its package
// clause, imports, comments and directives, so what is left is an import, a build
// constraint or another directive: each can change what the package does without a
// declaration changing. A removed line is placed against before; without it, every
// removed line that is not blank or a comment counts.
func substantiveOutside(diff string, after, before *locate.Index) map[string]int {
	files, err := parsePatch(diff)
	if err != nil {
		return nil
	}
	inside := func(ix *locate.Index, file string, line int) bool {
		if ix == nil {
			return false
		}
		f, _ := ix.ResolveFile(file)
		if f == "" {
			return false
		}
		_, match := ix.At(f, line)
		return match == locate.MatchSpan || match == locate.MatchEnclosing
	}
	out := map[string]int{}
	for _, f := range files {
		key := f.newPath
		if key == "" {
			key = f.oldPath
		}
		for _, h := range f.hunks {
			walkHunk(h, func(op byte, oldLine, newLine int, text string) {
				if trivialLine(text) || fileLocalLine(text) {
					return
				}
				if op == '+' && !inside(after, f.newPath, newLine) {
					out[key]++
				}
				if op == '-' && (before == nil || !inside(before, f.oldPath, oldLine)) {
					out[key]++
				}
			})
		}
	}
	return out
}

// importLine matches a line of an import declaration or block: `import "p"`,
// `import name "p"`, `import (`, or `name "p"` / `"p"` inside the block.
var importLine = regexp.MustCompile(`^(import\s*\(|(import\s+)?([A-Za-z_][A-Za-z0-9_]*\s+|\.\s+)?"[^"]*")\s*(//.*)?$`)

// fileLocalLine is a line outside any declaration whose effect stays inside its own
// package, which runs whole for any change in it: the package clause, an import that
// binds a name (Go scopes imports to their file; a broken one fails to compile there),
// and a closing parenthesis. A blank import runs its package's init in every binary
// that links this one, and a dot import's names reach the file's declarations, so
// those are not local.
func fileLocalLine(text string) bool {
	t := strings.TrimSpace(text)
	switch {
	case t == ")", strings.HasPrefix(t, "package "):
		return true
	case importLine.MatchString(t):
		rest := strings.TrimSpace(strings.TrimPrefix(t, "import"))
		return !strings.HasPrefix(rest, "_ ") && !strings.HasPrefix(rest, ". ")
	}
	return false
}

// trivialLine is a line that cannot change what Go code does: blank, or a comment that
// is not a directive (//go:..., the old // +build).
func trivialLine(text string) bool {
	t := strings.TrimSpace(text)
	switch {
	case t == "":
		return true
	case strings.HasPrefix(t, "//go:"), strings.HasPrefix(t, "// +build"), strings.HasPrefix(t, "//line "):
		return false
	case strings.HasPrefix(t, "//"), strings.HasPrefix(t, "/*"), strings.HasPrefix(t, "*"):
		return true
	}
	return false
}
