package cppextractor

import (
	"context"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/extractors/detectnames"
	"github.com/enola-labs/enola/internal/extractors/ioclosure"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
)

// Language identifiers emitted as the per-fact "language" prop. This extractor is
// a C/C++ family extractor: .c (and C-context .h) files are parsed with the
// tree-sitter-c grammar, while .cpp/.cc/... (and C++-context .h) use tree-sitter-cpp.
const (
	langC   = "c"
	langCpp = "cpp"
)

// relFuncPtrCandidate is an internal, provisional relation kind for an identifier
// used as a function pointer (in an initializer value or a call argument). It is
// resolved by resolveFuncPtrRefs in Extract — rewritten to facts.RelCalls when the
// target names a real function in the snapshot, otherwise dropped — so it never
// appears in emitted facts.
const relFuncPtrCandidate = "func_ptr_candidate"

// relReceiverCallCandidate is emitted for obj.method()/ptr->method() when the
// file AST gives obj an explicit type. The project pass keeps it as a real call
// only when that type and qualified method resolve uniquely: to one declaration in
// the repository, or to the one declaration the caller can see (typeIndex.resolve).
const relReceiverCallCandidate = "receiver_call_candidate"

// writtenTypeMark precedes a receiver call candidate whose receiver is declared with a
// qualified type, after that type as written: `BitVector::Iterator|Iterator::Advance`.
const writtenTypeMark = "|"

const relLexicalFieldCall = "lexical_field_call_candidate"

// relCapitalizedCallCandidate is emitted for a bare capitalized C++ callee that is
// not a method of the enclosing class. canonicalizeTargets makes it an
// instantiation when the name is a type the caller can see, a call when it is a
// function, and drops it otherwise; it never appears in emitted facts.
const relCapitalizedCallCandidate = "capitalized_call_candidate"

// relQualifiedFuncValue is emitted for a qualified name in value position
// (`d->cb = ns::handler;`, `register(&Type::method)`). canonicalizeTargets resolves
// it like a qualified call and keeps it only when it names a function or method,
// so a static data member or an enumerator adds no edge; it never appears in
// emitted facts.
const relQualifiedFuncValue = "qualified_func_value"

// relDeclValueCandidate is emitted for a bare or template name passed as a value
// in a local declaration (`Holder h("a", Callback)`, an in-body table, a returned
// `Fn<T>`). canonicalizeTargets keeps it only when it resolves to a function and
// is not a data member of the caller's class (`Curve brepc(c)` passes the member
// c); it never appears in emitted facts.
const relDeclValueCandidate = "decl_value_candidate"

// relBareFuncValue is a C++ relFuncPtrCandidate that named a function by its short
// name: a bare name passed as a value. canonicalizeTargets resolves it as a call,
// except that a short name unique in the repository binds it only to a free
// function or a member of the caller's own class: a bare name never names another
// class's method, so `Fill(result, offset)` does not call some T::offset. It never
// appears in emitted facts.
const relBareFuncValue = "bare_func_value"

// CppExtractor extracts architectural facts from C and C++ source code using
// tree-sitter AST parsing (see cpp_ast.go for the walker implementation). It owns
// both languages: a per-file grammar choice (see parsedLanguage) routes .c files
// to tree-sitter-c and .cpp/... to tree-sitter-cpp, and every fact carries a
// "language" prop ("c" or "cpp") so the two are distinguishable downstream.
type CppExtractor struct{}

// New creates a new CppExtractor.
func New() *CppExtractor {
	return &CppExtractor{}
}

func (e *CppExtractor) Name() string {
	return "cpp"
}

// Detect returns true if the repository looks like a C or C++ project.
//
// The extractor handles both languages, so a pure-C source (.c) or an
// unambiguous C++ source extension (.cpp/.cc/.cxx/.hpp/...) is decisive. A build
// file (CMakeLists.txt/Makefile/meson.build/*.vcxproj) plus any header is also
// accepted. A bare .h alone is NOT a signal — that would false-positive on repos
// that merely vendor a header.
func (e *CppExtractor) Detect(repoPath string) (bool, error) {
	return e.DetectFiles(repoPath, detectnames.Walk(repoPath))
}

// DetectFiles implements plugin.FileListDetector: the same question answered over
// the names the engine already walked, with no depth bound to fall off.
//
// The bound this replaces was three directory levels, and dotnet/runtime keeps
// every one of its 3,270 C/C++ sources below it (src/coreclr/vm/... is four), so
// the extractor never ran and 5,574 files it owns were absent from the graph. The
// receipt said so all along — "claimed by cpp, which did not run this snapshot" —
// which is how the miss was sized rather than guessed at.
func (e *CppExtractor) DetectFiles(_ string, files []string) (bool, error) {
	return cfamily.Detect(files) || slices.ContainsFunc(files, cfamily.IsMetal), nil
}

// Extract parses C++ files with tree-sitter and emits architectural facts.
//
// It mirrors the Swift extractor's structure:
//   - Pass 1 walks each file's AST (extractFileAST) to emit declaration, member,
//     include-dependency and call-graph facts, while building a type index
//     (simple type name -> module dir) and a header index (header basename -> dir).
//   - dedupeSymbols merges header method prototypes with their out-of-line source
//     definitions (the same canonical name resolves both; see cpp_ast.go).
//   - canonicalizeTargets rewrites bare call/inheritance/instantiation edge targets
//     to canonical "<dir>.<...>" fact names so reverse traversal connects dependents.
//   - resolveIncludeDependencies rewrites quoted #include targets to module dirs.
//   - Module facts are emitted per directory.
func (e *CppExtractor) Extract(ctx context.Context, repoPath string, files []string) ([]facts.Fact, error) {
	return e.extract(ctx, repoPath, files, nil)
}

// ExtractWithTests implements plugin.TestAwareExtractor: Extract over files, plus
// one KindTestRef fact per test file (see testpass.go).
func (e *CppExtractor) ExtractWithTests(ctx context.Context, repoPath string, files, testFiles []string) ([]facts.Fact, error) {
	return e.extract(ctx, repoPath, files, testFiles)
}

// extract runs the C and C++ pass and, when the repository has shaders, the Metal
// pass over its own units (see metal.go), so neither resolves names in the other's.
func (e *CppExtractor) extract(ctx context.Context, repoPath string, files, testFiles []string) ([]facts.Fact, error) {
	read := func(relFile string) ([]byte, error) {
		return os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(relFile)))
	}
	headers := classifyMetalHeaders(files, read)
	var out []facts.Fact
	// A repository whose only C-family files are shaders and bare headers is no C
	// project: its headers are the host language's, as they were before shaders.
	metal := metalUnits(files, headers, read)
	if len(metal.files) == 0 {
		return extractC(ctx, repoPath, files, testFiles, read), nil
	}
	cFiles := slices.DeleteFunc(slices.Clone(files), func(f string) bool { return headers.own[f] })
	if cfamily.Detect(cFiles) {
		out = extractC(ctx, repoPath, cFiles, testFiles, read)
	}
	m := extractMetal(ctx, repoPath, files, metal, headers, out)
	dropCallsOf(out, m)
	return append(out, m...), nil
}

// extractC is the C and C++ pass.
func extractC(ctx context.Context, repoPath string, files, testFiles []string, read readFile) []facts.Fact {
	// Per-directory grammar attribution for bare .h headers: a header is C++ only
	// when its own directory subtree contains C++ sources. This localises a handful
	// of stray .cpp files (e.g. tools/ in a kernel tree) instead of flipping every
	// .h in the repo to the C++ grammar. One that stays C there and holds C++ is
	// read as C++ by its content (headerlang.go).
	hdrLang := buildHeaderLangIndex(withTests(files, testFiles))

	units := unitSet{
		langByFile: make(map[string]string),
		read:       read,
		parse:      extractFileAST,
		parseIn:    extractFileASTIn,
	}
	for _, relFile := range files {
		if lang := parsedLanguage(relFile, hdrLang); lang != "" {
			units.files = append(units.files, relFile)
			units.langByFile[relFile] = lang
		}
	}
	all := extractUnits(ctx, repoPath, units, testFiles, hdrLang)

	// A SwiftPM C target is one module, its include/ directory included.
	return foldSPMTargets(all, spmCTargets(repoPath, units.files))
}

