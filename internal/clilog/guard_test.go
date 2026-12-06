package clilog

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// problemWords mark a log line that reports something wrong. In a quiet run a
// log.Printf goes to the buffer and is never seen, so such a line must be a Warnf.
var problemWords = regexp.MustCompile(`(?i)\b(warning|error|errors|fail|failed|failure|could not|cannot|unable|invalid|corrupt)\b`)

// serverOnly are packages whose logging only the MCP server and the dashboard do.
// The server never runs quiet (its stderr is its log), so log.Printf is right there.
var serverOnly = []string{"internal/server/", "pkg/dashboard/", "pkg/status/"}

// TestProblemsAreWarnings fails a log.Printf whose format reports a problem, in
// any package a command-line run reaches: quiet, it would be swallowed.
func TestProblemsAreWarnings(t *testing.T) {
	root := filepath.Join("..", "..")
	var bad []string
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") ||
			(!strings.HasPrefix(rel, "internal/") && !strings.HasPrefix(rel, "pkg/")) {
			return nil
		}
		for _, p := range serverOnly {
			if strings.HasPrefix(rel, p) {
				return nil
			}
		}
		scanned++
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Printf" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "log" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				return true
			}
			format, err := strconv.Unquote(lit.Value)
			if err == nil && problemWords.MatchString(format) {
				bad = append(bad, fset.Position(call.Pos()).String()+": "+format)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("scanned %d files under internal/ and pkg/; the walk is not reaching the source", scanned)
	}
	for _, b := range bad {
		t.Errorf("log.Printf reports a problem, which a quiet run would swallow; use clilog.Warnf: %s", b)
	}
}
