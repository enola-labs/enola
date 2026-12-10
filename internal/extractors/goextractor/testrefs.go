package goextractor

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
)

// isGoTestFile reports whether a repo-relative path is a Go test file. The Go
// toolchain defines the suffix, so this needs no directory scoping — a production
// file cannot legally be named *_test.go and still compile into the package.
func isGoTestFile(relFile string) bool { return strings.HasSuffix(relFile, "_test.go") }

// ExtractTestRefs implements plugin.TestRefExtractor. It parses *_test.go files for
// the SOLE purpose of capturing their outbound references into production code,
// emitting one facts.KindTestRef fact per file that carries only RelCalls edges —
// no symbols. Test functions therefore never become dead-code candidates, and no
// symbol/module/route explainer is affected, while the dead-code detector can see
// that a production function is exercised by a test and not mis-report it as dead.
//
// The engine hands every TestGlob match to every TestRefExtractor whose repo it
// detected, scoped by plugin.FileOwner when the extractor implements it.
// GoExtractor deliberately does not: FileOwner is what opts an extractor into the
// incremental cache (see its doc comment), and implementing it here would both
// enable Go caching and pull .go files out of computeExtractorKeys' shared
// partition, changing the shared hash that keys EVERY other extractor. So the
// filter lives here instead — Ruby's ExtractTestRefs filters internally too.
// prodFiles is read for its go.mod files only: Go call targets resolve
// lexically through the repository's modules and each file's own imports, so
// this pass needs no other view of which production files exist.
func (e *GoExtractor) ExtractTestRefs(ctx context.Context, repoPath string, testFiles, prodFiles []string) ([]facts.Fact, error) {
	var goFiles []string
	for _, relFile := range testFiles {
		if isGoTestFile(relFile) {
			goFiles = append(goFiles, relFile)
		}
	}
	if len(goFiles) == 0 {
		return nil, nil
	}

	// The go.mod files are production files: the modules come from there.
	mods := readModules(repoPath, prodFiles)

	// One package at a time, because a test reaches production code through what
	// the package's own functions return: `testRunner().Doctor(...)`, or
	// `s := New(cfg); s.Serve()`. Those return types come from the directory's test
	// files (where helpers like testRunner live) and its production files (where
	// constructors live), so both are read for each directory that has tests.
	testsByDir := map[string][]string{}
	var dirs []string
	for _, rel := range goFiles {
		dir := factpath.Dir(rel)
		if _, ok := testsByDir[dir]; !ok {
			dirs = append(dirs, dir)
		}
		testsByDir[dir] = append(testsByDir[dir], rel)
	}
	prodByDir := map[string][]string{}
	for _, rel := range prodFiles {
		if strings.HasSuffix(rel, ".go") && !isGoTestFile(rel) {
			if dir := factpath.Dir(rel); testsByDir[dir] != nil {
				prodByDir[dir] = append(prodByDir[dir], rel)
			}
		}
	}

	perDir := parallel.MapFiles(ctx, dirs, func(dir string) []facts.Fact {
		return refsFromGoTestDir(repoPath, dir, testsByDir[dir], prodByDir[dir], mods)
	})

	var out []facts.Fact
	for _, ff := range perDir {
		out = append(out, ff...)
	}
	return out, nil
}