// unitSet is the files one pass extracts and resolves together.
type unitSet struct {
	files      []string
	langByFile map[string]string // rel path -> "c"/"cpp"
	read       readFile
	parse      func(src []byte, relFile, lang string, macros macroTable) []facts.Fact
	// parseIn, when set, parses a file as the body of a namespace: one included
	// only inside that namespace (wrappedIncludes).
	parseIn func(src []byte, relFile, lang string, macros macroTable, ns []string) []facts.Fact
	// qualify, when set, renames what the files declare alike before they are merged.
	qualify func(perFile [][]facts.Fact)
}

// extractUnits parses a set of units and resolves them against one another, and the
// test files against them.
func extractUnits(ctx context.Context, repoPath string, units unitSet, testFiles []string, hdrLang map[string]string) []facts.Fact {
	var allFacts []facts.Fact
	cppFiles, langByFile := units.files, units.langByFile

	modules := make(map[string]bool)
	dirLang := make(map[string]string)              // dir -> module language ("c"/"cpp")
	types := newTypeIndex()                         // simple type name -> declaring dirs
	funcNames := make(map[string]bool)              // short names of all functions/methods
	moduleRefs := make(map[string][]facts.Relation) // dir -> file-scope macro-call refs

	headerIndex := buildHeaderPathIndex(cppFiles)
	headerDirs := buildHeaderDirIndex(cppFiles)

	// Pre-pass: build a project-wide #define table (parallel scan), so a file-scope
	// macro invocation (CONFIGFS_ATTR, DEVICE_ATTR_RO, …) can be expanded using the
	// definition that lives in a header, recovering the token-pasted callbacks it
	// references. Merged in file order for deterministic last-write-wins.
	// The same read settles the language of a header its directory leaves as C.
	perFileMacros, isCpp := collectFileMacros(ctx, cppFiles, units.read, func(relFile string) bool {
		return langByFile[relFile] == langC && undecidedHeader(relFile, hdrLang)
	})
	byContent := make(map[string]bool)
	for i, f := range cppFiles {
		if isCpp[i] {
			langByFile[f] = langCpp
			byContent[f] = true
		}
	}
	macros := macroTable{}
	for _, t := range perFileMacros {
		for name, def := range t {
			macros[name] = def
		}
	}
	tests := newTestPass(ctx, repoPath, testFiles, hdrLang, cppFiles, perFileMacros)

	// extractFileAST is pure; parse in parallel. The type index below is then
	// rebuilt by iterating the per-file results in file order, so it (and the order
	// of the directories declaring a duplicated name) is identical to a serial run.
	readUnit := func(relFile string) ([]byte, bool) {
		src, err := units.read(relFile)
		if err != nil {
			clilog.Warnf("[cpp-extractor] error reading %s: %v", relFile, err)
			return nil, false
		}
		if byContent[relFile] {
			src = blankNamespaceMacros(blankClassMacros(src, macros), macros)
		}
		return src, true
	}
	perFileFacts := parallel.MapFiles(ctx, cppFiles, func(relFile string) []facts.Fact {
		src, ok := readUnit(relFile)
		if !ok {
			return nil
		}
		return units.parse(src, relFile, langByFile[relFile], macros)
	})
	if wrapped := wrappedIncludes(perFileFacts, cppFiles); units.parseIn != nil {
		for i, ns := range wrapped {
			if src, ok := readUnit(cppFiles[i]); ok {
				perFileFacts[i] = units.parseIn(src, cppFiles[i], langByFile[cppFiles[i]], macros, ns)
				for j := range perFileFacts[i] {
					delete(perFileFacts[i][j].Props, namespaceProp)
				}
			}
		}
	}
	qualifyMains(perFileFacts, cppFiles)
	if units.qualify != nil {
		units.qualify(perFileFacts)
	}

	for i, fileFacts := range perFileFacts {
		relFile := cppFiles[i]
		dir := factpath.Dir(relFile)

		for _, f := range fileFacts {
			// The walker emits a KindModule fact only to host file-scope macro-call
			// references; fold those into the per-dir set and emit one canonical
			// module fact per directory below.
			if f.Kind == facts.KindModule {
				moduleRefs[dir] = append(moduleRefs[dir], f.Relations...)
				continue
			}
			allFacts = append(allFacts, f)
		}

		modules[dir] = true
		// A directory mixing C and C++ sources is treated as a C++ module; a
		// C-only directory stays "c".
		if langByFile[relFile] == langCpp {
			dirLang[dir] = langCpp
		} else if dirLang[dir] == "" {
			dirLang[dir] = langC
		}

		// Index declared types so edge targets resolve.
		for _, fact := range fileFacts {
			if fact.Kind != facts.KindSymbol {
				continue
			}
			sk, _ := fact.PropAny("symbol_kind").(string)
			switch sk {
			case facts.SymbolClass, facts.SymbolStruct, facts.SymbolEnum, facts.SymbolInterface:
				if simple := lastScopeComponent(fact.Name); simple != "" {
					if fact.PropBool("nested_type") {
						simple = strings.TrimPrefix(fact.Name, dir+".")
					}
					types.addFact(simple, dir, fact)
				}
			case facts.SymbolFunc, facts.SymbolMethod:
				if simple := lastScopeComponent(fact.Name); simple != "" {
					funcNames[simple] = true
				}
			}
		}
	}

	// Emit module facts per directory, before func-pointer resolution so the
	// file-scope registration-macro references collected on them (module_init(foo),
	// EXPORT_SYMBOL(foo)) resolve and canonicalise alongside ordinary edges.
	for dir := range modules {
		lang := dirLang[dir]
		if lang == "" {
			lang = langC
		}
		allFacts = append(allFacts, facts.Fact{
			Kind:      facts.KindModule,
			Name:      dir,
			File:      dir,
			Props:     map[string]any{"language": lang},
			Relations: moduleRefs[dir],
		})
	}

	// Resolve provisional func-pointer references (initializer values, call
	// arguments, and file-scope macro-call arguments): keep only those that name a
	// real function, rewriting them to call edges; drop the rest so ordinary data
	// identifiers create no edge.
	testRefs := tests.resolve(ctx, repoPath, allFacts)
	resolveFuncPtrRefs(allFacts, funcNames)

	// Merge header method declarations with source definitions.
	foldHeaderAlternatives(allFacts)
	fuseStaticPrototypes(allFacts)
	// A name is a macro where the project defines it and no type bears it.
	isMacro := func(name string) bool {
		_, defined := macros[name]
		return defined && len(types.dirs[name]) == 0
	}
	prototyped := bodilessCallables(allFacts)
	allFacts = dedupeSymbols(allFacts, isMacro)

	// Canonicalise edge targets. A bare call is initially scoped to its caller's
	// directory; when that name is not declared there but exactly one function in
	// the repository has the same short name, bind it to that declaration. This
	// recovers free functions declared through headers without guessing among
	// overloads or common helper names.
	visibility := buildIncludeVisibility(allFacts, headerIndex, headerDirs)
	allFacts, joined := joinSplitDeclarations(allFacts, prototyped, types, visibility, isMacro, nil)
	visibility.declaredIn = joined.declaredIn
	carryOverride(allFacts, visibility)
	resolution := canonicalizeTargets(allFacts, types, indexFunctionNames(allFacts).withAliases(joined), visibility)
	resolveConstructions(allFacts, types, visibility)
	joined.finish(allFacts, testRefs)
	log.Printf("[cpp-extractor] call resolution: total=%d exact=%d type_scoped=%d unique_short=%d qualified_suffix=%d enclosing_scope=%d receiver_resolved=%d receiver_rejected=%d rejected_no_include_path=%d unresolved=%d",
		resolution.total, resolution.exact, resolution.typeScoped, resolution.uniqueShort, resolution.qualifiedSuffix, resolution.enclosingScope, resolution.receiverResolved, resolution.receiverRejected, resolution.noIncludePath, resolution.unresolved)

	// Propagate the direct-I/O signal transitively over the (now-canonical) call
	// graph, so a function reaching a file/socket primitive through a wrapper is
	// also performs_io — lets the performance analyzer flag an in-loop wrapper call
	// as an N+1.
	opaque := cppOpaqueToIO(allFacts)
	ioclosure.PropagateWith(allFacts, ioclosure.Options{Opaque: func(name string) bool { return opaque[name] }})

	// Resolve quoted #include targets to module dirs.
	allFacts = resolveIncludeDependencies(allFacts, headerIndex)
	allFacts = bindIncludeFiles(allFacts, cppFiles, langByFile)
	dropAlternativeMarks(allFacts)

	return append(allFacts, testRefs...)
}

