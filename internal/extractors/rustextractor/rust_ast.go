package rustextractor

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	rust "github.com/tree-sitter/tree-sitter-rust/bindings/go"
)

// It also returns the file's inner doc, the doc of the module the file opens.
func extractFileASTFull(src []byte, relFile string, crates []crateInfo, moduleDirs map[string]bool) ([]facts.Fact, []implPair, []axumBuilder, string) {
	r := extractRustFile(src, relFile, crates, moduleDirs, nil, false)
	return r.facts, r.impls, r.builders, r.doc
}

// rustFileOut is one file's extraction.
type rustFileOut struct {
	facts         []facts.Fact
	impls         []implPair
	builders      []axumBuilder
	freeCalls     []rustFreeCall
	reexports     []rustReexport
	pathOverrides []rustPathOverride
	declaredMods  []rustModDecl
	doc           string
	// testSubmods names the body-less modules the file declares under
	// #[cfg(test)] (`#[cfg(test)] mod tests;`), and, for a file walked as test
	// code, every body-less module it declares: their files are test code too.
	testSubmods []string
}

// extractRustFile extracts one file. testFile walks the whole file as the body of
// a #[cfg(test)] module, because a parent declared it as one: it emits no symbol,
// and its calls become the file's test reference.
func extractRustFile(src []byte, relFile string, crates []crateInfo, moduleDirs, moduleFiles map[string]bool, testFile bool) rustFileOut {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(rust.Language())); err != nil {
		return rustFileOut{}
	}

	tree := parser.Parse(src, nil)
	defer tree.Close()
	root := tree.RootNode()

	dir := factpath.Dir(relFile)
	w := &astWalker{
		src:         src,
		relFile:     relFile,
		dir:         dir,
		crateDir:    nearestCrateDir(dir, crates),
		crates:      crates,
		moduleDirs:  moduleDirs,
		moduleFiles: moduleFiles,
		fileRefIdx:  -1,
		inTestMod:   testFile,
	}
	w.dieselInScope = rustDieselInScope(root, src, crates)
	w.walkSourceFile(root)

	// A #[cfg(test)] module's calls into production code are collected across
	// the whole file (see enterTestMod) into a single reference-only fact,
	// rather than one per test function, matching the KindTestRef convention
	// used by the Ruby extractor's spec-file handling.
	if len(w.testRefRels) > 0 {
		for i := range w.freeCalls {
			if w.freeCalls[i].owner == -1 {
				w.freeCalls[i].owner = len(w.out)
			}
		}
		w.out = append(w.out, facts.Fact{
			Kind:      facts.KindTestRef,
			Name:      relFile,
			File:      relFile,
			Props:     map[string]any{"language": "rust"},
			Relations: w.testRefRels,
		})
	}

	facts.AttachNested(w.out, relFile, nestedFunctions(root, src))

	if testFile {
		return rustFileOut{facts: w.out, freeCalls: w.freeCalls, reexports: w.reexports, testSubmods: w.testSubmods}
	}
	if bytes.Contains(src, []byte("route")) {
		w.out = append(w.out, extractAxumRoutes(root, src, relFile, dir)...)
	}
	if bytes.Contains(src, []byte("utoipa")) {
		w.out = append(w.out, extractUtoipaRoutes(root, src, relFile, dir)...)
	}

	return rustFileOut{
		facts:         w.out,
		impls:         w.impls,
		builders:      collectAxumBuilders(root, src, relFile, bytes.Contains(src, []byte("nest"))),
		freeCalls:     w.freeCalls,
		reexports:     w.reexports,
		pathOverrides: w.pathOverrides,
		declaredMods:  w.declaredMods,
		doc:           rustFileDoc(root, src),
		testSubmods:   w.testSubmods,
	}
}

type astWalker struct {
	src      []byte
	relFile  string
	dir      string
	crateDir string

	crates      []crateInfo
	moduleDirs  map[string]bool
	moduleFiles map[string]bool

	// out is the accumulating fact list; impls collects impl-Trait-for-Type
	// observations resolved later by applyImplements.
	out   []facts.Fact
	impls []implPair

	// ownerStack[len-1] indexes into out for the symbol fact currently being
	// constructed. Stored as an index, not a *facts.Fact: a nested item (a
	// local `fn` inside a function body) appends to out too, which can
	// reallocate its backing array and strand a raw pointer.
	ownerStack []int

	// fileRefIdx: index into out of the lazily-created file-scope reference
	// fact (facts.KindFileRef), or -1 until first used. Catches calls/
	// references made in macro content with no enclosing symbol — a
	// macro_rules! template body, or an item-level macro invocation standing
	// in for a whole function (e.g. `ffi_fn! { fn foo() { ... } }`) — which
	// emitEdge would otherwise silently drop for lack of an owner.
	fileRefIdx int

	// implTrait: the trait name of the impl block currently being walked
	// ("" outside any impl, or for a plain inherent impl). Lets handleFunction
	// recognize compilerOrRuntimeInvokedMethods (Drop::drop, Future::poll).
	implTrait string

	// modStack/typeStack hold the enclosing inline-`mod { }` and
	// impl/trait-block names, so a nested declaration's canonical name is
	// "<dir>.<mod1>.<mod2>...<Type>.<name>" — the same qualification scheme
	// the Kotlin/Java extractors use for nested types. methodStack is
	// parallel to typeStack: the set of method names declared directly in the
	// innermost enclosing impl/trait block, used to resolve a same-block
	// sibling call.
	modStack    []string
	typeStack   []string
	methodStack []map[string]bool

	// modFnStack[len-1]: function names declared directly in the enclosing
	// mod/file scope, order-independent. Parallel to modStack.
	modFnStack []map[string]bool

	// modSubmoduleStack[len-1]: body-less `mod foo;` names declared directly
	// in the enclosing mod/file scope. Parallel to modStack.
	modSubmoduleStack []map[string]bool
	// inlineModStack mirrors it for the `mod foo { ... }` each scope declares.
	inlineModStack []map[string]bool

	// decisions counts cyclomatic decision points in the function/method body
	// currently being walked; saved/restored around nested function items.
	decisions int

	// Loop/IO complexity state, mirroring the Python/Kotlin extractors so the
	// performance analyzer works for Rust too. The walk-time depth
	// counters track the loop nesting at the current node; the fn-prefixed
	// accumulators collect the per-function peak/collection that becomes the
	// symbol's loop_depth/scaling_loop_depth/calls_in_loop/... props. All are
	// saved/zeroed/restored around each function body alongside `decisions`.
	loopDepth    int // syntactic loop nesting (for/while/loop)
	scalingDepth int // nesting of loops with a data-dependent (non-constant) trip count
	// loopScopes are the enclosing loops' variables, for the rule in hierarchy.go.
	loopScopes []rustLoopScope

	fnMaxLoop        int             // peak loopDepth seen in the current function
	fnMaxScaling     int             // peak scalingDepth seen in the current function
	fnLoopCount      int             // number of loop constructs in the current function
	fnCallsInLoop    []string        // resolved callees invoked at loopDepth > 0
	fnCallsInScaling []string        // resolved callees invoked at repeatDepth > 0 (scaling subset)
	fnInLoopSeen     map[string]bool // dedup set for fnCallsInLoop
	fnInScalingSeen  map[string]bool // dedup set for fnCallsInScaling
	// fnScalingCallDepth is the deepest scaling nesting each of those is called at
	// (calldepth.go).
	fnScalingCallDepth map[string]int
	fnIODirect         bool           // the current function makes a direct I/O call
	dieselInScope      bool           // the file's use declarations bring diesel's query traits into scope
	fnRecursive        bool           // the current function calls itself
	fnStored           map[string]int // function → references that store it (propValueRefs)
	fnSelfName         string         // canonical name of the current function (for recursion)

	// importMap maps a `use`-imported simple name to its canonical symbol fact
	// name (e.g. "run" -> "src/helper.run") when the import resolved to a known
	// internal directory, or to "" when it resolved to an external/stdlib crate
	// (imported, but no local fact — a bare call to it must not be resolved).
	// Populated by emitDependency; consulted by resolveCall.
	importMap     map[string]string
	importPaths   map[string]rustImportPath
	freeCalls     []rustFreeCall
	reexports     []rustReexport
	callShadowed  map[string]bool
	pathOverrides []rustPathOverride
	// declaredMods lists the file-level `mod name;` declarations of this file: the
	// modules it declares as files, not inline.
	declaredMods []rustModDecl
	// importOtherFile holds the imported names whose path leaves this file.
	importOtherFile map[string]bool

	// localTypes holds the stated types of the current function's parameters and
	// lets (receivers.go).
	localTypes map[string]rustTypeExpr
	// bufferLocals holds the current function's parameters and lets that the
	// source shows are in-memory buffers or generic parameters (iobuffer.go).
	bufferLocals map[string]bool

	// inTestMod is true while walking inside a #[cfg(test)] module's subtree.
	// No symbol facts are emitted there (test functions/fixtures never become
	// production symbols), and calls are redirected into testRefRels instead of
	// the owner stack — see enterTestMod.
	inTestMod bool
	// testSubmods: see rustFileOut.testSubmods.
	testSubmods []string
	// testInlineDepth counts the inline `mod {}` bodies test mode is inside.
	testInlineDepth int
	// testRefRels accumulates the (deduplicated) RelCalls edges a #[cfg(test)]
	// module makes into production code, later emitted as a single KindTestRef
	// fact for the file. Built as a plain slice rather than a pointer held into
	// w.out, since appends to w.out elsewhere in the walk can reallocate its
	// backing array and silently orphan writes through a stale pointer.
	testRefRels []facts.Relation
	testRefSeen map[string]bool

	// compileTimeDepth is non-zero while walking a const/static initializer.
	// Local functions there can exist solely to make the compiler type-check or
	// lint their bodies, even when no runtime call reaches them.
	compileTimeDepth int

	// registeredNestedDepth is non-zero inside an attribute macro that turns
	// nested function declarations into runtime-dispatched registrations (for
	// example starlark_module).
	registeredNestedDepth int
	typeParams            []string
	externalImports       map[string]bool
	scopeDeclared         map[string]bool
	scopeImports          map[string]bool
}

// calleeForm classifies how a call_expression's callee was written, so the
// walker knows which resolution strategy is safe to apply.
type calleeForm int

const (
	calleeBare    calleeForm = iota // foo() — same-module lexical scope
	calleeSelfRef                   // self.foo() / Self::foo() / Type::foo() (Type == enclosing impl type)
	calleeOther                     // recv.foo() / other::path::foo() — receiver/path type unknown
)

func (w *astWalker) qualify(name string) string {
	parts := make([]string, 0, len(w.modStack)+len(w.typeStack)+1)
	parts = append(parts, w.modStack...)
	parts = append(parts, w.typeStack...)
	parts = append(parts, name)
	return strings.Join(parts, ".")
}

// qualifyMod is like qualify but drops typeStack — used by resolveCall's
// same-scope fallback, so it doesn't mistake a bare call to an unrelated
// top-level function for a call scoped to the caller's enclosing impl block.
func (w *astWalker) qualifyMod(name string) string {
	parts := make([]string, 0, len(w.modStack)+1)
	parts = append(parts, w.modStack...)
	parts = append(parts, name)
	return strings.Join(parts, ".")
}

func (w *astWalker) pushOwner(idx int) { w.ownerStack = append(w.ownerStack, idx) }
func (w *astWalker) popOwner()         { w.ownerStack = w.ownerStack[:len(w.ownerStack)-1] }
func (w *astWalker) currentOwner() *facts.Fact {
	if len(w.ownerStack) == 0 {
		return nil
	}
	return &w.out[w.ownerStack[len(w.ownerStack)-1]]
}

func (w *astWalker) pushType(name string, methods map[string]bool) {
	w.typeStack = append(w.typeStack, name)
	w.methodStack = append(w.methodStack, methods)
}

func (w *astWalker) popType() {
	w.typeStack = w.typeStack[:len(w.typeStack)-1]
	w.methodStack = w.methodStack[:len(w.methodStack)-1]
}

func (w *astWalker) currentMethods() map[string]bool {
	if len(w.methodStack) == 0 {
		return nil
	}
	return w.methodStack[len(w.methodStack)-1]
}

func (w *astWalker) walkSourceFile(root *sitter.Node) {
	if w.inTestMod {
		for i := uint(0); i < uint(root.ChildCount()); i++ {
			w.walkTestItem(root.Child(i))
		}
		return
	}
	w.modFnStack = append(w.modFnStack, collectFnNames(root, w.src))
	w.modSubmoduleStack = append(w.modSubmoduleStack, collectSubmoduleNames(root, w.src, false))
	w.inlineModStack = append(w.inlineModStack, collectSubmoduleNames(root, w.src, true))
	w.scopeDeclared = declaredItemNames(root, w.src)
	w.walkItems(root)
	w.modSubmoduleStack = w.modSubmoduleStack[:len(w.modSubmoduleStack)-1]
	w.inlineModStack = w.inlineModStack[:len(w.inlineModStack)-1]
	w.modFnStack = w.modFnStack[:len(w.modFnStack)-1]
}

