package cppextractor

import (
	"bytes"
	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"slices"
	"strings"
	"unicode"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	cpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"
)

// extractFileAST parses a C++ translation unit with tree-sitter and emits
// architectural facts (parity with the Swift/Kotlin extractors).
//
// Symbols are named "<dir>.<ns1::ns2::...::Class::member>": enola's "<dir>."
// module convention on the outside, native C++ "::" scope separators inside. The
// scheme is what makes an out-of-line definition "Foo::bar" (parsed from a
// qualified_identifier) produce a byte-identical name to its in-class declaration,
// so the header/source dedup pass in Extract collapses them automatically.
//
// Call-graph / inheritance / instantiation edge targets are emitted as bare names
// here (e.g. "Msg::Error", "GEntity") and canonicalised to "<dir>.<...>" by the
// post-pass in Extract, which holds the project-wide type index.
//
// lang selects the tree-sitter grammar ("c" -> tree-sitter-c, otherwise
// tree-sitter-cpp) and is emitted as the per-fact "language" prop. The two
// grammars share node-type names for every kind the walker reads; the C++-only
// kinds (class_specifier, namespace_definition, template_declaration,
// qualified_identifier, alias_declaration) simply never appear in C trees.
func extractFileAST(src []byte, relFile, lang string, macros macroTable) []facts.Fact {
	return extractFileASTIn(src, relFile, lang, macros, nil)
}

// extractFileASTIn reads a file as the body of namespace ns, as an #include
// inside a namespace block makes the compiler read it (see wrappedIncludes).
func extractFileASTIn(src []byte, relFile, lang string, macros macroTable, ns []string) []facts.Fact {
	parser := sitter.NewParser()
	defer parser.Close()
	grammar := cpp.Language()
	if lang == langC {
		grammar = c.Language()
	}
	if err := parser.SetLanguage(sitter.NewLanguage(grammar)); err != nil {
		return nil
	}
	kinds := kindsFor(lang)
	src, condLines := blankDeclarationBodyConditionals(src)
	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil
	}
	// A group rewrite is kept only when it leaves less than half as much of the
	// file unparsed and closes every block it opens: where the rewritten read
	// still fails, the recovery that salvages the old read stays the file's.
	var dropped [][2]uint
	unrewritten := src
	if kept, ranges := rewriteUnbalancedGroups(src, condLines); len(src) > 0 && &kept[0] != &src[0] {
		if alt := parser.Parse(kept, nil); alt != nil {
			if 2*errorBytes(alt.RootNode()) < errorBytes(tree.RootNode()) && !assumesClosingBrace(alt.RootNode()) {
				tree.Close()
				tree, src, dropped = alt, kept, ranges
			} else {
				alt.Close()
			}
		}
	}

	w := &astWalker{
		src:            src,
		kinds:          kinds,
		relFile:        relFile,
		dir:            factpath.Dir(relFile),
		lang:           lang,
		moduleOwnerIdx: -1,
		callArgs:       -1,
		macros:         macros,
		nsStack:        slices.Clone(ns),
		nsBase:         len(ns),
		dropped:        dropped,
		unrewritten:    unrewritten,
		parser:         parser,
	}
	tree, recovered, kept := w.recoverFlattened(parser, tree)
	defer tree.Close()
	w.fileMethods = buildFileMethodIndex(kinds, tree.RootNode(), src)
	w.root = tree.RootNode()
	w.walkDeclList(tree.RootNode())
	for _, r := range recovered {
		w.walkDecl(r.def)
		defer r.tree.Close()
	}
	for _, k := range kept {
		for i := range k.nodes {
			w.walkDecl(&k.nodes[i])
		}
		defer k.tree.Close()
	}
	// Recover callbacks from macro-opened struct initializers (machine_desc), which
	// tree-sitter can't parse and scatters as `.field = fn` assignment debris.
	w.salvageMacroStructAssigns(tree.RootNode())
	// Includes can occur inside an initializer, outside the declaration walk.
	seenIncludes := map[int]bool{}
	for _, f := range w.out {
		if f.Kind == facts.KindDependency && f.PropString("include") != "" {
			seenIncludes[f.Line] = true
		}
	}
	// The queries run only for a file with more #include lines than the walk saw.
	missing := countIncludeDirectives(src) > len(seenIncludes)
	if missing {
		roots := []*sitter.Node{tree.RootNode()}
		for _, r := range recovered {
			roots = append(roots, r.def)
		}
		for _, root := range roots {
			for _, include := range tsutil.QueryNodes(lang, sitter.NewLanguage(grammar), "(preproc_include) @include", root) {
				line := int(include.StartPosition().Row) + 1
				if !seenIncludes[line] {
					w.handleInclude(include)
					seenIncludes[line] = true
				}
			}
		}
	}
	var errorFragments []*sitter.Node
	if missing && tree.RootNode().HasError() {
		errorFragments = tsutil.QueryNodes(lang, sitter.NewLanguage(grammar), "(ERROR) @error", tree.RootNode())
	}
	for _, fragment := range errorFragments {
		if strings.Join(strings.Fields(nodeText(fragment, src)), "") != "#include" {
			continue
		}
		literal := fragment.NextNamedSibling()
		if literal == nil || kindOf(kinds, literal) != "string_literal" || literal.StartPosition().Row != fragment.StartPosition().Row {
			continue
		}
		line := int(fragment.StartPosition().Row) + 1
		prefix := src[:fragment.StartByte()]
		if i := bytes.LastIndexByte(prefix, '\n'); i >= 0 {
			prefix = prefix[i+1:]
		}
		if len(strings.TrimSpace(string(prefix))) == 0 && !seenIncludes[line] {
			w.emitInclude(strings.Trim(nodeText(literal, src), `"`), "quoted", line)
			seenIncludes[line] = true
		}
	}
	qualifyInternals(w.out, w.internal, relFile, w.dir, true)
	markAlternatives(w.out, w.alternatives)
	return w.out
}

// buildFileMethodIndex collects, per simple class name, the set of method names
// declared or defined anywhere in this file (inline prototypes/definitions and
// out-of-line "Class::method" definitions). It lets an out-of-line method body
// resolve calls to sibling methods of the same class to their canonical names.
func buildFileMethodIndex(kinds *tsutil.KindTable, root *sitter.Node, src []byte) map[string]map[string]bool {
	idx := make(map[string]map[string]bool)
	add := func(owner, method string) {
		if owner == "" || method == "" {
			return
		}
		if idx[owner] == nil {
			idx[owner] = make(map[string]bool)
		}
		idx[owner][method] = true
	}
	// By value, for the reason walkForCallsAt gives.
	var visit func(nv sitter.Node)
	visit = func(nv sitter.Node) {
		n := &nv
		switch kindOf(kinds, n) {
		case "class_specifier", "struct_specifier", "union_specifier":
			if nn := n.ChildByFieldName("name"); nn != nil {
				owner := simpleTypeName(nn, src)
				for m := range collectMethodNames(kinds, n.ChildByFieldName("body"), src) {
					add(owner, m)
				}
			}
		case "function_definition":
			if fd := findFunctionDeclarator(kinds, n.ChildByFieldName("declarator")); fd != nil {
				nameNode := fd.ChildByFieldName("declarator")
				if _, named := misreadScope(kinds, nameNode, src); named != nil {
					nameNode = named
				}
				if nameNode != nil && kindOf(kinds, nameNode) == "qualified_identifier" {
					scopes, leaf := splitQualified(kinds, nameNode, src)
					if len(scopes) > 0 {
						add(scopes[len(scopes)-1], leaf)
					}
				}
			}
		}
		for i := uint(0); i < n.ChildCount(); i++ {
			if c, ok := n.ChildAt(i); ok {
				visit(c)
			}
		}
	}
	if root != nil {
		visit(*root)
	}
	return idx
}

type astWalker struct {
	src     []byte
	relFile string
	dir     string
	// lang is "c" or "cpp" — emitted as the per-fact "language" prop and used to
	// apply C-only semantics (e.g. static => file-private).
	lang string
	// kinds names node types for the grammar `lang` selected. It travels with the
	// walker because the two grammars do not share symbol ids; see kinds.go.
	kinds *tsutil.KindTable

	out []facts.Fact

	// nsStack holds the enclosing namespace components (e.g. ["gmsh","fs"]).
	nsStack []string
	// nsBase is how many of nsStack the file is read in (extractFileASTIn), rather
	// than opens itself.
	nsBase int
	// dropped holds the byte ranges of the branches rewriteUnbalancedGroups
	// blanked, unrewritten the source before it did, and parser the file's parser,
	// for walkDroppedBranches.
	dropped     [][2]uint
	unrewritten []byte
	parser      *sitter.Parser
	// refWriters keeps what cppReferenceParamFunctions read for the tree being walked.
	refWriters cppRefWriters
	// typeStack holds the enclosing class/struct/union names. methodStack is
	// parallel and holds the set of method names declared directly in each
	// enclosing type, used to resolve same-type bare/this calls.
	typeStack []string
	// classEnd is the byte the innermost class being walked ends at, 0 outside one.
	classEnd    uint
	methodStack []map[string]bool

	// ownerStack holds INDICES into out (not pointers) of the symbol fact whose
	// body is currently being walked. Indices stay valid across append/realloc,
	// which pointers would not. -1 means no owner.
	ownerStack []int

	// fileMethods maps a simple class name to the set of its method names declared
	// anywhere in this file, so out-of-line method bodies can resolve sibling calls.
	fileMethods map[string]map[string]bool

	// moduleOwnerIdx is the index in out of a lazily-emitted KindModule fact that
	// hosts file-scope macro-call references (module_init(foo), EXPORT_SYMBOL(foo)).
	// -1 until first needed. Extract folds its relations into the canonical per-dir
	// module fact.
	moduleOwnerIdx int

	// macros is the project-wide #define table, used to expand file-scope macro
	// invocations (CONFIGFS_ATTR, DEVICE_ATTR_RO, …) and recover the token-pasted
	// callbacks they reference.
	macros macroTable
	// macroExpander expands against macros, caching lexed bodies for this file.
	macroExpander *expander

	// Per-function complexity state, set up by handleFunctionDefinition around
	// walkForCalls and saved/restored across the re-entrant body walk. metrics is
	// nil outside a function body walk. loopDepth is the current loop nesting depth;
	// selfName/selfShort are the enclosing function's full and leaf names (for
	// direct-recursion detection).
	metrics *cppBodyMetrics
	// callArgs is the argument count of the call handleCall is reading, -1 outside
	// one: recordInLoop notes it per in-loop target (calls_in_scaling_loop_args).
	callArgs  int
	loopDepth int
	// scalingDepth counts only input-scaling (unbounded) loops — the Big-O exponent.
	// repeatDepth counts loops that run a non-constant number of times; it differs from
	// scalingDepth only for `for (;;)` / `while (true)`, which add no factor of n but
	// whose body still runs many times, so a query inside stays an N+1 candidate.
	scalingDepth int
	repeatDepth  int
	selfName     string
	selfShort    string
	// receiverTypes maps explicit parameter/local names in the current function
	// body to their simple project type. Empty values mark conflicting declarations.
	receiverTypes map[string]string
	// receiverWritten holds, for those declared with a qualified type
	// (`BitVector::Iterator it`), the type as written.
	receiverWritten map[string]string
	// receiverTemplates maps every parameter/local name in the current function
	// body to "leaf|argument" when its type is a smart pointer or a container
	// (std::vector<Row> is "vector|Row"), and to "" otherwise (construct.go).
	receiverTemplates map[string]string
	// receiverChains maps an auto local bound to a chain of members
	// (`auto &arena = state.context.arena;`) to that chain as written, "" for a
	// name bound to several (construct.go).
	receiverChains map[string]string
	// swallowed collects the function definitions found inside the body being
	// walked. C and C++ have no nested functions, so one there is a later
	// definition that parse-error recovery attached to a function it could not
	// close. localClassDepth is non-zero inside a local class, whose inline methods
	// are legitimately inside the body.
	swallowed       []*sitter.Node
	localClassDepth int
	// alternatives holds the line spans of the #else and #elif branches walked.
	alternatives [][2]int
	// errorGuardDepth is non-zero while walking a preprocessor guard reached
	// through an ERROR node, where only definitions are trusted.
	errorGuardDepth int
	// paramNames holds the enclosing constructor's parameter names while its member
	// initializer list is walked. There a bare argument is almost always a parameter
	// forwarded to a member (`name(std::move(name))`), never a function value.
	paramNames map[string]bool
	// valueScope is the function whose body is being walked, for valueLocal: its
	// declarator and body, and the names it declares (filled on first use).
	valueScope struct {
		fdecl, body *sitter.Node
		locals      map[string]bool
		// protos holds the names a call may still mean a function by: the
		// functions the body declares by prototype (`int helper(int);` in a block)
		// or `extern` (a global, not a local), locals declared under a preprocessor
		// conditional, which a configuration may leave out (bison's `char *yymsg`
		// beside `yymsg(...)`), and declarations the parser misread (a statement
		// macro read as a type).
		protos map[string]bool
		// funcs holds the names a C body declares by block-scope prototype, which
		// name the function itself wherever they are used. In C++ the same shape
		// is mostly a local object built with arguments (`SPoint3 p(x, y, z);`).
		funcs map[string]bool
	}
	// templateParams holds the enclosing templates' parameter names, and
	// factoryParams the current function template's own (construct.go).
	templateParams                      [][]string
	pendingFactoryParams, factoryParams []string
	// root is the file's tree, and fileTypes the type names it declares, built on
	// first use (construct.go).
	root      *sitter.Node
	fileTypes map[string]bool
	// anonDepth is non-zero inside an anonymous namespace, and internal holds the
	// names this file declares with internal linkage (internallinkage.go).
	anonDepth int
	internal  map[string]bool
}

// cppBodyMetrics accumulates per-function complexity signals during the single
// walkForCalls body traversal — mirrors the other extractors.
type cppBodyMetrics struct {
	loopDepth          int             // max loop nesting depth
	loopCount          int             // number of loop constructs (syntactic + STL-algorithm lambdas)
	decisions          int             // decision points (cyclomatic = 1 + decisions)
	callsInLoop        []string        // distinct call targets invoked at loop depth >= 1
	inLoopSeen         map[string]bool // dedup set for callsInLoop
	scalingLoopDepth   int             // max nesting counting only unbounded (input-scaling) loops
	callsInScalingLoop []string        // distinct targets invoked inside a repeating loop (N+1 candidates)
	inScalingSeen      map[string]bool // dedup set for callsInScalingLoop
	scalingCallDepth   map[string]int  // deepest scaling nesting each of those is called at (calldepth.go)
	scalingCallArgs    map[string]int  // argument count each of those is called with; -1 when calls disagree or it is unknown
	recursive          bool            // body directly calls the enclosing function
	ioDirect           bool            // body makes a direct file/socket I/O call
}

// cppStlIterators are <algorithm>/<numeric> functions whose lambda/functor argument
// runs once per element — i.e. a loop. A lambda passed to a function NOT in this set
// is a deferred scope and not treated as a loop.
var cppStlIterators = map[string]bool{
	"for_each": true, "transform": true, "accumulate": true, "reduce": true,
	"count_if": true, "find_if": true, "find_if_not": true, "copy_if": true,
	"remove_if": true, "remove_copy_if": true, "replace_if": true, "erase_if": true,
	"sort": true, "stable_sort": true, "partial_sort": true, "nth_element": true,
	"generate": true, "generate_n": true, "transform_reduce": true, "transform_exclusive_scan": true,
	"all_of": true, "any_of": true, "none_of": true, "partition": true, "stable_partition": true,
	"min_element": true, "max_element": true, "sort_heap": true, "inner_product": true,
}

// recordCallMetrics notes a resolved call target against the current function's
// complexity metrics: flags direct recursion and records calls made inside loops.
func (w *astWalker) recordCallMetrics(target string) {
	if w.metrics == nil || target == "" {
		return
	}
	if target == w.selfName || target == w.selfShort {
		w.metrics.recursive = true
	}
	w.recordInLoop(target)
}

// recordInLoop adds a target to calls_in_loop (deduped) when inside a loop, without
// the recursion check — used for raw instance-method names.
func (w *astWalker) recordInLoop(target string) {
	if w.metrics == nil || target == "" || w.loopDepth == 0 {
		return
	}
	if w.metrics.inLoopSeen == nil {
		w.metrics.inLoopSeen = make(map[string]bool)
	}
	if !w.metrics.inLoopSeen[target] {
		w.metrics.inLoopSeen[target] = true
		w.metrics.callsInLoop = append(w.metrics.callsInLoop, target)
	}
	// A call inside a loop that repeats a non-constant number of times is an N+1
	// candidate. A constant loop (literal-bounded for, range-for over a braced list)
	// excludes its calls; `for (;;)` / `while (true)` repeats, so its calls stay
	// candidates even though its depth is discounted from the Big-O exponent.
	if w.repeatDepth > 0 {
		if w.metrics.inScalingSeen == nil {
			w.metrics.inScalingSeen = make(map[string]bool)
		}
		w.metrics.scalingCallDepth = noteCallDepth(w.metrics.scalingCallDepth, target, w.scalingDepth)
		w.metrics.scalingCallArgs = noteCallArgs(w.metrics.scalingCallArgs, target, w.callArgs)
		if !w.metrics.inScalingSeen[target] {
			w.metrics.inScalingSeen[target] = true
			w.metrics.callsInScalingLoop = append(w.metrics.callsInScalingLoop, target)
		}
	}
}