// collectFileMacros reads each file's #defines and, where undecided, whether it
// reads as C++ (headerlang.go), both in file order.
func collectFileMacros(ctx context.Context, files []string, read readFile, undecided func(relFile string) bool) ([]macroTable, []bool) {
	type prepass struct {
		macros macroTable
		isCpp  bool
	}
	perFile := parallel.MapFiles(ctx, files, func(relFile string) prepass {
		src, err := read(relFile)
		if err != nil {
			return prepass{}
		}
		p := prepass{macros: macroTable{}, isCpp: undecided(relFile) && readsAsCpp(src)}
		collectMacros(src, p.macros)
		return p
	})
	macros, isCpp := make([]macroTable, len(files)), make([]bool, len(files))
	for i, p := range perFile {
		macros[i], isCpp[i] = p.macros, p.isCpp
	}
	return macros, isCpp
}

// dedupeSymbols merges duplicate symbol facts that share a canonical name — most
// importantly a class's header method prototype and its out-of-line source
// definition. The definition (has_body=true) is authoritative for File/Line/EndLine and
// carries the call-graph relations; props and relations are unioned.
// resolveFuncPtrRefs finalizes the provisional relFuncPtrCandidate edges emitted
// for identifiers used as function pointers (initializer values, call arguments).
// An edge is kept — rewritten to facts.RelCalls — only when its target's short
// name is an actual function/method in the snapshot; otherwise it is dropped, so a
// data identifier that merely shares a name space with nothing real adds no edge.
// Duplicates of an edge already present on the fact are collapsed.
func resolveFuncPtrRefs(allFacts []facts.Fact, funcNames map[string]bool) {
	for i := range allFacts {
		rels := allFacts[i].Relations
		if len(rels) == 0 {
			continue
		}
		seen := make(map[string]bool, len(rels))
		for _, r := range rels {
			if r.Kind != relFuncPtrCandidate {
				seen[r.Kind+"\x00"+r.Target] = true
			}
		}
		out := rels[:0]
		for _, r := range rels {
			if r.Kind == relFuncPtrCandidate {
				if !funcNames[lastScopeComponent(r.Target)] {
					continue // not a real function — drop the provisional edge
				}
				if seen[facts.RelCalls+"\x00"+r.Target] {
					continue // already a real call edge to the same target
				}
				seen[facts.RelCalls+"\x00"+r.Target] = true
				r.Kind = facts.RelCalls
				if allFacts[i].PropString("language") == langCpp {
					r.Kind = relBareFuncValue
				}
			}
			out = append(out, r)
		}
		allFacts[i].Relations = out
	}
}

func dedupeSymbols(in []facts.Fact, isMacro func(string) bool) []facts.Fact {
	// A name any free `static` declaration bears is one declaration across the files
	// that hold it: a header's static stub stands in for the definition a
	// configuration builds instead. Those names fold by name alone, as do the
	// file-qualified names of internal linkage (internallinkage.go).
	foldByName := map[string]bool{}
	for _, f := range in {
		if f.PropString("symbol_kind") == facts.SymbolFunc && f.PropBool("static") {
			foldByName[f.Name] = true
		}
	}
	folds := func(f facts.Fact) bool { return cppInternalName(f.Name) || foldByName[f.Name] }
	// Otherwise overloads are facts of one name that differ by signature: a
	// prototype joins the definition of its own signature, and only that one.
	keyFor := func(f facts.Fact) string {
		if cppCallable(f) && !folds(f) {
			return f.Name + "\x00" + f.PropString("signature")
		}
		return f.Name
	}
	bodies := map[string]int{}
	type definition struct{ key, signature string }
	definitions := map[string][]definition{} // by name, one per distinct definition key
	declaredExactly := map[string]bool{}
	for _, f := range in {
		if !cppCallable(f) || folds(f) {
			continue
		}
		key := keyFor(f)
		if !f.PropBool("has_body") {
			declaredExactly[key] = true
			continue
		}
		if bodies[key]++; bodies[key] == 1 {
			definitions[f.Name] = append(definitions[f.Name], definition{key, f.PropString("signature")})
		}
	}
	// A prototype spells its parameters as its header does (a macro, an alias, a
	// `struct` tag) where the definition spells them as its source does. With no
	// definition of its exact signature it joins the one definition it can be
	// the same declaration as (cppSignaturesCompatible), unless that definition
	// already has a prototype of its own. Otherwise it stays a declaration of its own.
	declaredBy := func(f facts.Fact) string {
		key := keyFor(f)
		if !cppCallable(f) || f.PropBool("has_body") || bodies[key] > 0 || folds(f) {
			return key
		}
		var match []string
		for _, d := range definitions[f.Name] {
			if !declaredExactly[d.key] && cppSignaturesCompatible(f.PropString("signature"), d.signature, isMacro) {
				match = append(match, d.key)
			}
		}
		if len(match) == 1 {
			return match[0]
		}
		return key
	}
	byName := make(map[string]int)
	out := make([]facts.Fact, 0, len(in))
	for _, f := range in {
		if f.Kind != facts.KindSymbol {
			out = append(out, f)
			continue
		}
		key := declaredBy(f)
		if bodies[key] > 1 {
			out = append(out, f)
			continue
		}
		if j, ok := byName[key]; ok {
			mergeSymbol(&out[j], f)
			continue
		}
		byName[key] = len(out)
		out = append(out, f)
	}
	return out
}

func mergeSymbol(dst *facts.Fact, src facts.Fact) {
	dstHasBody, _ := dst.PropAny("has_body").(bool)
	srcHasBody, _ := src.PropAny("has_body").(bool)

	// Prefer the definition's location, span and doc; a prototype's doc stands in
	// for a definition that has none, through the union below. The span moves with the
	// location: a header prototype's one line, kept against the definition's file and
	// start, would describe neither.
	if srcHasBody && !dstHasBody {
		dst.File = src.File
		dst.Line = src.Line
		dst.EndLine = src.EndLine
		facts.CopyDoc(dst, src)
	}

	// Union props, preferring truthy booleans and keeping a non-empty receiver.
	for k, v := range src.Props {
		switch existing := dst.PropAny(k); existing {
		case nil:
			dst.SetProp(k, v)
		default:
			if b, ok := v.(bool); ok && b {
				dst.SetProp(k, true)
			}
			if k == "receiver" {
				if s, ok := v.(string); ok && s != "" {
					dst.SetProp(k, s)
				}
			}
		}
	}
	// A method identity wins over a plain function (out-of-line defs are methods).
	if skSrc, _ := src.PropAny("symbol_kind").(string); skSrc == facts.SymbolMethod {
		dst.SetProp("symbol_kind", facts.SymbolMethod)
	}

	// Union relations (dedup by kind+target).
	for _, r := range src.Relations {
		dup := false
		for _, e := range dst.Relations {
			if e.Kind == r.Kind && e.Target == r.Target {
				dup = true
				break
			}
		}
		if !dup {
			dst.Relations = append(dst.Relations, r)
		}
	}
}

// canonicalizeTargets rewrites bare simple-name / "Scope::name" targets of
// call-graph and inheritance relations to canonical "<dir>.<...>" fact names using
// the type index. Targets that already contain "." are left unchanged.
//
// Unresolved RelInstantiates edges are DROPPED: a bare capitalized callee that is
// not a known repo type is almost always a C-style macro or function (e.g.
// Malloc, List_Nbr), not a constructor — keeping them would flood the graph with
// false instantiation edges. RelImplements / RelCalls to unknown (external) names
// are kept, since cross-module/external inheritance and calls are meaningful.
type callResolutionStats struct {
	total, exact, typeScoped, uniqueShort, qualifiedSuffix        int
	enclosingScope                                                int
	receiverResolved, receiverRejected, noIncludePath, unresolved int
}