// refsFromGoTestDir is refsFromGoTestFile for every test file of one directory, sharing
// the return types its functions declare.
func refsFromGoTestDir(repoPath, dir string, tests, prods []string, mods goModules) []facts.Fact {
	type parsed struct {
		rel string
		f   *ast.File
	}
	var testAST []parsed
	var all []*ast.File
	for _, rel := range tests {
		if f := parseGoTest(repoPath, rel); f != nil {
			testAST = append(testAST, parsed{rel, f})
			all = append(all, f)
		}
	}
	for _, rel := range prods {
		src, err := os.ReadFile(filepath.Join(repoPath, rel))
		if err != nil {
			continue
		}
		if f, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution); err == nil {
			all = append(all, f)
		}
	}
	returns := collectReturnTypes(all, mods.importPathOf(dir), mods, nil, nil)

	// The helper functions of each package of the directory (svc and svc_test are two):
	// a test reaches what a helper in any of its package's test files calls.
	helpers := map[string]map[string]bool{}
	for _, p := range testAST {
		pkg := p.f.Name.Name
		if helpers[pkg] == nil {
			helpers[pkg] = map[string]bool{}
		}
		for _, d := range p.f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && testCaseKind(fd) == facts.TestCaseHelper {
				helpers[pkg][fd.Name.Name] = true
			}
		}
	}

	var out []facts.Fact
	for _, p := range testAST {
		out = append(out, refsFromGoTestFile(p.f, p.rel, mods, returns, helpers[p.f.Name.Name])...)
	}
	return out
}

// testCaseKind classifies a test file's function for test selection.
func testCaseKind(fd *ast.FuncDecl) byte {
	switch name := fd.Name.Name; {
	case fd.Recv != nil:
		return facts.TestCaseMethod
	case name == "init" || name == "TestMain":
		return facts.TestCasePackage
	case facts.IsGoTestFunc(name):
		return facts.TestCaseTest
	}
	return facts.TestCaseHelper
}

// parseGoTest reads and parses one test file, keeping its clean declarations when it
// parses only in part.
func parseGoTest(repoPath, relFile string) *ast.File {
	src, err := os.ReadFile(filepath.Join(repoPath, relFile))
	if err != nil {
		clilog.Warnf("[go-extractor] error reading test file %s: %v", relFile, err)
		return nil
	}
	mode := parser.SkipObjectResolution
	if bytes.Contains(src, []byte("//go:embed")) {
		mode |= parser.ParseComments // the directives are comments
	}
	f, err := parser.ParseFile(token.NewFileSet(), relFile, src, mode)
	if err != nil {
		if f = keepCleanDecls(f); f == nil {
			clilog.Warnf("[go-extractor] error parsing test file %s: %v", relFile, err)
			return nil
		}
		log.Printf("[go-extractor] read test file %s in part: %v", relFile, err)
	}
	return f
}