// cppLoopClass classifies a loop by two independent properties: whether it adds a
// factor of n to Big-O (scales) and whether its body runs a non-constant number of
// times (repeats). A constant-count loop — `for (int i = 0; i < 3; i++)`, a range-for
// over a braced init-list — does neither. An infinite `for (;;)` / `while (true)` does
// not scale but still repeats. Collapsing the two deletes true positives (cache.go v99).
type cppLoopClass int

const (
	cppLoopScaling cppLoopClass = iota
	cppLoopConstant
	cppLoopInfinite
)

func (c cppLoopClass) scales() bool  { return c == cppLoopScaling }
func (c cppLoopClass) repeats() bool { return c != cppLoopConstant }

// cppSyntacticLoopClass classifies a for / range-for / while / do-while statement.
func cppSyntacticLoopClass(kinds *tsutil.KindTable, node *sitter.Node, src []byte) cppLoopClass {
	switch kindOf(kinds, node) {
	case "for_statement":
		cond := node.ChildByFieldName("condition")
		if cond == nil {
			return cppLoopInfinite // for (;;)
		}
		// Both ends have to be constant. `for (i = n - 1; i >= 0; i--)` compares against a
		// literal and walks all n: the bound that scales is where it starts. The
		// condition alone used to decide, which read every descending loop as a
		// fixed-count one and dropped it, and the calls inside it, from the analysis.
		if cppConstantForCondition(kinds, cond) && cppForStartsAtConstant(kinds, node, src) {
			return cppLoopConstant
		}
	case "for_range_loop":
		// for (T x : {a, b, c}) — a braced init-list iterates a fixed count. A variable
		// range (for (x : xs)) scales.
		if r := node.ChildByFieldName("right"); r != nil && kindOf(kinds, r) == "initializer_list" {
			return cppLoopConstant
		}
	case "while_statement", "do_statement":
		if cppIsTrueCondition(node.ChildByFieldName("condition"), src) {
			return cppLoopInfinite
		}
	}
	return cppLoopScaling
}

// cppConstantForCondition reports whether a three-clause for's condition compares the
// loop variable against a numeric literal (`i < 3`), so the loop runs a statically fixed
// number of times. A data-derived bound (`i < n`, `i < v.size()`) or a compound
// condition is conservatively treated as scaling — no genuine O(n) finding is deleted.
// cppForStartsAtConstant reports whether a for statement initialises its counter
// (every counter, if it declares several) to a number literal or an ALL_CAPS
// macro or constant. No initialiser, or one computed from anything else, does not
// qualify.
func cppForStartsAtConstant(kinds *tsutil.KindTable, node *sitter.Node, src []byte) bool {
	init := node.ChildByFieldName("initializer")
	if init == nil {
		return false
	}
	constant := func(v *sitter.Node) bool {
		if v == nil {
			return false
		}
		switch kindOf(kinds, v) {
		case "number_literal":
			return true
		case "identifier":
			return cppScreaming(string(src[v.StartByte():v.EndByte()]))
		}
		return false
	}
	switch kindOf(kinds, init) {
	case "assignment_expression":
		return constant(init.ChildByFieldName("right"))
	case "declaration":
		seen := false
		for i := uint(0); i < init.NamedChildCount(); i++ {
			d := init.NamedChild(i)
			if kindOf(kinds, d) != "init_declarator" {
				continue
			}
			if !constant(d.ChildByFieldName("value")) {
				return false
			}
			seen = true
		}
		return seen
	}
	return false
}

// cppScreaming reports whether name is ALL_CAPS with at least two characters, the
// convention for a macro or a constant.
func cppScreaming(name string) bool {
	if len(name) < 2 {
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

func cppConstantForCondition(kinds *tsutil.KindTable, cond *sitter.Node) bool {
	if cond == nil || kindOf(kinds, cond) != "binary_expression" {
		return false
	}
	hasCmp, hasLiteral := false, false
	for i := uint(0); i < cond.ChildCount(); i++ {
		switch kindOf(kinds, cond.Child(i)) {
		case "<", "<=", ">", ">=", "!=":
			hasCmp = true
		case "number_literal":
			hasLiteral = true
		}
	}
	return hasCmp && hasLiteral
}

// cppIsTrueCondition reports whether a loop condition is the literal `true` (or C's
// `1`) — `while (true)`, `do … while (1)`. A named constant is not matched. The
// condition arrives wrapped (condition_clause / parenthesized_expression), so strip
// the outer parens and compare text.
func cppIsTrueCondition(cond *sitter.Node, src []byte) bool {
	if cond == nil {
		return false
	}
	t := strings.TrimSpace(nodeText(cond, src))
	for strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")") {
		t = strings.TrimSpace(t[1 : len(t)-1])
	}
	return t == "true" || t == "1"
}

// cppCheapMethods are obviously-cheap STL container / iterator / accessor methods.
// A call to one of these on an unknown receiver inside a loop is NOT recorded in
// calls_in_loop, keeping the metric focused on potential per-iteration work (the
// analyzer's keyword gate is the real precision filter, but suppressing these at the
// source avoids false positives like a JSON `db.begin()`/`db.end()` matching the
// generic `db.` I/O prefix).
var cppCheapMethods = map[string]bool{
	"begin": true, "end": true, "cbegin": true, "cend": true,
	"rbegin": true, "rend": true, "size": true, "length": true,
	"empty": true, "clear": true, "data": true, "c_str": true,
	"at": true, "front": true, "back": true, "top": true,
	"push_back": true, "emplace_back": true, "pop_back": true,
	"push": true, "pop": true, "emplace": true, "reserve": true,
	"first": true, "second": true, "count": true, "capacity": true,
	"str": true, "get": true, "set": true, "key": true, "value": true,
}

// cppIODirect are distinctive C/C++ primitives that perform a direct file or
// socket DATA transfer — the seed for io_direct/performs_io. Deliberately narrow:
// only unambiguous data-I/O free functions. Console/logging primitives
// (printf/fprintf/fputs) are excluded (they would mark every Msg::-style logger as
// I/O and turn ordinary logging-in-a-loop into false N+1s), as are the ambiguous
// socket verbs (bind = std::bind, connect = Qt signal, send/recv/accept). C++
// <fstream> stream I/O (ifs.read(), operator>>) is not detectable here — member
// calls on non-`this` receivers and std::-qualified names are dropped upstream.
var cppIODirect = map[string]bool{
	"fopen": true, "freopen": true, "fread": true, "fwrite": true,
	"socket": true, "recvfrom": true, "sendto": true,
}

// cppBooleanOp reports whether a binary_expression's operator is a short-circuit
// boolean operator (&& / ||), which adds a cyclomatic decision point.
func cppBooleanOp(kinds *tsutil.KindTable, node *sitter.Node) bool {
	for i := uint(0); i < node.ChildCount(); i++ {
		switch kindOf(kinds, node.Child(i)) {
		case "&&", "||":
			return true
		}
	}
	return false
}

// cppByteContains reports whether inner's byte span is nested within outer's.
func cppByteContains(outer, inner *sitter.Node) bool {
	return inner.StartByte() >= outer.StartByte() && inner.EndByte() <= outer.EndByte()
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

// scopePrefix returns the "ns::...::Class::" prefix for the current position, or
// "" at file scope.
func (w *astWalker) scopePrefix() string {
	n := len(w.nsStack) + len(w.typeStack)
	if n == 0 {
		return ""
	}
	parts := make([]string, 0, n)
	parts = append(parts, w.nsStack...)
	parts = append(parts, w.typeStack...)
	return strings.Join(parts, "::") + "::"
}

func (w *astWalker) qualify(name string) string { return w.scopePrefix() + name }

// factName returns the canonical "<dir>.<scope>::<name>" fact name.
func (w *astWalker) factName(name string) string { return w.dir + "." + w.qualify(name) }

// enclosingTypeReceiver returns the innermost enclosing class name (the receiver
// for a method), or "" when at namespace/file scope.
func (w *astWalker) enclosingTypeReceiver() string {
	if len(w.typeStack) == 0 {
		return ""
	}
	return w.typeStack[len(w.typeStack)-1]
}

func (w *astWalker) pushOwner(i int) { w.ownerStack = append(w.ownerStack, i) }
func (w *astWalker) popOwner()       { w.ownerStack = w.ownerStack[:len(w.ownerStack)-1] }
func (w *astWalker) currentOwner() int {
	if len(w.ownerStack) == 0 {
		return -1
	}
	return w.ownerStack[len(w.ownerStack)-1]
}

// addOwnerEdge appends a relation to the current owner fact, if any, avoiding
// duplicate relations on the same fact.
// noteMemberCall records a call on the object the current method runs on that its
// class does not declare: a member it may inherit, which the inherited-calls binder
// looks up through the class's bases (facts.PropMemberCalls). Outside a method the
// binder finds no owning type and ignores it.
func (w *astWalker) noteMemberCall(name string) {
	if idx := w.currentOwner(); idx >= 0 {
		w.out[idx].AddPropStrings(facts.PropMemberCalls, name)
	}
}

func (w *astWalker) addOwnerEdge(kind, target string) {
	idx := w.currentOwner()
	if idx < 0 || target == "" {
		return
	}
	for _, r := range w.out[idx].Relations {
		if r.Kind == kind && r.Target == target {
			return
		}
	}
	w.out[idx].Relations = append(w.out[idx].Relations, facts.Relation{Kind: kind, Target: target})
}

// walkDeclList dispatches every child of a translation_unit / declaration_list /
// preproc guard body to walkDecl.
func (w *astWalker) walkDeclList(node *sitter.Node) {
	if node == nil {
		return
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		w.walkDecl(node.Child(i))
	}
}

// walkDecl handles a single top-level / namespace-level / preproc-guarded
// declaration node.
func (w *astWalker) walkDecl(node *sitter.Node) {
	if node == nil {
		return
	}
	if w.errorGuardDepth > 0 {
		// Inside an ERROR region the loose declarations and statements are the
		// unparsed construct's debris. A definition is trusted, and what it
		// contains is walked normally.
		switch kindOf(w.kinds, node) {
		case "declaration", "expression_statement", "compound_statement",
			"static_assert_declaration", "type_definition", "alias_declaration":
			return
		case "function_definition":
			if w.isMisreadStatement(node, false) {
				return
			}
			fallthrough
		case "namespace_definition", "class_specifier", "struct_specifier", "union_specifier",
			"enum_specifier", "template_declaration", "linkage_specification":
			saved := w.errorGuardDepth
			w.errorGuardDepth = 0
			defer func() { w.errorGuardDepth = saved }()
		}
	}
	switch kindOf(w.kinds, node) {
	case "preproc_include":
		w.handleInclude(node)
	case "namespace_definition":
		w.handleNamespace(node)
	case "class_specifier":
		w.handleClassLike(node, facts.SymbolClass)
	case "struct_specifier":
		w.handleClassLike(node, facts.SymbolStruct)
	case "union_specifier":
		w.handleClassLike(node, facts.SymbolStruct)
	case "enum_specifier":
		w.handleEnum(node)
	case "function_definition":
		w.handleFunctionDefinition(node)
	case "template_declaration":
		w.handleTemplate(node)
	case "declaration":
		w.handleDeclaration(node)
	case "type_definition":
		w.handleTypedef(node)
	case "alias_declaration":
		w.handleUsing(node)
	case "using_declaration", "namespace_alias_definition":
		w.recordScopeAlias(node)
	case "linkage_specification":
		// extern "C" { ... } — recurse into the wrapped body.
		w.walkDeclList(findChildByKind(w.kinds, node, "declaration_list"))
	case "expression_statement":
		// A bare `call_expression;` at file/namespace scope is illegal C/C++ — it is
		// always a registration macro the preprocessor would expand (module_init(foo),
		// fs_initcall(foo), EXPORT_SYMBOL(foo), DEVICE_ATTR(name, mode, show, store)).
		// Macros are not expanded, so the function-name arguments would otherwise be
		// invisible and the referenced entry points mis-reported as dead.
		w.handleFileScopeMacroCall(node)
	case "static_assert_declaration":
		// File-scope constexpr calls are real uses even though they have no
		// enclosing function owner: `static_assert(encodedWords(N) < Limit)`.
		// Credit them to the module so dead-code analysis sees the inbound edge.
		w.pushOwner(w.moduleOwner())
		w.walkForCalls(node)
		w.popOwner()
	case "preproc_def", "preproc_function_def":
		// A function called inside a #define body (e.g. `#define ____cmpxchg(...) (
		// size == 2 ? ____cmpxchg_u16(p,o,n) : ...)`) is invisible to the AST — the
		// replacement list is opaque preproc_arg text — so the called function looks
		// dead. Scan that text for call-position identifiers and record them.
		w.handleMacroBodyCalls(node)
	case "compound_statement":
		// A bare `{ ... }` at file/namespace scope is illegal C/C++ — like the bare
		// call_expression above, it is always the detached body of a function defined
		// by a name-carrying macro: SYSCALL_DEFINE2(name, ...) { ... },
		// COMPAT_SYSCALL_DEFINE*, and kin. tree-sitter renders the macro head as a
		// separate (errored) call_expression and leaves this body loose, so its calls
		// have no owning function_definition and would be dropped — making a static
		// helper reached only from a syscall handler look dead. Credit the body's
		// calls to the module owner.
		w.handleDetachedBody(node)
	case "preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif",
		"preproc_elifdef":
		// Descend through #if/#ifdef guards: declarations inside them are direct
		// children (after the condition/name field). gmsh wraps large amounts of
		// code in #if defined(HAVE_*); headers wrap everything in #ifndef guards.
		if k := kindOf(w.kinds, node); k != "preproc_if" && k != "preproc_ifdef" {
			w.alternatives = append(w.alternatives, [2]int{int(node.StartPosition().Row) + 1, int(node.EndPosition().Row) + 1})
		}
		w.walkGuardChildren(node)
	case "ERROR":
		w.walkErrorRegion(node)
	}
}

// isMisreadStatement reports whether a function_definition found where no
// definition can be (inside a body, or under an ERROR node) is a statement in a
// definition's clothes, not a definition recovery displaced:
//
//   - `if (x) { ... }` after unparseable text reads as a function named "if";
//   - `for_each_net(net) for_each_netdev(net, dev) { ... }` reads as a function
//     whose return type is the first macro;
//   - `CRITFLAGS DBG(__func__) ...` reads as one returning CRITFLAGS.
//
// A real definition has a return type that is not a macro call (or, with none, a
// qualified name: an out-of-line constructor or destructor), and its parameter
// list holds parameter declarations only, not all of them bare names.
//
// With no function declarator at all the node is a macro followed by a block. At
// file scope that is a name-carrying macro such as SYSCALL_DEFINE0(name) { ... },
// which handleFunctionDefinition knows; inside a body it is a loop macro,
// `for_each_possible_cpu(i) { ... }`, and is the body's own code.
func (w *astWalker) isMisreadStatement(node *sitter.Node, inBody bool) bool {
	declarator := node.ChildByFieldName("declarator")
	fdecl := findFunctionDeclarator(w.kinds, declarator)
	if fdecl == nil {
		return inBody
	}
	// Inside a body, a definition whose own declarator is parenthesized is the loop
	// macro `FOR_NODES(next()) { ... }`: the call in parentheses would become a
	// phantom definition of a function that is only called. At file scope the same
	// shape is real, `typeof(x)(find_entry(uint type)) { ... }`.
	if inBody && kindOf(w.kinds, declarator) == "parenthesized_declarator" {
		return true
	}
	name := declaratorLeafName(w.kinds, fdecl.ChildByFieldName("declarator"), w.src)
	if cppStatementKeywords[name] {
		return true
	}
	typ := node.ChildByFieldName("type")
	if typ == nil {
		typ, _ = misreadScope(w.kinds, fdecl.ChildByFieldName("declarator"), w.src)
	}
	if typ == nil {
		return !strings.Contains(name, "::")
	}
	if kindOf(w.kinds, typ) == "macro_type_specifier" {
		return true
	}
	params := fdecl.ChildByFieldName("parameters")
	if params == nil {
		return false
	}
	named, bare := 0, 0
	for i := uint(0); i < params.ChildCount(); i++ {
		p := params.Child(i)
		switch kindOf(w.kinds, p) {
		case "parameter_declaration":
		case "optional_parameter_declaration", "variadic_parameter", "variadic_parameter_declaration", "comment":
			named++
			continue
		case "identifier":
			// A K&R identifier list, `int gcd(a, b) int a; int b; { ... }`, which
			// is a definition only with the declarations that type its names.
			if findChildByKind(w.kinds, node, "declaration") == nil {
				return true
			}
			named++
			continue
		default:
			if p.IsNamed() {
				// A literal or an expression: these are a macro call's arguments.
				return true
			}
			continue
		}
		t := p.ChildByFieldName("type")
		if p.ChildByFieldName("declarator") == nil && t != nil && kindOf(w.kinds, t) == "type_identifier" {
			bare++
		} else {
			named++
		}
	}
	return bare > 0 && named == 0
}

var cppStatementKeywords = map[string]bool{
	"if": true, "else": true, "for": true, "while": true, "do": true, "switch": true,
	"case": true, "return": true, "catch": true, "sizeof": true, "defined": true,
}

// walkErrorRegion extracts the definitions inside an ERROR node. When a construct
// cannot be parsed (a brace opened in both branches of an #if, a macro standing in
// for syntax), recovery wraps it and often everything after it in ERROR, with the
// later definitions intact underneath. Only nodes that are definitions in their own
// right are walked; loose declarations and expression fragments in the region are
// the unparsed construct's debris and are left alone.
func (w *astWalker) walkErrorRegion(node *sitter.Node) {
	for i := uint(0); i < node.ChildCount(); i++ {
		child := node.Child(i)
		switch kindOf(w.kinds, child) {
		case "function_definition", "template_declaration", "namespace_definition",
			"class_specifier", "struct_specifier", "union_specifier", "enum_specifier",
			"linkage_specification", "preproc_include",
			"preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_elifdef",
			"ERROR":
			w.errorGuardDepth++
			w.walkDecl(child)
			w.errorGuardDepth--
		}
	}
}

// walkGuardChildren walks the declaration children of a preproc guard, skipping
// the field children (the condition/name and the nested alternative branch, which
// is itself a preproc_* node handled via walkDecl).
func (w *astWalker) walkGuardChildren(node *sitter.Node) {
	for i := uint(0); i < node.ChildCount(); i++ {
		child := node.Child(i)
		switch fieldName := node.FieldNameForChild(uint32(i)); fieldName {
		case "condition", "name":
			continue
		}
		w.walkDecl(child)
	}
}

func (w *astWalker) handleNamespace(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	var pushed int
	if nameNode != nil {
		// namespace_identifier (simple) or nested_namespace_specifier (C++17 A::B).
		// A name the project defines as an object-like macro of a qualified name
		// (`namespace CPPHTTPLIB_NAMESPACE {`) is the namespace it expands to.
		written := nodeText(nameNode, w.src)
		if def, ok := w.macros[written]; ok && def.params == nil && !def.variadic && qualifiedName(strings.TrimSpace(def.body)) {
			written = strings.TrimSpace(def.body)
		}
		for _, comp := range strings.Split(written, "::") {
			comp = strings.TrimSpace(comp)
			if comp == "" {
				continue
			}
			w.nsStack = append(w.nsStack, comp)
			pushed++
		}
	}
	// nameNode == nil ⇒ anonymous namespace: push nothing, and what it declares
	// has internal linkage.
	if nameNode == nil {
		w.anonDepth++
		defer func() { w.anonDepth-- }()
	}
	w.walkDeclList(node.ChildByFieldName("body"))
	w.nsStack = w.nsStack[:len(w.nsStack)-pushed]
}

func (w *astWalker) handleClassLike(node *sitter.Node, kind string) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return // anonymous struct/union (e.g. inside a typedef) — skip
	}
	name := simpleTypeName(nameNode, w.src)
	if name == "" {
		return
	}
	var outerScopes []string
	if kindOf(w.kinds, nameNode) == "qualified_identifier" {
		outerScopes, _ = splitQualified(w.kinds, nameNode, w.src)
	}
	for _, scope := range outerScopes {
		w.pushType(scope, nil)
	}
	defer func() {
		for range outerScopes {
			w.popType()
		}
	}()
	body := node.ChildByFieldName("body")
	if body == nil {
		return // forward declaration (class Foo;) — emit nothing
	}
	bodyEnd := w.classBodyEnd(body)

	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.factName(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": kind,
			"exported":    true, // C++ has no file-private types; visibility is via access specifiers
			"language":    w.lang,
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	}
	if bodyEnd < body.EndByte() {
		f.EndLine = bytes.Count(w.src[:bodyEnd], []byte("\n")) + 1
	}
	if len(w.typeStack) > 0 {
		f.SetProp("nested_type", true)
	}
	if doc := cppDoc(w.kinds, node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if kindOf(w.kinds, node) == "union_specifier" {
		f.SetProp("union", true)
	}
	if classCarriesFinal(w.kinds, node, w.src) {
		f.SetProp("final", true)
	}
	for _, base := range baseClassNames(w.kinds, node, w.src) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImplements, Target: base})
	}
	w.recordBaseParameters(&f, node)

	w.out = append(w.out, f)
	ownerIdx := len(w.out) - 1

	savedEnd := w.classEnd
	w.classEnd = bodyEnd
	w.pushOwner(ownerIdx)
	w.pushType(name, collectMethodNames(w.kinds, body, w.src))
	w.walkClassBodyUntil(body, bodyEnd)
	w.popType()
	w.popOwner()
	w.classEnd = savedEnd
	if bodyEnd < body.EndByte() {
		for range outerScopes {
			w.popType()
		}
		outerScopes = nil
		w.walkPastClass(body, bodyEnd)
	}
}