// isKnownFn checks every enclosing scope (function-local, then outward
// through mod/file scope), not just the innermost, so a value-reference
// inside a function body still resolves to an outer mod-level sibling.
func (w *astWalker) isKnownFn(name string) bool {
	for i := len(w.modFnStack) - 1; i >= 0; i-- {
		if w.modFnStack[i][name] {
			return true
		}
	}
	return false
}

// isKnownSubmodule checks every enclosing mod/file scope for a body-less
// `mod name;` declaration, so `use name::item;` (no self::/crate:: prefix)
// is recognized as a reference to that sibling file, not an external crate.
func (w *astWalker) isKnownSubmodule(name string) bool {
	for i := len(w.modSubmoduleStack) - 1; i >= 0; i-- {
		if w.modSubmoduleStack[i][name] {
			return true
		}
	}
	return false
}

// isInlineMod reports whether the module being walked declares `mod name { ... }`.
func (w *astWalker) isInlineMod(name string) bool {
	return len(w.inlineModStack) > 0 && w.inlineModStack[len(w.inlineModStack)-1][name]
}

// rustItemAttrs is the one-pass interpretation of the attribute_item siblings
// attached to a Rust item. Keeping this typed summary avoids rescanning raw
// attribute text in each consumer and makes attribute ownership explicit.
type rustItemAttrs struct {
	pathOverride        bool
	plainPath           bool // an unconditional #[path]: no cfg_attr can leave the module at its conventional file
	paths               []string
	cfgTest             bool
	test                bool
	runtimeEntrypoint   bool
	uniffiExport        bool
	registersNested     bool
	executableTokenTree []*sitter.Node
}

func (a *rustItemAttrs) add(item *sitter.Node, src []byte) {
	attr, ok := parseRustAttribute(item, src)
	if !ok {
		return
	}
	a.cfgTest = a.cfgTest || attr.isCfgTest(src)
	a.pathOverride = a.pathOverride || attr.path == "path" || rustConditionalPathOverride(attr, src)
	a.plainPath = a.plainPath || attr.path == "path"
	a.paths = append(a.paths, rustPathAttributeValues(attr, src)...)
	a.test = a.test || isTestAttribute(attr.path)
	a.runtimeEntrypoint = a.runtimeEntrypoint || rustRuntimeEntrypoint(attr, src)
	a.uniffiExport = a.uniffiExport || attr.path == "uniffi::export"
	a.registersNested = a.registersNested || attr.path == "starlark_module"
	if attr.path == "instrument" || attr.path == "tracing::instrument" || attr.path == "error" {
		if attr.args != nil {
			a.executableTokenTree = append(a.executableTokenTree, attr.args)
		}
	}
}

// rustAttribute is the structural portion of an attribute used for
// classification. In particular, path never includes token-tree contents or
// string literals, so documentation such as `#[doc = "#[pymodule]"]` cannot
// masquerade as an entrypoint attribute.
type rustAttribute struct {
	path  string
	args  *sitter.Node
	value *sitter.Node
}

func rustConditionalPathOverride(attr rustAttribute, src []byte) bool {
	if attr.path == "cfg_attr" {
		return cfgAttrApplies(attr.args, src, rustConditionalPathOverride)
	}
	return attr.path == "path" && attr.value != nil
}

func parseRustAttribute(item *sitter.Node, src []byte) (rustAttribute, bool) {
	attr := findChildByKind(item, "attribute")
	if attr == nil || attr.NamedChildCount() == 0 {
		return rustAttribute{}, false
	}
	name := attr.NamedChild(0)
	switch kindOf(name) {
	case "identifier", "scoped_identifier":
	default:
		return rustAttribute{}, false
	}
	return rustAttribute{
		path:  strings.Join(strings.Fields(nodeText(name, src)), ""),
		args:  findChildByKind(attr, "token_tree"),
		value: attr.ChildByFieldName("value"),
	}, true
}

// walkItems pairs attributes with the item they annotate before dispatching it.
// tree-sitter represents attributes as siblings, so comments must be skipped
// without consuming the pending attributes. Used for file, module, impl and
// trait bodies.
func (w *astWalker) walkItems(parent *sitter.Node) {
	w.preloadImports(parent)
	var attrs rustItemAttrs
	for i := uint(0); i < uint(parent.ChildCount()); i++ {
		c := parent.Child(i)
		if kindOf(c) == "attribute_item" {
			attrs.add(c, w.src)
			continue
		}
		if kindOf(c) == "line_comment" || kindOf(c) == "block_comment" {
			continue
		}
		if kindOf(c) == "mod_item" && attrs.pathOverride {
			if name := c.ChildByFieldName("name"); name != nil {
				if p, ok := w.absoluteCallPath([]string{"self", nodeText(name, w.src)}); ok {
					w.notePathOverrides(p, attrs.paths, !attrs.plainPath)
				}
			}
		}
		switch {
		case kindOf(c) == "mod_item" && attrs.cfgTest:
			if c.ChildByFieldName("body") == nil {
				w.noteTestSubmod(c)
			}
			w.enterTestMod(c)
		case kindOf(c) == "function_item" && attrs.test:
			saved := w.inTestMod
			w.inTestMod = true
			w.walkTestItem(c)
			w.inTestMod = saved
		default:
			w.walkItem(c, attrs)
		}
		attrs = rustItemAttrs{}
	}
}

// isTestAttribute recognizes test entry points, including procedural macros
// that generate parameterized tests. Their bodies contribute test references,
// not production symbols, even outside a #[cfg(test)] module. Match the final
// path segment so imported and crate-qualified spellings behave alike.
func isTestAttribute(path string) bool {
	if i := strings.LastIndex(path, "::"); i >= 0 {
		path = path[i+2:]
	}
	switch path {
	case "test", "wasm_bindgen_test", "test_case", "test_matrix", "rstest":
		return true
	}
	return false
}

// isCfgTest reports whether this is a cfg gate that compiles its item only in a
// test or fuzz build. The predicate is evaluated, not searched: `test` and `all(test, x)`
// require a test build, while `not(all(test, loom))` excludes one and
// `any(feature = "x", test)` is also built without one, so neither is test code.
func (a rustAttribute) isCfgTest(src []byte) bool {
	if a.path != "cfg" || a.args == nil {
		return false
	}
	preds := cfgPredicates(a.args, src)
	return len(preds) == 1 && preds[0].requiresTest()
}

// cfgPredicate is one cfg predicate: a name, and the predicates inside its
// parentheses when it has them (`all(...)`, `any(...)`, `not(...)`).
type cfgPredicate struct {
	name string
	args []cfgPredicate
	call bool
}

func (p cfgPredicate) requiresTest() bool {
	switch {
	case !p.call:
		// fuzzing is the cfg cargo-fuzz sets: a fuzz build, which never ships.
		return p.name == "test" || p.name == "fuzzing"
	case p.name == "all":
		for _, a := range p.args {
			if a.requiresTest() {
				return true
			}
		}
	case p.name == "any":
		for _, a := range p.args {
			if !a.requiresTest() {
				return false
			}
		}
		return len(p.args) > 0
	}
	return false // not(...), and anything unknown
}

// cfgPredicates reads the comma-separated predicates of a token tree `( ... )`.
// A `key = "value"` predicate becomes one entry named key, which requires no test.
func cfgPredicates(tree *sitter.Node, src []byte) []cfgPredicate {
	var out []cfgPredicate
	var cur *cfgPredicate
	for i := uint(0); i < tree.ChildCount(); i++ {
		c := tree.Child(i)
		switch kindOf(c) {
		case "identifier":
			if cur == nil {
				out = append(out, cfgPredicate{name: nodeText(c, src)})
				cur = &out[len(out)-1]
			}
		case "token_tree":
			if cur != nil && !cur.call {
				cur.call = true
				cur.args = cfgPredicates(c, src)
			}
		case ",":
			cur = nil
		}
	}
	return out
}

// enterTestMod walks a #[cfg(test)] module's body in test mode: no symbol
// facts are emitted for anything declared inside (so test helpers/fixtures
// never pollute production symbol/complexity stats), and calls made from test
// function bodies are credited to the file's single KindTestRef fact instead —
// letting the dead-code detector see that a production symbol is exercised by
// a test without treating the test code itself as production surface.
func (w *astWalker) enterTestMod(node *sitter.Node) {
	body := node.ChildByFieldName("body")
	if body == nil {
		return
	}
	saved := w.inTestMod
	outerPaths := w.importPaths
	w.importPaths = maps.Clone(outerPaths)
	w.inTestMod = true
	w.testInlineDepth++
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		w.walkTestItem(body.Child(i))
	}
	w.testInlineDepth--
	w.inTestMod = saved
	w.importPaths = outerPaths
}

// noteTestSubmod records a body-less `mod name;` reached in test mode at file
// scope, whose file is then test code. One nested in an inline `mod {}` lives in
// a directory of that module's name, which the caller does not resolve.
func (w *astWalker) noteTestSubmod(c *sitter.Node) {
	if len(w.modStack) > 0 || w.testInlineDepth > 0 {
		return
	}
	if name := c.ChildByFieldName("name"); name != nil {
		w.testSubmods = append(w.testSubmods, nodeText(name, w.src))
	}
}

// walkTestItem dispatches one item inside a #[cfg(test)] module. Only
// function bodies are walked (for the calls they make into production code);
// struct/enum/trait/impl/const/static declarations are test-only fixtures and
// are skipped entirely — no fact, no further descent, since walking their
// internals for calls into production code is low-value here. A nested `mod`
// stays in test mode (module qualification doesn't matter — no symbol names
// are being built), and `use` is still processed normally (e.g. `use super::*;`
// contributes nothing resolvable to importMap, but is harmless to record).
func (w *astWalker) walkTestItem(c *sitter.Node) {
	switch kindOf(c) {
	case "function_item":
		if body := c.ChildByFieldName("body"); body != nil {
			w.walkForCalls(body)
		}
	case "mod_item":
		if body := c.ChildByFieldName("body"); body != nil {
			w.testInlineDepth++
			for i := uint(0); i < uint(body.ChildCount()); i++ {
				w.walkTestItem(body.Child(i))
			}
			w.testInlineDepth--
		} else {
			w.noteTestSubmod(c)
		}
	case "use_declaration":
		w.handleUse(c)
	case "impl_item":
		w.walkTestImpl(c)
	case "const_item", "static_item":
		// A fixture constant built by a production call uses that call.
		w.walkForCalls(c.ChildByFieldName("value"))
	case "struct_item", "enum_item", "trait_item", "type_item", "function_signature_item":
		// Test-only declarations: intentionally not emitted or descended into.
	default:
		w.walkForCalls(c)
	}
}

// walkChild dispatches an item declaration to its own handler (creating a new
// owner/type scope as needed) or, for anything else, falls through to
// walkForCalls so calls/decisions nested in ordinary statements are still
// found. Used uniformly at file scope, inside mod/impl/trait bodies, and for
// item declarations nested inside a function body (Rust allows local `fn`,
// `struct`, etc.).
func (w *astWalker) walkChild(c *sitter.Node) {
	// Test mode is reference-only. In particular, a local `fn` nested inside a
	// #[test] body must not escape through the normal declaration dispatcher and
	// become a production symbol (dbt-core uses several function-pointer stubs
	// of exactly this shape).
	if w.inTestMod {
		w.walkTestItem(c)
		return
	}
	w.walkItem(c, rustItemAttrs{})
}

func (w *astWalker) walkItem(c *sitter.Node, attrs rustItemAttrs) {
	switch kindOf(c) {
	case "use_declaration":
		w.handleUse(c)
	case "extern_crate_declaration":
		w.handleExternCrate(c)
	case "foreign_mod_item":
		// An extern block declares functions implemented outside this repository.
		// They are imports, not removable Rust function bodies.
		return
	case "mod_item":
		w.handleMod(c)
	case "struct_item", "union_item":
		w.handleStruct(c, attrs)
	case "enum_item":
		w.handleEnum(c, attrs)
	case "trait_item":
		w.handleTrait(c)
	case "impl_item":
		w.handleImpl(c)
	case "function_item":
		w.handleFunction(c, attrs)
	case "function_signature_item":
		w.handleFunctionSignature(c)
	case "type_item":
		w.handleTypeAlias(c)
	case "const_item":
		w.handleConstOrStatic(c, facts.SymbolConstant)
	case "static_item":
		w.handleConstOrStatic(c, facts.SymbolVariable)
	default:
		w.walkForCalls(c)
	}
}