func canonicalizeTargets(allFacts []facts.Fact, types typeIndex, functions functionNames, visibility *includeVisibility) callResolutionStats {
	var stats callResolutionStats
	known := make(map[string]bool)
	callable := make(map[string]bool)
	methods := make(map[string]bool)
	dataMembers := make(map[string]bool) // Class::field
	for i := range allFacts {
		if allFacts[i].Kind == facts.KindSymbol {
			known[allFacts[i].Name] = true
			switch sk := allFacts[i].PropString("symbol_kind"); sk {
			case facts.SymbolFunc, facts.SymbolMethod:
				callable[allFacts[i].Name] = true
				if sk == facts.SymbolMethod {
					methods[allFacts[i].Name] = true
				}
			case facts.SymbolVariable, facts.SymbolConstant:
				if allFacts[i].PropString("receiver") != "" {
					dataMembers[allFacts[i].Name] = true
				}
			}
		}
	}
	for alias, to := range functions.aliases {
		known[alias], callable[alias], methods[alias] = true, callable[to], methods[to]
	}
	qualifyBases(allFacts, types, visibility)
	returns := newReturnIndex(allFacts, known, functions, types, visibility)
	bases := classBases(allFacts, types, visibility)
	fields := newCppFieldIndex(allFacts)
	enclosing := newEnclosingLookup(allFacts, types, bases, known, visibility)
	for i := range allFacts {
		if allFacts[i].Kind == facts.KindSymbol {
			resolveLoopCalls(&allFacts[i], known, functions)
		}
		rels := allFacts[i].Relations
		kept := rels[:0]
		source := sourceDir(&allFacts[i])
		for _, r := range rels {
			if r.Kind == relLexicalFieldCall {
				field, method, ok := strings.Cut(r.Target, ".")
				if !ok {
					continue
				}
				typ := fields.receiver(&allFacts[i], field, bases, types, visibility)
				if typ == "" {
					continue
				}
				r.Kind, r.Target = relReceiverCallCandidate, typ+"::"+method
			}
			// A type written by its simple name inside a method means the nearest
			// enclosing scope that declares one: a nested class of the method's own
			// class, then of its namespaces. Outside them it stays the simple name.
			switch r.Kind {
			case relCapitalizedCallCandidate, facts.RelInstantiates:
				r.Target = scopedTypeName(&allFacts[i], r.Target, types, visibility)
			case relReceiverCallCandidate:
				if written, target, ok := strings.Cut(r.Target, writtenTypeMark); ok {
					r.Target = target
					if nested := scopedQualifiedType(&allFacts[i], written, types, visibility); nested != "" {
						r.Target = nested + strings.TrimPrefix(target, lastScopeComponent(written))
						break
					}
				}
				if typ, rest, ok := strings.Cut(r.Target, "::"); ok {
					// A pointer receiver is marked `T->`: scope T, and keep the mark.
					// A namesake of the pointer's type in the caller's namespace that the
					// caller cannot see is another target's class: keep the name as written.
					base, arrow := strings.CutSuffix(typ, "->")
					typ = scopedTypeName(&allFacts[i], base, types, visibility)
					if arrow {
						if typ != base && types.resolve(typ, source, visibility, nil) == "" {
							typ = base
						}
						typ += "->"
					}
					r.Target = typ + "::" + rest
				}
			}
			// A capitalized callee is a type when the caller can see one by that
			// name; otherwise it must resolve as a call below, or it is dropped.
			callOnly := false
			if r.Kind == relDeclValueCandidate {
				if class, _, ok := cutLast(allFacts[i].Name, "::"); ok && dataMembers[class+"::"+lastScopeComponent(r.Target)] {
					continue
				}
				r.Kind = relQualifiedFuncValue
			}
			if r.Kind == relQualifiedFuncValue {
				r.Kind = facts.RelCalls
				callOnly = true
			}
			bareValue := false
			if r.Kind == relBareFuncValue {
				r.Kind = facts.RelCalls
				bareValue = true
			}
			if r.Kind == relCapitalizedCallCandidate {
				if types.resolve(r.Target, source, visibility, nil) != "" {
					r.Kind = facts.RelInstantiates
				} else {
					if allFacts[i].PropString("symbol_kind") == facts.SymbolMethod {
						allFacts[i].AddPropStrings(facts.PropMemberCalls, r.Target)
					}
					r.Kind = facts.RelCalls
					r.Target = source + "." + r.Target
					callOnly = true
				}
			}
			// declaresMember narrows a duplicated type name to the directories whose
			// copy has the member this edge names.
			declaresMember := func(dir string) bool {
				_, scoped := functions.scoped[dir+"."+r.Target]
				return scoped || known[dir+"."+r.Target]
			}
			switch r.Kind {
			case facts.RelImplements, facts.RelDependsOn:
				if slices.Contains(allFacts[i].PropStrings("type_parameters"), r.Target) {
					break
				}
				if !strings.Contains(r.Target, ".") {
					if dir := types.resolve(r.Target, source, visibility, nil); dir != "" {
						r.Target = types.canonical(dir, r.Target)
					}
				}
			case facts.RelInstantiates:
				if !strings.Contains(r.Target, ".") {
					dir := types.resolve(r.Target, source, visibility, nil)
					if dir == "" {
						// drop: not a known type (macro / external function), or a
						// name declared in several directories none of which the
						// caller can be shown to mean.
						continue
					}
					r.Target = types.canonical(dir, r.Target)
				}
			case relReceiverCallCandidate:
				stats.total++
				if target, ok := returns.resolveMarkedCandidate(r.Target, source); ok {
					r.Target = target
				} else {
					stats.receiverRejected++
					continue
				}
				typ, method, ok := cutLast(r.Target, "::")
				if !ok || len(types.dirs[typ]) == 0 {
					stats.receiverRejected++
					continue
				}
				if dir := types.resolve(typ, source, visibility, declaresMember); dir != "" {
					candidate := types.canonical(dir, typ) + "::" + method
					if !known[candidate] {
						candidate = functions.scoped[candidate]
					}
					if candidate != "" {
						r.Kind = facts.RelCalls
						r.Target = candidate
						stats.receiverResolved++
						break
					}
				}
				// A member the type inherits: declared on the nearest base that has
				// it, and the call keeps the type it was made on.
				if dir := types.resolve(typ, source, visibility, nil); dir != "" {
					own := types.canonical(dir, typ)
					name := r.Target[strings.LastIndex(r.Target, "::")+2:]
					if decl := bases.lookup(own, name, known); decl != "" {
						r.Kind = facts.RelCalls
						r.Target = decl
						allFacts[i].AddInheritedCalls(own + "::" + name)
						stats.receiverResolved++
						break
					}
				}
				canonical := functions.qualified[r.Target]
				if canonical == "" || !visibility.allows(source, canonical) {
					stats.receiverRejected++
					continue
				}
				r.Kind = facts.RelCalls
				r.Target = canonical
				stats.receiverResolved++
			case facts.RelCalls:
				stats.total++
				if prefix := source + "."; strings.HasPrefix(r.Target, prefix) {
					name := strings.TrimPrefix(r.Target, prefix)
					if !strings.Contains(name, "::") && allFacts[i].PropString("receiver") != "" {
						if end := strings.LastIndex(allFacts[i].Name, "::"); end >= 0 {
							// The caller's own class: as named beside the caller, then
							// as the type index finds it. An out-of-line definition
							// sits in a different directory than its class.
							classes := []string{allFacts[i].Name[:end]}
							if scope, ok := strings.CutPrefix(allFacts[i].Name[:end], prefix); ok {
								for _, c := range []string{scope, lastScopeComponent(scope)} {
									if dir := types.resolve(templateBase(c), source, visibility, nil); dir != "" {
										classes = append(classes, types.canonical(dir, templateBase(c)))
									}
								}
							}
							for _, class := range classes {
								if member := class + "::" + name; known[member] {
									r.Target = member
								} else if member := bases.lookup(class, name, known); member != "" {
									r.Target = member
								} else if bases.hasMember(class, name, known) {
									r.Target = class + "::" + name
								} else {
									continue
								}
								break
							}
						}
					}
				}
				if known[r.Target] {
					stats.exact++
					break
				}
				if canonical := functions.internals.resolve(&allFacts[i], r.Target, functions.includedSources); canonical != "" {
					r.Target = canonical
					stats.exact++
					break
				}
				resolved := false
				if !strings.Contains(r.Target, ".") {
					// "Scope::name" — resolve the scope (a class/namespace type) to its dir.
					if idx := strings.Index(r.Target, "::"); idx >= 0 {
						if dir := types.resolve(r.Target[:idx], source, visibility, declaresMember); dir != "" {
							r.Target = dir + "." + r.Target
							if known[r.Target] {
								stats.typeScoped++
								resolved = true
							}
						} else if canonical := functions.qualified[r.Target]; canonical != "" {
							if visibility.allows(source, canonical) {
								r.Target = canonical
								stats.qualifiedSuffix++
								resolved = true
							} else {
								stats.noIncludePath++
							}
						}
					}
				}
				if !resolved && !known[r.Target] {
					// A type-index rewrite may already have supplied the declaring
					// directory while omitting an enclosing namespace (dir.Type::m
					// versus dir.DB::Type::m). Resolve its qualified suffix first:
					// within that directory, then across the repository.
					if canonical := functions.scoped[r.Target]; canonical != "" {
						r.Target = canonical
						stats.qualifiedSuffix++
						resolved = true
					} else if _, candidate, ok := cutFactDir(r.Target); ok {
						if strings.Contains(candidate, "::") {
							if canonical := functions.qualified[candidate]; canonical != "" {
								if visibility.allows(source, canonical) {
									r.Target = canonical
									stats.qualifiedSuffix++
									resolved = true
								} else {
									stats.noIncludePath++
								}
							}
						}
					}
					// resolveCall scopes an unqualified call to the current directory.
					// Only rewrite that exact shape; qualified calls have different C++
					// lookup rules and need their own evidence.
					//
					// A module fact is left out. Its edges are file-scope macro
					// arguments, kept as references by name alone, and a bare
					// identifier there is too weak a signal to bind to a function
					// in another directory: on a C++ tree it ties modules to
					// whatever unrelated function shares a variable's name.
					prefix := source + "."
					if !resolved && allFacts[i].Kind != facts.KindModule && strings.HasPrefix(r.Target, prefix) {
						candidate := strings.TrimPrefix(r.Target, prefix)
						if strings.Contains(candidate, "::") {
							if canonical := functions.qualified[candidate]; canonical != "" {
								if visibility.allows(source, canonical) {
									r.Target = canonical
									stats.qualifiedSuffix++
									resolved = true
								} else {
									stats.noIncludePath++
								}
							}
						} else if canonical := enclosing.resolve(&allFacts[i], source, candidate); canonical != "" {
							r.Target = canonical
							stats.enclosingScope++
							resolved = true
						} else {
							if canonical := functions.short[candidate]; canonical != "" && bareNameMayBind(canonical, &allFacts[i], bareValue, source, callable, methods, types) {
								if visibility.allows(source, canonical) {
									r.Target = canonical
									stats.uniqueShort++
									resolved = true
								} else {
									stats.noIncludePath++
								}
							} else if canonical == "" {
								if only := functions.onlyInSight(candidate, source, allFacts[i].File, visibility, func(c string) bool {
									return bareNameMayBind(c, &allFacts[i], bareValue, source, callable, methods, types)
								}); only != "" {
									r.Target = only
									stats.uniqueShort++
									resolved = true
								}
							}
						}
					}
				}
				if !resolved && !known[r.Target] {
					if callOnly {
						continue
					}
					stats.unresolved++
				}
			}
			if callOnly && (!callable[r.Target] || isConstructorName(r.Target)) {
				// A typedef, a template parameter or a variable is not a call, and a
				// constructor is a type the index could not resolve: no edge, as before.
				continue
			}
			if bareValue && containsRelation(kept, r) {
				continue // the caller already calls it
			}
			kept = append(kept, r)
		}
		allFacts[i].Relations = kept
	}
	return stats
}