// walkPastClass walks what error recovery read into a class body after the class's
// own end, as declarations of the scope the class is in. What lies past an enclosing
// class's end too is left to that class.
func (w *astWalker) walkPastClass(node *sitter.Node, end uint) {
	for i := range node.ChildCount() {
		c := node.Child(i)
		switch {
		case w.classEnd > 0 && c.StartByte() >= w.classEnd:
			return
		case c.StartByte() >= end && kindOf(w.kinds, c) == "field_declaration":
			// Outside every class it is no field: what remains are the types and the
			// prototypes it declares. One with an error of its own is debris.
			if len(w.typeStack) > 0 || !c.HasError() && findFunctionDeclarator(w.kinds, c.ChildByFieldName("declarator")) != nil {
				w.handleFieldDeclaration(c)
			} else {
				for j := range c.NamedChildCount() {
					w.walkDecl(c.NamedChild(j))
				}
			}
		case c.StartByte() >= end:
			w.walkDecl(c)
		case c.EndByte() > end:
			w.walkPastClass(c, end)
		}
	}
}

// walkClassBodyUntil iterates the direct members of a field_declaration_list, up to
// the byte the class ends at.

func (w *astWalker) walkClassBodyUntil(body *sitter.Node, end uint) {
	for i := uint(0); i < body.ChildCount(); i++ {
		c := body.Child(i)
		if c.StartByte() >= end {
			continue
		}
		switch kindOf(w.kinds, c) {
		case "field_declaration":
			w.handleFieldDeclaration(c)
		case "function_definition":
			w.handleFunctionDefinition(c) // inline method definition
		case "class_specifier":
			w.handleClassLike(c, facts.SymbolClass)
		case "struct_specifier":
			w.handleClassLike(c, facts.SymbolStruct)
		case "union_specifier":
			w.handleClassLike(c, facts.SymbolStruct)
		case "enum_specifier":
			w.handleEnum(c)
		case "template_declaration":
			w.handleTemplate(c)
		case "type_definition":
			w.handleTypedef(c)
		case "alias_declaration":
			w.handleUsing(c)
		case "friend_declaration":
			// friend functions/classes: walk the inner decl so e.g. friend
			// operator definitions still contribute symbols, but don't crash.
			for j := uint(0); j < c.ChildCount(); j++ {
				w.walkDecl(c.Child(j))
			}
		case "preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_elifdef", "ERROR":
			w.walkClassBodyUntil(c, end)
		}
	}
}

func (w *astWalker) handleEnum(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return // anonymous enum — skip
	}
	name := simpleTypeName(nameNode, w.src)
	if name == "" {
		return
	}
	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.factName(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolEnum,
			"exported":    true,
			"language":    w.lang,
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	}
	if doc := cppDoc(w.kinds, node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if isScopedEnum(node, w.src) {
		f.SetProp("scoped", true)
	}
	w.out = append(w.out, f)
}

// handleFunctionDefinition handles a function_definition, which may be a free
// function, an inline method (inside a class body), or an OUT-OF-LINE method /
// namespaced-function definition (declarator is a qualified_identifier).
func (w *astWalker) handleFunctionDefinition(node *sitter.Node) {
	fdecl := findFunctionDeclarator(w.kinds, node.ChildByFieldName("declarator"))
	if fdecl == nil {
		// A function_definition with no function_declarator is a name-carrying macro
		// that tree-sitter parsed cleanly (rather than as an errored expression): a
		// zero-argument SYSCALL_DEFINE0(rt_sigreturn) { … } renders as a
		// function_definition whose declarator is a parenthesized_declarator around the
		// bare syscall name, so there is no function_declarator to name a symbol from.
		// We still credit the body's calls (a helper reached only from that handler
		// would otherwise look dead) — the same crediting handleDetachedBody applies to
		// the errored SYSCALL_DEFINE1-6 form parsed as a loose top-level block.
		if body := node.ChildByFieldName("body"); body != nil {
			w.handleDetachedBody(body)
		}
		return
	}
	nameNode := fdecl.ChildByFieldName("declarator")
	misreadType, named := misreadScope(w.kinds, nameNode, w.src)
	if named != nil {
		nameNode = named
	}
	if nameNode == nil {
		return
	}

	var symbolName, receiver, shortName string
	var outOfLineScopes []string // scope chain to push for an out-of-line def
	switch kindOf(w.kinds, nameNode) {
	case "qualified_identifier":
		// Out-of-line definition: "A::B::method". Combine any enclosing namespace
		// with the qualified scope so the name matches the in-class declaration.
		scopes, leaf := splitQualified(w.kinds, nameNode, w.src)
		if leaf == "" {
			return
		}
		comps := make([]string, 0, len(w.nsStack)+len(scopes)+1)
		comps = append(comps, w.nsStack...)
		comps = append(comps, scopes...)
		comps = append(comps, leaf)
		symbolName = w.dir + "." + strings.Join(comps, "::")
		shortName = leaf
		if len(scopes) > 0 {
			receiver = scopes[len(scopes)-1] // immediate scope owning the definition
			outOfLineScopes = scopes
		}
	default:
		leaf := declaratorLeafName(w.kinds, nameNode, w.src)
		if leaf == "" {
			return
		}
		symbolName = w.factName(leaf)
		shortName = leaf
		receiver = w.enclosingTypeReceiver()
	}

	sk := facts.SymbolFunc
	if receiver != "" {
		sk = facts.SymbolMethod
	}
	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    symbolName,
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": sk,
			"exported":    true,
			"language":    w.lang,
			"has_body":    true,
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	}
	if doc := cppDoc(w.kinds, node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if receiver != "" {
		f.SetProp("receiver", receiver)
	} else if w.isMacroWrittenDefinition(node, nameNode) {
		f.SetProp(facts.PropFrameworkRoot, rootMacro)
	}
	if named != nil {
		f.SetProp(propBehindMacro, true)
	}
	w.applyFuncQualifiers(&f, node, fdecl)
	w.noteInternal(&f, receiver)
	w.callableSignature(&f, node, fdecl)
	returnType := returnTypeName(node, w.src)
	if named != nil && !isAllCapsConst(nodeText(misreadType, w.src)) {
		returnType = simpleReturnType(misreadType, w.src) // node's type is the macro
	}
	if returnType != "" {
		f.SetProp(propReturnType, returnType)
	}

	if w.lang == "cpp" && isLazyAccessor(w.kinds, node.ChildByFieldName("body"), w.src) {
		f.SetProp(propLazyAccessor, true)
	}

	w.out = append(w.out, f)
	idx := len(w.out) - 1

	w.pushOwner(idx)
	// For an out-of-line def, push the full scope chain so the body's qualified
	// context (and thus sibling/this call resolution) matches the in-class names.
	// Only the innermost scope (the class) carries the file-wide method set.
	for i, comp := range outOfLineScopes {
		var methods map[string]bool
		if i == len(outOfLineScopes)-1 {
			methods = w.fileMethods[comp]
		}
		w.pushType(comp, methods)
	}
	// Set up per-function complexity tracking. walkForCalls can recurse into nested
	// scopes (lambdas), so save and restore the outer state. Props are written via
	// the stable index (the pointer may be invalidated if the body walk grows w.out).
	savedMetrics, savedDepth := w.metrics, w.loopDepth
	savedScaling, savedRepeat := w.scalingDepth, w.repeatDepth
	savedName, savedShort, savedReceiverTypes := w.selfName, w.selfShort, w.receiverTypes
	savedReceiverTemplates, savedReceiverChains, savedReceiverWritten := w.receiverTemplates, w.receiverChains, w.receiverWritten
	w.metrics = &cppBodyMetrics{}
	w.loopDepth = 0
	w.scalingDepth = 0
	w.repeatDepth = 0
	w.selfName = symbolName
	w.selfShort = shortName
	savedSwallowed, savedClassDepth := w.swallowed, w.localClassDepth
	w.swallowed, w.localClassDepth = nil, 0
	savedValueScope := w.valueScope
	savedFactory := w.factoryParams
	w.factoryParams, w.pendingFactoryParams = w.pendingFactoryParams, nil
	if body := node.ChildByFieldName("body"); body != nil {
		w.receiverTypes, w.receiverWritten, w.receiverTemplates, w.receiverChains = collectExplicitReceiverTypes(w.kinds, w.lang, fdecl, body, w.src)
		w.valueScope.fdecl, w.valueScope.body, w.valueScope.locals, w.valueScope.protos, w.valueScope.funcs = fdecl, body, nil, nil, nil
		// A constructor's member initializer list (S() : m(helper(x)) {}) runs as
		// part of the constructor, before its body.
		if inits := findChildByKind(w.kinds, node, "field_initializer_list"); inits != nil {
			w.paramNames = parameterNames(w.kinds, fdecl, w.src)
			w.walkForCalls(inits)
			w.paramNames = nil
		}
		w.walkForCalls(body)
		w.walkDroppedBranches(body)
	}
	w.valueScope = savedValueScope
	w.factoryParams = savedFactory
	swallowed := w.swallowed
	w.swallowed, w.localClassDepth = savedSwallowed, savedClassDepth
	m := w.metrics
	props := w.out[idx].Props
	props["cyclomatic"] = 1 + m.decisions
	if m.loopDepth > 0 {
		props["loop_depth"] = m.loopDepth
		// Emit the scaling depth (bounded loops discounted) alongside — even when 0 — so
		// the consumer distinguishes "all loops bounded" from "signal absent".
		props["scaling_loop_depth"] = m.scalingLoopDepth
	}
	if m.loopCount > 0 {
		props["loop_count"] = m.loopCount
	}
	if len(m.callsInLoop) > 0 {
		props["calls_in_loop"] = m.callsInLoop
		// Emit the N+1 subset alongside — even when EMPTY — so the consumer distinguishes
		// "no call repeats" from "signal absent" and does not fall back to calls_in_loop.
		if m.callsInScalingLoop == nil {
			m.callsInScalingLoop = []string{}
		}
		props["calls_in_scaling_loop"] = m.callsInScalingLoop
		props["calls_in_scaling_loop_depth"] = callDepths(m.callsInScalingLoop, m.scalingCallDepth)
		props["calls_in_scaling_loop_args"] = callArgCounts(m.callsInScalingLoop, m.scalingCallArgs)
	}
	if m.recursive {
		props["recursive_self"] = true
	}
	if m.ioDirect {
		props["io_direct"] = true
	}
	w.metrics, w.loopDepth = savedMetrics, savedDepth
	w.scalingDepth, w.repeatDepth = savedScaling, savedRepeat
	w.selfName, w.selfShort = savedName, savedShort
	w.receiverTypes, w.receiverTemplates, w.receiverChains = savedReceiverTypes, savedReceiverTemplates, savedReceiverChains
	w.receiverWritten = savedReceiverWritten
	for range outOfLineScopes {
		w.popType()
	}
	w.popOwner()
	// The definitions recovery nested in this body belong to the scope this
	// function was declared in. Extract them now that its own state is unwound.
	for _, def := range swallowed {
		w.walkDecl(def)
	}
}