func (w *astWalker) handleMod(node *sitter.Node) {
	body := node.ChildByFieldName("body")
	if body == nil {
		// `mod foo;` declares another file, parsed independently.
		if n := node.ChildByFieldName("name"); n != nil && len(w.modStack) == 0 {
			w.declaredMods = append(w.declaredMods, rustModDecl{file: w.relFile, name: nodeText(n, w.src)})
		}
		return
	}
	name := ""
	if n := node.ChildByFieldName("name"); n != nil {
		name = nodeText(n, w.src)
	}
	w.modStack = append(w.modStack, name)
	outerPaths := w.importPaths
	w.importPaths = map[string]rustImportPath{}
	defer func() { w.importPaths = outerPaths }()
	w.modFnStack = append(w.modFnStack, collectFnNames(body, w.src))
	w.modSubmoduleStack = append(w.modSubmoduleStack, collectSubmoduleNames(body, w.src, false))
	w.inlineModStack = append(w.inlineModStack, collectSubmoduleNames(body, w.src, true))
	outerExternal, outerDeclared, outerImports := w.externalImports, w.scopeDeclared, w.scopeImports
	w.externalImports, w.scopeDeclared, w.scopeImports = nil, declaredItemNames(body, w.src), nil
	w.walkItems(body)
	w.externalImports, w.scopeDeclared, w.scopeImports = outerExternal, outerDeclared, outerImports
	w.modSubmoduleStack = w.modSubmoduleStack[:len(w.modSubmoduleStack)-1]
	w.inlineModStack = w.inlineModStack[:len(w.inlineModStack)-1]
	w.modFnStack = w.modFnStack[:len(w.modFnStack)-1]
	w.modStack = w.modStack[:len(w.modStack)-1]
}

func isExported(node *sitter.Node) bool {
	return findChildByKind(node, "visibility_modifier") != nil
}

func (w *astWalker) handleStruct(node *sitter.Node, attrs rustItemAttrs) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	w.out = append(w.out, facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolStruct,
			"exported":    isExported(node),
			"language":    "rust",
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	if kindOf(node) == "union_item" {
		w.out[len(w.out)-1].SetProp("union", true) // as the C++ extractor marks one
	}
	w.setDoc(node)
	defer w.enterTypeParams(node)()
	ownerIdx := len(w.out) - 1
	w.recordFieldTypes(&w.out[ownerIdx], node.ChildByFieldName("body"))
	w.pushOwner(ownerIdx)
	w.scanItemAttributeCalls(attrs)
	w.scanAttributeFnRefs(node.ChildByFieldName("body"))
	w.scanTypeNames(node.ChildByFieldName("type_parameters"))
	w.scanTypeNames(findChildByKind(node, "where_clause"))
	w.scanTypeNames(node.ChildByFieldName("body"))
	w.popOwner()
}

func (w *astWalker) handleEnum(node *sitter.Node, attrs rustItemAttrs) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	w.out = append(w.out, facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolEnum,
			"exported":    isExported(node),
			"language":    "rust",
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	w.setDoc(node)
	defer w.enterTypeParams(node)()
	ownerIdx := len(w.out) - 1
	w.pushOwner(ownerIdx)
	w.scanItemAttributeCalls(attrs)
	w.scanAttributeFnRefs(node.ChildByFieldName("body"))
	w.scanTypeNames(node.ChildByFieldName("type_parameters"))
	w.scanTypeNames(findChildByKind(node, "where_clause"))
	w.scanTypeNames(node.ChildByFieldName("body"))
	w.popOwner()
}

func (w *astWalker) handleTrait(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	w.out = append(w.out, facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolInterface,
			"exported":    isExported(node),
			"language":    "rust",
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	w.setDoc(node)
	defer w.enterTypeParams(node)()

	w.pushOwner(len(w.out) - 1)
	w.scanTypeNames(node.ChildByFieldName("type_parameters"))
	w.scanTypeNames(node.ChildByFieldName("bounds"))
	w.scanTypeNames(findChildByKind(node, "where_clause"))
	w.popOwner()

	body := node.ChildByFieldName("body")
	w.pushType(name, collectFnNames(body, w.src))
	if body != nil {
		w.walkItems(body)
	}
	w.popType()
}

func (w *astWalker) handleImpl(node *sitter.Node) {
	typeNode := node.ChildByFieldName("type")
	typeName := simpleTypeName(typeNode, w.src)
	if typeName == "" {
		return
	}
	traitName := ""
	implIdx := -1
	if traitNode := node.ChildByFieldName("trait"); traitNode != nil {
		if traitName = simpleTypeName(traitNode, w.src); traitName != "" {
			w.impls = append(w.impls, implPair{
				typeName:  w.dir + "." + w.qualify(typeName),
				traitName: traitName,
			})
			implIdx = len(w.impls) - 1
		}
	}

	defer w.enterTypeParams(node)()
	w.scanTypeNames(node.ChildByFieldName("type_parameters"))
	w.scanTypeNames(findChildByKind(node, "where_clause"))
	body := node.ChildByFieldName("body")
	w.pushType(typeName, collectFnNames(body, w.src))
	savedImplTrait := w.implTrait
	w.implTrait = traitName
	first := len(w.out)
	if body != nil {
		w.walkItems(body)
	}
	if implIdx >= 0 && body != nil {
		type pos struct {
			name string
			line int
		}
		direct := map[pos]bool{}
		for i := uint(0); i < uint(body.NamedChildCount()); i++ {
			switch c := body.NamedChild(i); kindOf(c) {
			case "function_item", "type_item", "const_item":
				if n := c.ChildByFieldName("name"); n != nil {
					direct[pos{nodeText(n, w.src), int(c.StartPosition().Row) + 1}] = true
				}
			}
		}
		for i := first; i < len(w.out); i++ {
			f := w.out[i]
			switch f.PropAny("symbol_kind") {
			case facts.SymbolMethod, facts.SymbolType, facts.SymbolConstant:
				if direct[pos{f.Name[strings.LastIndex(f.Name, ".")+1:], f.Line}] {
					w.impls[implIdx].members = append(w.impls[implIdx].members, i)
				}
			}
		}
	}
	w.implTrait = savedImplTrait
	w.popType()
}

func (w *astWalker) handleFunction(node *sitter.Node, attrs rustItemAttrs) {
	savedShadows := w.callShadowed
	w.callShadowed = rustCallShadows(node, w.src)
	defer func() { w.callShadowed = savedShadows }()
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)

	symbolKind := facts.SymbolFunc
	if len(w.typeStack) > 0 {
		symbolKind = facts.SymbolMethod
	}

	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": symbolKind,
			"exported":    isExported(node),
			"language":    "rust",
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	}
	setAttributedStart(&f, node)
	if doc := rustDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if len(w.typeStack) > 0 {
		f.SetProp("receiver", w.typeStack[len(w.typeStack)-1])
		if !hasSelfParam(node.ChildByFieldName("parameters")) {
			f.SetProp("static", true)
		}
	}
	if compilerInvokedTraitMethods[w.implTrait][name] {
		f.SetProp("override", true)
	}
	if attrs.runtimeEntrypoint || w.registeredNestedDepth > 0 {
		f.SetProp("framework_registered", true)
	}
	if attrs.uniffiExport && len(w.typeStack) == 0 {
		if ns := uniffiNamespace(w.crateDir, w.crates); ns != "" {
			f.SetProp(facts.PropUniFFIName, "uniffi."+ns+"."+lowerCamel(name))
		}
	}
	if w.compileTimeDepth > 0 {
		f.SetProp("compile_time_context", true)
	}
	defer w.enterTypeParams(node)()
	if t := w.typeOf(node.ChildByFieldName("return_type")); t != "" {
		f.SetProp(propReturns, t)
	}
	if t := w.tryReturnType(node.ChildByFieldName("return_type")); t != "" {
		f.SetProp(propTryReturns, t)
	}

	w.out = append(w.out, f)
	ownerIdx := len(w.out) - 1
	w.pushOwner(ownerIdx)
	savedLocals, savedBuffers := w.localTypes, w.bufferLocals
	w.localTypes = make(map[string]rustTypeExpr)
	w.bufferLocals = make(map[string]bool)
	w.bindParameters(node.ChildByFieldName("parameters"))
	w.bindBufferParameters(node.ChildByFieldName("parameters"))
	w.scanTypeNames(node.ChildByFieldName("type_parameters"))
	w.scanTypeNames(node.ChildByFieldName("parameters"))
	w.scanTypeNames(node.ChildByFieldName("return_type"))
	w.scanTypeNames(findChildByKind(node, "where_clause"))

	// Save/zero the cyclomatic + loop/IO state around this body so a nested
	// `fn` item does not leak its metrics into the enclosing function.
	savedDecisions := w.decisions
	savedLoopDepth, savedScaling := w.loopDepth, w.scalingDepth
	savedMaxLoop, savedMaxScaling, savedLoopCount := w.fnMaxLoop, w.fnMaxScaling, w.fnLoopCount
	savedCIL, savedCIS := w.fnCallsInLoop, w.fnCallsInScaling
	savedILSeen, savedISSeen := w.fnInLoopSeen, w.fnInScalingSeen
	savedCallDepth := w.fnScalingCallDepth
	w.fnScalingCallDepth = nil
	savedIO, savedRec, savedSelf := w.fnIODirect, w.fnRecursive, w.fnSelfName
	savedScopes := w.loopScopes
	w.loopScopes = nil
	w.decisions = 0
	w.loopDepth, w.scalingDepth = 0, 0
	w.fnMaxLoop, w.fnMaxScaling, w.fnLoopCount = 0, 0, 0
	w.fnCallsInLoop, w.fnCallsInScaling = nil, nil
	w.fnInLoopSeen, w.fnInScalingSeen = nil, nil
	w.fnIODirect, w.fnRecursive = false, false
	w.fnSelfName = f.Name
	savedStored := w.fnStored
	w.fnStored = nil
	w.scanItemAttributeCalls(attrs)

	if body := node.ChildByFieldName("body"); body != nil {
		w.modFnStack = append(w.modFnStack, collectFnNames(body, w.src))
		if attrs.registersNested {
			w.registeredNestedDepth++
		}
		w.walkForCalls(body)
		if attrs.registersNested {
			w.registeredNestedDepth--
		}
		w.modFnStack = w.modFnStack[:len(w.modFnStack)-1]
	}
	w.out[ownerIdx].SetProp("cyclomatic", 1+w.decisions)
	// Emit the loop/IO props using the identical string keys the Python/Kotlin
	// extractors and internal/perf already consume. The scaling values and
	// call collections are emitted whenever the function contains any loop (even
	// when the scaling subset is empty) so the consumer can tell "all bounded"
	// from "no loop signal at all".
	if w.fnLoopCount > 0 {
		w.out[ownerIdx].SetProp("loop_depth", w.fnMaxLoop)
		w.out[ownerIdx].SetProp("loop_count", w.fnLoopCount)
		w.out[ownerIdx].SetProp("scaling_loop_depth", w.fnMaxScaling)
		w.out[ownerIdx].SetProp("calls_in_loop", nonNilStrings(w.fnCallsInLoop))
		w.out[ownerIdx].SetProp("calls_in_scaling_loop", nonNilStrings(w.fnCallsInScaling))
		w.out[ownerIdx].SetProp("calls_in_scaling_loop_depth", callDepths(w.fnCallsInScaling, w.fnScalingCallDepth))
	}
	if w.fnRecursive {
		w.out[ownerIdx].SetProp("recursive_self", true)
	}
	if w.fnIODirect {
		w.out[ownerIdx].SetProp("io_direct", true)
	}
	if refs := storedOnly(w.out[ownerIdx].Relations, w.fnStored); len(refs) > 0 {
		w.out[ownerIdx].SetProp(propValueRefs, refs)
	}
	w.fnStored = savedStored

	w.decisions = savedDecisions
	w.loopDepth, w.scalingDepth = savedLoopDepth, savedScaling
	w.fnMaxLoop, w.fnMaxScaling, w.fnLoopCount = savedMaxLoop, savedMaxScaling, savedLoopCount
	w.fnCallsInLoop, w.fnCallsInScaling = savedCIL, savedCIS
	w.fnInLoopSeen, w.fnInScalingSeen = savedILSeen, savedISSeen
	w.fnScalingCallDepth = savedCallDepth
	w.fnIODirect, w.fnRecursive, w.fnSelfName = savedIO, savedRec, savedSelf
	w.loopScopes = savedScopes
	w.localTypes, w.bufferLocals = savedLocals, savedBuffers

	w.popOwner()
}

