package testselect

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"sort"
	"strconv"
	"strings"
)

// namedPaths returns, sorted, the repository paths a Go file in pkgDir names: each
// string literal that looks like a path, and each path.Join or filepath.Join whose
// arguments are all literals, resolved from pkgDir (where `go test` runs it) and from
// the repository root (where a test that finds the root resolves it). A path above the
// package itself, or outside the repository, names nothing.
func namedPaths(f *ast.File, pkgDir string) []string {
	seen := map[string]bool{}
	add := func(p string) {
		if !looksLikePath(p) {
			return
		}
		for _, base := range []string{pkgDir, "."} {
			r := path.Clean(path.Join(base, p))
			if r == "." || r == ".." || strings.HasPrefix(r, "../") || r == pkgDir || strings.HasPrefix(pkgDir+"/", r+"/") {
				continue
			}
			seen[r] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.CallExpr:
			if p, ok := literalJoin(n); ok {
				add(p)
				return false
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				if s, err := strconv.Unquote(n.Value); err == nil {
					add(s)
				}
			}
		}
		return true
	})
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// literalJoin evaluates path.Join or filepath.Join over string literals only.
func literalJoin(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Join" {
		return "", false
	}
	if x, ok := sel.X.(*ast.Ident); !ok || (x.Name != "filepath" && x.Name != "path") {
		return "", false
	}
	parts := make([]string, 0, len(call.Args))
	for _, a := range call.Args {
		lit, ok := a.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return "", false
		}
		parts = append(parts, s)
	}
	return path.Join(parts...), len(parts) > 0
}

// Namer finds the Go files that name a path in a literal (namedPaths): a test reading
// a fixture outside its testdata, a document it checks, or a helper of the package
// that opens one. Each file is read and parsed at most once, and only when it
// mentions the name.
type Namer struct {
	tests  []string
	read   func(path string) ([]byte, bool)
	src    map[string][]byte
	parsed map[string][]string
}

// NewNamer returns a Namer over the given Go files, read with read.
func NewNamer(tests []string, read func(path string) ([]byte, bool)) *Namer {
	return &Namer{tests: tests, read: read, src: map[string][]byte{}, parsed: map[string][]string{}}
}

// NamedBy returns, sorted, the Go files that name file or a directory above it.
func (n *Namer) NamedBy(file string) []string {
	var words [][]byte
	for p := file; p != "." && p != ""; p = path.Dir(p) {
		words = append(words, []byte(path.Base(p)))
	}
	var out []string
	for _, t := range n.tests {
		src, ok := n.src[t]
		if !ok {
			src, _ = n.read(t)
			n.src[t] = src
		}
		if !containsAny(src, words) {
			continue
		}
		paths, ok := n.parsed[t]
		if !ok {
			if f, err := parser.ParseFile(token.NewFileSet(), t, src, parser.SkipObjectResolution); err == nil {
				paths = namedPaths(f, path.Dir(t))
			}
			n.parsed[t] = paths
		}
		for _, p := range paths {
			if _, in := under(file, p); in {
				out = append(out, t)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func containsAny(src []byte, words [][]byte) bool {
	for _, w := range words {
		if bytes.Contains(src, w) {
			return true
		}
	}
	return false
}

// looksLikePath keeps a literal that can name a repository file: relative, one line,
// no spaces or URL, and with a directory or an extension in it.
func looksLikePath(s string) bool {
	if s == "" || len(s) > 256 || strings.ContainsAny(s, " \t\n\r*?[]\\%{}()<>|\"'=,;:$") ||
		strings.HasPrefix(s, "/") || strings.HasPrefix(s, "-") || strings.Contains(s, "://") {
		return false
	}
	return strings.Contains(s, "/") || strings.Contains(path.Base(s), ".")
}