func containsRelation(rels []facts.Relation, r facts.Relation) bool {
	for _, e := range rels {
		if e.Kind == r.Kind && e.Target == r.Target {
			return true
		}
	}
	return false
}

// bareNameMayBind reports whether a bare name the caller writes may be the
// function canonical, found by its unique short name. A free function may be, and
// so may a constructor (`T(x)` of a lower-case class constructs it). A member of
// a class or struct may not from C, where a bare name never names a struct member
// (a function-pointer member is called through its object, and a bare `cmd(…)` is
// a parameter or local), nor from outside any member function in C++. A member
// function's bare call may reach a member of its class or a base; passed as a
// value, only of its own class (namesFreeOrOwnMember).
func bareNameMayBind(canonical string, caller *facts.Fact, bareValue bool, source string, callable, methods map[string]bool, types typeIndex) bool {
	if bareValue {
		return namesFreeOrOwnMember(canonical, caller, source, callable, methods)
	}
	if !methods[canonical] || isConstructorName(canonical) || !memberOfKnownType(canonical, types) {
		return true
	}
	return caller.PropString("language") != langC && caller.PropString("symbol_kind") == facts.SymbolMethod
}

// memberOfKnownType reports whether canonical's scope is a class, struct or enum
// the repository declares; a "member" of anything else is a misread free function.
func memberOfKnownType(canonical string, types typeIndex) bool {
	_, scoped, _ := cutFactDir(canonical)
	scope, _, ok := cutLast(scoped, "::")
	if !ok {
		return false
	}
	owner, _, _ := strings.Cut(lastScopeComponent(scope), "<")
	return len(types.dirs[owner]) > 0
}

// namesFreeOrOwnMember reports whether a bare name passed as a value may name
// canonical: a free function, or a member of the class the caller belongs to (a
// static member function named from inside its class).
func namesFreeOrOwnMember(canonical string, caller *facts.Fact, source string, callable, methods map[string]bool) bool {
	if !callable[canonical] {
		return false
	}
	if !methods[canonical] {
		return true
	}
	_, scoped, _ := cutFactDir(canonical)
	class, _, ok := cutLast(scoped, "::")
	if !ok {
		return true
	}
	own, _, ok := cutLast(strings.TrimPrefix(caller.Name, source+"."), "::")
	return ok && own == class
}

// cutLast splits s around the last sep.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// isConstructorName reports whether a canonical name ends in Type::Type (or
// Type<T>::Type), the name a constructor is declared under.
func isConstructorName(name string) bool {
	parts := strings.Split(name[strings.LastIndex(name, ".")+1:], "::")
	if len(parts) < 2 {
		return false
	}
	class, _, _ := strings.Cut(parts[len(parts)-2], "<")
	return parts[len(parts)-1] == class
}

// typeIndex records every directory that declares a simple type name, in file
// order. Most names have one; a name with several (vendored copies of a header, or
// two modules that each define a Config) is resolved per referencing fact, never
// by which declaration happened to be indexed last.
type typeIndex struct {
	dirs map[string][]string
	// names maps "<dir>.<simple name>" to the fact that declares it there, so a
	// type inside a namespace or another type (dir.ns::Type) is reached by its
	// simple name. Empty when the directory declares that simple name twice.
	names map[string]string
	// primary holds "<dir>.<name>" for every name dir declares outside an #else
	// branch (propPreprocAlternative), under each spelling add indexes.
	primary map[string]bool
}

func newTypeIndex() typeIndex {
	return typeIndex{dirs: map[string][]string{}, names: map[string]string{}, primary: map[string]bool{}}
}