// handleFieldDeclaration handles a member of a class body: either a member
// function declaration (prototype) or one-or-more data members.
func (w *astWalker) handleFieldDeclaration(node *sitter.Node) {
	if w.lang == langCpp {
		if typ := node.ChildByFieldName("type"); typ != nil {
			switch kindOf(w.kinds, typ) {
			case "class_specifier":
				w.handleClassLike(typ, facts.SymbolClass)
			case "struct_specifier", "union_specifier":
				w.handleClassLike(typ, facts.SymbolStruct)
			}
		}
	}
	if fdecl := findFunctionDeclarator(w.kinds, node.ChildByFieldName("declarator")); fdecl != nil {
		// Member function prototype (no body) — e.g. "virtual void clear();".
		nameNode := fdecl.ChildByFieldName("declarator")
		leaf := declaratorLeafName(w.kinds, nameNode, w.src)
		if leaf == "" {
			return
		}
		f := facts.Fact{
			Kind:    facts.KindSymbol,
			Name:    w.factName(leaf),
			File:    w.relFile,
			Line:    int(node.StartPosition().Row) + 1,
			EndLine: tsutil.EndLine(node),
			Props: map[string]any{
				"symbol_kind": facts.SymbolMethod,
				"exported":    true,
				"language":    w.lang,
				"receiver":    w.enclosingTypeReceiver(),
			},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
		}
		if len(w.typeStack) == 0 { // absorbed by a class body (walkPastClass)
			f.SetProp("symbol_kind", facts.SymbolFunc)
			f.DelProp("receiver")
		}
		if doc := cppDoc(w.kinds, node, w.src); doc != "" {
			facts.SetDoc(&f, doc)
		}
		w.applyFuncQualifiers(&f, node, fdecl)
		w.callableSignature(&f, node, fdecl)
		w.out = append(w.out, f)
		return
	}

	// Data member(s): "Foo *a, b;" → one SymbolVariable per declared name.
	w.emitFieldConstruction(node)
	w.recordFieldTemplates(node)
	constMember := strings.Contains(declTypePrefix(node, w.src), "const")
	fieldType := w.memberTypeName(node)
	for i := uint(0); i < node.ChildCount(); i++ {
		if node.FieldNameForChild(uint32(i)) != "declarator" {
			continue
		}
		leaf := declaratorLeafName(w.kinds, node.Child(i), w.src)
		if leaf == "" {
			continue
		}
		kind := facts.SymbolVariable
		if constMember {
			kind = facts.SymbolConstant
		}
		w.out = append(w.out, facts.Fact{
			Kind:    facts.KindSymbol,
			Name:    w.factName(leaf),
			File:    w.relFile,
			Line:    int(node.StartPosition().Row) + 1,
			EndLine: tsutil.EndLine(node),
			Props: map[string]any{
				"symbol_kind": kind,
				"exported":    true,
				"language":    w.lang,
				"receiver":    w.enclosingTypeReceiver(),
			},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
		})
		w.setDoc(node)
		if idx := w.currentOwner(); fieldType != "" && idx >= 0 {
			// The class's field types, for its methods wherever they are defined and
			// for subclasses, which call through them (facts.PropFieldTypes, read by
			// the inherited-calls binder).
			types, _ := w.out[idx].PropAny(facts.PropFieldTypes).(map[string]string)
			if types == nil {
				types = map[string]string{}
			}
			types[leaf] = fieldType
			w.out[idx].SetProp(facts.PropFieldTypes, types)
			for j := range node.NamedChildCount() {
				c := node.NamedChild(j)
				if kindOf(w.kinds, c) == "storage_class_specifier" && nodeText(c, w.src) == "static" {
					w.out[idx].AddPropStrings("cpp_static_fields", leaf)
				}
			}
		}
	}
}

// memberTypeName is the class a data member holds, a pointer to or a reference to:
// a named type, not a builtin, a template or an auto.
func (w *astWalker) memberTypeName(node *sitter.Node) string {
	t := node.ChildByFieldName("type")
	if t == nil {
		return ""
	}
	switch kindOf(w.kinds, t) {
	case "type_identifier", "qualified_identifier":
		name := strings.TrimSpace(nodeText(t, w.src))
		if cppBuiltinTypes[name] {
			return ""
		}
		return name
	}
	return ""
}

// fieldRoot returns the member a call's receiver names, `helper_` or
// `this->helper_`, or "" for any other receiver.
func fieldRoot(root string) string {
	root = strings.TrimPrefix(root, "this->")
	if root == "" {
		return ""
	}
	for _, r := range root {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return ""
		}
	}
	return root
}

// handleTemplate unwraps a template_declaration to its inner class/function/etc.
// declaration and marks every fact the inner decl produced as templated.
func (w *astWalker) handleTemplate(node *sitter.Node) {
	var inner *sitter.Node
	for i := uint(0); i < node.ChildCount(); i++ {
		c := node.Child(i)
		if kindOf(w.kinds, c) == "template_parameter_list" {
			w.emitTemplateDefaultRefs(c)
			continue
		}
		if !c.IsNamed() {
			continue
		}
		inner = c
	}
	if inner == nil {
		return
	}
	before := len(w.out)
	params := w.templateParamNames(findChildByKind(w.kinds, node, "template_parameter_list"))
	w.templateParams = append(w.templateParams, params)
	if kindOf(w.kinds, inner) == "function_definition" {
		w.pendingFactoryParams = params
	}
	w.walkDecl(inner)
	w.pendingFactoryParams = nil
	w.templateParams = w.templateParams[:len(w.templateParams)-1]
	for i := before; i < len(w.out); i++ {
		if w.out[i].Props != nil {
			w.out[i].SetProp("templated", true)
		}
	}
}

// emitTemplateDefaultRefs records functions installed as non-type template
// defaults, e.g. `template <typename T, auto Make = defaultMake<T>>`. There is
// no call_expression in that syntax, but instantiating the template uses the
// function value. Candidates are filtered against the project function index
// later, so type names, constants and template parameters do not become edges.
func (w *astWalker) emitTemplateDefaultRefs(params *sitter.Node) {
	w.pushOwner(w.moduleOwner())
	defer w.popOwner()
	var walk func(*sitter.Node)
	walk = func(node *sitter.Node) {
		if node == nil {
			return
		}
		if kindOf(w.kinds, node) == "optional_parameter_declaration" {
			if value := node.ChildByFieldName("default_value"); value != nil {
				var values func(*sitter.Node)
				values = func(v *sitter.Node) {
					if kindOf(w.kinds, v) == "identifier" {
						w.emitFuncPtrRef(nodeText(v, w.src))
					}
					for i := uint(0); i < v.ChildCount(); i++ {
						values(v.Child(i))
					}
				}
				values(value)
			}
			return
		}
		for i := uint(0); i < node.ChildCount(); i++ {
			walk(node.Child(i))
		}
	}
	walk(params)
}

// handleDeclaration handles a translation-unit / namespace-level declaration:
// free-function prototypes (which dedup with their out-of-line definitions) and
// class/struct/enum specifiers used as a declaration's type.
func (w *astWalker) handleDeclaration(node *sitter.Node) {
	// `class Foo {...} bar;` / `struct X {...};` — the specifier is the type field.
	if t := node.ChildByFieldName("type"); t != nil {
		switch kindOf(w.kinds, t) {
		case "class_specifier":
			w.handleClassLike(t, facts.SymbolClass)
		case "struct_specifier":
			w.handleClassLike(t, facts.SymbolStruct)
		case "union_specifier":
			w.handleClassLike(t, facts.SymbolStruct)
		case "enum_specifier":
			w.handleEnum(t)
		case "macro_type_specifier":
			// `static DEFINE_SIMPLE_DEV_PM_OPS(name, suspend, resume);` — a qualifier
			// (static/const) makes tree-sitter parse a registration macro as a
			// declaration whose "type" is a macro_type_specifier, with the macro args
			// as type_identifier nodes. Record the function-name args as uses so the
			// PM/driver callbacks are not mis-reported as dead (the bare
			// expression_statement form is handled by handleFileScopeMacroCall).
			w.handleMacroTypeSpecifier(t)
		case "type_identifier":
			// `static DEVICE_ATTR_RO(name);` — the single-arg form parses as a plain
			// declaration whose type is the macro name (a type_identifier) and whose
			// declarator wraps the arg (parenthesized_declarator). When the "type" is
			// actually a known function-like macro, expand it to recover its pasted
			// callbacks (name##_show / _store), then stop (it's not a real prototype).
			if w.expandMacroDeclaration(t, node.ChildByFieldName("declarator")) {
				return
			}
		}
	}
	// A file-scope object declaration with an initializer (e.g. a kernel ops table
	// `static const struct file_operations f = { .read = foo };` or a function
	// pointer `int (*fp)(void) = bar;`) is a variable definition, not a function
	// prototype — emit the variable and record any function-pointer references in
	// its initializer so the pointed-to functions are not mis-reported as dead.
	if w.handleVarInitializers(node) {
		return
	}
	// Free-function prototype: declarator is (or wraps) a function_declarator whose
	// own declarator is a plain identifier or a qualified_identifier.
	fdecl := findFunctionDeclarator(w.kinds, node.ChildByFieldName("declarator"))
	if fdecl == nil {
		return
	}
	nameNode := fdecl.ChildByFieldName("declarator")
	_, named := misreadScope(w.kinds, nameNode, w.src)
	if named != nil {
		nameNode = named
	}
	if nameNode == nil {
		return
	}
	var symbolName, receiver string
	switch kindOf(w.kinds, nameNode) {
	case "qualified_identifier":
		scopes, leaf := splitQualified(w.kinds, nameNode, w.src)
		if leaf == "" {
			return
		}
		comps := append(append([]string{}, w.nsStack...), scopes...)
		comps = append(comps, leaf)
		symbolName = w.dir + "." + strings.Join(comps, "::")
		if n := len(comps) - 1; n > 0 {
			receiver = comps[n-1]
		}
	default:
		leaf := declaratorLeafName(w.kinds, nameNode, w.src)
		if leaf == "" {
			return
		}
		symbolName = w.factName(leaf)
		receiver = w.enclosingTypeReceiver()
	}
	sk := facts.SymbolFunc
	if receiver != "" {
		sk = facts.SymbolMethod
	}
	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    symbolName,
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": sk,
			"exported":    true,
			"language":    w.lang,
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	}
	if doc := cppDoc(w.kinds, node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if receiver != "" {
		f.SetProp("receiver", receiver)
	}
	if named != nil {
		f.SetProp(propBehindMacro, true)
	}
	w.applyFuncQualifiers(&f, node, fdecl)
	w.noteInternal(&f, receiver)
	w.callableSignature(&f, node, fdecl)
	w.out = append(w.out, f)
}

// handleVarInitializers emits a SymbolVariable/SymbolConstant for each file-scope
// object declarator that has an initializer, and walks that initializer for
// function-pointer references. It returns true when the declaration is an
// initialized object definition, so the caller skips the function-prototype path
// (a function is never initialized). This is what surfaces kernel-style ops
// tables — `static const struct file_operations f = { .read = proc_reg_read }` —
// so the pointed-to functions get an inbound edge and aren't reported as dead.
func (w *astWalker) handleVarInitializers(node *sitter.Node) bool {
	constVar := strings.Contains(declTypePrefix(node, w.src), "const")
	handled := false
	for i := uint(0); i < node.ChildCount(); i++ {
		if node.FieldNameForChild(uint32(i)) != "declarator" {
			continue
		}
		decl := node.Child(i)
		if kindOf(w.kinds, decl) != "init_declarator" {
			continue
		}
		value := decl.ChildByFieldName("value")
		if value == nil {
			continue
		}
		handled = true
		leaf := declaratorLeafName(w.kinds, decl.ChildByFieldName("declarator"), w.src)
		if leaf == "" {
			continue
		}
		kind := facts.SymbolVariable
		if constVar {
			kind = facts.SymbolConstant
		}
		if len(w.typeStack) == 0 && (w.anonDepth > 0 || w.hasStaticSpecifier(node)) {
			w.markInternal(w.factName(leaf))
		}
		w.out = append(w.out, facts.Fact{
			Kind:    facts.KindSymbol,
			Name:    w.factName(leaf),
			File:    w.relFile,
			Line:    int(node.StartPosition().Row) + 1,
			EndLine: tsutil.EndLine(node),
			Props: map[string]any{
				"symbol_kind": kind,
				"exported":    true,
				"language":    w.lang,
			},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
		})
		w.setDoc(node)
		w.pushOwner(len(w.out) - 1)
		w.walkInitializerRefs(value)
		w.popOwner()
	}
	return handled
}

// walkInitializerRefs scans a variable's initializer subtree for identifiers that
// name a function used as a pointer (struct `.field = func`, `&func`, a bare func
// in a positional/array initializer, or a nested initializer_list) and attaches a
// provisional func-pointer edge to the current owner. The `.field` designators,
// literals, and macro-shaped constants are skipped (see emitFuncPtrRef).
func (w *astWalker) walkInitializerRefs(node *sitter.Node) {
	if node == nil {
		return
	}
	switch kindOf(w.kinds, node) {
	case "identifier":
		w.emitFuncPtrRef(nodeText(node, w.src))
		return
	case "pointer_expression": // &func / *func
		w.walkInitializerRefs(node.ChildByFieldName("argument"))
		return
	case "qualified_identifier":
		// ns::fn or Type::member names that declaration, not whatever shares its
		// last component.
		w.emitValueRef(node)
		return
	case "initializer_pair":
		// Recurse only into the value — never the ".field" / "[i]" designator.
		w.walkInitializerRefs(node.ChildByFieldName("value"))
		return
	case "field_designator", "subscript_designator", "field_identifier",
		"number_literal", "char_literal", "string_literal", "concatenated_string":
		return // not a function reference
	case "call_expression":
		// A function-like macro building the value (`= __ATTR_RO(role)`) may paste
		// the callbacks it wires from its arguments (`role##_show`); a call of
		// anything else expands to nothing.
		if fn := node.ChildByFieldName("function"); fn != nil && kindOf(w.kinds, fn) == "identifier" {
			if def, ok := w.macros[nodeText(fn, w.src)]; ok && def.params != nil {
				if args := node.ChildByFieldName("arguments"); args != nil {
					for _, ref := range assignedIdents(w.expander().call(nodeText(fn, w.src), argTexts(args, w.src))) {
						w.emitFuncPtrRef(ref)
					}
				}
			}
		}
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		w.walkInitializerRefs(node.Child(i))
	}
}

// moduleOwner lazily emits the directory's module fact and returns its index in
// out, giving file-scope references (registration-macro arguments) an owner to
// hang edges on — addOwnerEdge drops edges when there is no owner, and file-scope
// code has no enclosing symbol. Extract folds this fact's relations into the
// canonical per-dir module fact.
func (w *astWalker) moduleOwner() int {
	if w.moduleOwnerIdx >= 0 {
		return w.moduleOwnerIdx
	}
	w.out = append(w.out, facts.Fact{
		Kind:  facts.KindModule,
		Name:  w.dir,
		File:  w.dir,
		Props: map[string]any{"language": w.lang},
	})
	w.moduleOwnerIdx = len(w.out) - 1
	return w.moduleOwnerIdx
}

// handleMacroTypeSpecifier records the function-name arguments of a registration
// macro that a leading qualifier turned into a declaration (e.g.
// `static DEFINE_SIMPLE_DEV_PM_OPS(name, suspend, resume);`). tree-sitter renders
// the macro args as type_identifier nodes under the macro_type_specifier; the
// macro name itself is a plain identifier (the `.name` field), so collecting
// type_identifier leaves yields just the args. resolveFuncPtrRefs keeps only the
// ones that are real functions (the suspend/resume callbacks), dropping the ops
// table name and other non-functions.
func (w *astWalker) handleMacroTypeSpecifier(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	w.pushOwner(w.moduleOwner())
	var args []string
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		if nameNode != nil && n.StartByte() == nameNode.StartByte() && n.EndByte() == nameNode.EndByte() {
			return // the macro name itself, not an argument
		}
		// Args land as type_identifier or (across a line break, under an ERROR node)
		// plain identifier. Non-function args are dropped by funcNames.
		if k := kindOf(w.kinds, n); k == "type_identifier" || k == "identifier" {
			txt := nodeText(n, w.src)
			w.emitFuncPtrRef(txt)
			args = append(args, txt)
			return
		}
		for i := uint(0); i < n.ChildCount(); i++ {
			walk(n.Child(i))
		}
	}
	walk(node)
	// Also expand the macro itself (e.g. a PM-ops macro that wires .suspend = fn),
	// in case its callbacks are pasted rather than passed through directly.
	if nameNode != nil {
		w.emitExpandedMacroRefs(nodeText(nameNode, w.src), args)
	}
	w.popOwner()
}

// expandMacroDeclaration handles `static DEVICE_ATTR_RO(name);` — a declaration
// whose type_identifier is actually a known function-like macro and whose
// declarator is the macro-call argument list (a parenthesized or function
// declarator, not a plain variable name). It expands the macro to record the
// callbacks it wires. Returns true when handled, so the caller skips the normal
// prototype/variable path.
func (w *astWalker) expandMacroDeclaration(typ, declarator *sitter.Node) bool {
	if typ == nil || declarator == nil {
		return false
	}
	def, ok := w.macros[nodeText(typ, w.src)]
	if !ok || def.params == nil { // must be a known function-like macro
		return false
	}
	if k := kindOf(w.kinds, declarator); k != "parenthesized_declarator" && k != "function_declarator" {
		return false // a plain `static MacroTyped var;` is not a macro invocation
	}
	var args []string
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		if k := kindOf(w.kinds, n); k == "identifier" || k == "type_identifier" {
			args = append(args, nodeText(n, w.src))
			return
		}
		for i := uint(0); i < n.ChildCount(); i++ {
			walk(n.Child(i))
		}
	}
	walk(declarator)
	w.pushOwner(w.moduleOwner())
	w.emitExpandedMacroRefs(nodeText(typ, w.src), args)
	w.popOwner()
	return true
}

