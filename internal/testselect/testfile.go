package testselect

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TestFuncsChanged names, for each changed Go test file, the test functions the change
// is confined to: every changed line that can change what Go code does lies inside a
// top-level Test, Benchmark, Fuzz or Example function, or in the import block, on both
// sides of the change. Those functions are then all the change can make behave
// differently: `go test` compiles every test file of the package whatever runs, so a
// change that breaks compilation still shows. A test file missing from the result, or
// one the change deletes, can reach the package's other tests through a helper, a
// package variable, init or TestMain, and runs its package whole.
//
// readNew reads a file as the change leaves it, readOld as it was.
func TestFuncsChanged(diff string, readNew, readOld func(path string) ([]byte, bool)) map[string][]string {
	files, err := parsePatch(diff)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, f := range files {
		if f.newPath == "" || !isGoTest(f.newPath) {
			continue
		}
		var added, removed []int
		for _, h := range f.hunks {
			walkHunk(h, func(op byte, oldLine, newLine int, text string) {
				if trivialLine(text) {
					return
				}
				if op == '+' {
					added = append(added, newLine)
				} else {
					removed = append(removed, oldLine)
				}
			})
		}
		names := map[string]bool{}
		if !testFuncScope(readNew, f.newPath, added, names) {
			continue
		}
		if len(removed) > 0 && (f.oldPath == "" || !testFuncScope(readOld, f.oldPath, removed, names)) {
			continue
		}
		list := make([]string, 0, len(names))
		for n := range names {
			list = append(list, n)
		}
		sort.Strings(list)
		out[f.newPath] = list
	}
	return out
}

// walkHunk calls fn for each added and removed line of h with its line number on the
// old and the new side.
func walkHunk(h hunk, fn func(op byte, oldLine, newLine int, text string)) {
	oldLine, newLine := h.oldStart, h.newStart
	if h.oldCount == 0 {
		oldLine++
	}
	if h.newCount == 0 {
		newLine++
	}
	for _, l := range h.lines {
		switch l.op {
		case ' ':
			oldLine++
			newLine++
		case '+':
			fn('+', oldLine, newLine, l.text)
			newLine++
		case '-':
			fn('-', oldLine, newLine, l.text)
			oldLine++
		}
	}
}

// testFuncScope adds to names the test functions of file that hold lines, and reports
// whether every one of lines lies in a test function or the import block.
func testFuncScope(read func(string) ([]byte, bool), file string, lines []int, names map[string]bool) bool {
	if len(lines) == 0 {
		return true
	}
	src, ok := read(file)
	if !ok {
		return false
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return false
	}
	type span struct {
		from, to int
		name     string // "" for the import block
	}
	var spans []span
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				spans = append(spans, span{fset.Position(d.Pos()).Line, fset.Position(d.End()).Line, ""})
			}
		case *ast.FuncDecl:
			if d.Recv == nil && isTestFunc(d.Name.Name) {
				spans = append(spans, span{fset.Position(d.Pos()).Line, fset.Position(d.End()).Line, d.Name.Name})
			}
		}
	}
	for _, line := range lines {
		in := false
		for _, s := range spans {
			if line >= s.from && line <= s.to {
				in = true
				if s.name != "" {
					names[s.name] = true
				}
				break
			}
		}
		if !in {
			return false
		}
	}
	return true
}

// isTestFunc reports whether name is one `go test` runs on its own: Test, Benchmark,
// Fuzz or Example, followed by nothing or by a character that is not a lower-case
// letter. TestMain runs every test of the package, so it is not one.
func isTestFunc(name string) bool {
	if name == "TestMain" {
		return false
	}
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			if rest == "" {
				return true
			}
			r, _ := utf8.DecodeRuneInString(rest)
			return !unicode.IsLower(r)
		}
	}
	return false
}