// addFact indexes a type fact under name, as add does, noting whether it is a
// preprocessor alternative.
func (t typeIndex) addFact(name, dir string, f facts.Fact) {
	t.add(name, dir, f.Name)
	if f.PropBool(propPreprocAlternative) {
		return
	}
	t.primary[dir+"."+name] = true
	t.primary[dir+"."+f.Name] = true
	if qualified, ok := strings.CutPrefix(f.Name, dir+"."); ok {
		t.primary[dir+"."+qualified] = true
	}
}

func (t typeIndex) add(name, dir, factName string) {
	if !slices.Contains(t.dirs[name], dir) {
		t.dirs[name] = append(t.dirs[name], dir)
	}
	indexUniqueName(t.names, dir+"."+name, factName)
	if name != factName {
		if !slices.Contains(t.dirs[factName], dir) {
			t.dirs[factName] = append(t.dirs[factName], dir)
		}
		indexUniqueName(t.names, dir+"."+factName, factName)
	}
	if qualified, ok := strings.CutPrefix(factName, dir+"."); ok && qualified != name {
		if !slices.Contains(t.dirs[qualified], dir) {
			t.dirs[qualified] = append(t.dirs[qualified], dir)
		}
		indexUniqueName(t.names, dir+"."+qualified, factName)
	}
}

// canonical names the declaration of name in dir.
func (t typeIndex) canonical(dir, name string) string {
	if declared := t.names[dir+"."+name]; declared != "" {
		return declared
	}
	return dir + "." + name
}

// resolve returns the directory whose declaration of name a fact in sourceDir
// refers to, or "" when the name is unknown or cannot be told apart. Only the
// copies the fact may see count: its own directory and the directories its
// includes may reach (mayReach). A name declared once is no exception, because a
// lone copy the source cannot include is another program's type that shares the
// name (a wrapper library's ScalarFunction, a vendored library's IntType), not the
// one meant. declares, when set, narrows the candidates to those that have the
// member being referenced (it is ignored when no copy passes, so a
// namespace-wrapped or inherited member still gets a directory for the later
// passes to work from). A name declared once resolves to its copy, and so does
// the one copy of several that has the member. Otherwise the fact's own directory
// wins, then the single directory its includes are known to reach: a copy only an
// unplaced include may reach is not picked from several on that alone. Anything
// else is ambiguous.
func (t typeIndex) resolve(name, sourceDir string, visibility *includeVisibility, declares func(dir string) bool) string {
	all := t.dirs[name]
	var candidates []string
	for _, dir := range all {
		if visibility.mayReach(sourceDir, dir) {
			candidates = append(candidates, dir)
		}
	}
	byMember := false
	if declares != nil {
		var narrowed []string
		for _, dir := range candidates {
			if declares(dir) {
				narrowed = append(narrowed, dir)
			}
		}
		if len(narrowed) > 0 {
			candidates, byMember = narrowed, true
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	candidates = t.preferPrimary(name, candidates)
	if len(candidates) == 1 && (len(all) == 1 || byMember) {
		return candidates[0]
	}
	if slices.Contains(candidates, sourceDir) {
		return sourceDir
	}
	visible := ""
	for _, dir := range candidates {
		if !visibility.reaches(sourceDir, dir) {
			continue
		}
		if visible != "" {
			return ""
		}
		visible = dir
	}
	return visible
}

// sourceDir is the directory a fact's edges originate from. A module fact's File
// is already its directory.
// baseIndex maps each class to its bases, both by canonical name.
type baseIndex map[string][]string

// classBases reads every class's bases, canonicalized as the implements relations
// they come from are.
func classBases(allFacts []facts.Fact, types typeIndex, visibility *includeVisibility) baseIndex {
	out := baseIndex{}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind != facts.RelImplements {
				continue
			}
			base := r.Target
			if slices.Contains(f.PropStrings("type_parameters"), base) {
				continue
			}
			if !strings.Contains(base, ".") {
				dir := types.resolve(base, sourceDir(f), visibility, nil)
				if dir == "" {
					continue
				}
				base = types.canonical(dir, base)
			}
			if !slices.Contains(out[f.Name], base) {
				out[f.Name] = append(out[f.Name], base)
			}
		}
	}
	return instantiateBaseParameters(out, allFacts, types, visibility)
}

// lookup returns the member a class inherits under name: the nearest base, breadth
// first, that declares it. "" when none does.
func (b baseIndex) lookup(class, name string, known map[string]bool) string {
	queue := append([]string{}, b[class]...)
	seen := map[string]bool{class: true}
	found := ""
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if seen[t] {
			continue
		}
		seen[t] = true
		owner := t
		if i := strings.IndexByte(owner, '<'); i >= 0 {
			owner = owner[:i]
		}
		if decl := owner + "::" + name; known[decl] {
			if found != "" && found != decl {
				return ""
			}
			found = decl
		} else {
			queue = append(queue, b[t]...)
		}
	}
	return found
}

func (b baseIndex) hasMember(class, name string, known map[string]bool) bool {
	for _, base := range b.ancestors(class) {
		if i := strings.IndexByte(base, '<'); i >= 0 {
			base = base[:i]
		}
		if known[base+"::"+name] {
			return true
		}
	}
	return false
}

// ancestors lists a class's bases, nearest first (breadth first), each once.
func (b baseIndex) ancestors(class string) []string {
	var out []string
	seen := map[string]bool{class: true}
	queue := append([]string(nil), b[class]...)
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
		queue = append(queue, b[t]...)
	}
	return out
}

func sourceDir(f *facts.Fact) string {
	if f.Kind == facts.KindModule {
		return f.Name
	}
	return factpath.Dir(f.File)
}

type includeVisibility struct {
	edges map[string]map[string]bool
	cache map[string]map[string]bool
	// maybe holds, for an include the index cannot place (a bare <name.h> found
	// through an -I path, an installed <pkg/name.h>, a path several headers end
	// with), an edge to every directory with a header of that file name. What
	// such a file sees is not known, so mayReach counts those directories as
	// possibly in sight.
	maybe      map[string]map[string]bool
	maybeCache map[string]map[string]bool
	// declaredIn holds, for a definition joined with a declaration in another
	// directory, the directories that declared it: a caller sees it through them.
	declaredIn map[string][]string
}

// buildIncludeVisibility records the module graph established by quoted includes.
// It deliberately uses the same basename index as resolveIncludeDependencies, so
// call resolution and the module graph cannot disagree about what an include names.
// headerDirs (file name to the directories with a header of that name) supplies the
// possible targets of an include the index does not place.
func buildIncludeVisibility(allFacts []facts.Fact, headerIndex headerPathIndex, headerDirs map[string][]string) *includeVisibility {
	v := &includeVisibility{edges: map[string]map[string]bool{}, cache: map[string]map[string]bool{},
		maybe: map[string]map[string]bool{}, maybeCache: map[string]map[string]bool{}}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency {
			continue
		}
		inc := f.PropString("include")
		target := headerIndex.resolve(f.File, inc, f.PropString("include_style"))
		source := factpath.Dir(f.File)
		if source == "" {
			continue
		}
		if target == "" {
			for _, dir := range headerDirs[path.Base(filepath.ToSlash(inc))] {
				if dir != source {
					addEdge(v.maybe, source, dir)
				}
			}
			continue
		}
		if source != target {
			addEdge(v.edges, source, target)
		}
	}
	return v
}

func addEdge(edges map[string]map[string]bool, from, to string) {
	if edges[from] == nil {
		edges[from] = map[string]bool{}
	}
	edges[from][to] = true
}

func (v *includeVisibility) allows(source, targetName string) bool {
	return v.seesDeclaration(source, targetName, false)
}

// seesDeclaration reports whether source reaches the directory of the declaration
// named targetName, or one that declared it before it was joined with its
// definition (splitdecl.go). With may, an include the index cannot place counts
// (mayReach).
func (v *includeVisibility) seesDeclaration(source, targetName string, may bool) bool {
	dir, _, ok := cutFactDir(targetName)
	if !ok {
		return false
	}
	reach := v.reaches
	if may {
		reach = v.mayReach
	}
	if reach(source, dir) {
		return true
	}
	for _, declared := range v.declaredIn[targetName] {
		if reach(source, declared) {
			return true
		}
	}
	return false
}