// refsFromGoTestFile returns, for one parsed Go test file, a single reference-only fact
// carrying the production symbols it calls, or nil when it references nothing.
//
// Call targets are resolved with the PRODUCTION resolvers (callTarget,
// collectLocalTypes), so a reference from a test is spelled exactly
// as the same reference from production code would be, and the dead-code detector
// needs no special case. That also inherits goBuiltins filtering, so len/make/min
// never become phantom targets.
//
// Only call expressions yield targets — matching analyzeBody, which likewise
// ignores composite literals. A type constructed only as `Foo{}` from a test is
// therefore still reported dead, but so is one constructed only that way from
// production code: that blind spot is pre-existing and not specific to tests.
//
// returns holds the return types the package's functions declare, so a call through a
// function's result resolves.
//
// helpers names the helper functions of the file's package, across the directory's
// test files; each declaration records which it names, for test selection.
func refsFromGoTestFile(f *ast.File, relFile string, mods goModules, returns map[string][]string, helpers map[string]bool) []facts.Fact {
	base := resolveCtx{
		returnTypes: returns,
		pkgDir:      mods.importPathOf(factpath.Dir(relFile)),
		mods:        mods,
		// pkgNames is deliberately nil. It exists to recover a declared package name
		// that differs from its directory base ("go-auth" → package auth), which
		// needs a view of every parsed package — and this pass sees only test files.
		// Worse, a test file's own package name carries a _test suffix
		// (`package svc_test`), so feeding these in would alias the import under
		// test as "svc_test" and break the very idiom this exists to resolve.
		// buildFileImports then falls back to the import path's base, exactly as the
		// production pass does for any package it did not parse.
		imports: buildFileImports(f, mods, nil),
	}

	index := make(map[string]int)
	var rels []facts.Relation
	// cur is the declaration being read: each call target and helper it names is
	// recorded on it as well as on the file.
	var cur *facts.TestCase
	var cases []*facts.TestCase
	inCase := map[*facts.TestCase]map[int]bool{}
	add := func(target string) {
		if target == "" {
			return
		}
		i, ok := index[target]
		if !ok {
			i = len(rels)
			index[target] = i
			rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: target})
		}
		if cur != nil && !inCase[cur][i] {
			inCase[cur][i] = true
			cur.Rels = append(cur.Rels, i)
		}
	}
	begin := func(kind byte, name string) {
		cur = &facts.TestCase{Kind: kind, Name: name}
		cases = append(cases, cur)
		inCase[cur] = map[int]bool{}
	}
	collectCalls := func(n ast.Node, ctx resolveCtx) {
		named := map[string]bool{}
		ast.Inspect(n, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				// callTarget, as the production pass resolves calls: a plain chain
				// resolves as it always did, and one through a call's result
				// (`testRunner().Doctor(...)`) resolves to a method of the type
				// the called function returns.
				add(callTarget(node.Fun, ctx))
			case *ast.Ident:
				// A helper named, called or passed as a value (t.Run(name, helper)).
				if helpers[node.Name] && !named[node.Name] && cur != nil {
					named[node.Name] = true
					cur.Refs = append(cur.Refs, node.Name)
				}
			}
			return true
		})
	}

	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			ctx := base
			if d.Recv != nil && len(d.Recv.List) > 0 {
				field := d.Recv.List[0]
				ctx.recvType = typeExprToString(field.Type)
				if len(field.Names) > 0 {
					ctx.recvVar = field.Names[0].Name
				}
			}
			ctx.localTypes = collectLocalTypes(d.Body, ctx)
			// A method is named alone: it counts for the whole package, so which
			// type it belongs to does not matter, and a generic receiver's
			// spelling would not fit the encoding.
			begin(testCaseKind(d), d.Name.Name)
			collectCalls(d.Body, ctx)
		case *ast.GenDecl:
			// File-scope initializers (`var _ = Register(handler)`) reference
			// production code with no enclosing function to attribute them to.
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if len(vs.Values) > 0 {
					begin(facts.TestCasePackage, vs.Names[0].Name)
				}
				for _, v := range vs.Values {
					collectCalls(v, base)
				}
			}
		}
	}

	var encoded []string
	refs := false
	for _, c := range cases {
		sort.Strings(c.Refs)
		refs = refs || len(c.Refs) > 0
		// Every test function is listed, so the file's tests can be named to -run;
		// other declarations only when they reach something.
		if c.Kind == facts.TestCaseTest || len(c.Rels) > 0 || len(c.Refs) > 0 {
			encoded = append(encoded, c.String())
		}
	}
	if len(rels) == 0 && !refs {
		return nil
	}
	props := map[string]any{"language": "go", facts.PropTestPackage: f.Name.Name}
	if len(encoded) > 0 {
		props[facts.PropTestCases] = encoded
	}
	if imps := repoTestImports(f, mods); len(imps) > 0 {
		props[facts.PropTestImports] = imps
	}
	if pats := embedPatterns(f); len(pats) > 0 {
		props[facts.PropEmbeds] = pats
	}
	return []facts.Fact{{
		Kind:      facts.KindTestRef,
		Name:      relFile,
		File:      relFile,
		Props:     props,
		Relations: rels,
	}}
}

// repoTestImports lists, sorted, the import paths of a test file that one of the
// repository's own modules owns. Test selection bounds a test by them: a Go test
// can only run code linked into its binary.
func repoTestImports(f *ast.File, mods goModules) []string {
	var out []string
	for _, imp := range f.Imports {
		ip, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if _, ok := mods.resolve(ip); ok {
			out = append(out, ip)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}