// rustRuntimeEntrypoint reports whether compact attribute text marks a function
// invoked through a generated ABI or framework registry rather than an ordinary
// Rust call edge.
// Keep this list to attributes with entry-point semantics: treating arbitrary
// proc macros as registration would hide genuinely unused functions.
var rustRuntimeEntrypointAttrs = map[string]struct{}{
	"pymodule":             {},
	"proc_macro":           {},
	"proc_macro_attribute": {},
	"proc_macro_derive":    {},
	"no_mangle":            {},
	"export_name":          {},
	"wasm_bindgen":         {},
	"uniffi::export":       {},
	"tauri::command":       {},
	"ctor::ctor":           {},
	"divan::bench":         {},
	"op2":                  {},
	"deno_core::op2":       {},
	"bench":                {},
	"lang":                 {},
	"panic_handler":        {},
	"alloc_error_handler":  {},

	"rustc_std_internal_symbol": {},
}

func rustRuntimeEntrypoint(attr rustAttribute, src []byte) bool {
	if attr.path == "cfg_attr" {
		return cfgAttrApplies(attr.args, src, rustRuntimeEntrypoint)
	}
	if _, ok := rustRuntimeEntrypointAttrs[attr.path]; ok {
		return true
	}
	// Rust 2024 requires unsafe attributes to use #[unsafe(no_mangle)]. Match
	// the exact nested identifier rather than arbitrary text in the arguments.
	return attr.path == "unsafe" && (tokenTreeSingleIdentifier(attr.args, "no_mangle", src) ||
		tokenTreeLeadingIdentifier(attr.args, "export_name", src))
}

// cfgAttrApplies reports whether any attribute `cfg_attr(condition, a, b(..))`
// applies when the condition holds satisfies match: the condition is the first
// comma-separated item, the rest are attributes.
func cfgAttrApplies(tree *sitter.Node, src []byte, match func(rustAttribute, []byte) bool) bool {
	if tree == nil {
		return false
	}
	pastCondition := false
	for i := uint(0); i < tree.ChildCount(); i++ {
		c := tree.Child(i)
		switch kindOf(c) {
		case ",":
			pastCondition = true
		case "identifier", "scoped_identifier", "unsafe":
			if !pastCondition {
				continue
			}
			path := nodeText(c, src)
			for next := tree.Child(i + 1); next != nil && kindOf(next) == "::"; next = tree.Child(i + 1) {
				seg := tree.Child(i + 2)
				if seg == nil || kindOf(seg) != "identifier" {
					break
				}
				path += "::" + nodeText(seg, src)
				i += 2
			}
			attr := rustAttribute{path: path}
			j := i + 1
			for next := tree.Child(j); next != nil && (kindOf(next) == "line_comment" || kindOf(next) == "block_comment"); next = tree.Child(j) {
				j++
			}
			if next := tree.Child(j); next != nil && kindOf(next) == "token_tree" {
				attr.args = next
			} else if next != nil && kindOf(next) == "=" {
				j++
				for value := tree.Child(j); value != nil && (kindOf(value) == "line_comment" || kindOf(value) == "block_comment"); value = tree.Child(j) {
					j++
				}
				if value := tree.Child(j); value != nil && value.IsNamed() {
					attr.value = value
				}
			}
			if match(attr, src) {
				return true
			}
		}
	}
	return false
}

func tokenTreeLeadingIdentifier(tree *sitter.Node, want string, src []byte) bool {
	return tree != nil && tree.NamedChildCount() > 0 &&
		kindOf(tree.NamedChild(0)) == "identifier" && nodeText(tree.NamedChild(0), src) == want
}

func tokenTreeSingleIdentifier(tree *sitter.Node, want string, src []byte) bool {
	return tree != nil && tree.NamedChildCount() == 1 &&
		kindOf(tree.NamedChild(0)) == "identifier" && nodeText(tree.NamedChild(0), src) == want
}

// scanItemAttributeCalls records calls evaluated by selected attribute macros.
// `tracing::instrument(fields(...))` is the common case: its field expressions
// execute on function entry and can be the only reference to a helper. A
// curated list avoids interpreting descriptive identifiers in arbitrary
// attributes as code references.
func (w *astWalker) scanItemAttributeCalls(attrs rustItemAttrs) {
	for _, tree := range attrs.executableTokenTree {
		w.walkForCalls(tree)
	}
}

// nonNilStrings returns s, or an empty (non-nil) slice when s is nil, so a
// prop marked "present but empty" survives JSON round-trips as [] not null.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// handleFunctionSignature emits a symbol fact for a trait method declared
// without a body (`fn foo(&self);`) — a real part of the trait's contract,
// but with nothing to walk for calls/complexity.
func (w *astWalker) handleFunctionSignature(node *sitter.Node) {
	// Body-less functions are valid only inside a trait or an extern block.
	// A top-level signature therefore represents foreign code (including modern
	// `unsafe extern` syntax parsed through error recovery by the pinned grammar),
	// never a removable implementation from this repository.
	if len(w.typeStack) == 0 {
		return
	}
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	symbolKind := facts.SymbolFunc
	if len(w.typeStack) > 0 {
		symbolKind = facts.SymbolMethod
	}
	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": symbolKind,
			"exported":    isExported(node),
			"language":    "rust",
			"cyclomatic":  1,
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	}
	setAttributedStart(&f, node)
	if doc := rustDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if len(w.typeStack) > 0 {
		f.SetProp("receiver", w.typeStack[len(w.typeStack)-1])
	}
	w.out = append(w.out, f)
	defer w.enterTypeParams(node)()
	w.pushOwner(len(w.out) - 1)
	w.scanTypeNames(node.ChildByFieldName("type_parameters"))
	w.scanTypeNames(node.ChildByFieldName("parameters"))
	w.scanTypeNames(node.ChildByFieldName("return_type"))
	w.scanTypeNames(findChildByKind(node, "where_clause"))
	w.popOwner()
}

func (w *astWalker) handleTypeAlias(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	w.out = append(w.out, facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolType,
			"exported":    isExported(node),
			"language":    "rust",
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	defer w.enterTypeParams(node)()
	if len(w.typeStack) == 0 {
		if t := w.typeOf(node.ChildByFieldName("type")); t != "" {
			w.out[len(w.out)-1].SetProp(propAliasOf, t)
		}
	}
	w.setDoc(node)
	w.pushOwner(len(w.out) - 1)
	w.scanTypeNames(node.ChildByFieldName("type_parameters"))
	w.scanTypeNames(findChildByKind(node, "where_clause"))
	w.scanTypeNames(node.ChildByFieldName("type"))
	w.popOwner()
}

func (w *astWalker) handleConstOrStatic(node *sitter.Node, symbolKind string) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": symbolKind,
			"exported":    isExported(node),
			"language":    "rust",
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	}
	setAttributedStart(&f, node)
	if doc := rustDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	w.out = append(w.out, f)
	w.pushOwner(len(w.out) - 1)
	w.scanTypeNames(node.ChildByFieldName("type"))
	if valueNode := node.ChildByFieldName("value"); valueNode != nil {
		w.compileTimeDepth++
		w.walkForCalls(valueNode)
		w.compileTimeDepth--
	}
	w.popOwner()
}

func (w *astWalker) handleUse(node *sitter.Node) {
	argNode := node.ChildByFieldName("argument")
	if argNode == nil {
		return
	}
	line := int(node.StartPosition().Row) + 1
	for _, leaf := range collectUseLeaves(argNode, w.src, nil) {
		boundName := leafBoundName(leaf)
		segments := leaf.segs
		if len(segments) > 1 && segments[len(segments)-1] == "self" {
			segments = segments[:len(segments)-1]
		}
		p, boundPath := w.absoluteCallPath(segments)
		delete(w.importPaths, boundName)
		if boundPath && boundName != "" && boundName != "*" {
			if w.importPaths == nil {
				w.importPaths = map[string]rustImportPath{}
			}
			w.importPaths[boundName] = p
		}
		if boundPath {
			if n := len(p.segments); boundName == "*" && n > 0 {
				p.segments = p.segments[:n-1]
				p.tail = p.tail[:max(len(p.tail)-1, 0)]
			}
			w.noteReexport(node, boundName, p)
		}
		if len(leaf.segs) > 0 {
			bound := leaf.segs[len(leaf.segs)-1]
			if leaf.alias != "" {
				bound = leaf.alias
			}
			if w.importOtherFile == nil {
				w.importOtherFile = make(map[string]bool)
			}
			w.importOtherFile[bound] = !w.pathStaysInFile(leaf.segs)
		}
		if leaf.alias == "" || len(leaf.segs) == 0 {
			w.emitDependency(leaf.segs, line)
			continue
		}
		// `use a::f as g` brings g into scope, not f: bind the alias, and leave
		// whatever f meant before.
		last := leaf.segs[len(leaf.segs)-1]
		prev, had := w.importMap[last]
		prevExternal := w.externalImports[last]
		w.emitDependency(leaf.segs, line)
		target, resolved := w.importMap[last]
		if had {
			w.importMap[last] = prev
		} else {
			delete(w.importMap, last)
		}
		if prevExternal {
			w.externalImports[last] = true
		} else {
			delete(w.externalImports, last)
		}
		if leaf.alias != "_" && resolved && len(leaf.segs) > 1 && last != "self" {
			w.importMap[leaf.alias] = target
			w.markScopeImport(leaf.alias, target != "")
		}
		if leaf.alias != "_" && resolved && target == "" {
			if w.externalImports == nil {
				w.externalImports = make(map[string]bool)
			}
			w.externalImports[leaf.alias] = true
		}
	}
}

// pathStaysInFile reports whether a `use` path names an item of the file being
// walked: no module between the path prefix and the item, or the file's own module.
func (w *astWalker) pathStaysInFile(segs []string) bool {
	if len(segs) == 0 || segs[0] == "super" {
		return false
	}
	mods := segs[:len(segs)-1]
	if len(mods) > 0 && (segs[0] == "crate" || segs[0] == "self") {
		mods = mods[1:]
	}
	if len(mods) == 0 {
		return true
	}
	stem := strings.TrimSuffix(factpath.Base(w.relFile), ".rs")
	switch stem {
	case "mod":
		stem = factpath.Base(factpath.Dir(w.relFile))
	case "lib", "main":
		return false
	}
	return mods[len(mods)-1] == stem
}

func (w *astWalker) handleExternCrate(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	w.emitDependency([]string{nodeText(nameNode, w.src)}, int(node.StartPosition().Row)+1)
}

// emitDependency classifies a `use`/`extern crate` path, emits the dependency
// fact, and records the imported simple name in importMap so a later bare call
// to it resolves (see resolveCall).
func (w *astWalker) emitDependency(segs []string, line int) {
	if len(segs) == 0 || segs[len(segs)-1] == "" {
		return
	}
	var target, source string
	switch {
	case segs[0] != "self" && segs[0] != "super" && segs[0] != "crate" && w.isKnownSubmodule(segs[0]):
		// An unprefixed `use foo::bar;` where "foo" is a body-less `mod foo;`
		// declared in this same file/mod scope is a reference to that sibling
		// file, not an external crate — classifyUsePath can't see that on its
		// own since foo.rs shares its parent's directory (no subdirectory to
		// find in moduleDirs).
		target, source = joinRustPath(w.dir, segs, w.moduleDirs), "internal"
	case w.importedModuleDir(segs) != "":
		// `use task::trace::f;` after `use crate::runtime::task;`: the path starts
		// from a module already in scope, not from a crate.
		target, source = joinRustPath(w.importedModuleDir(segs), segs[1:], w.moduleDirs), "internal"
	default:
		target, source = classifyUsePath(segs, w.dir, w.crateDir, w.crates, w.moduleDirs)
	}
	raw := strings.Join(segs, "::")
	w.out = append(w.out, facts.Fact{
		Kind: facts.KindDependency,
		Name: w.dir + " -> " + raw,
		File: w.relFile,
		Line: line,
		Props: map[string]any{
			"language": "rust",
			"source":   source,
		},
		Relations: []facts.Relation{{Kind: facts.RelImports, Target: target}},
	})
	w.recordImportMapping(segs, target, source)
}

// markScopeImport records whether a name the current module imported is a repository one.
func (w *astWalker) markScopeImport(name string, internal bool) {
	if !internal {
		delete(w.scopeImports, name)
		return
	}
	if w.scopeImports == nil {
		w.scopeImports = map[string]bool{}
	}
	w.scopeImports[name] = true
}

// importedModuleDir is the directory of the module a path's first segment names
// when that name was imported from inside the repository, "" otherwise.
func (w *astWalker) importedModuleDir(segs []string) string {
	if len(segs) < 2 || segs[0] == "self" || segs[0] == "super" || segs[0] == "crate" {
		return ""
	}
	imported, ok := w.importMap[segs[0]]
	if !ok || !w.scopeImports[segs[0]] {
		return ""
	}
	base, found := strings.CutSuffix(imported, "."+segs[0])
	if !found || !w.isRealModule(base, segs[0]) {
		return ""
	}
	return base
}