// reaches reports whether target is source itself or a module its quoted includes
// lead to, directly or transitively.
func (v *includeVisibility) reaches(source, target string) bool {
	if source == target {
		return true
	}
	if reachable, ok := v.cache[source]; ok {
		return reachable[target]
	}
	reachable := closure(source, v.edges, nil)
	v.cache[source] = reachable
	return reachable[target]
}

// mayReach is reaches with the includes the index could not place followed to
// every directory they may name: false only when source cannot include target.
func (v *includeVisibility) mayReach(source, target string) bool {
	if source == target {
		return true
	}
	if reachable, ok := v.maybeCache[source]; ok {
		return reachable[target]
	}
	reachable := closure(source, v.edges, v.maybe)
	v.maybeCache[source] = reachable
	return reachable[target]
}

// closure is the set of modules source's includes lead to over edges and extra.
func closure(source string, edges, extra map[string]map[string]bool) map[string]bool {
	reachable := map[string]bool{}
	queue := []string{source}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range [2]map[string]bool{edges[cur], extra[cur]} {
			for dir := range next {
				if reachable[dir] {
					continue
				}
				reachable[dir] = true
				queue = append(queue, dir)
			}
		}
	}
	return reachable
}

type functionNames struct {
	short, qualified map[string]string
	// scoped is qualified restricted to one directory, keyed "<dir>.<suffix>": the
	// lookup for a call whose directory is already known.
	scoped map[string]string
	// internals finds the internal-linkage declaration a file outside its own may
	// call (internallinkage.go); includedSources is what that depends on.
	internals       internalIndex
	includedSources map[string]bool
	// aliases names the definition each joined declaration became (splitdecl.go).
	aliases map[string]string
	// shorts lists every function of a short name, in fact order, each once, and
	// files the files declaring each.
	shorts map[string][]string
	files  map[string][]string
}

// onlyInSight is the one function of a short name several declare that a call in
// file (in directory source) means: the one file itself declares, else the one it
// can see when every other one is out of its sight, no include of source's leading
// to it. A C or C++ call names a function its translation unit declares, so a
// namesake in a library the caller never includes is not a candidate. "" when none
// or several are in sight, or one may be.
func (fn functionNames) onlyInSight(short, source, file string, visibility *includeVisibility, mayBind func(string) bool) string {
	// The caller's own file declaring one of them is the one it means: a declaration
	// there precedes the call in every translation unit that compiles it.
	own := ""
	for _, c := range fn.shorts[short] {
		if slices.Contains(fn.files[c], file) {
			if own != "" {
				own = ""
				break
			}
			own = c
		}
	}
	if own != "" && mayBind(own) {
		return own
	}
	only := ""
	for _, c := range fn.shorts[short] {
		if !visibility.seesDeclaration(source, c, true) {
			continue
		}
		// A header's static is declared only in the files that include that header,
		// which a directory in sight does not show: internals.resolve decides those.
		if _, internal := splitInternal(c); internal {
			return ""
		}
		if only != "" || !mayBind(c) || !visibility.allows(source, c) {
			return ""
		}
		only = c
	}
	return only
}

// indexFunctionNames maps both short names and namespace/class-qualified suffixes
// to canonical fact names. A value is usable only when the repository declares
// that spelling once; an empty value marks ambiguity.
func indexFunctionNames(allFacts []facts.Fact) functionNames {
	out := functionNames{short: map[string]string{}, qualified: map[string]string{}, scoped: map[string]string{}, shorts: map[string][]string{}, files: map[string][]string{}}
	out.includedSources = includedSourceNames(allFacts)
	out.internals = newInternalIndex(allFacts, out.includedSources)
	// A source file's static function is never found by name from another file,
	// but its name still counts: a header's static of a name some source also
	// declares static (a libc shim beside a tool's own helper) is not the one meant.
	sourceStatics := map[string]bool{}
	for i := range allFacts {
		f := &allFacts[i]
		if name, internal := splitInternal(f.Name); internal && f.Kind == facts.KindSymbol && !cfamily.IsHeader(f.File) {
			if sk := f.PropString("symbol_kind"); sk == facts.SymbolFunc || sk == facts.SymbolMethod {
				sourceStatics[lastScopeComponent(name)] = true
			}
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		kind := f.PropString("symbol_kind")
		if kind != facts.SymbolFunc && kind != facts.SymbolMethod {
			continue
		}
		// An internal declaration is found by the name it qualifies, and only a
		// header's, which every file including it sees.
		name, internal := splitInternal(f.Name)
		if internal && !cfamily.IsHeader(f.File) {
			continue
		}
		short := lastScopeComponent(name)
		if short == "" || internal && sourceStatics[short] {
			continue
		}
		indexUniqueName(out.short, short, f.Name)
		if !slices.Contains(out.shorts[short], f.Name) {
			out.shorts[short] = append(out.shorts[short], f.Name)
		}
		if !slices.Contains(out.files[f.Name], f.File) {
			out.files[f.Name] = append(out.files[f.Name], f.File)
		}
		if dir, qualified, ok := cutFactDir(name); ok && qualified != "" {
			if strings.Contains(qualified, "::") {
				// A call site can omit enclosing namespaces that are active through
				// its lexical context or a using declaration. Index every qualified
				// suffix (DB::Type::method and Type::method), but only a suffix unique
				// across the repository remains resolvable.
				for candidate := qualified; strings.Contains(candidate, "::"); {
					indexUniqueName(out.qualified, candidate, f.Name)
					if candidate != qualified {
						indexUniqueName(out.scoped, dir+"."+candidate, f.Name)
					}
					i := strings.Index(candidate, "::")
					candidate = candidate[i+2:]
				}
			}
		}
	}
	return out
}

func indexUniqueName(index map[string]string, key, canonical string) {
	if prior, exists := index[key]; !exists {
		index[key] = canonical
	} else if prior != canonical {
		index[key] = ""
	}
}

// resolveIncludeDependencies rewrites quoted #include dependency targets (bare
// header paths) to the module dir that declares the header. Includes that resolve
// to a different module are kept as inter-module edges; same-dir and unresolved
// (external/vendored/system) includes are marked accordingly.
func resolveIncludeDependencies(allFacts []facts.Fact, headerIndex headerPathIndex) []facts.Fact {
	kept := allFacts[:0]
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency {
			kept = append(kept, *f)
			continue
		}
		inc, _ := f.PropAny("include").(string)
		if inc == "" {
			kept = append(kept, *f)
			continue
		}
		if dir := headerIndex.resolve(f.File, inc, f.PropString("include_style")); dir != "" {
			for j := range f.Relations {
				if f.Relations[j].Kind == facts.RelImports {
					f.Relations[j].Target = dir
				}
			}
			f.SetProp("source", "internal")
		} else {
			if f.PropString("include_style") == "angle" {
				continue
			}
			f.SetProp("source", "external")
		}
		kept = append(kept, *f)
	}
	return kept
}

type headerPathIndex map[string]string

// buildHeaderPathIndex maps every path suffix to a module only while that suffix
// is unique. Thus "jemalloc/internal/mutex.h" cannot be stolen by re2's mutex.h,
// while a genuinely unambiguous local "other.h" remains resolvable.
func buildHeaderPathIndex(files []string) headerPathIndex {
	index := headerPathIndex{}
	for _, file := range files {
		if !cfamily.IsHeader(file) && !cfamily.IsMetal(file) {
			continue
		}
		for suffix := path.Clean(filepath.ToSlash(file)); suffix != "."; {
			indexUniqueName(index, suffix, factpath.Dir(file))
			i := strings.IndexByte(suffix, '/')
			if i < 0 {
				break
			}
			suffix = suffix[i+1:]
		}
	}
	return index
}

// buildHeaderDirIndex maps a header's file name to every directory with a header
// of that name, in file order.
func buildHeaderDirIndex(files []string) map[string][]string {
	out := map[string][]string{}
	for _, file := range files {
		if !cfamily.IsHeader(file) && !cfamily.IsMetal(file) {
			continue
		}
		base, dir := path.Base(filepath.ToSlash(file)), factpath.Dir(file)
		if !slices.Contains(out[base], dir) {
			out[base] = append(out[base], dir)
		}
	}
	return out
}