// salvageMacroStructAssigns recovers function-pointer references from a
// macro-opened struct initializer — `DT_MACHINE_START(...) .init_machine = fn, ...
// MACHINE_END`. The hidden opening brace makes tree-sitter fail to parse the block;
// depending on the surrounding code it renders the `.field = fn` lines as a chain
// of `assignment_expression`s with a `field_expression` left side, scattered under
// an ERROR node, a bare top-level expression, or a neighbouring declaration. Rather
// than chase every recovery shape, walk the whole tree (skipping function bodies,
// whose assignments walkForCalls already handles) and capture the RHS of every
// `<field> = fn` assignment on the module owner. resolveFuncPtrRefs keeps only the
// real functions, so this is generic (no hard-coded macro names) and safe.
func (w *astWalker) salvageMacroStructAssigns(root *sitter.Node) {
	var assigns []*sitter.Node
	// By value, for the reason walkForCallsAt gives.
	var walk func(nv sitter.Node)
	walk = func(nv sitter.Node) {
		n := &nv
		if kindOf(w.kinds, n) == "function_definition" {
			return
		}
		if kindOf(w.kinds, n) == "assignment_expression" {
			if l := n.ChildByFieldName("left"); l != nil && kindOf(w.kinds, l) == "field_expression" {
				kept := *n // n may be a child held on the caller's stack (ChildAt)
				assigns = append(assigns, &kept)
			}
		}
		for i := uint(0); i < n.ChildCount(); i++ {
			if c, ok := n.ChildAt(i); ok {
				walk(c)
			}
		}
	}
	if root != nil {
		walk(*root)
	}
	if len(assigns) == 0 {
		return
	}
	w.pushOwner(w.moduleOwner())
	for _, a := range assigns {
		w.emitAssignFuncPtrRef(a)
	}
	w.popOwner()
}

// handleMacroBodyCalls scans a #define replacement list (preproc_def /
// preproc_function_def) for identifiers used as functions — in call position
// (`IDENT(`) or value position (`= IDENT` / `.field = IDENT` / `= &IDENT`) — and
// records each as a provisional func-pointer reference on the module owner.
// tree-sitter keeps the replacement list as one opaque preproc_arg token, so both
// calls inside a macro body (the size-dispatched `____cmpxchg_u16(...)` in an arch
// cmpxchg header) and ops tables defined via a macro (`#define F7188X_GPIO_BANK(..)
// { .set = f7188x_gpio_set, ... }`) are otherwise invisible. resolveFuncPtrRefs
// keeps only the names that are real functions, so macro params, constants, field
// names, and other macros add no edge.
func (w *astWalker) handleMacroBodyCalls(node *sitter.Node) {
	val := node.ChildByFieldName("value")
	if val == nil || kindOf(w.kinds, val) != "preproc_arg" {
		return
	}
	body := w.src[val.StartByte():val.EndByte()]
	w.pushOwner(w.moduleOwner())
	for _, name := range macroFuncRefIdents(body) {
		w.emitFuncPtrRef(name)
	}
	w.popOwner()
}

// handleDetachedBody credits the calls inside a bare top-level compound_statement
// — the detached body of a function defined by a name-carrying macro that
// tree-sitter cannot attach to a function_definition (SYSCALL_DEFINE2(name, ...)
// { ... }, COMPAT_SYSCALL_DEFINE*, …). We deliberately do NOT emit a symbol for the
// macro-defined handler: a syscall handler is dispatched through the syscall table,
// never called by C name, so a symbol for it would itself be a false dead-code
// orphan. We only credit the body's calls, so a static helper reached only from the
// handler is no longer mis-reported as dead. Same mechanism as handleMacroBodyCalls
// (scan the text for function-position identifiers, hang them off the module owner);
// resolveFuncPtrRefs keeps only the names that are real functions, so keywords,
// macros, and locals add no edge. -> cache.go v116
func (w *astWalker) handleDetachedBody(node *sitter.Node) {
	body := w.src[node.StartByte():node.EndByte()]
	w.pushOwner(w.moduleOwner())
	for _, name := range macroFuncRefIdents(body) {
		w.emitFuncPtrRef(name)
	}
	w.popOwner()
}

// macroFuncRefIdents returns the identifiers in src that are used as a function:
// in call position (immediately followed, modulo whitespace, by '(') or in value
// position (immediately preceded by a plain `=`, optionally through one `&`). The
// latter catches function pointers assigned in designated initializers inside a
// macro body (`.set = fn`). Comparison/compound operators (`==`, `!=`, `+=`, …)
// are not treated as assignment.
func macroFuncRefIdents(src []byte) []string {
	var out []string
	i := 0
	n := len(src)
	for i < n {
		if isIdentStart(src[i]) {
			start := i
			for i < n && isIdentPart(src[i]) {
				i++
			}
			if followedByCallParen(src, i) || precededByAssign(src, start) {
				out = append(out, string(src[start:i]))
			}
			continue
		}
		i++
	}
	return out
}

func isMacroSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\\'
}

// followedByCallParen reports whether the first non-space byte at or after pos is
// '(' — i.e. the identifier ending at pos is in call position.
func followedByCallParen(src []byte, pos int) bool {
	j := pos
	for j < len(src) && isMacroSpace(src[j]) {
		j++
	}
	return j < len(src) && src[j] == '('
}

// precededByAssign reports whether the identifier starting at pos is the value of
// a plain `=` assignment — `= ident`, `.field = ident`, or `= &ident` — and not the
// operand of a comparison/compound operator (`==`, `!=`, `<=`, `>=`, `+=`, …).
func precededByAssign(src []byte, pos int) bool {
	k := pos - 1
	for k >= 0 && isMacroSpace(src[k]) {
		k--
	}
	if k >= 0 && src[k] == '&' { // address-of: = &fn
		k--
		for k >= 0 && isMacroSpace(src[k]) {
			k--
		}
	}
	if k < 0 || src[k] != '=' {
		return false
	}
	if k-1 >= 0 {
		switch src[k-1] { // reject ==, !=, <=, >=, +=, -=, *=, /=, %=, &=, |=, ^=, ~=
		case '=', '!', '<', '>', '+', '-', '*', '/', '%', '&', '|', '^', '~':
			return false
		}
	}
	return true
}