// isRealModule reports whether name is a module of the repository: base is its
// own directory, or base holds name/ or name.rs. A name imported
// from inside the repository can also be a re-exported crate (`pub use dep;`).
func (w *astWalker) isRealModule(base, name string) bool {
	join := func(parts ...string) string {
		if base == "" || base == "." {
			return strings.Join(parts, "/")
		}
		return base + "/" + strings.Join(parts, "/")
	}
	if base == name || strings.HasSuffix(base, "/"+name) {
		return w.moduleDirs[base]
	}
	return w.moduleDirs[join(name)] || w.moduleFiles[join(name+".rs")]
}

// recordImportMapping maps the imported item's simple name — the last "::"
// segment, e.g. "run" in "self::helper::run" — to its canonical symbol fact
// name (target + "." + name) when the import resolved internally, or to ""
// when it resolved to an external/stdlib crate (imported, but no local fact
// exists, so a bare call to it must not be resolved). A wildcard import
// (`use foo::*;`, last segment "*") brings an unknown set of names into scope
// and is skipped — recording nothing is safe; it just leaves those calls
// unresolved rather than guessing.
func (w *astWalker) recordImportMapping(segs []string, target, source string) {
	last := segs[len(segs)-1]
	if last == "" || last == "*" || last == "self" {
		return
	}
	if w.importMap == nil {
		w.importMap = make(map[string]string)
	}
	if source == "internal" {
		w.importMap[last] = target + "." + last
		w.markScopeImport(last, true)
		delete(w.externalImports, last)
	} else {
		w.importMap[last] = ""
		w.markScopeImport(last, false)
		if w.externalImports == nil {
			w.externalImports = make(map[string]bool)
		}
		w.externalImports[last] = true
	}
}

// useLeaf is one path a `use` declaration imports and the name it is bound to
// when the declaration renames it (`use a::f as g`).
type useLeaf struct {
	segs  []string
	alias string
}

func collectUseLeaves(node *sitter.Node, src []byte, prefix []string) []useLeaf {
	if node == nil {
		return nil
	}
	switch kindOf(node) {
	case "identifier", "self", "super", "crate", "metavariable":
		return []useLeaf{{segs: appendSegs(prefix, nodeText(node, src))}}
	case "scoped_identifier":
		return []useLeaf{{segs: appendSegs(prefix, strings.Split(nodeText(node, src), "::")...)}}
	case "use_as_clause":
		if p := node.ChildByFieldName("path"); p != nil {
			leaves := collectUseLeaves(p, src, prefix)
			if a := node.ChildByFieldName("alias"); a != nil {
				for i := range leaves {
					leaves[i].alias = nodeText(a, src)
				}
			}
			return leaves
		}
	case "use_wildcard":
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			if c := node.Child(i); c.IsNamed() {
				items := collectUseLeaves(c, src, prefix)
				for i2 := range items {
					items[i2].segs = append(items[i2].segs, "*")
				}
				return items
			}
		}
	case "scoped_use_list":
		newPrefix := prefix
		if p := node.ChildByFieldName("path"); p != nil {
			newPrefix = appendSegs(prefix, strings.Split(nodeText(p, src), "::")...)
		}
		if l := node.ChildByFieldName("list"); l != nil {
			return collectUseLeaves(l, src, newPrefix)
		}
	case "use_list":
		var out []useLeaf
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			if c := node.Child(i); c.IsNamed() {
				out = append(out, collectUseLeaves(c, src, prefix)...)
			}
		}
		return out
	}
	return nil
}

func appendSegs(prefix []string, segs ...string) []string {
	out := make([]string, 0, len(prefix)+len(segs))
	out = append(out, prefix...)
	out = append(out, segs...)
	return out
}

// walkForCalls recursively scans a subtree for cyclomatic decision points and
// call_expression nodes, attributing calls/instantiations to the current
// owner. It dispatches nested item declarations (a local `fn`/`struct`/etc.
// inside a function body, which Rust allows) back through walkChild so they
// get their own owner/type scope instead of being treated as part of the
// enclosing function's body.
func (w *astWalker) walkForCalls(node *sitter.Node) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "block":
		// A `use` inside a block is visible in the whole block, before and after
		// it, and nowhere else.
		restore := w.enterImportScope(node)
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.walkChild(node.Child(i))
		}
		restore()
		return
	case "let_declaration":
		// A local bound from the current element is still the current element:
		// `let frames = trace.frames();` puts `frames` one step from `trace`.
		// So is one popped off a work list: `let child = children.pop().unwrap();`
		// takes a round's element as `while let Some(child) = children.pop()` does.
		if len(w.loopScopes) > 0 && (rustReachedThroughElement(node.ChildByFieldName("value"), w.src, w.loopScopes) ||
			rustPopsElement(node.ChildByFieldName("value"), w.src)) {
			rustBindPattern(node.ChildByFieldName("pattern"), w.src, &w.loopScopes[len(w.loopScopes)-1])
		}
		// The name is bound after its value is walked: `let x = x.next()` calls
		// next on the earlier x.
		if w.localTypes != nil {
			name, t, ok := w.letType(node)
			for i := uint(0); i < uint(node.ChildCount()); i++ {
				w.walkChild(node.Child(i))
			}
			if name != "" {
				if ok {
					w.localTypes[name] = t
				} else {
					delete(w.localTypes, name)
				}
			}
			w.bindBufferLet(node)
			return
		}
	case "if_expression", "match_arm", "try_expression":
		w.decisions++
	case "while_expression", "for_expression", "loop_expression":
		w.decisions++
		w.walkLoop(node)
		return // walkLoop brackets its own child recursion with depth tracking
	case "binary_expression":
		if rustBooleanOp(node) {
			w.decisions++
		}
	case "call_expression":
		w.handleCallExpression(node)
	case "struct_expression":
		w.handleStructExpression(node)
	case "token_tree":
		w.scanTokenTreeCalls(node)
	case "arguments", "array_expression":
		w.scanArgumentReferences(node)
	case "field_initializer":
		w.emitValueReference(node.ChildByFieldName("value"))
	case "shorthand_field_initializer":
		if node.NamedChildCount() > 0 {
			w.emitValueReference(node.NamedChild(0))
		}
	case "type_cast_expression":
		value := node.ChildByFieldName("value")
		if value == nil && node.NamedChildCount() > 0 {
			value = node.NamedChild(0)
		}
		w.emitValueReference(value)
	case "reference_expression":
		w.emitValueReference(node.ChildByFieldName("value"))
	case "scoped_identifier":
		w.scanScopedVariantReference(node)
		return // path segments hold nothing else worth walking
	case "identifier":
		if name := nodeText(node, w.src); isCapitalized(name) {
			w.emitEdge(facts.RelInstantiates, name)
		}
	case "associated_type":
		// `type Out<U>;` declares its own generic parameters.
		restore := w.enterTypeParams(node)
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.walkChild(node.Child(i))
		}
		restore()
		return
	case "type_identifier":
		switch {
		case w.isAssociatedTypeName(node), isDeclaredName(node):
		case isQualifiedName(node):
			w.emitEdge(facts.RelNames, nodeText(node, w.src))
		default:
			w.emitTypeName(nodeText(node, w.src))
		}
	}

	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.walkChild(node.Child(i))
	}
}

// emitTypeName records a names edge for a written type, skipping `Self`, the
// inferred `_` and the generic parameters in scope, which name no declaration.
func (w *astWalker) emitTypeName(name string) {
	if name == "Self" || name == "_" {
		return
	}
	// A name this module imports from outside the repository is not one it declares,
	// unless the module also declares it: feature-gated twins (`#[cfg(a)] use x::T as P;`
	// beside `#[cfg(not(a))] type P = ();`) share one name.
	if w.externalImports[name] && !w.scopeDeclared[name] {
		return
	}
	for _, p := range w.typeParams {
		if p == name {
			return
		}
	}
	w.emitEdge(facts.RelNames, name)
}

// enterTypeParams brings the generic parameters declared on node into scope and
// returns a func that restores the previous scope.
func (w *astWalker) enterTypeParams(node *sitter.Node) func() {
	saved := len(w.typeParams)
	if tp := node.ChildByFieldName("type_parameters"); tp != nil {
		for i := uint(0); i < uint(tp.NamedChildCount()); i++ {
			c := tp.NamedChild(i)
			switch kindOf(c) {
			case "type_identifier":
				w.typeParams = append(w.typeParams, nodeText(c, w.src))
			case "type_parameter", "constrained_type_parameter", "optional_type_parameter", "const_parameter":
				n := c.ChildByFieldName("name")
				if n == nil {
					n = c.ChildByFieldName("left")
				}
				if n != nil {
					w.typeParams = append(w.typeParams, nodeText(n, w.src))
				}
			}
		}
	}
	return func() { w.typeParams = w.typeParams[:saved] }
}

// enterImportScope starts the scope of a block: its own `use` declarations are
// known up front, and the imports it adds are dropped when it ends.
func (w *astWalker) enterImportScope(block *sitter.Node) func() {
	saved := maps.Clone(w.externalImports)
	savedPaths := maps.Clone(w.importPaths)
	w.preloadImports(block)
	return func() {
		w.externalImports = saved
		w.importPaths = savedPaths
	}
}

// preloadImports records the names the `use` declarations directly under container
// import from outside the repository. A `use` applies to its whole scope, not only
// to what follows it.
func (w *astWalker) preloadImports(container *sitter.Node) {
	for i := uint(0); i < uint(container.NamedChildCount()); i++ {
		c := container.NamedChild(i)
		if kindOf(c) != "use_declaration" {
			continue
		}
		for _, leaf := range collectUseLeaves(c.ChildByFieldName("argument"), w.src, nil) {
			bound := leafBoundName(leaf)
			if bound == "" || !w.useIsExternal(leaf.segs) {
				continue
			}
			if w.externalImports == nil {
				w.externalImports = make(map[string]bool)
			}
			w.externalImports[bound] = true
		}
	}
}

// leafBoundName is the name a `use` leaf brings into scope: its alias, or its last
// segment (the module's own name for `self`), and "" for `as _`.
func leafBoundName(leaf useLeaf) string {
	if leaf.alias == "_" || len(leaf.segs) == 0 {
		return ""
	}
	if leaf.alias != "" {
		return leaf.alias
	}
	name := leaf.segs[len(leaf.segs)-1]
	if name == "self" && len(leaf.segs) > 1 {
		name = leaf.segs[len(leaf.segs)-2]
	}
	return name
}

// declaredItemNames returns the names of the items declared directly in a module body.
func declaredItemNames(container *sitter.Node, src []byte) map[string]bool {
	var out map[string]bool
	for i := uint(0); i < uint(container.NamedChildCount()); i++ {
		c := container.NamedChild(i)
		switch kindOf(c) {
		case "struct_item", "enum_item", "union_item", "trait_item", "type_item", "function_item", "const_item", "static_item":
			if n := c.ChildByFieldName("name"); n != nil {
				if out == nil {
					out = map[string]bool{}
				}
				out[nodeText(n, src)] = true
			}
		}
	}
	return out
}

// useIsExternal reports whether a `use` path leaves the repository, as emitDependency
// classifies it.
func (w *astWalker) useIsExternal(segs []string) bool {
	if len(segs) == 0 || segs[len(segs)-1] == "" || segs[len(segs)-1] == "*" {
		return false
	}
	if segs[0] != "self" && segs[0] != "super" && segs[0] != "crate" && w.isKnownSubmodule(segs[0]) {
		return false
	}
	_, source := classifyUsePath(segs, w.dir, w.crateDir, w.crates, w.moduleDirs)
	return source != "internal"
}

// isDeclaredName reports whether node is the name an associated type declares,
// as `Item` is in `trait Has { type Item; }`: a declaration, not a use.
func isDeclaredName(node *sitter.Node) bool {
	p := node.Parent()
	if p == nil || kindOf(p) != "associated_type" {
		return false
	}
	name := p.ChildByFieldName("name")
	return name != nil && name.StartByte() == node.StartByte()
}

// isQualifiedName reports whether node is the last segment of a module-qualified
// type path (`Input` in `crate::models::Input`): the path says which declaration.
func isQualifiedName(node *sitter.Node) bool {
	p := node.Parent()
	if p == nil || kindOf(p) != "scoped_type_identifier" {
		return false
	}
	name := p.ChildByFieldName("name")
	return name != nil && name.StartByte() == node.StartByte()
}

// isAssociatedTypeName reports whether node is the last segment of a path whose
// head is itself a type: `Item` in `T::Item`, `Self::Output` or `<T as Has>::Item`.
func (w *astWalker) isAssociatedTypeName(node *sitter.Node) bool {
	p := node.Parent()
	if p == nil || kindOf(p) != "scoped_type_identifier" {
		return false
	}
	name := p.ChildByFieldName("name")
	if name == nil || name.StartByte() != node.StartByte() {
		return false
	}
	path := p.ChildByFieldName("path")
	if path == nil {
		return false
	}
	switch kindOf(path) {
	case "type_identifier", "generic_type", "bracketed_type", "qualified_type", "scoped_type_identifier":
		return true
	}
	text := strings.TrimLeft(nodeText(path, w.src), ":")
	// A type in the standard library is not a declaration of this repository.
	if rustStdlibCrates[text[:strings.Index(text+":", ":")]] {
		return true
	}
	return isCapitalized(text[strings.LastIndex(text, ":")+1:])
}