func (index headerPathIndex) resolve(sourceFile, include, style string) string {
	include = path.Clean(filepath.ToSlash(include))
	if include == "." || include == "" {
		return ""
	}
	// A bare <assert.h> or <stdint.h> denotes the toolchain even when a vendored
	// library happens to contain a file with that basename.
	if style == "angle" && !strings.ContainsRune(include, '/') {
		return ""
	}
	if relative := path.Clean(path.Join(factpath.Dir(sourceFile), include)); index[relative] != "" {
		return index[relative]
	}
	return index[include]
}

// lastScopeComponent returns the final "::"-separated component of a "<dir>.<...>"
// fact name (e.g. "Geo.gmsh::Base" -> "Base").
func lastScopeComponent(name string) string {
	// Drop the "<dir>." prefix, and the file qualifier of an internal declaration.
	if _, scoped, ok := cutFactDir(name); ok {
		name = scoped
	}
	name, _ = splitInternal(name)
	if idx := strings.LastIndex(name, "::"); idx >= 0 {
		return name[idx+2:]
	}
	return name
}

// cutFactDir splits a fact name "<dir>.<scoped name>" around the dot that ends
// its directory. A directory may have dots of its own ("xnr/xnr_1.0.encode"; the
// repository root is ".", so its names start with ".."), but an identifier has
// none: that dot is the last one before the scoped name's first "::" or "<". Past
// those a template argument may hold one (`Pack<Ts...>`).
func cutFactDir(name string) (dir, scoped string, ok bool) {
	end := len(name)
	if i := strings.Index(name, "::"); i >= 0 {
		end = i
	}
	if i := strings.IndexByte(name[:end], '<'); i >= 0 {
		end = i
	}
	dot := strings.LastIndexByte(name[:end], '.')
	if dot < 0 {
		return name, "", false
	}
	return name[:dot], name[dot+1:], true
}

// --- file extension helpers ---

// parsedLanguage reports which grammar should parse a file, or "" if the file is
// not a C/C++ source the extractor handles. hdrLang maps a directory to the
// language attributed to its bare .h headers (see buildHeaderLangIndex).
func parsedLanguage(path string, hdrLang map[string]string) string {
	if cfamily.IsC(path) {
		return langC
	}
	if cfamily.IsCpp(path) {
		return langCpp
	}
	if strings.ToLower(filepath.Ext(path)) == ".h" {
		if l := hdrLang[factpath.Dir(path)]; l != "" {
			return l
		}
		return langC // default: bare .h with no nearby C++ sources is C
	}
	return ""
}

// buildHeaderLangIndex attributes a language to the bare .h headers in each
// directory. A header is C++ only when its own directory subtree contains
// unambiguous C++ sources; otherwise it is C. This localises stray C++ files
// (e.g. a few tools/*.cpp in an otherwise pure-C kernel tree) to their own
// subtrees instead of flipping every .h in the repo to the C++ grammar.
//
// The returned map holds langCpp for directories whose subtree contains C++
// sources, and langC for others that hold an Objective-C source: a C++ class
// declared there is implemented and used in files that are not read, so its header
// stays C. Directories absent from the map default to langC at lookup time, unless
// a header's own content says C++ (headerlang.go).
func buildHeaderLangIndex(files []string) map[string]string {
	// Directories that directly contain an unambiguous C++ or an Objective-C source.
	cppDirs := make(map[string]bool)
	objcDirs := make(map[string]bool)
	for _, f := range files {
		if cfamily.IsCpp(f) {
			cppDirs[factpath.Dir(f)] = true
		}
		if ext := filepath.Ext(f); ext == ".m" || ext == ".mm" {
			objcDirs[factpath.Dir(f)] = true
		}
	}
	// A header's directory is C++ if it, or any ancestor directory, directly
	// contains C++ sources (covers a src/ tree with headers in subdirs).
	hdrLang := make(map[string]string)
	for _, f := range files {
		if strings.ToLower(filepath.Ext(f)) != ".h" {
			continue
		}
		dir := factpath.Dir(f)
		if _, done := hdrLang[dir]; done {
			continue
		}
		if objcDirs[dir] {
			hdrLang[dir] = langC
		}
		for d := dir; ; d = factpath.Dir(d) {
			if cppDirs[d] {
				hdrLang[dir] = langCpp
				break
			}
			if d == "." || d == "/" || d == factpath.Dir(d) {
				break
			}
		}
	}
	return hdrLang
}

// OwnsFile implements plugin.FileOwner for incremental caching. It owns every
// file the extractor may parse — C and C++ sources plus bare .h headers (the
// per-directory header-language decision is not available per-file, so .h is
// always claimed). Over-claiming only narrows what counts as shared config and
// never under-invalidates the cache.
func (e *CppExtractor) OwnsFile(relFile string) bool {
	if cfamily.IsCpp(relFile) || cfamily.IsC(relFile) || cfamily.IsMetal(relFile) {
		return true
	}
	return strings.ToLower(filepath.Ext(relFile)) == ".h"
}

// scopedTypeName qualifies a simple type name written inside caller with the
// nearest enclosing scope that declares a type of that name, or returns it as
// written. The scopes are the caller's own, innermost first.
func scopedTypeName(caller *facts.Fact, name string, types typeIndex, visibility *includeVisibility) string {
	if name == "" || strings.ContainsAny(name, ":.<") {
		return name
	}
	qualified, ok := strings.CutPrefix(caller.Name, sourceDir(caller)+".")
	if !ok {
		return name
	}
	scopes := callerScopes(qualified)
	source := sourceDir(caller)
	for n := len(scopes) - 1; n > 0; n-- {
		if candidate := strings.Join(scopes[:n], "::") + "::" + name; len(types.dirs[candidate]) > 0 && ownScopeDeclares(types, visibility, source, strings.Join(scopes[:n], "::"), candidate) {
			return candidate
		}
	}
	return name
}

// ownScopeDeclares reports whether candidate, a type nested in scope, may be the
// one a caller in source means: when the caller's own directory declares the class
// scope, its nested type is that copy's, so another copy's does not count; when
// another directory does, a copy there counts only if the caller's includes are
// known to reach it. A namespace scope is not checked.
func ownScopeDeclares(types typeIndex, visibility *includeVisibility, source, scope, candidate string) bool {
	if slices.Contains(types.dirs[scope], source) {
		return slices.Contains(types.dirs[candidate], source)
	}
	if len(types.dirs[scope]) == 0 || visibility == nil {
		return true
	}
	for _, dir := range types.dirs[candidate] {
		if visibility.reaches(source, dir) {
			return true
		}
	}
	return false
}

// callerScopes splits a caller's qualified name into its scopes, each without its
// template arguments: a member defined out of line as SplayTree<K, V>::Walk is in
// the scope of the class SplayTree, whose nested types it names by simple name.
func callerScopes(qualified string) []string {
	scopes := strings.Split(qualified, "::")
	for i, s := range scopes[:len(scopes)-1] {
		if strings.Count(s, "<") != strings.Count(s, ">") {
			return scopes // a template argument with a scope of its own: as written
		}
		scopes[i] = templateBase(s)
	}
	return scopes
}

// scopedQualifiedType is the type a qualified name written inside caller means, searched
// as C++ does from the caller's innermost scope outwards, or "" when none declares it.
func scopedQualifiedType(caller *facts.Fact, written string, types typeIndex, visibility *includeVisibility) string {
	qualified, _ := strings.CutPrefix(caller.Name, sourceDir(caller)+".")
	scopes := callerScopes(qualified)
	for n := len(scopes) - 1; n >= 0; n-- {
		if candidate := strings.Join(append(scopes[:n:n], written), "::"); len(types.dirs[candidate]) > 0 && (n == 0 || ownScopeDeclares(types, visibility, sourceDir(caller), strings.Join(scopes[:n], "::"), candidate)) {
			return candidate
		}
	}
	return ""
}