func isIdentStart(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

// handleFileScopeMacroCall records provisional func-pointer references for the
// bare identifier / &identifier arguments of a file-scope macro invocation, hung
// off the module owner. resolveFuncPtrRefs later keeps only the arguments whose
// short name is a real function, so non-function arguments (a DEVICE_ATTR name, a
// mode literal) add no edge.
func (w *astWalker) handleFileScopeMacroCall(node *sitter.Node) {
	call := findChildByKind(w.kinds, node, "call_expression")
	if call == nil {
		return
	}
	args := call.ChildByFieldName("arguments")
	if args == nil {
		return
	}
	w.pushOwner(w.moduleOwner())
	w.emitArgRefs(args)
	if fn := call.ChildByFieldName("function"); fn != nil && kindOf(w.kinds, fn) == "identifier" {
		w.emitExpandedMacroRefs(nodeText(fn, w.src), argTexts(args, w.src))
	}
	w.popOwner()
}

// argTexts returns the source text of each named (top-level) argument of an
// argument_list — used to feed a macro invocation's args to the expander.
func argTexts(args *sitter.Node, src []byte) []string {
	var out []string
	for i := uint(0); i < args.ChildCount(); i++ {
		if a := args.Child(i); a.IsNamed() {
			out = append(out, nodeText(a, src))
		}
	}
	return out
}

// expander returns the file's macro expander, made on first use.
func (w *astWalker) expander() *expander {
	if w.macroExpander == nil {
		w.macroExpander = &expander{table: w.macros}
	}
	return w.macroExpander
}

// emitExpandedMacroRefs expands the macro invocation name(argTexts...) using the
// project #define table and records the function references in its expansion —
// recovering token-pasted callbacks like CONFIGFS_ATTR(pfx, name) -> .show =
// pfx##name##_show. No-op when the macro is unknown or object-like. Must be called
// with an owner pushed; resolveFuncPtrRefs drops any non-function name.
func (w *astWalker) emitExpandedMacroRefs(name string, args []string) {
	if w.macros == nil {
		return
	}
	toks := w.expander().call(name, args)
	if toks == nil {
		return
	}
	for _, ref := range referencedIdents(toks) {
		w.emitFuncPtrRef(ref)
	}
}

// assignedIdents returns the identifiers an expansion assigns as a whole value,
// `.show = role_show,` or `= &fn;`: the callbacks a designated initializer wires.
// A name in a string, a callee, an operand or an argument is not one.
func assignedIdents(toks []token) []string {
	var out []string
	next := func(i int) int {
		for i++; i < len(toks) && toks[i].kind == tkSpace; i++ {
		}
		return i
	}
	prev := func(i int) int {
		for i--; i >= 0 && toks[i].kind == tkSpace; i-- {
		}
		return i
	}
	for i, t := range toks {
		if t.kind != tkIdent {
			continue
		}
		p := prev(i)
		if p >= 0 && toks[p].text == "&" {
			p = prev(p)
		}
		if p < 0 || toks[p].text != "=" {
			continue
		}
		if pp := prev(p); pp >= 0 && toks[pp].kind == tkPunct && strings.ContainsAny(toks[pp].text, "=!<>+-*/%&|^~") {
			continue // ==, !=, <=, +=, ...
		}
		if n := next(i); n < len(toks) && toks[n].text != "," && toks[n].text != "}" && toks[n].text != ";" {
			continue
		}
		out = append(out, t.text)
	}
	return out
}

// emitArgRefs scans the DIRECT arguments of a call for bare function names used as
// function pointers — `register(foo)`, `request_irq(irq, &handler, ...)` — and
// attaches a provisional func-pointer edge for each. Only top-level `identifier`
// and `&identifier` arguments are considered; complex argument expressions
// (`x->field`, `a + b`, nested calls) are left to the normal call walk, so we do
// not over-emit on ordinary data arguments.
func (w *astWalker) emitArgRefs(args *sitter.Node) {
	if args == nil {
		return
	}
	for i := uint(0); i < args.ChildCount(); i++ {
		if a := args.Child(i); a.IsNamed() {
			w.emitValueRef(a)
		}
	}
}

// emitValueRef records a function named by a value: a bare name, a qualified name
// (ns::fn), a template id (fn<T>), or the address of any of them. A bare or
// template name is a func-pointer candidate; a qualified one is a
// relQualifiedFuncValue, kept only when it resolves to a function. Any other
// expression is not a function value.
func (w *astWalker) emitValueRef(v *sitter.Node) {
	switch kindOf(w.kinds, v) {
	case "identifier":
		w.emitFuncPtrRef(nodeText(v, w.src))
	case "template_function":
		w.emitFuncPtrRef(identifierLeaf(w.kinds, v, w.src))
	case "qualified_identifier":
		name, _, root := calleeInfo(w.kinds, v, w.src)
		if name != "" && !systemNamespaces[root] && !isAllCapsConst(name) {
			w.addOwnerEdge(relQualifiedFuncValue, root+"::"+name)
		}
	case "pointer_expression": // &func
		if inner := v.ChildByFieldName("argument"); inner != nil && kindOf(w.kinds, inner) != "pointer_expression" {
			w.emitValueRef(inner)
		}
	}
}

// emitInitListRefs records the function values in a braced initializer inside a
// function body (`static const Rule rules[] = {{match, combine}}`), the in-body
// counterpart of the file-scope walkInitializerRefs. Only the list's own elements
// are values; expressions inside them are walked as code.
func (w *astWalker) emitInitListRefs(list *sitter.Node) {
	for i := uint(0); i < list.ChildCount(); i++ {
		e := list.Child(i)
		if !e.IsNamed() {
			continue
		}
		switch kindOf(w.kinds, e) {
		case "initializer_list":
			w.emitInitListRefs(e)
		case "initializer_pair":
			if v := e.ChildByFieldName("value"); v != nil {
				if kindOf(w.kinds, v) == "initializer_list" {
					w.emitInitListRefs(v)
				} else {
					w.emitDeclValueRef(v, true)
				}
			}
		default:
			w.emitDeclValueRef(e, true)
		}
	}
}

// emitDeclValueRef is emitValueRef for a value in a local declaration or a return.
// A bare name (or its address) counts only when bare is set and the enclosing
// function does not declare that name as a parameter or local. A bare or template
// name becomes a relDeclValueCandidate, which the project pass keeps only when it
// resolves to a function and is not a data member of the caller's class.
func (w *astWalker) emitDeclValueRef(v *sitter.Node, bare bool) {
	inner := v
	if kindOf(w.kinds, v) == "pointer_expression" {
		inner = v.ChildByFieldName("argument")
	}
	switch kindOf(w.kinds, inner) {
	case "identifier":
		if name := nodeText(inner, w.src); bare && !w.valueLocal(name) {
			w.emitDeclValueCandidate(name)
		}
	case "template_function":
		w.emitDeclValueCandidate(identifierLeaf(w.kinds, inner, w.src))
	default:
		w.emitValueRef(v)
	}
}

func (w *astWalker) emitDeclValueCandidate(name string) {
	if name == "" || isAllCapsConst(name) {
		return
	}
	if target := w.resolveCall(name); target != "" {
		w.addOwnerEdge(relDeclValueCandidate, target)
	}
}

// emitVexingParseRefs reads a local direct-initialization that tree-sitter parsed
// as a function declaration, because every argument looks like a type:
// `CompressionFunction result(CompressionType::RLE, data_type, InitAnalyze<T>)`.
// A parameter list whose entries name no parameter is that argument list, so each
// entry is a value; non-functions are dropped later, as for any argument.
func (w *astWalker) emitVexingParseRefs(node *sitter.Node) {
	for i := uint(0); i < node.ChildCount(); i++ {
		if node.FieldNameForChild(uint32(i)) != "declarator" {
			continue
		}
		fdecl := node.Child(i)
		if kindOf(w.kinds, fdecl) != "function_declarator" {
			continue
		}
		params := fdecl.ChildByFieldName("parameters")
		if params == nil {
			continue
		}
		var types []*sitter.Node
		for j := uint(0); j < params.ChildCount(); j++ {
			p := params.Child(j)
			if !p.IsNamed() {
				continue
			}
			if kindOf(w.kinds, p) != "parameter_declaration" || p.ChildByFieldName("declarator") != nil {
				types = nil // a real prototype: its parameters have names
				break
			}
			if t := p.ChildByFieldName("type"); t != nil {
				types = append(types, t)
			}
		}
		for _, t := range types {
			switch kindOf(w.kinds, t) {
			case "type_identifier":
				if name := nodeText(t, w.src); !w.valueLocal(name) {
					w.emitDeclValueCandidate(name)
				}
			case "template_type":
				w.emitDeclValueCandidate(identifierLeaf(w.kinds, t, w.src))
			case "qualified_identifier":
				w.emitValueRef(t)
			}
		}
	}
}

// valueLocal reports whether the function being walked declares name as a
// parameter or a local.
func (w *astWalker) valueLocal(name string) bool {
	sc := &w.valueScope
	if sc.body == nil {
		return false
	}
	if sc.locals == nil {
		sc.locals = map[string]bool{}
		var decls []*sitter.Node
		if params := sc.fdecl.ChildByFieldName("parameters"); params != nil {
			for i := uint(0); i < params.ChildCount(); i++ {
				decls = append(decls, params.Child(i))
			}
		}
		params := len(decls)
		decls = append(decls, queryDeclarations(w.lang, sc.body)...)
		for di, d := range decls {
			for i := uint(0); i < d.ChildCount(); i++ {
				if d.FieldNameForChild(uint32(i)) != "declarator" {
					continue
				}
				decl := referencedDeclarator(w.kinds, d.Child(i))
				if n := declaratorLeafName(w.kinds, decl, w.src); n != "" {
					sc.locals[n] = true
					if di >= params && w.lang == langC && isBlockPrototype(w.kinds, decl) {
						if sc.funcs == nil {
							sc.funcs = map[string]bool{}
						}
						sc.funcs[n] = true
					}
					if di >= params && (isBlockPrototype(w.kinds, decl) || d.HasError() || w.hasStorageClassText(d, "extern") || underPreprocessorConditional(w.kinds, d, sc.body)) {
						if sc.protos == nil {
							sc.protos = map[string]bool{}
						}
						sc.protos[n] = true
					}
				}
			}
		}
	}
	return sc.locals[name]
}

// isBlockPrototype reports whether decl declares a function, `helper(int)`, not
// a pointer to one, `(*helper)(int)`.
func isBlockPrototype(kinds *tsutil.KindTable, decl *sitter.Node) bool {
	if kindOf(kinds, decl) != "function_declarator" {
		return false
	}
	inner := declaratorChild(kinds, decl)
	return inner != nil && kindOf(kinds, inner) != "parenthesized_declarator"
}

// underPreprocessorConditional reports whether node sits in an #if, #ifdef or
// #else branch between it and stop.
func underPreprocessorConditional(kinds *tsutil.KindTable, node, stop *sitter.Node) bool {
	for p := node.Parent(); p != nil && p.Id() != stop.Id(); p = p.Parent() {
		switch kindOf(kinds, p) {
		case "preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_elifdef":
			return true
		}
	}
	return false
}

// callsThroughValue reports whether a bare call to name calls a parameter or
// local of the function being walked (a function pointer, a functor), which
// hides any function of that name: the call is a value flow, not a call to it.
// A block-scope prototype declares the function itself and hides nothing.
func (w *astWalker) callsThroughValue(name string) bool {
	return w.valueLocal(name) && !w.valueScope.protos[name]
}

// passesValue reports whether name, passed as an argument or used as a value, is
// a parameter or local of the function being walked rather than a function of
// that name. Only a C block-scope prototype names the function: a local under #if
// or one the parser misread is still far likelier the value than the function,
// unlike a bare call of the name.
func (w *astWalker) passesValue(name string) bool {
	return w.valueLocal(name) && !w.valueScope.funcs[name]
}

// emitFuncPtrRef attaches a PROVISIONAL func-pointer reference (relFuncPtrCandidate)
// for an identifier used as a function pointer — in an initializer value or a call
// argument. It suppresses builtins (via resolveCall) and UPPER_SNAKE macro/constant
// names. The edge is only kept (and rewritten to RelCalls) by resolveFuncPtrRefs in
// Extract when the target's short name is an actual function in the snapshot, so
// ordinary data identifiers never produce a spurious reference.
func (w *astWalker) emitFuncPtrRef(name string) {
	if name == "" || isAllCapsConst(name) || w.paramNames[name] {
		return
	}
	// A parameter or local of the enclosing function hides a function of that
	// name: `SetListSize(result, offset)` and `gunzip(..., flush)` pass the variable.
	if w.passesValue(name) {
		return
	}
	if target := w.resolveCall(name); target != "" {
		w.addOwnerEdge(relFuncPtrCandidate, target)
	}
}

// isAllCapsConst reports whether s is an UPPER_SNAKE macro/constant name, which by
// C/C++ convention is never a function used as a pointer.
func isAllCapsConst(s string) bool {
	hasLetter := false
	for _, r := range s {
		switch {
		case unicode.IsUpper(r):
			hasLetter = true
		case unicode.IsDigit(r) || r == '_':
		default:
			return false
		}
	}
	return hasLetter
}

func (w *astWalker) handleTypedef(node *sitter.Node) {
	leaf := declaratorLeafName(w.kinds, node.ChildByFieldName("declarator"), w.src)
	if leaf == "" {
		return
	}
	w.emitTypeAlias(leaf, node)
}

func (w *astWalker) handleUsing(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := simpleTypeName(nameNode, w.src)
	if name == "" {
		return
	}
	w.emitTypeAlias(name, node)
}

func (w *astWalker) emitTypeAlias(name string, node *sitter.Node) {
	w.out = append(w.out, facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.factName(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolType,
			"exported":    true,
			"language":    w.lang,
		},
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	w.setDoc(node)
	if typ := node.ChildByFieldName("type"); typ != nil {
		if target := cppSmartPointee(nodeText(typ, w.src)); target != "" {
			w.out[len(w.out)-1].SetProp("pointee_type", target)
		}
	}
}

func (w *astWalker) handleInclude(node *sitter.Node) {
	pathNode := node.ChildByFieldName("path")
	if pathNode == nil {
		return
	}
	style := ""
	switch kindOf(w.kinds, pathNode) {
	case "string_literal":
		style = "quoted"
	case "system_lib_string":
		// ClickHouse and many CMake projects use <Project/header.h> for their own
		// headers. Emit it provisionally; the project-wide header index later keeps
		// repository-owned paths and drops actual system headers such as <vector>.
		style = "angle"
	default:
		return
	}
	inc := strings.Trim(nodeText(pathNode, w.src), `"<>`)
	if inc == "" {
		return
	}
	w.emitInclude(inc, style, int(node.StartPosition().Row)+1)
}

func (w *astWalker) emitInclude(inc, style string, line int) {
	w.out = append(w.out, facts.Fact{
		Kind: facts.KindDependency,
		Name: w.dir + " -> " + inc,
		File: w.relFile,
		Line: line,
		Props: map[string]any{
			"language":      w.lang,
			"include":       inc,
			"include_style": style,
			"source":        "internal",
		},
		Relations: []facts.Relation{{Kind: facts.RelImports, Target: inc}},
	})
	if len(w.nsStack) > w.nsBase && w.anonDepth == 0 && len(w.typeStack) == 0 && style == "quoted" {
		w.out[len(w.out)-1].Props[namespaceProp] = strings.Join(w.nsStack, "::")
	}
}

// applyFuncQualifiers tags a function/method fact with the static, virtual,
// override, final and const specifiers its AST actually carries.
//
// These were once substring tests over the declaration's source text, which
// cannot tell a specifier from an identifier that merely contains one: a function
// named `staticCast` or `callVirtual` was tagged static and virtual, and in C the
// bogus `static` also set exported=false. Every specifier here is a named node in
// both grammars, so the text is not needed:
//
//	virtual           an anonymous `virtual` child of the declaration
//	static            a `storage_class_specifier` child of the declaration
//	override / final  a `virtual_specifier` child of the function_declarator
//	const             a `type_qualifier` child of the function_declarator, after the parameters
//
// `override` matters beyond accuracy: a C++11 override does not repeat the base's
// `virtual`, so unmarked it reads as an ordinary method and find_orphans calls it
// dead code. docs/extraction/cpp.md carries the reasoning; the prop name is the one
// the Swift, Kotlin, Dart, Rust and C# extractors already emit, which is what
// orphans reads.
func (w *astWalker) applyFuncQualifiers(f *facts.Fact, node, fdecl *sitter.Node) {
	applyStatic := func() {
		f.SetProp("static", true)
		// In C a `static` function has internal linkage — it is file-private, not
		// externally visible. In C++ `static` may be a class member's, so a free
		// function's internal linkage is cleared where it is named for its file
		// (qualifyInternals).
		if w.lang == langC {
			f.SetProp("exported", false)
		}
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		c := node.Child(i)
		switch kindOf(w.kinds, c) {
		case "virtual":
			f.SetProp("virtual", true)
		case "storage_class_specifier":
			if nodeText(c, w.src) != "static" {
				continue
			}
			applyStatic()
		case "ERROR":
			// Stacked macro attributes break the parse and bury the specifiers:
			// `ATTR1 ATTR2 static bool f()` absorbs ATTR1 as the return type, and
			// error recovery re-tokenizes `static` (and `virtual`) as plain
			// identifier tokens inside an ERROR node. A declaration-level scan
			// that only trusts named specifier children silently loses the flag
			// on exactly these lines — gtest's paired GTEST_ATTRIBUTE_* macros
			// hit this seven times in its own tree. So scan the ERROR span, but
			// only for token-exact keyword text: no identifier can be *named*
			// static or virtual (they are reserved keywords in both grammars),
			// which keeps the old substring bug — `staticCast`, `callVirtual` —
			// dead while recovering the real specifiers.
			for _, kw := range errorSpecifierKeywords(w.kinds, c, w.src) {
				switch kw {
				case "virtual":
					f.SetProp("virtual", true)
				case "static":
					applyStatic()
				}
			}
		}
	}
	if fdecl == nil {
		return
	}
	params := fdecl.ChildByFieldName("parameters")
	for i := uint(0); i < fdecl.ChildCount(); i++ {
		c := fdecl.Child(i)
		switch kindOf(w.kinds, c) {
		case "type_qualifier":
			// Trailing const: a type_qualifier child after the parameter_list.
			if params != nil && c.StartByte() >= params.EndByte() && nodeText(c, w.src) == "const" {
				f.SetProp("const", true)
			}
		case "virtual_specifier":
			// [class.virtual]: only a virtual member that overrides a base member
			// may carry `override` or `final`, so both spellings imply `virtual`
			// and both are overrides — a language guarantee, not a dispatch guess.
			// Marking `final` as an override too is what keeps a final override out
			// of the dead-code report: orphans treats the prop as reached through
			// the supertype and not deletable in isolation, which is exactly true.
			f.SetProp("virtual", true)
			f.SetProp("override", true)
			if nodeText(c, w.src) == "final" {
				f.SetProp("final", true)
			}
		}
	}
}

// noteInternal records f's name as internal to this file when it is a free
// function declared `static` or inside an anonymous namespace.
func (w *astWalker) noteInternal(f *facts.Fact, receiver string) {
	if receiver != "" || len(w.typeStack) > 0 {
		return
	}
	if w.anonDepth > 0 || f.PropBool("static") {
		w.markInternal(f.Name)
	}
}

func (w *astWalker) markInternal(name string) {
	if w.internal == nil {
		w.internal = map[string]bool{}
	}
	w.internal[name] = true
}

// hasStorageClassText reports whether a declaration carries the storage class kw.
func (w *astWalker) hasStorageClassText(node *sitter.Node, kw string) bool {
	for i := uint(0); i < node.ChildCount(); i++ {
		c := node.Child(i)
		if kindOf(w.kinds, c) == "storage_class_specifier" && nodeText(c, w.src) == kw {
			return true
		}
	}
	return false
}

// hasStaticSpecifier reports whether a declaration carries the `static` storage class.
func (w *astWalker) hasStaticSpecifier(node *sitter.Node) bool {
	for i := uint(0); i < node.ChildCount(); i++ {
		c := node.Child(i)
		if kindOf(w.kinds, c) == "storage_class_specifier" && nodeText(c, w.src) == "static" {
			return true
		}
	}
	return false
}

// errorSpecifierKeywords returns the C/C++ specifier keywords that error
// recovery re-tokenized as ordinary identifier tokens inside an ERROR node.
// Only an exact whole-token match counts — the ERROR span holds real source,
// so a substring would repeat the bug the AST read replaced. The walk is
// depth-bounded: ERROR recovery nests shallowly, and a deep walk could
// wander into a body it has no business reading specifiers from.
func errorSpecifierKeywords(kinds *tsutil.KindTable, node *sitter.Node, src []byte) []string {
	var out []string
	var walk func(n *sitter.Node, depth uint)
	walk = func(n *sitter.Node, depth uint) {
		if depth > 3 {
			return
		}
		for i := uint(0); i < n.ChildCount(); i++ {
			c := n.Child(i)
			switch kindOf(kinds, c) {
			case "ERROR":
				walk(c, depth+1)
			case "identifier", "type_identifier":
				switch nodeText(c, src) {
				case "static", "virtual":
					out = append(out, nodeText(c, src))
				}
			}
		}
	}
	walk(node, 0)
	return out
}

// classCarriesFinal reports a `class X final` / `struct X final` — a type nothing
// may derive from. The specifier is a named `virtual_specifier` child of the spec
// node, and at type level it can only ever read `final`, since `override` on a type
// is ill-formed. It says nothing about the members: a final class still declares
// ordinary virtuals, so this must not imply `virtual` anywhere.
func classCarriesFinal(kinds *tsutil.KindTable, node *sitter.Node, src []byte) bool {
	for i := uint(0); i < node.ChildCount(); i++ {
		c := node.Child(i)
		if kindOf(kinds, c) == "virtual_specifier" && nodeText(c, src) == "final" {
			return true
		}
	}
	return false
}

// --- call graph ---

// walkForCalls recursively scans a function body for call_expression nodes and
// attaches edges to the current owner (mirrors the Swift walker):
//   - Type(...)        -> RelInstantiates (constructor)
//   - bare lower call  -> RelCalls (resolved via resolveCall)
//   - Ns::fn / T::m    -> RelCalls to "scope::name" (canonicalised later)
//   - this->m()        -> RelCalls to the enclosing type's method
func (w *astWalker) walkForCalls(node *sitter.Node) {
	if node == nil {
		return
	}
	w.walkForCallsAt(*node)
}

// walkForCallsAt is walkForCalls taking the node by value. It recurses by value too:
// passing a child's address into its own parameter would move every child to the heap,
// since escape analysis cannot tell the recursive frames apart, and that was 128M
// allocations on the linux kernel. node points at this frame's copy.
func (w *astWalker) walkForCallsAt(nv sitter.Node) {
	node := &nv
	kind := kindOf(w.kinds, node)

	// A function definition inside a function body is not this function's code.
	// Set it aside (handleFunctionDefinition extracts it afterwards) so its calls
	// and decision points are not credited here. A local class's inline methods
	// are the exception and stay part of the enclosing body.
	switch kind {
	case "function_definition":
		if w.metrics != nil && w.localClassDepth == 0 && !w.isMisreadStatement(node, true) {
			// A copy: node may be a child the caller holds on its stack (ChildAt).
			kept := *node
			w.swallowed = append(w.swallowed, &kept)
			return
		}
	case "class_specifier", "struct_specifier", "union_specifier":
		w.localClassDepth++
		defer func() { w.localClassDepth-- }()
	}

	// A lambda is a deferred scope: its body runs when invoked, NOT per-iteration of
	// the enclosing loops — so reset the loop depth for its subtree (e.g. a callback
	// defined inside a loop). An STL iterator's OWN lambda is handled in the
	// call_expression branch (its body walks at +1).
	if w.metrics != nil && kind == "lambda_expression" {
		saved, savedScaling, savedRepeat := w.loopDepth, w.scalingDepth, w.repeatDepth
		w.loopDepth, w.scalingDepth, w.repeatDepth = 0, 0, 0
		for i := uint(0); i < node.ChildCount(); i++ {
			if c, ok := node.ChildAt(i); ok {
				w.walkForCallsAt(c)
			}
		}
		w.loopDepth, w.scalingDepth, w.repeatDepth = saved, savedScaling, savedRepeat
		return
	}

	// Complexity decision points: the single body walk doubles as the cyclomatic pass.
	if w.metrics != nil {
		switch kind {
		case "if_statement", "conditional_expression", "case_statement", "catch_clause":
			w.metrics.decisions++
		case "binary_expression":
			if cppBooleanOp(w.kinds, node) {
				w.metrics.decisions++
			}
		}
	}

	switch kind {
	case "for_statement", "while_statement", "do_statement", "for_range_loop":
		// Syntactic loops: everything in the body runs per iteration. A constant-count
		// loop raises loop_depth but not scaling_loop_depth (the Big-O exponent); an
		// infinite loop is discounted from the exponent but still repeats.
		class := cppSyntacticLoopClass(w.kinds, node, w.src)
		if class == cppLoopScaling && w.metrics != nil &&
			(cppCappedIteration(w.kinds, node, w.valueScope.body, w.src) || cppArrayBoundedLoop(w.kinds, node, w.valueScope.body, w.src, &w.refWriters)) {
			class = cppLoopConstant // capped.go, arraybound.go
		}
		if w.metrics != nil {
			w.metrics.loopCount++
			w.metrics.decisions++
			if w.loopDepth+1 > w.metrics.loopDepth {
				w.metrics.loopDepth = w.loopDepth + 1
			}
			if class.scales() && w.scalingDepth+1 > w.metrics.scalingLoopDepth {
				w.metrics.scalingLoopDepth = w.scalingDepth + 1
			}
		}
		w.loopDepth++
		if class.scales() {
			w.scalingDepth++
		}
		if class.repeats() {
			w.repeatDepth++
		}
		for i := uint(0); i < node.ChildCount(); i++ {
			if c, ok := node.ChildAt(i); ok {
				w.walkForCallsAt(c)
			}
		}
		w.loopDepth--
		if class.scales() {
			w.scalingDepth--
		}
		if class.repeats() {
			w.repeatDepth--
		}
		return
	case "call_expression":
		w.handleCall(node)
		// An STL algorithm with a lambda (std::for_each(b, e, [&]{ … })) is a loop:
		// its lambda body runs per element, but the receiver/other args run once.
		if w.metrics != nil {
			if lambda := w.cppStlLambda(node); lambda != nil {
				// An STL algorithm iterates its [begin, end) container, so it scales with
				// the input — count it toward scaling_loop_depth too.
				w.metrics.loopCount++
				w.metrics.decisions++
				if w.loopDepth+1 > w.metrics.loopDepth {
					w.metrics.loopDepth = w.loopDepth + 1
				}
				if w.scalingDepth+1 > w.metrics.scalingLoopDepth {
					w.metrics.scalingLoopDepth = w.scalingDepth + 1
				}
				for i := uint(0); i < node.ChildCount(); i++ {
					c, _ := node.ChildAt(i)
					if cppByteContains(&c, lambda) {
						w.walkCppLambdaSubtree(&c, lambda)
					} else {
						w.walkForCallsAt(c)
					}
				}
				return
			}
		}
	case "assignment_expression":
		// `obj->cb = func;` / `obj.cb = func;` / `p = &func;` — wiring a function
		// into a struct callback field (kernel gpio_chip/irq_chip/pmu_ops probes) or
		// a function-pointer variable. The RHS function is a use; without this it
		// looks dead. Non-function RHS is dropped by resolveFuncPtrRefs.
		w.emitAssignFuncPtrRef(node)
	case "init_declarator":
		// A C++ local declaration's initializer: `Holder h("a", Callback);` or a
		// braced table of callbacks name functions by bare name, never by a name the
		// function declares itself. `auto cb = ns::handler;` copies one only by a
		// qualified or template name: a bare `= name` is almost always a variable.
		if w.lang != langCpp {
			break
		}
		switch value := node.ChildByFieldName("value"); kindOf(w.kinds, value) {
		case "argument_list":
			for i := uint(0); i < value.ChildCount(); i++ {
				if a := value.Child(i); a.IsNamed() {
					w.emitDeclValueRef(a, true)
				}
			}
		case "initializer_list":
			w.emitInitListRefs(value)
		case "":
		default:
			w.emitDeclValueRef(value, false)
		}
	case "declaration":
		if w.lang == langCpp && w.metrics != nil {
			w.emitVexingParseRefs(node)
			w.emitDeclConstructions(node)
		}
	case "ERROR":
		if callee := w.misreadCall(node); callee != nil {
			if name, kind, root := calleeInfo(w.kinds, callee, w.src); name != "" && kind != calleeField {
				w.emitFreeCall(name, kind, root)
			}
		}
	case "new_expression":
		w.emitNewConstruction(node)
	case "return_statement":
		// `return Fn<T>;` / `return ns::fn;` hands a function out as a value.
		if v := firstNamedChild(node); v != nil && w.lang == langCpp {
			w.emitDeclValueRef(v, false)
		}
	case "compound_literal_expression":
		// An in-body designated initializer — `cfg = (struct regmap_config){ .lock =
		// fn, ... };` — wires callbacks like a file-scope ops table but inside a
		// function. Reuse the initializer walk (handles .field = fn, &fn, nesting);
		// the enclosing function is the owner.
		w.walkInitializerRefs(node)
	}

	for i := uint(0); i < node.ChildCount(); i++ {
		if c, ok := node.ChildAt(i); ok {
			w.walkForCallsAt(c)
		}
	}
}

// emitAssignFuncPtrRef records a provisional func-pointer reference for the RHS of
// a plain `=` assignment whose value is a bare function name or `&func` — the
// callback-wiring pattern `obj->field = func`. Compound assignments (`+=`) and
// complex RHS expressions are left alone; the funcNames filter in
// resolveFuncPtrRefs drops any RHS that is not a real function.
func (w *astWalker) emitAssignFuncPtrRef(node *sitter.Node) {
	if op := node.ChildByFieldName("operator"); op == nil || nodeText(op, w.src) != "=" {
		return
	}
	rhs := node.ChildByFieldName("right")
	if rhs == nil {
		return
	}
	w.emitValueRef(rhs)
}

// handleCall emits the call-graph edge for a call_expression and feeds the current
// function's complexity metrics (recursion + calls_in_loop).
func (w *astWalker) handleCall(node *sitter.Node) {
	emitCall := func(kind, target string) { w.addOwnerEdge(kind, target) }
	outer := w.callArgs
	w.callArgs = cppArgumentCount(w.kinds, node.ChildByFieldName("arguments"), w.src)
	defer func() { w.callArgs = outer }()
	// Functions passed as arguments (callbacks) are references too:
	// register(foo), request_irq(irq, &handler, ...). Resolved against the
	// project function index in Extract so non-function args are dropped.
	w.emitArgRefs(node.ChildByFieldName("arguments"))

	callee := node.ChildByFieldName("function")
	name, kind, root := calleeInfo(w.kinds, callee, w.src)
	w.handleFactoryCall(callee, name, kind, root)
	// io_direct: a direct file/socket data-transfer primitive called as a free or
	// namespaced function (fopen/fread/… , not an obj->method()). Kept deliberately
	// narrow — console/logging primitives (fprintf/fputs) and the ambiguous socket
	// verbs (bind/connect/send) are excluded to avoid mass false positives.
	if kind != calleeField && w.metrics != nil && cppIODirect[name] {
		w.metrics.ioDirect = true
	}
	switch {
	case name == "":
		// unresolved (call through pointer, etc.)
	case kind == calleePlain || kind == calleeQualified:
		w.emitFreeCall(name, kind, root)
	case kind == calleeField && root == "this":
		if w.currentMethods()[name] {
			target := w.factName(name)
			emitCall(facts.RelCalls, target)
			w.recordCallMetrics(target)
		} else {
			w.noteMemberCall(name)
		}
	case kind == calleeField:
		if emplaceMethods[name] {
			w.emitEmplaceConstruction(root)
		}
		// Resolve only a simple receiver with one explicit, unambiguous parameter or
		// local type. Project-wide canonicalization later verifies that the type and
		// method actually exist; auto, templates, fields and expressions stay unknown.
		argument := callee.ChildByFieldName("argument")
		if typ := w.receiverExpressionType(argument); typ != "" {
			target := typ + cppReceiverSeparator(callee, w.src) + name
			if kindOf(w.kinds, argument) == "identifier" {
				if full := w.receiverWritten[nodeText(argument, w.src)]; full != "" {
					target = full + writtenTypeMark + target
				}
			}
			emitCall(relReceiverCallCandidate, target)
			if !strings.HasSuffix(typ, callMark) {
				w.recordCallMetrics(typ + "::" + name)
				break
			}
			// An `auto` typed by a call (factoryreturns.go): the loop metrics read
			// the call as written, as for any receiver of unknown type.
		}
		if w.receiverTypes[root] == "" {
			// Maybe a member of the class or of a base, typed where it is declared
			// (facts.PropMemberCalls; the binder reads the field types).
			if field := fieldRoot(root); field != "" {
				w.noteMemberCall(field + "." + name)
				if !w.valueLocal(field) {
					emitCall(relLexicalFieldCall, field+"."+name)
				}
			}
		}
		// Unknown receiver calls still feed the in-loop metric. Skip obviously cheap
		// container/iterator methods to keep calls_in_loop focused.
		if !cppCheapMethods[name] {
			tgt := name
			if root != "" {
				tgt = root + "." + name
			}
			w.recordInLoop(tgt)
		}
	}
}

// emitFreeCall records a call written by a name, bare or qualified, without an object.
func (w *astWalker) emitFreeCall(name string, kind calleeKind, root string) {
	switch {
	case kind == calleePlain && w.callsThroughValue(name):
		// a call through a parameter or local of that name, not to a function
	case kind == calleeQualified:
		if !systemNamespaces[root] {
			target := root + "::" + name
			w.addOwnerEdge(facts.RelCalls, target)
			w.recordCallMetrics(target)
		}
	case isTypeName(name):
		if w.lang == langC {
			// C has no constructors: a capitalized callee is either a function
			// (e.g. an ALL-CAPS `static inline` like NE_PTR/STNIC_READ) or a
			// value-macro (ARRAY_SIZE, BIT). Emit a provisional func-pointer edge
			// so resolveFuncPtrRefs keeps it only when the name is a real
			// function; value-macros are dropped. (C++ keeps instantiation.)
			if target := w.resolveCall(name); target != "" {
				w.addOwnerEdge(relFuncPtrCandidate, target)
			}
		} else if !cppBuiltinTypes[name] {
			w.handleCapitalizedCall(name)
		}
	default:
		if target := w.resolveCall(name); target != "" {
			w.addOwnerEdge(facts.RelCalls, target)
			w.recordCallMetrics(target)
			if !w.currentMethods()[name] {
				w.noteMemberCall(name)
			}
		}
	}
}

// misreadCall is the callee of a call statement the parser read as a declaration: one
// with an argument that constructs a dependent type (`copy(a, typename T::tag());`)
// and no other that only a call can have.
func (w *astWalker) misreadCall(node *sitter.Node) *sitter.Node {
	if w.lang != langCpp || w.metrics == nil || node.NamedChildCount() != 1 {
		return nil
	}
	fdecl := node.NamedChild(0)
	if kindOf(w.kinds, fdecl) != "function_declarator" {
		return nil
	}
	params := fdecl.ChildByFieldName("parameters")
	for i := range params.NamedChildCount() {
		p := params.NamedChild(i)
		if kindOf(w.kinds, p.ChildByFieldName("type")) == "dependent_type" &&
			kindOf(w.kinds, p.ChildByFieldName("declarator")) == "abstract_function_declarator" {
			return fdecl.ChildByFieldName("declarator")
		}
	}
	return nil
}

// handleCapitalizedCall reads a bare capitalized C++ callee, Foo(x) or Foo<T>(x).
// Inside a class, a method of that class named Foo is found first, as C++ lookup
// does, unless Foo is the class itself (its injected name: a temporary). Otherwise
// the project pass decides: an instantiation when a type the caller can see is
// named Foo, a call when a function is, nothing when neither (a macro).
func (w *astWalker) handleCapitalizedCall(name string) {
	class, _, _ := strings.Cut(w.enclosingTypeReceiver(), "<") // Chain<C> is Chain
	if w.currentMethods()[name] && name != class {
		target := w.factName(name)
		w.addOwnerEdge(facts.RelCalls, target)
		w.recordCallMetrics(target)
		return
	}
	w.addOwnerEdge(relCapitalizedCallCandidate, name)
}

// collectExplicitReceiverTypes finds parameter and local declarations whose type
// is a simple project class/struct name. It intentionally ignores auto, builtins,
// template wrappers (a unique_ptr<T> receiver is not a T), nested lambdas and any
// variable declared with conflicting types in the same function. The second map
// holds the smart pointers and containers among them, "leaf|argument" by name
// (templateArgument), and is nil when there are none. The third holds the auto
// locals bound to a chain of members, the chain by name, and is nil when there are
// none.
func collectExplicitReceiverTypes(kinds *tsutil.KindTable, lang string, fdecl, body *sitter.Node, src []byte) (out, written, templates, chains map[string]string) {
	out, written = map[string]string{}, map[string]string{}
	addDeclaration := func(node *sitter.Node) {
		typeNode := node.ChildByFieldName("type")
		if lang == langCpp {
			if leaf, arg := templateArgument(kinds, typeNode, src); smartPointers[leaf] || elementContainers[leaf] {
				if templates == nil {
					templates = map[string]string{}
				}
				for i := uint(0); i < node.ChildCount(); i++ {
					if node.FieldNameForChild(uint32(i)) != "declarator" {
						continue
					}
					if name := declaratorLeafName(kinds, referencedDeclarator(kinds, node.Child(i)), src); name != "" {
						if prior, exists := templates[name]; exists && prior != leaf+"|"+arg {
							templates[name] = ""
						} else {
							templates[name] = leaf + "|" + arg
						}
					}
				}
				return
			}
		}
		if isAuto(kinds, typeNode, src) {
			// `auto e = makeEngine()`: what the call returns (factoryreturns.go).
			for i := uint(0); i < node.ChildCount(); i++ {
				d := node.Child(i)
				if node.FieldNameForChild(uint32(i)) != "declarator" || kindOf(kinds, d) != "init_declarator" {
					continue
				}
				name := declaratorLeafName(kinds, referencedDeclarator(kinds, d), src)
				typ := autoCallType(kinds, d.ChildByFieldName("value"), src, out)
				if name != "" && typ == "" && lang == langCpp {
					if chain := memberChain(kinds, d.ChildByFieldName("value"), src); chain != "" {
						if chains == nil {
							chains = map[string]string{}
						}
						if prior, exists := chains[name]; exists && prior != chain {
							chain = ""
						}
						chains[name] = chain
					}
				}
				if name == "" || typ == "" {
					continue
				}
				if prior, exists := out[name]; !exists {
					out[name] = typ
				} else if prior != typ {
					out[name] = ""
				}
			}
			return
		}
		typ := simpleTypeName(typeNode, src)
		if typ == "" || !isTypeName(typ) || (typeNode != nil && strings.Contains(nodeText(typeNode, src), "<")) {
			return
		}
		full := ""
		if lang == langCpp && kindOf(kinds, typeNode) == "qualified_identifier" {
			full = strings.Join(strings.Fields(nodeText(typeNode, src)), "")
		}
		for i := uint(0); i < node.ChildCount(); i++ {
			if node.FieldNameForChild(uint32(i)) != "declarator" {
				continue
			}
			name := declaratorLeafName(kinds, referencedDeclarator(kinds, node.Child(i)), src)
			if name == "" {
				continue
			}
			if prior, exists := out[name]; !exists {
				out[name] = typ
			} else if prior != typ {
				out[name] = ""
			}
			if prior, exists := written[name]; !exists {
				written[name] = full
			} else if prior != full {
				written[name] = ""
			}
		}
	}
	if params := fdecl.ChildByFieldName("parameters"); params != nil {
		for i := uint(0); i < params.ChildCount(); i++ {
			if p := params.Child(i); kindOf(kinds, p) == "parameter_declaration" {
				addDeclaration(p)
			}
		}
	}
	// The declarations are found with a tree-sitter QUERY rather than by walking the
	// body in Go. The walk visited every node in the function to find the few that
	// are declarations, and go-tree-sitter allocates a Go object for each one it
	// hands back — `Node.Child` and `TreeCursor.Node` both return `&Node{...}`, so
	// there is no traversal idiom that avoids it. Matching runs in C and only the
	// matches cross the boundary: on a 92 KB source file that is 845 allocations
	// instead of 32,150, and 3.2x faster.
	for _, decl := range queryDeclarations(lang, body) {
		if declaredInsideLambda(kinds, decl, body) {
			continue // a lambda has its own scope; the walk this replaced skipped them
		}
		addDeclaration(decl)
	}
	return out, written, templates, chains
}

// parameterNames returns the names a function declarator gives its parameters.
func parameterNames(kinds *tsutil.KindTable, fdecl *sitter.Node, src []byte) map[string]bool {
	out := map[string]bool{}
	params := fdecl.ChildByFieldName("parameters")
	if params == nil {
		return out
	}
	for i := uint(0); i < params.ChildCount(); i++ {
		p := params.Child(i)
		switch kindOf(kinds, p) {
		case "parameter_declaration", "optional_parameter_declaration", "variadic_parameter_declaration":
			if d := p.ChildByFieldName("declarator"); d != nil {
				if name := declaratorLeafName(kinds, referencedDeclarator(kinds, d), src); name != "" {
					out[name] = true
				}
			}
		}
	}
	return out
}

// referencedDeclarator steps through the wrappers around a local declaration's name:
// `T &name`, `T &name = init`, `T (&name)[3]`. It is the same descent members and
// out-of-line definitions use (findFunctionDeclarator, declaratorLeafName) — one rule,
// declaratorChild, rather than a second copy of the reference step that only locals knew
// about. That copy is why the reference-declarator gap looked like a member-only bug:
// locals had always handled the untagged operand, everything else did not.
func referencedDeclarator(kinds *tsutil.KindTable, node *sitter.Node) *sitter.Node {
	for {
		switch kindOf(kinds, node) {
		case "init_declarator", "reference_declarator":
			inner := declaratorChild(kinds, node)
			if inner == nil || inner == node {
				return node
			}
			node = inner
		default:
			return node
		}
	}
}

// declaredInsideLambda reports whether node sits under a lambda between it and
// stop. The query cannot express "not under a lambda", so the exclusion the walk
// made by refusing to descend is made here instead — over matches rather than over
// every node, which is why it stays cheap.
func declaredInsideLambda(kinds *tsutil.KindTable, node, stop *sitter.Node) bool {
	for p := node.Parent(); p != nil && p.Id() != stop.Id(); p = p.Parent() {
		// A function definition here is one that recovery nested in this body. Its
		// locals are its own, like a lambda's.
		if k := kindOf(kinds, p); k == "lambda_expression" || k == "function_definition" {
			return true
		}
	}
	return false
}

// cppStlLambda returns the lambda argument of an STL-iterator call
// (std::for_each(b, e, [&]{…})), or nil if the call is not an iterator with a lambda.
func (w *astWalker) cppStlLambda(call *sitter.Node) *sitter.Node {
	name, _, _ := calleeInfo(w.kinds, call.ChildByFieldName("function"), w.src)
	if name == "" || !cppStlIterators[name] {
		return nil
	}
	args := call.ChildByFieldName("arguments")
	if args == nil {
		return nil
	}
	for i := uint(0); i < args.ChildCount(); i++ {
		if c := args.Child(i); kindOf(w.kinds, c) == "lambda_expression" {
			return c
		}
	}
	return nil
}

// walkCppLambdaSubtree descends to an STL iterator's lambda and walks its BODY at +1
// (it runs per element), while walking everything else (other args) at the current
// depth. Kind-checked so an ancestor with the same byte span isn't mistaken for the
// lambda.
func (w *astWalker) walkCppLambdaSubtree(node, lambda *sitter.Node) {
	if node == nil {
		return
	}
	if kindOf(w.kinds, node) == "lambda_expression" && node.StartByte() == lambda.StartByte() && node.EndByte() == lambda.EndByte() {
		// The STL algorithm invokes this lambda per element and scales with the
		// container, so bump the scaling and repeat depths alongside loop_depth.
		w.loopDepth++
		w.scalingDepth++
		w.repeatDepth++
		for i := uint(0); i < node.ChildCount(); i++ {
			if c, ok := node.ChildAt(i); ok {
				w.walkForCalls(&c)
			}
		}
		w.loopDepth--
		w.scalingDepth--
		w.repeatDepth--
		return
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		if c := node.Child(i); cppByteContains(c, lambda) {
			w.walkCppLambdaSubtree(c, lambda)
		} else {
			w.walkForCalls(c)
		}
	}
}

// resolveCall maps a bare (unqualified) call name to a canonical symbol fact name:
// a same-type method, a suppressed builtin, or a same-scope free function.
func (w *astWalker) resolveCall(name string) string {
	if w.currentMethods()[name] {
		return w.factName(name)
	}
	if cppBuiltins[name] {
		return ""
	}
	return w.dir + "." + name
}

type calleeKind int

const (
	calleeNone calleeKind = iota
	calleePlain
	calleeQualified
	calleeField
)

// calleeInfo inspects a call_expression's callee node and returns the called leaf
// name, its kind, and (for qualified/field calls) the relevant root: the immediate
// scope for "A::B::f" or the receiver identifier ("this" for this->m()).
func calleeInfo(kinds *tsutil.KindTable, callee *sitter.Node, src []byte) (name string, kind calleeKind, root string) {
	if callee == nil {
		return "", calleeNone, ""
	}
	switch kindOf(kinds, callee) {
	case "identifier":
		return nodeText(callee, src), calleePlain, ""
	case "qualified_identifier":
		scopes, leaf := splitQualified(kinds, callee, src)
		if leaf == "" || len(scopes) == 0 {
			return "", calleeNone, ""
		}
		return leaf, calleeQualified, scopes[len(scopes)-1]
	case "field_expression":
		field := callee.ChildByFieldName("field")
		arg := callee.ChildByFieldName("argument")
		if field == nil {
			return "", calleeNone, ""
		}
		r := ""
		if arg != nil && kindOf(kinds, arg) == "this" {
			r = "this"
		} else if arg != nil {
			r = nodeText(arg, src)
		}
		return identifierLeaf(kinds, field, src), calleeField, r
	case "template_function":
		// foo<T>(...) — the name is under the "name" field.
		if n := callee.ChildByFieldName("name"); n != nil {
			return identifierLeaf(kinds, n, src), calleePlain, ""
		}
	}
	return "", calleeNone, ""
}

// --- node helpers ---

// findFunctionDeclarator descends through pointer/reference/array/parenthesized
// declarator wrappers to the function_declarator, or returns nil.
func findFunctionDeclarator(kinds *tsutil.KindTable, node *sitter.Node) *sitter.Node {
	for node != nil {
		switch kindOf(kinds, node) {
		case "function_declarator":
			return node
		case "pointer_declarator", "reference_declarator", "array_declarator",
			"init_declarator", "parenthesized_declarator":
			node = declaratorChild(kinds, node)
			if node == nil {
				return nil
			}
		default:
			return nil
		}
	}
	return nil
}

// propBehindMacro marks a function misreadScope found the name of. What uses a
// function declared behind a macro is often no call (a binding, a pointer table), so
// the orphan detector counts it as a weak lead.
const propBehindMacro = "behind_macro"

// misreadScope tells a return type from a scope. A macro before a declaration's type
// (`LIB_API Result solve(int);`) can be read as the type, and the type and the name
// as one qualified name whose `::` the parser had to supply, as can a macro between
// the two (`Result LIB_CALL solve(int);`). It returns the type or the macro and
// what follows it, nil for a name that is qualified as written. A name in
// capitals is itself a macro, written after the function's name
// (`int solve ARGS((int));`).
func misreadScope(kinds *tsutil.KindTable, node *sitter.Node, src []byte) (typ, named *sitter.Node) {
	for node != nil && kindOf(kinds, node) == "qualified_identifier" && node.HasError() {
		name := node.ChildByFieldName("name")
		for i := range node.ChildCount() {
			if c := node.Child(i); c.IsMissing() && kindOf(kinds, c) == "::" {
				if name == nil || isAllCapsConst(nodeText(name, src)) {
					return nil, nil
				}
				if typ, named := misreadScope(kinds, name, src); named != nil {
					return typ, named // two macros: the first was read as a type too
				}
				return node.ChildByFieldName("scope"), name
			}
		}
		node = name
	}
	return nil, nil
}

// declaratorChild returns the declarator that a wrapper node wraps.
//
// The wrapper kinds do not agree about tagging it. A pointer_declarator's inner node
// carries field "declarator"; a reference_declarator's carries no field at all — the
// grammar puts the `&` and the wrapped node in as bare children. A descent written
// against the field alone therefore follows `float* fn()` happily and stops dead at
// `float& fn()`, and the symbol vanishes with no symptom: no declaration, no
// definition, no callers, and an override that never reaches the props orphans reads.
// So: trust the field when it is there, otherwise take the first child that is itself
// a declarator, then the first named child.
func declaratorChild(kinds *tsutil.KindTable, node *sitter.Node) *sitter.Node {
	if node == nil {
		return nil
	}
	if d := node.ChildByFieldName("declarator"); d != nil {
		return d
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		if c := node.Child(i); strings.HasSuffix(kindOf(kinds, c), "_declarator") {
			return c
		}
	}
	return firstNamedChild(node)
}

// declaratorLeafName descends a declarator subtree to its leaf name (identifier,
// field_identifier, qualified_identifier text, operator_name or destructor_name).
func declaratorLeafName(kinds *tsutil.KindTable, node *sitter.Node, src []byte) string {
	for node != nil {
		switch kindOf(kinds, node) {
		case "identifier", "field_identifier", "type_identifier":
			return nodeText(node, src)
		case "operator_name", "destructor_name":
			return strings.Join(strings.Fields(nodeText(node, src)), " ")
		case "qualified_identifier":
			if _, named := misreadScope(kinds, node, src); named != nil {
				node = named
				continue
			}
			scopes, leaf := splitQualified(kinds, node, src)
			if leaf == "" {
				return ""
			}
			return strings.Join(append(scopes, leaf), "::")
		case "function_declarator", "pointer_declarator", "reference_declarator",
			"array_declarator", "init_declarator", "parenthesized_declarator",
			"pointer_type_declarator", "reference_type_declarator":
			// A function-pointer declarator nests the name in an unnamed-field
			// child, e.g. "(*g_cb)(void)" → parenthesized_declarator → pointer_
			// declarator → identifier, which is why the descent cannot rely on the
			// field alone. See declaratorChild.
			node = declaratorChild(kinds, node)
		default:
			node = firstNamedChild(node)
		}
	}
	return ""
}

// identifierLeaf returns the simple identifier text of a (possibly qualified or
// templated) name node.
func identifierLeaf(kinds *tsutil.KindTable, node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	switch kindOf(kinds, node) {
	case "identifier", "field_identifier", "type_identifier":
		return nodeText(node, src)
	case "qualified_identifier":
		_, leaf := splitQualified(kinds, node, src)
		return leaf
	case "template_method", "template_function", "template_type":
		if n := node.ChildByFieldName("name"); n != nil {
			return identifierLeaf(kinds, n, src)
		}
	}
	if id := findFirstIdentifier(kinds, node, src); id != nil {
		return nodeText(id, src)
	}
	return ""
}

// splitQualified descends the "name" chain of a qualified_identifier, returning
// the ordered scope components and the final leaf name. For "A::B::method" it
// returns (["A","B"], "method").
func splitQualified(kinds *tsutil.KindTable, node *sitter.Node, src []byte) (scopes []string, leaf string) {
	cur := node
	for cur != nil && kindOf(kinds, cur) == "qualified_identifier" {
		if s := cur.ChildByFieldName("scope"); s != nil {
			scopes = append(scopes, nodeText(s, src))
		}
		cur = cur.ChildByFieldName("name")
	}
	if cur == nil {
		return scopes, ""
	}
	switch kindOf(kinds, cur) {
	case "operator_name", "destructor_name":
		return scopes, strings.Join(strings.Fields(nodeText(cur, src)), " ")
	case "template_type", "template_function", "template_method":
		if n := cur.ChildByFieldName("name"); n != nil {
			return scopes, nodeText(n, src)
		}
	}
	return scopes, nodeText(cur, src)
}

// baseClassNames returns the base-class names from a class/struct's
// base_class_clause (access specifiers and virtual keywords are anonymous tokens
// and are skipped; template arguments are stripped). A qualified base keeps the scope
// it is written with, for qualifyBases.
func baseClassNames(kinds *tsutil.KindTable, node *sitter.Node, src []byte) []string {
	bc := findChildByKind(kinds, node, "base_class_clause")
	if bc == nil {
		return nil
	}
	var names []string
	for i := uint(0); i < bc.ChildCount(); i++ {
		c := bc.Child(i)
		switch kindOf(kinds, c) {
		case "qualified_identifier":
			if name := writtenBase(c, src); name != "" {
				names = append(names, name)
			}
		case "type_identifier", "template_type", "qualified_type":
			if name := simpleTypeName(c, src); name != "" {
				names = append(names, name)
			}
		}
	}
	return names
}

// collectMethodNames returns the set of method names declared directly in a class
// body (from both inline definitions and prototypes), used to resolve same-type
// bare/this calls.
func collectMethodNames(kinds *tsutil.KindTable, body *sitter.Node, src []byte) map[string]bool {
	methods := make(map[string]bool)
	if body == nil {
		return methods
	}
	for i := uint(0); i < body.ChildCount(); i++ {
		c := body.Child(i)
		var fdecl *sitter.Node
		switch kindOf(kinds, c) {
		case "function_definition", "field_declaration":
			fdecl = findFunctionDeclarator(kinds, c.ChildByFieldName("declarator"))
		}
		if fdecl == nil {
			continue
		}
		if leaf := declaratorLeafName(kinds, fdecl.ChildByFieldName("declarator"), src); leaf != "" {
			methods[leaf] = true
		}
	}
	return methods
}

// isScopedEnum reports whether an enum_specifier is "enum class" / "enum struct".
func isScopedEnum(node *sitter.Node, src []byte) bool {
	for i := uint(0); i < node.ChildCount(); i++ {
		c := node.Child(i)
		if c.IsNamed() {
			continue
		}
		switch nodeText(c, src) {
		case "class", "struct":
			return true
		}
	}
	return false
}

// declTypePrefix returns the type-field text of a declaration/field_declaration
// (used to detect const data members).
func declTypePrefix(node *sitter.Node, src []byte) string {
	if t := node.ChildByFieldName("type"); t != nil {
		// Include any leading type_qualifier siblings (const).
		return string(src[node.StartByte():t.EndByte()])
	}
	return ""
}

// simpleTypeName extracts the simple (rightmost, generics-stripped) type name from
// a type node.
func simpleTypeName(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	s := nodeText(node, src)
	// Strip template arguments.
	if idx := strings.IndexByte(s, '<'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(s)
	// Keep the rightmost "::" component.
	if idx := strings.LastIndex(s, "::"); idx >= 0 {
		s = s[idx+2:]
	}
	return strings.TrimSpace(s)
}

func findChildByKind(kinds *tsutil.KindTable, node *sitter.Node, kind string) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		if c := node.Child(i); kindOf(kinds, c) == kind {
			return c
		}
	}
	return nil
}

func firstNamedChild(node *sitter.Node) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		if c := node.Child(i); c.IsNamed() {
			return c
		}
	}
	return nil
}

