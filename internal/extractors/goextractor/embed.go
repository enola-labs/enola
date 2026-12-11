package goextractor

import (
	"go/ast"
	"sort"
	"strconv"
	"strings"
)

// embedPatterns returns the //go:embed patterns of files, sorted and unique, as written:
// relative to the package directory. A directive sits in the doc comment of the var
// it fills; one line may hold several patterns, each bare or quoted.
func embedPatterns(files ...*ast.File) []string {
	seen := map[string]bool{}
	for _, f := range files {
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				rest, ok := strings.CutPrefix(c.Text, "//go:embed")
				if !ok || (rest != "" && rest[0] != ' ' && rest[0] != '\t') {
					continue
				}
				for _, p := range splitEmbedPatterns(rest) {
					seen[p] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// splitEmbedPatterns splits the argument of a //go:embed line the way the go command
// does: space-separated, with "double" or `back` quotes around a pattern that has
// spaces in it.
func splitEmbedPatterns(s string) []string {
	var out []string
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		switch s[0] {
		case '"', '`':
			end := strings.IndexByte(s[1:], s[0])
			if end < 0 {
				return out
			}
			lit := s[:end+2]
			if p, err := strconv.Unquote(lit); err == nil && p != "" {
				out = append(out, p)
			}
			s = s[end+2:]
		default:
			end := strings.IndexAny(s, " \t")
			if end < 0 {
				end = len(s)
			}
			out = append(out, s[:end])
			s = s[end:]
		}
	}
	return out
}