// scanTypeNames records a names edge for every type written in a type position
// under node: a signature, a field, a turbofish argument, an annotation.
func (w *astWalker) scanTypeNames(node *sitter.Node) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "type_identifier":
		w.emitTypeName(nodeText(node, w.src))
		return
	case "scoped_type_identifier":
		// `T::Item` and `<T as Has>::Item` name an associated type of the path, not
		// a declaration called Item; `crate::models::Input` names Input itself.
		w.scanTypeNames(node.ChildByFieldName("path"))
		if name := node.ChildByFieldName("name"); name != nil && !w.isAssociatedTypeName(name) {
			w.emitEdge(facts.RelNames, nodeText(name, w.src))
		}
		return
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.scanTypeNames(node.Child(i))
	}
}

// walkLoop brackets the child recursion of a for/while/loop node with loop-depth
// tracking, mirroring the Python extractor's walkForCalls loop handling. It
// peak-tracks the per-function loop/scaling depth *before* descending, increments
// the walk-time depth counters, recurses, then restores them. A "bounded" loop
// (a constant-trip `for` over a literal range/array, or an infinite `loop {}`/
// `while true`) contributes to loop_depth but not to scaling_loop_depth: it adds
// no data-dependent Big-O factor, so an in-loop call is not counted as N+1.
func (w *astWalker) walkLoop(node *sitter.Node) {
	bounded := w.rustLoopBounded(node)
	// The scope is built before the hierarchical test discounts the loop: a loop
	// with a constant trip count has no factor of n to pass on, a hierarchical one
	// passes its parent's.
	scope := rustLoopScope{amortizes: !bounded}
	pattern, value := rustLoopSource(node)
	rustBindPattern(pattern, w.src, &scope)
	if !bounded && rustReachedThroughElement(value, w.src, w.loopScopes) {
		bounded = true
	}

	w.fnLoopCount++
	if w.loopDepth+1 > w.fnMaxLoop {
		w.fnMaxLoop = w.loopDepth + 1
	}
	if !bounded && w.scalingDepth+1 > w.fnMaxScaling {
		w.fnMaxScaling = w.scalingDepth + 1
	}

	// A `for` evaluates what it iterates once, before the first iteration; walking
	// it with the body read `for x in load()` as a load per element. A `while let`
	// scrutinee is different: it is re-evaluated every time round.
	var once *sitter.Node
	if kindOf(node) == "for_expression" {
		if once = value; once != nil {
			w.walkChild(once)
		}
	}
	w.loopDepth++
	if !bounded {
		w.scalingDepth++
	}
	w.loopScopes = append(w.loopScopes, scope)
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); once == nil || c.StartByte() != once.StartByte() || c.EndByte() != once.EndByte() {
			w.walkChild(c)
		}
	}
	w.loopScopes = w.loopScopes[:len(w.loopScopes)-1]
	w.loopDepth--
	if !bounded {
		w.scalingDepth--
	}
}

// rustLoopBounded reports whether a loop has a constant (data-independent) trip
// count and so introduces no Big-O factor. A `for` over a literal integer range
// (`0..10`) or an array/tuple literal is constant; `loop {}` and `while true`
// are infinite (their exponent doesn't scale with input size — a daemon poll,
// not an N+1); everything else (`for x in items`, `while cond`) scales.
func (w *astWalker) rustLoopBounded(node *sitter.Node) bool {
	switch kindOf(node) {
	case "for_expression":
		return rustConstIterable(node.ChildByFieldName("value"), w.src)
	case "while_expression":
		return rustCondIsTrue(node.ChildByFieldName("condition"), w.src)
	case "loop_expression":
		return true
	}
	return false
}

// rustConstIterable reports whether a `for` loop's iterable has a compile-time
// constant length: a literal integer range (`0..10`) or an array/tuple literal.
// A range with a non-literal bound (`0..items.len()`) or any other expression
// (`for x in items`) scales with the data and is not constant.
func rustConstIterable(val *sitter.Node, src []byte) bool {
	if val == nil {
		return false
	}
	switch kindOf(val) {
	case "range_expression":
		return rustRangeConstBounds(val, src)
	case "array_expression", "tuple_expression":
		return true
	case "reference_expression", "parenthesized_expression":
		// `&TABLE`, `(0..N)`
		if v := val.ChildByFieldName("value"); v != nil {
			return rustConstIterable(v, src)
		}
		return val.NamedChildCount() > 0 && rustConstIterable(val.NamedChild(0), src)
	case "identifier", "scoped_identifier":
		// `for x in TABLE`, `for x in config::TABLE`
		return rustConstName(val, src)
	case "call_expression":
		// `TABLE.iter()`, `(0..N).rev()`: an argument-less adaptor of a constant.
		fn, args := val.ChildByFieldName("function"), val.ChildByFieldName("arguments")
		if fn != nil && kindOf(fn) == "field_expression" && (args == nil || args.NamedChildCount() == 0) {
			return rustConstIterable(fn.ChildByFieldName("value"), src)
		}
	}
	return false
}

// rustConstName reports whether a path names a `const` or `static` by the
// convention the compiler itself lints for: SCREAMING_SNAKE_CASE. One capital
// letter counts here, unlike elsewhere: `const N: usize` and a const generic `N`
// are both fixed at compile time, and rustc warns on any other use of the form.
func rustConstName(n *sitter.Node, src []byte) bool {
	name := nodeText(n, src)
	if i := strings.LastIndex(name, "::"); i >= 0 {
		name = name[i+2:]
	}
	if name == "" {
		return false
	}
	hasLetter := false
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return hasLetter
}

// rustRangeConstBounds reports whether every bound operand of a range
// expression is an integer literal or a named constant (`0..3`, `0..CHUNK_SIZE`),
// so the trip count is fixed at compile time.
func rustRangeConstBounds(node *sitter.Node, src []byte) bool {
	saw := false
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		switch kindOf(c) {
		case "..", "..=", "...":
			continue // the range operator itself
		case "integer_literal":
			saw = true
		case "identifier", "scoped_identifier":
			if !rustConstName(c, src) {
				return false // a variable bound (e.g. `0..n`) scales
			}
			saw = true
		default:
			return false // a non-literal bound (e.g. items.len()) — scales
		}
	}
	return saw
}

// rustCondIsTrue reports whether a `while` condition is the literal `true`.
func rustCondIsTrue(cond *sitter.Node, src []byte) bool {
	if cond == nil {
		return false
	}
	return kindOf(cond) == "true" || nodeText(cond, src) == "true"
}

// scanTokenTreeCalls finds calls inside a macro's unparsed token_tree body
// (e.g. `bail!(f(x))`), invisible to handleCallExpression otherwise: an
// `identifier` immediately followed by a parenthesized token_tree sibling.
func (w *astWalker) scanTokenTreeCalls(node *sitter.Node) {
	n := node.ChildCount()
	for i := uint(0); i < n; i++ {
		c := node.Child(i)
		if kindOf(c) != "identifier" {
			continue
		}
		var next *sitter.Node
		if i+1 < n {
			next = node.Child(i + 1)
		}
		if next != nil && kindOf(next) == "token_tree" && next.ChildCount() > 0 && kindOf(next.Child(0)) == "(" {
			name := nodeText(c, w.src)
			if isCapitalized(name) {
				w.emitEdge(facts.RelInstantiates, name)
				continue
			}
			if i > 0 && kindOf(node.Child(i-1)) == "." {
				w.emitEdge(facts.RelCalls, name)
				continue
			}
			if target := w.resolveCall(name); target != "" {
				w.emitEdge(facts.RelCalls, target)
				w.noteFreeCallPath(tokenTreePath(node, i, w.src), target, name)
				if !w.currentMethods()[name] {
					w.noteSelfCall(target)
				}
			}
			continue
		}
		// Not applied as a call: may still be a function passed by name as a
		// value nested inside a macro's own argument, e.g. Box::new(f) inside
		// vec![...]. Skip path segments (preceded/followed by "."/"::") and
		// attribute-style `key = value` pairs, already handled by scanAttribute.
		if i > 0 {
			if pk := kindOf(node.Child(i - 1)); pk == "." || pk == "::" {
				continue
			}
		}
		if next != nil {
			if nk := kindOf(next); nk == "::" || nk == "=" {
				continue
			}
		}
		if target := w.resolveValueReference(nodeText(c, w.src)); target != "" {
			w.emitEdge(facts.RelCalls, target)
			w.noteFreeCallPath(nil, target, nodeText(c, w.src))
		}
	}
}

// tokenTreePath is the path ending at the identifier child i of a token tree
// (`crate::db::load` before its arguments), or nil when it stands alone.
func tokenTreePath(tree *sitter.Node, i uint, src []byte) []string {
	segs := []string{nodeText(tree.Child(i), src)}
	for i >= 2 && kindOf(tree.Child(i-1)) == "::" {
		i -= 2
		segs = append([]string{nodeText(tree.Child(i), src)}, segs...)
	}
	if len(segs) == 1 {
		return nil
	}
	return segs
}