func findFirstIdentifier(kinds *tsutil.KindTable, node *sitter.Node, src []byte) *sitter.Node {
	if node == nil {
		return nil
	}
	switch kindOf(kinds, node) {
	case "identifier", "field_identifier", "type_identifier":
		return node
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		c := node.Child(i)
		if !c.IsNamed() {
			continue
		}
		if found := findFirstIdentifier(kinds, c, src); found != nil {
			return found
		}
	}
	return nil
}

func nodeText(node *sitter.Node, src []byte) string { return tsutil.Text(node, src) }

func isCapitalized(s string) bool {
	if s == "" {
		return false
	}
	return unicode.IsUpper([]rune(s)[0])
}

// isTypeName reports whether s looks like a constructor/type name (capitalized
// identifier), filtering out junk before it becomes an instantiation edge.
func isTypeName(s string) bool {
	if !isCapitalized(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

// systemNamespaces are scope roots whose qualified calls are external and should
// not become RelCalls edges.
var systemNamespaces = map[string]bool{
	"std": true, "__gnu_cxx": true, "detail": true,
}

// cppBuiltins are global/standard-library functions that appear as bare calls.
// Resolving them would create dangling phantom edges, so they are suppressed.
var cppBuiltins = map[string]bool{
	"printf": true, "fprintf": true, "sprintf": true, "snprintf": true, "scanf": true,
	"malloc": true, "calloc": true, "realloc": true, "free": true,
	"memcpy": true, "memmove": true, "memset": true, "memcmp": true,
	"strlen": true, "strcmp": true, "strncmp": true, "strcpy": true, "strncpy": true,
	"strcat": true, "strstr": true, "strchr": true, "atoi": true, "atof": true,
	"abs": true, "fabs": true, "min": true, "max": true, "sqrt": true, "pow": true,
	"sin": true, "cos": true, "tan": true, "exp": true, "log": true, "floor": true, "ceil": true,
	"assert": true, "exit": true, "abort": true, "move": true, "forward": true,
	"sizeof": true, "static_cast": true, "dynamic_cast": true, "reinterpret_cast": true,
	"const_cast": true, "make_pair": true, "make_shared": true, "make_unique": true,
}

// cppBuiltinTypes are capitalized names that look like constructors but are
// builtins/macros, so they should not become RelInstantiates edges.
var cppBuiltinTypes = map[string]bool{
	"T": true, "U": true, "K": true, "V": true,
}

// setDoc sets the doc prop of the declaration node on the fact just appended for it.
func (w *astWalker) setDoc(node *sitter.Node) {
	if doc := cppDoc(w.kinds, node, w.src); doc != "" {
		facts.SetDoc(&w.out[len(w.out)-1], doc)
	}
}

// countIncludeDirectives counts the lines that open with `#include`, allowing
// blanks around the `#`. A directive inside a comment or string counts too, which
// only makes the caller look closer.
func countIncludeDirectives(src []byte) int {
	n := 0
	for len(src) > 0 {
		line := src
		if i := bytes.IndexByte(src, '\n'); i >= 0 {
			line, src = src[:i], src[i+1:]
		} else {
			src = nil
		}
		line = bytes.TrimLeft(line, " \t")
		if len(line) == 0 || line[0] != '#' {
			continue
		}
		if bytes.HasPrefix(bytes.TrimLeft(line[1:], " \t"), []byte("include")) {
			n++
		}
	}
	return n
}

// walkDroppedBranches credits the calls of the branches rewriteUnbalancedGroups
// blanked inside body to the function being walked: the rewrite keeps one
// configuration so the grammar reads the block, but each branch is code some
// configuration compiles. A branch is read on its own, its blocks closed and at
// its own lines, as the body of a function nothing else sees.
func (w *astWalker) walkDroppedBranches(body *sitter.Node) {
	if len(w.dropped) == 0 {
		return
	}
	w.declaresTypeInFile("") // the file's types, read from the real tree first
	for i, r := range w.dropped {
		if r[0] < body.StartByte() || r[1] > body.EndByte() || r[1] <= r[0] {
			continue
		}
		w.dropped[i] = [2]uint{} // read once, by the innermost function walked first
		text := w.unrewritten[r[0]:r[1]]
		depth, low := 0, 0
		for _, l := range scanCondLines(text) {
			if l.directive != "" || l.cont {
				continue
			}
			low = min(low, depth+l.dip)
			depth += l.opens - l.closes
		}
		var frag bytes.Buffer
		frag.WriteString("void enola_branch(void) {")
		frag.WriteString(strings.Repeat("{", -low))
		frag.WriteString(strings.Repeat("\n", bytes.Count(w.unrewritten[:r[0]], []byte("\n"))))
		frag.WriteString(strings.Repeat(" ", int(r[0])-(bytes.LastIndexByte(w.unrewritten[:r[0]], '\n')+1)))
		frag.Write(text)
		frag.WriteString("\n;")
		frag.WriteString(strings.Repeat("}", depth-low+1))
		frag.WriteString("\n")
		src := frag.Bytes()
		tree := w.parser.Parse(src, nil)
		if tree == nil {
			continue
		}
		fn := tree.RootNode().NamedChild(0)
		if fn != nil && kindOf(w.kinds, fn) == "function_definition" {
			w.valueLocal("") // the body's locals, read from the real tree first
			savedSrc, savedMetrics := w.src, w.metrics
			w.src, w.metrics = src, nil
			w.walkForCalls(fn.ChildByFieldName("body"))
			w.src, w.metrics = savedSrc, savedMetrics
		}
		tree.Close()
	}
}