// scanArgumentReferences checks each element (a call argument or array
// literal item) for a function passed by name (`.map_err(f)`, `&[f, g]`
// dispatch tables), which produces no call_expression since it isn't applied.
func (w *astWalker) scanArgumentReferences(node *sitter.Node) {
	allowUnresolved, stores := false, false
	if kindOf(node) == "arguments" {
		if call := node.Parent(); call != nil && kindOf(call) == "call_expression" {
			name, _ := w.calleeTrailing(call.ChildByFieldName("function"))
			allowUnresolved = rustCallbackMethods[name]
			// `Some(handler)` keeps the function; nothing here runs it.
			stores = isCapitalized(name)
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		c := node.NamedChild(i)
		if stores && kindOf(c) == "identifier" && !isCapitalized(nodeText(c, w.src)) {
			if target := w.resolveValueReference(nodeText(c, w.src)); target != "" {
				if w.fnStored == nil {
					w.fnStored = map[string]int{}
				}
				w.fnStored[target]++
			}
		}
		w.emitValueReferenceWithFallback(c, allowUnresolved)
	}
}

// propValueRefs lists the calls edges that only store a function (ioclosure).
const propValueRefs = "value_refs"

// storedOnly returns the functions every calls edge of rels to stores.
func storedOnly(rels []facts.Relation, stored map[string]int) []string {
	calls := map[string]int{}
	for _, r := range rels {
		if r.Kind == facts.RelCalls && stored[r.Target] > 0 {
			calls[r.Target]++
		}
	}
	var out []string
	for target, n := range calls {
		if n == stored[target] {
			out = append(out, target)
		}
	}
	slices.Sort(out)
	return out
}

// rustCallbackMethods accept callable values. For these APIs, an unresolved
// bare identifier is still emitted by short name: wildcard imports make exact
// resolution impossible, while the orphan detector already matches references
// conservatively by their final segment.
var rustCallbackMethods = map[string]bool{
	"and_then": true, "filter": true, "filter_map": true, "flat_map": true,
	"for_each": true, "inspect": true, "inspect_err": true, "map": true,
	"map_err": true, "or_else": true, "sort_by": true, "sort_by_key": true,
	"then": true,
}

// emitValueReference treats a bare identifier/generic-function/scoped-path
// as a reference when passed as a value rather than called (`&f`, `diff_fn:
// f`). A nested call like `foo(f())` is unaffected — f() isn't a leaf shape.
func (w *astWalker) emitValueReference(v *sitter.Node) {
	w.emitValueReferenceWithFallback(v, false)
}

func (w *astWalker) emitValueReferenceWithFallback(v *sitter.Node, allowUnresolved bool) {
	if v == nil {
		return
	}
	switch kindOf(v) {
	case "identifier":
		name := nodeText(v, w.src)
		if isCapitalized(name) {
			return
		}
		if target := w.resolveValueReference(name); target != "" {
			w.emitEdge(facts.RelCalls, target)
			w.noteFreeCall(v, target, name)
		} else if allowUnresolved {
			w.emitEdge(facts.RelCalls, name)
		}
	case "generic_function":
		w.emitValueReferenceWithFallback(v.ChildByFieldName("function"), allowUnresolved)
	case "scoped_identifier":
		if nameNode := v.ChildByFieldName("name"); nameNode != nil {
			w.emitEdge(facts.RelCalls, nodeText(nameNode, w.src))
			w.noteFreeCall(v, nodeText(nameNode, w.src), nodeText(nameNode, w.src))
		}
	}
}

// handleStructExpression emits a RelInstantiates edge for a named struct
// literal (`Foo { field: value }`), the idiomatic Rust construction form —
// unlike a tuple-call construction (`Foo()`), it isn't a call_expression, so
// it needs its own case. Field values are walked for nested calls by the
// normal child recursion in walkForCalls, not here.
func (w *astWalker) handleStructExpression(node *sitter.Node) {
	name := simpleTypeName(node.ChildByFieldName("name"), w.src)
	if name == "" {
		return
	}
	w.emitEdge(facts.RelInstantiates, name)
}

func (w *astWalker) handleCallExpression(node *sitter.Node) {
	fn := node.ChildByFieldName("function")
	if rustIsIODirectCall(fn, w.src) && !w.ioOnBuffer(fn) || w.isDieselQueryCall(node) {
		w.fnIODirect = true
	}
	name, form := w.calleeTrailing(fn)
	if name == "" {
		return
	}
	if isCapitalized(name) {
		w.emitEdge(facts.RelInstantiates, name)
		return
	}
	// Type::new() constructs Type via an associated fn, not a literal —
	// record it, since nothing else would reference Type from this call.
	if seg := scopedCalleeTypePrefix(fn, w.src); seg != "" {
		w.emitEdge(facts.RelInstantiates, seg)
	}
	switch form {
	case calleeBare:
		if target := w.resolveCall(name); target != "" {
			w.emitEdge(facts.RelCalls, target)
			w.noteFreeCall(fn, target, name)
			// A bare `f()` never reaches a method, whatever resolveCall bound the
			// edge to: inside `impl Drop`, `drop(x)` is the free function.
			if !w.importOtherFile[name] && !w.currentMethods()[name] {
				w.noteSelfCall(target)
			}
		}
	case calleeSelfRef:
		if methods := w.currentMethods(); methods[name] {
			target := w.dir + "." + w.qualify(name)
			w.emitEdge(facts.RelCalls, target)
			w.noteSelfCall(target)
			break
		}
		// Not a sibling of this impl block (another impl block, a trait
		// default) — still unambiguously a method call, so fall back, and let
		// resolveTypedCalls find it on the type.
		w.emitEdge(facts.RelCalls, name)
		if t := w.implType(); t != "" {
			w.noteTypedCall(rustTypeExpr{base: t}, name)
		}
	case calleeOther:
		// A module path names its target outright: `db::load_users()` after
		// `use crate::db;` is src.load_users, and nothing about it needs type
		// inference. Resolved only when the path's first segment is inside the
		// crate; an external crate, the standard library and an unknown segment
		// keep the bare name, as does every `recv.method()`.
		if target := w.resolveModulePathCall(fn, name); target != "" {
			w.emitEdge(facts.RelCalls, target)
			w.noteFreeCall(fn, target, name)
			break
		}
		// The bare member name lets short-name dead-code matching mark the
		// target used. Where the receiver's or path's type is stated,
		// resolveTypedCalls replaces it with the method (receivers.go).
		w.emitEdge(facts.RelCalls, name)
		w.noteFreeCall(fn, name, name)
		if recv, ok := w.calleeReceiverType(fn); ok {
			w.noteTypedCall(recv, name)
		}
	}
}

// resolveModulePathCall returns the canonical target of a call written through a
// module path inside this crate (`crate::db::f()`, `super::db::f()`, `db::f()` with
// `db` imported or declared by `mod db;`), or "" when the path is not one. A path
// whose segments are not all lower-case names a type (`Order::find`) or an enum,
// and is left alone: its target is a method, which this cannot place.
func (w *astWalker) resolveModulePathCall(fn *sitter.Node, name string) string {
	if fn == nil || kindOf(fn) != "scoped_identifier" {
		return ""
	}
	pathNode := fn.ChildByFieldName("path")
	if pathNode == nil {
		return ""
	}
	// The edge keeps the directory-based target. noteFreeCall records the file
	// the path names, and resolveRustFunctionCalls rebinds the edge only when
	// that file declares the function; a name re-exported from a child module
	// (`context::enter_runtime`, declared in context/runtime.rs) must not
	// become a target nothing declares.
	dir := w.modulePathDir(strings.Split(nodeText(pathNode, w.src), "::"))
	if dir == "" {
		return ""
	}
	return dir + "." + name
}

// modulePathDir is the directory a module path inside this crate names
// (`crate::db`, `super::db`, `db` imported or declared by `mod db;`), or "".
func (w *astWalker) modulePathDir(segs []string) string {
	for _, s := range segs {
		if s == "" || !isModuleSegment(s) {
			return ""
		}
	}
	var dir string
	switch first := segs[0]; {
	case first == "crate" || first == "self" || first == "super":
		target, source := classifyUsePath(segs, w.dir, w.crateDir, w.crates, w.moduleDirs)
		if source != "internal" {
			return ""
		}
		dir = target
	case w.isKnownSubmodule(first):
		dir = joinRustPath(w.dir, segs, w.moduleDirs)
	default:
		imported, ok := w.importMap[first]
		if !ok {
			// Not imported in this file: a sibling crate by name resolves, anything
			// else (an external crate used by its path, `std`) does not.
			target, source := classifyUsePath(segs, w.dir, w.crateDir, w.crates, w.moduleDirs)
			if source != "internal" {
				return ""
			}
			dir = target
			break
		}
		// importMap holds "<module dir>.<name>" for an internal import and "" for an
		// external one.
		base, found := strings.CutSuffix(imported, "."+first)
		if !found || base == "" {
			return ""
		}
		dir = joinRustPath(base, segs[1:], w.moduleDirs)
	}
	return dir
}

// isModuleSegment reports whether a path segment can name a module: a lower-case
// identifier, or one of the path keywords.
func isModuleSegment(s string) bool {
	if s == "crate" || s == "self" || s == "super" {
		return true
	}
	c := s[0]
	return (c >= 'a' && c <= 'z') || c == '_'
}

// emitEdge records a relation either on the current production owner, or —
// while walking a #[cfg(test)] module (w.inTestMod) — as a deduplicated
// RelCalls reference into testRefRels. KindTestRef carries only RelCalls (per
// its doc comment), so a would-be RelInstantiates from a test still just
// proves the target is used, not constructed for real. With no owner and not
// in test mode, it's file-scope macro content (see fileRefIdx) — recorded
// there instead of dropped.
func (w *astWalker) emitEdge(kind, target string) {
	if w.inTestMod {
		if w.testRefSeen == nil {
			w.testRefSeen = make(map[string]bool)
		}
		if w.testRefSeen[target] {
			return
		}
		w.testRefSeen[target] = true
		w.testRefRels = append(w.testRefRels, facts.Relation{Kind: facts.RelCalls, Target: target})
		return
	}
	if kind == facts.RelCalls {
		w.recordCallMetrics(target)
	}
	owner := w.currentOwner()
	if owner == nil {
		idx := w.ensureFileRefFact()
		w.out[idx].Relations = append(w.out[idx].Relations, facts.Relation{Kind: kind, Target: target})
		return
	}
	owner.Relations = append(owner.Relations, facts.Relation{Kind: kind, Target: target})
}

// noteSelfCall flags direct recursion, and is reached only from a call written in
// a form that can name the enclosing function: `self.f()` / `Self::f()` for a
// method, a bare `f()` for a free function.
//
// It used to sit in recordCallMetrics, which sees every RelCalls edge, and the
// edges are deliberately liberal: a bare identifier resolves to a sibling method
// so that dead-code analysis keeps the method alive. An edge is not a call. A
// method that takes a parameter of its own name (`fn fmt(&self, fmt: &mut
// Formatter)` passing `fmt` on, `fn arg(self, arg)` forwarding to an inner
// builder) and `Drop::drop` calling the prelude's free `drop(x)` each produced an
// edge to themselves and were reported as recursive: 9 of the 12 recursion
// findings sampled on an async runtime.
func (w *astWalker) noteSelfCall(target string) {
	if w.fnSelfName != "" && target == w.fnSelfName {
		w.fnRecursive = true
	}
}

// recordCallMetrics attributes a resolved production call to the current
// function's loop metrics: it feeds calls_in_loop (any enclosing loop) and the
// calls_in_scaling_loop subset (a data-dependent loop only). Recursion is
// noteSelfCall's, which needs the call form and not just the edge.
func (w *astWalker) recordCallMetrics(target string) {
	if w.loopDepth > 0 {
		if w.fnInLoopSeen == nil {
			w.fnInLoopSeen = make(map[string]bool)
		}
		if !w.fnInLoopSeen[target] {
			w.fnInLoopSeen[target] = true
			w.fnCallsInLoop = append(w.fnCallsInLoop, target)
		}
	}
	if w.scalingDepth > 0 {
		w.fnScalingCallDepth = noteCallDepth(w.fnScalingCallDepth, target, w.scalingDepth)
		if w.fnInScalingSeen == nil {
			w.fnInScalingSeen = make(map[string]bool)
		}
		if !w.fnInScalingSeen[target] {
			w.fnInScalingSeen[target] = true
			w.fnCallsInScaling = append(w.fnCallsInScaling, target)
		}
	}
}

// ensureFileRefFact returns the index of this file's lazily-created
// file-scope reference fact (facts.KindFileRef), creating it on first use.
func (w *astWalker) ensureFileRefFact() int {
	if w.fileRefIdx < 0 {
		w.out = append(w.out, facts.Fact{
			Kind:  facts.KindFileRef,
			Name:  w.relFile,
			File:  w.relFile,
			Props: map[string]any{"language": "rust"},
		})
		w.fileRefIdx = len(w.out) - 1
	}
	return w.fileRefIdx
}

// attrFnRefKeys: field-attribute options whose value names a function —
// serde's #[serde(default = "some_fn")] (string), clap's
// #[arg(value_parser = some_fn)] (bare path), or the merge crate's
// #[merge(strategy = mod::path)] (scoped path) — resolved by that macro.
var attrFnRefKeys = map[string]bool{
	"default": true, "skip_serializing_if": true,
	"serialize_with": true, "deserialize_with": true, "with": true,
	"value_parser": true, "strategy": true, "schema_with": true,
}

// attrFnRefMacros: attribute macro names worth scanning for attrFnRefKeys.
var attrFnRefMacros = map[string]bool{"serde": true, "arg": true, "merge": true, "schemars": true}

// scanAttributeFnRefs walks a struct/enum body for #[serde(...)]/#[arg(...)]
// attributes referencing a function by name.
func (w *astWalker) scanAttributeFnRefs(body *sitter.Node) {
	if body == nil {
		return
	}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if kindOf(n) == "attribute" {
			w.scanAttribute(n)
			// Beyond the curated key=value macros above, an attribute can embed
			// an ordinary call — thiserror's #[error("{}", helper(x))] — using
			// the exact same flattened shape as a macro invocation's token_tree,
			// so the same scan applies regardless of which macro this is.
			if tree := findChildByKind(n, "token_tree"); tree != nil {
				w.scanTokenTreeCalls(tree)
			}
			return
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(body)
}

// scanAttribute scans one attribute's token_tree for `key = value` pairs
// keyed by attrFnRefKeys, where value is a string literal or a bare path.
func (w *astWalker) scanAttribute(attr *sitter.Node) {
	if attr.NamedChildCount() == 0 || !attrFnRefMacros[nodeText(attr.NamedChild(0), w.src)] {
		return
	}
	tree := findChildByKind(attr, "token_tree")
	if tree == nil {
		return
	}
	n := tree.ChildCount()
	for i := uint(0); i+2 < n; i++ {
		if !attrFnRefKeys[nodeText(tree.Child(i), w.src)] || kindOf(tree.Child(i+1)) != "=" {
			continue
		}
		name := ""
		switch v := tree.Child(i + 2); kindOf(v) {
		case "string_literal":
			if content := findChildByKind(v, "string_content"); content != nil {
				name = nodeText(content, w.src)
				if idx := strings.LastIndex(name, "::"); idx >= 0 {
					name = name[idx+2:]
				}
			}
		case "identifier":
			// A scoped path (mod::path::fn) is flattened into separate
			// identifier/"::" siblings inside a macro-like token_tree, not a
			// single scoped_identifier node — walk to the last segment.
			j := i + 2
			for j+2 < n && kindOf(tree.Child(j+1)) == "::" && kindOf(tree.Child(j+2)) == "identifier" {
				j += 2
			}
			name = nodeText(tree.Child(j), w.src)
		case "scoped_identifier":
			name = nodeText(v, w.src)
			if idx := strings.LastIndex(name, "::"); idx >= 0 {
				name = name[idx+2:]
			}
		}
		if name == "" {
			continue
		}
		w.emitEdge(facts.RelCalls, name)
	}
}

// resolveCall maps a bare call name to a canonical symbol fact name, in order
// of preference: a sibling method of the enclosing impl/trait block, a name
// brought into scope by a `use` import (internal target, or "" to suppress an
// external/stdlib one), or a same-directory top-level function as the final
// fallback.
func (w *astWalker) resolveCall(name string) string {
	if methods := w.currentMethods(); methods[name] {
		return w.dir + "." + w.qualify(name)
	}
	if target, ok := w.importMap[name]; ok {
		return target
	}
	if rustBuiltins[name] {
		return ""
	}
	return w.dir + "." + w.qualifyMod(name)
}

// resolveValueReference is resolveCall without the final directory guess,
// since a bare value is more often a variable than a function name.
func (w *astWalker) resolveValueReference(name string) string {
	if methods := w.currentMethods(); methods[name] {
		return w.dir + "." + w.qualify(name)
	}
	if w.isKnownFn(name) {
		return w.dir + "." + w.qualifyMod(name)
	}
	if target, ok := w.importMap[name]; ok {
		return target
	}
	return ""
}

// calleeTrailing extracts a call_expression's callee simple name and reports
// how it was written, so handleCallExpression knows which resolution strategy
// applies.
func (w *astWalker) calleeTrailing(fn *sitter.Node) (string, calleeForm) {
	if fn == nil {
		return "", calleeOther
	}
	switch kindOf(fn) {
	case "identifier":
		return nodeText(fn, w.src), calleeBare
	case "field_expression":
		fieldNode := fn.ChildByFieldName("field")
		if fieldNode == nil || kindOf(fieldNode) != "field_identifier" {
			return "", calleeOther
		}
		name := nodeText(fieldNode, w.src)
		if valueNode := fn.ChildByFieldName("value"); valueNode != nil && kindOf(valueNode) == "self" {
			return name, calleeSelfRef
		}
		return name, calleeOther
	case "scoped_identifier":
		nameNode := fn.ChildByFieldName("name")
		if nameNode == nil {
			return "", calleeOther
		}
		name := nodeText(nameNode, w.src)
		if pathNode := fn.ChildByFieldName("path"); pathNode != nil {
			pathText := nodeText(pathNode, w.src)
			currentType := ""
			if len(w.typeStack) > 0 {
				currentType = w.typeStack[len(w.typeStack)-1]
			}
			if pathText == "Self" || (currentType != "" && pathText == currentType) {
				return name, calleeSelfRef
			}
		}
		return name, calleeOther
	case "generic_function":
		return w.calleeTrailing(fn.ChildByFieldName("function"))
	default:
		return "", calleeOther
	}
}

// rustBooleanOp reports whether a binary_expression's operator is a logical
// connective — each adds a path for cyclomatic complexity.
func rustBooleanOp(node *sitter.Node) bool {
	op := node.ChildByFieldName("operator")
	if op == nil {
		return false
	}
	switch kindOf(op) {
	case "&&", "||":
		return true
	}
	return false
}

// rustIOMethods are distinctive method names that unambiguously perform I/O in
// idiomatic Rust — database driver query/execute methods (sqlx/diesel/tokio-
// postgres), file read/write, directory listing, and the reqwest request
// terminator. Ambiguous bare verbs (`get`/`read`/`write`) are deliberately
// excluded (they collide with in-memory accessors), mirroring the Python
// extractor's curated I/O set.
var rustIOMethods = map[string]bool{
	"execute": true, "fetch_one": true, "fetch_all": true, "fetch_optional": true,
	"query_as": true, "read_to_string": true, "read_to_end": true,
	"write_all": true, "read_dir": true, "send": true,
}

// rustIsIODirectCall reports whether a call_expression's callee node is a direct
// I/O primitive: a method call whose method segment is in rustIOMethods, or a
// scoped path to a filesystem/HTTP primitive (File::open, fs::read*, fs::write*,
// reqwest::get/post/...). Type inference isn't available, so this keys off the
// syntactic callee shape only, like Python's pyIsIODirectCall.
func rustIsIODirectCall(fn *sitter.Node, src []byte) bool {
	if fn == nil {
		return false
	}
	switch kindOf(fn) {
	case "field_expression":
		if f := fn.ChildByFieldName("field"); f != nil && kindOf(f) == "field_identifier" {
			return rustIOMethods[nodeText(f, src)]
		}
	case "scoped_identifier":
		name, path := "", ""
		if n := fn.ChildByFieldName("name"); n != nil {
			name = nodeText(n, src)
		}
		if p := fn.ChildByFieldName("path"); p != nil {
			path = nodeText(p, src)
		}
		if rustIOMethods[name] {
			return true
		}
		return rustIOScopedPrimitive(path, name)
	case "generic_function":
		return rustIsIODirectCall(fn.ChildByFieldName("function"), src)
	}
	return false
}

// rustIOScopedPrimitive reports whether a scoped call `<path>::<name>` names a
// filesystem or HTTP I/O primitive, keyed off the last path segment (so both
// `File::open` and `std::fs::File::open` match) plus the callee name.
func rustIOScopedPrimitive(path, name string) bool {
	leaf := path
	if i := strings.LastIndex(path, "::"); i >= 0 {
		leaf = path[i+2:]
	}
	switch leaf {
	case "File":
		return name == "open" || name == "create"
	case "fs":
		switch name {
		case "read", "write", "read_to_string", "read_to_end",
			"read_dir", "remove_file", "copy", "create_dir", "create_dir_all":
			return true
		}
	case "reqwest":
		switch name {
		case "get", "post", "put", "delete", "patch":
			return true
		}
	}
	return false
}

// rustBuiltins are free functions always in scope via the Rust prelude. They
// are not project symbols, so resolving them as same-directory calls would
// produce dangling phantom edges.
var rustBuiltins = map[string]bool{
	"drop": true, "panic": true, "print": true, "println": true,
	"format": true, "assert": true, "matches": true,
}

// compilerInvokedTraitMethods: trait methods invoked exclusively by the
// compiler (Drop::drop, at scope exit — calling it directly is a compile
// error) or the async runtime (Future::poll, driven by .await), never by
// their literal method name in ordinary code. Unlike fmt/eq/hash/clone/
// default — which sometimes genuinely are called by name — these have no
// legitimate direct-call precedent, so they're always safe to exclude.
var compilerInvokedTraitMethods = map[string]map[string]bool{
	"Drop":   {"drop": true},
	"Future": {"poll": true},
}

// hasSelfParam reports whether a `parameters` node's first parameter is
// `self`/`&self`/`&mut self`, distinguishing a method from an associated
// (static) function declared in the same impl/trait block.
func hasSelfParam(params *sitter.Node) bool {
	if params == nil {
		return false
	}
	for i := uint(0); i < uint(params.ChildCount()); i++ {
		if kindOf(params.Child(i)) == "self_parameter" {
			return true
		}
	}
	return false
}

// collectFnNames returns the set of function names declared directly in an
// impl/trait `declaration_list` body (both with and without a body), used to
// resolve same-block sibling calls regardless of declaration order.
func collectFnNames(body *sitter.Node, src []byte) map[string]bool {
	names := make(map[string]bool)
	if body == nil {
		return names
	}
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		if kindOf(c) != "function_item" && kindOf(c) != "function_signature_item" {
			continue
		}
		if n := c.ChildByFieldName("name"); n != nil {
			names[nodeText(n, src)] = true
		}
	}
	return names
}

// collectSubmoduleNames returns the names declared by body-less `mod foo;` (or, inline, `mod foo { ... }`)
// items directly in body — a file-based submodule (foo.rs or foo/mod.rs),
// as opposed to an inline `mod foo { ... }` block. Used to recognize an
// unprefixed `use foo::bar;` as a reference to that sibling file rather than
// an external crate.
func collectSubmoduleNames(body *sitter.Node, src []byte, inline bool) map[string]bool {
	names := make(map[string]bool)
	if body == nil {
		return names
	}
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		if kindOf(c) != "mod_item" || (c.ChildByFieldName("body") != nil) != inline {
			continue
		}
		if n := c.ChildByFieldName("name"); n != nil {
			names[nodeText(n, src)] = true
		}
	}
	return names
}

// simpleTypeName returns a type node's simple (rightmost) identifier, e.g.
// "Wrapper" for "Wrapper<T>" or "MyError" for "&MyError". Used for impl-block
// types/traits, where generics and references must be stripped.
func simpleTypeName(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	switch kindOf(node) {
	case "type_identifier":
		return nodeText(node, src)
	case "generic_type":
		return simpleTypeName(node.ChildByFieldName("type"), src)
	case "scoped_type_identifier":
		return simpleTypeName(node.ChildByFieldName("name"), src)
	case "reference_type":
		return simpleTypeName(node.ChildByFieldName("type"), src)
	}
	// Fallback: strip references/generics from the raw text.
	t := strings.TrimSpace(nodeText(node, src))
	t = strings.TrimLeft(t, "&")
	t = strings.TrimPrefix(strings.TrimSpace(t), "mut ")
	if i := strings.IndexAny(t, "<("); i >= 0 {
		t = t[:i]
	}
	if i := strings.LastIndex(t, "::"); i >= 0 {
		t = t[i+2:]
	}
	return strings.TrimSpace(t)
}

// scopedCalleeTypePrefix returns the capitalized type name leading a scoped
// call — "EventRecorder" in EventRecorder::new() — or "" if fn isn't a
// scoped call, has no path, or the path's last segment isn't a type (a
// module path, or literal "Self").
func scopedCalleeTypePrefix(fn *sitter.Node, src []byte) string {
	if fn == nil {
		return ""
	}
	if kindOf(fn) == "generic_function" {
		fn = fn.ChildByFieldName("function")
		if fn == nil {
			return ""
		}
	}
	if kindOf(fn) != "scoped_identifier" {
		return ""
	}
	seg := simpleTypeName(fn.ChildByFieldName("path"), src)
	if seg == "" || seg == "Self" || !isCapitalized(seg) || rustConversionTraits[seg] {
		return ""
	}
	return seg
}

// rustConversionTraits are standard traits called through their own name
// (`Default::default()`, `From::from(x)`), which construct the type the context
// asks for, never the trait.
var rustConversionTraits = map[string]bool{
	"Default": true, "From": true, "Into": true, "TryFrom": true, "TryInto": true,
	"FromStr": true, "Clone": true, "ToOwned": true, "ToString": true, "FromIterator": true,
}

// scanScopedVariantReference: Type::Variant (capitalized trailing segment)
// marks Type used, whether it's a plain value or inside a match pattern.
func (w *astWalker) scanScopedVariantReference(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	if !isCapitalized(name) {
		return
	}
	w.emitEdge(facts.RelInstantiates, name)
	if seg := simpleTypeName(node.ChildByFieldName("path"), w.src); seg != "" && seg != "Self" && isCapitalized(seg) {
		w.emitEdge(facts.RelInstantiates, seg)
	}
}

func isCapitalized(s string) bool {
	if s == "" {
		return false
	}
	r := []rune(s)[0]
	return unicode.IsUpper(r)
}

// --- tree-sitter helpers ---

func findChildByKind(node *sitter.Node, kind string) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); kindOf(c) == kind {
			return c
		}
	}
	return nil
}

func nodeText(node *sitter.Node, src []byte) string { return tsutil.Text(node, src) }

// setDoc sets the doc prop of the item node on the fact just appended for it.
func (w *astWalker) setDoc(node *sitter.Node) {
	setAttributedStart(&w.out[len(w.out)-1], node)
	if doc := rustDoc(node, w.src); doc != "" {
		facts.SetDoc(&w.out[len(w.out)-1], doc)
	}
}

// setAttributedStart records the attributes above an item, which the grammar keeps as its
// siblings. A comment may sit among them; one above the first is not part of the item.
func setAttributedStart(f *facts.Fact, node *sitter.Node) {
	for c := node.PrevSibling(); c != nil; c = c.PrevSibling() {
		switch kindOf(c) {
		case "attribute_item":
			facts.SetSpanStart(f, int(c.StartPosition().Row)+1)
			continue
		case "line_comment", "block_comment":
			continue
		}
		return
	}
}

// walkTestImpl walks an impl block inside test code for its references only: the
// trait it implements (a fixture standing in for a production trait uses it) and the
// calls its methods and associated constants make. The fixture's own type is pushed
// as it is for a production impl, so `self.helper()` names the fixture's method and
// not a production symbol of the same name.
func (w *astWalker) walkTestImpl(node *sitter.Node) {
	w.scanTypeNames(node.ChildByFieldName("trait"))
	body := node.ChildByFieldName("body")
	if body == nil {
		return
	}
	typeName := simpleTypeName(node.ChildByFieldName("type"), w.src)
	if typeName != "" {
		w.pushType(typeName, collectFnNames(body, w.src))
		defer w.popType()
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		switch c := body.NamedChild(i); kindOf(c) {
		case "function_item":
			w.walkForCalls(c.ChildByFieldName("body"))
		case "const_item":
			w.walkForCalls(c.ChildByFieldName("value"))
		}
	}
}
