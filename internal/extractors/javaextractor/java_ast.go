package javaextractor

import (
	"maps"
	"strings"
	"unicode"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/extractors/retrofit"
	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	java "github.com/tree-sitter/tree-sitter-java/bindings/go"
)

// extractFileAST parses a single Java file with tree-sitter and emits architectural
// facts: declaration symbols (classes, interfaces, enums, records, methods, fields),
// import dependencies, and call-graph relations (RelImplements, RelInstantiates,
// RelInjects, RelCalls).
//
// Relation targets for type references (implements/instantiates/injects) are emitted
// as fully-qualified names — resolved through the file's import map, or assumed to be
// same-package when no import matches. java.go's canonicalizeTargets rewrites those
// FQNs to canonical "<dir>.<Type>" fact names once every file has been indexed.
func extractFileAST(src []byte, relFile string) []facts.Fact {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(java.Language())); err != nil {
		return nil
	}
	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil
	}
	defer tree.Close()

	w := &astWalker{
		src:        src,
		relFile:    relFile,
		dir:        factpath.Dir(relFile),
		importMap:  make(map[string]string),
		fileRefIdx: noOwner,
	}
	// A Retrofit interface's methods are outbound HTTP calls; a test declares fake
	// endpoints to exercise a client, not calls the app makes.
	if retrofit.JavaUsesRetrofit(src) && !jvmsrc.IsTestSource(relFile) && !facts.IsTestPath(relFile) {
		w.retrofitConsts = retrofit.JavaStringConsts(src)
	}
	root := tree.RootNode()
	w.pkg = w.findPackage(root)
	w.fileTypes = make(map[string]bool)
	w.noteFileTypes(root, "")
	w.walkProgram(root)
	w.dropOwnStaticImports()
	w.addSQLTables(root)
	w.addKafkaTopics(root)
	return w.out
}

type astWalker struct {
	src     []byte
	relFile string
	dir     string
	pkg     string // dotted package name, e.g. "com.example.auth" ("" if none)

	// retrofitConsts is non-nil when the file can declare Retrofit endpoints: the
	// String constants their annotations may name.
	retrofitConsts map[string]string

	out []facts.Fact

	// importMap maps an imported simple type name to its fully-qualified name
	// (e.g. "Store" -> "com.example.data.Store"). Used to resolve bare type
	// references in supertypes, constructor calls, and injected parameters.
	importMap map[string]string
	// wildcards are the packages (or types) the file imports on demand, in source
	// order: `import com.example.rest.*;` adds "com.example.rest". Annotation names
	// fall back to them (annotationrefs.go).
	wildcards []string
	// fileRefIdx is the index in out of the file's reference fact, which carries
	// the types its static imports name (staticimports.go), or noOwner.
	fileRefIdx int

	// typeStack holds the simple names of the enclosing type declarations, so a
	// method declared in class Foo is named "<dir>.Foo.method". methodStack is
	// parallel and holds the method-name set of each enclosing type, used to
	// resolve same-class bare calls.
	typeStack []string
	// fileTypes and typeNames resolve a type's simple name (nestedtypes.go).
	fileTypes map[string]bool
	typeNames map[string]string
	// superStack is parallel to typeStack: the supertypes each enclosing type
	// declares, as written and without type arguments. Their member types are in
	// scope by simple name.
	superStack  [][]string
	methodStack []map[string]bool

	// ownerStack[len-1] is the index in out of the symbol fact currently being
	// built; call-graph edges discovered while walking its body attach to it. An
	// index rather than a pointer, because walking a body appends to out, and a
	// pointer taken before an append that grows out names a copy nobody reads.
	ownerStack []int

	// routeStack is parallel to typeStack: each entry carries the Spring route
	// context (whether the enclosing type is a @Controller/@RestController and its
	// class-level base path) so method handlers can emit route facts.
	routeStack []routeScope

	// Per-method complexity state, set up by handleMethod around walkForCalls and
	// saved/restored across the re-entrant nested-type walk. metrics is nil outside
	// a method body walk. loopDepth is the current loop nesting depth;
	// selfName/selfShort are the enclosing method's full and short names (for
	// direct-recursion detection).
	metrics   *javaBodyMetrics
	loopDepth int
	// scalingDepth is the current nesting counting only input-scaling (unbounded) loops
	// — the Big-O exponent. repeatDepth counts enclosing loops that run a non-constant
	// number of times; it differs from scalingDepth only for while(true)/for(;;), which
	// add no factor of n but whose body still runs many times, so a query inside stays
	// an N+1 candidate.
	scalingDepth int
	repeatDepth  int
	// loopScopes are the enclosing loops' variables, for the rule in hierarchy.go.
	loopScopes []javaLoopScope
	// fieldTypes are the declared types of the enclosing classes' fields, innermost
	// last, and localTypes those of the current method's parameters and locals
	// (nil outside a method). See receivers.go.
	fieldTypes []map[string]string
	localTypes map[string]string
	// localUndo restores localTypes at the end of a scope (locals.go).
	localUndo []localBinding
	lastTypes map[string]string
	// fieldNames are the enclosing classes' field and enum constant names,
	// innermost last; scopeNode is the method whose locals are in scope, and
	// scopeVars their names, read on first use; typeParams the type parameters in
	// scope. A name any of them declares is not a type (typerefs.go).
	fieldNames []map[string]bool
	scopeNode  *sitter.Node
	scopeVars  map[string]bool
	typeParams []string
	// written is the node of a member access a plain assignment is about to write;
	// bodyTypes the anonymous class and enum constant bodies being walked, innermost
	// last; staticMembers the type each single static import takes a member from, and
	// staticHolders the types imported from on demand (fieldreads.go).
	written       uintptr
	bodyTypes     []typeBody
	staticMembers map[string]string
	staticHolders []string
	selfName      string
	selfShort     string
	// selfParams is the enclosing method's declared parameter count. A resolved
	// self-call is only genuine recursion when its argument count matches — otherwise
	// it is a call to a same-named overload, not recursion.
	selfParams int
}

// javaBodyMetrics accumulates per-method complexity signals during the single
// walkForCalls body traversal — mirrors the other extractors.
type javaBodyMetrics struct {
	// typedCalls are the calls made on a receiver of declared type (receivers.go).
	typedCalls         []typedCall
	loopDepth          int             // max loop nesting depth
	loopCount          int             // number of loop constructs (syntactic + stream lambdas)
	decisions          int             // decision points (cyclomatic = 1 + decisions)
	callsInLoop        []string        // distinct call targets invoked at loop depth >= 1
	inLoopSeen         map[string]bool // dedup set for callsInLoop
	scalingLoopDepth   int             // max nesting counting only unbounded (input-scaling) loops
	callsInScalingLoop []string        // distinct targets invoked inside a repeating loop (N+1 candidates)
	inScalingSeen      map[string]bool // dedup set for callsInScalingLoop
	scalingCallDepth   map[string]int  // deepest scaling nesting each of those is called at (calldepth.go)
	recursive          bool            // body directly calls the enclosing method
	sawSuperSelf       bool            // body calls super.<enclosingName>() (override delegation)
}

// javaIterators are Stream/Collection methods whose lambda argument runs once per
// element — i.e. a loop. A lambda passed to a method NOT in this set (Runnable,
// Comparator, a listener, a Supplier) is deferred and not treated as a loop.
//
// Map.computeIfAbsent is not in it. Its lambda runs at most once, for the one key
// it was given, and counting it turned every "group these into a map" loop into a
// nest one level deeper than it is.
var javaIterators = map[string]bool{
	"forEach": true, "forEachOrdered": true, "map": true, "mapToInt": true,
	"mapToLong": true, "mapToDouble": true, "mapToObj": true, "flatMap": true,
	"filter": true, "reduce": true, "collect": true, "anyMatch": true,
	"allMatch": true, "noneMatch": true, "peek": true, "sorted": true,
	"removeIf": true, "replaceAll": true, "takeWhile": true,
	"dropWhile": true,
}

// javaCheapMethods are obviously-cheap methods that are not I/O. Calls to these on
// an unknown receiver inside a loop are not recorded in calls_in_loop, keeping it
// focused (the analyzer's keyword gate is the real precision filter).
var javaCheapMethods = map[string]bool{
	"toString": true, "equals": true, "hashCode": true, "get": true, "set": true,
	"add": true, "remove": true, "put": true, "contains": true, "size": true,
	"isEmpty": true, "length": true, "name": true, "value": true, "builder": true,
	"build": true, "stream": true, "iterator": true, "getClass": true, "valueOf": true,
	"format": true, "append": true, "charAt": true, "substring": true, "trim": true,
	"forEach": true, "map": true, "filter": true, "collect": true, "of": true,
}

// recordCallMetrics notes a resolved call target against the current method's
// complexity metrics: flags direct recursion and records calls made inside loops.
// argCount is the invocation's argument count; recursion is flagged only when it
// matches the enclosing method's parameter count, so a call to a same-named overload
// is not mistaken for self-recursion.
func (w *astWalker) recordCallMetrics(target string, argCount int) {
	if w.metrics == nil || target == "" {
		return
	}
	if (target == w.selfName || target == w.selfShort) && argCount == w.selfParams {
		w.metrics.recursive = true
	}
	w.recordInLoop(target)
}

// javaArgCount returns the number of arguments of a method_invocation node.
func javaArgCount(node *sitter.Node) int {
	args := node.ChildByFieldName("arguments")
	if args == nil {
		return 0
	}
	n := 0
	for i := uint(0); i < uint(args.ChildCount()); i++ {
		if args.Child(i).IsNamed() {
			n++
		}
	}
	return n
}

// javaParamCount returns the declared parameter count of a method declaration node.
func javaParamCount(node *sitter.Node) int {
	params := node.ChildByFieldName("parameters")
	if params == nil {
		params = findChildByKind(node, "formal_parameters")
	}
	if params == nil {
		return 0
	}
	n := 0
	for i := uint(0); i < uint(params.ChildCount()); i++ {
		switch kindOf(params.Child(i)) {
		case "formal_parameter", "spread_parameter":
			n++
		}
	}
	return n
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
	// candidate. Only a genuinely constant loop (a literal-bounded for, a for-each over
	// a collection literal) excludes its calls; while(true)/for(;;) repeats, so its
	// calls stay candidates even though its depth is discounted from the Big-O exponent.
	// A call made once per round of a paging loop is the batched call.
	if n := len(w.loopScopes); n > 0 && w.loopScopes[n-1].batch {
		return
	}
	if w.repeatDepth > 0 {
		if w.metrics.inScalingSeen == nil {
			w.metrics.inScalingSeen = make(map[string]bool)
		}
		w.metrics.scalingCallDepth = noteCallDepth(w.metrics.scalingCallDepth, target, w.scalingDepth)
		if !w.metrics.inScalingSeen[target] {
			w.metrics.inScalingSeen[target] = true
			w.metrics.callsInScalingLoop = append(w.metrics.callsInScalingLoop, target)
		}
	}
}

// javaLoopClass classifies a loop by two independent properties: whether it adds a
// factor of n to Big-O (scales) and whether its body runs a non-constant number of
// times (repeats). A constant-count loop — `for (int i = 0; i < 3; i++)`, a for-each
// over a collection literal or ALL_CAPS constant — does neither. An infinite
// `while (true)` / `for (;;)` does not scale but still repeats, so a query inside it
// stays an N+1 candidate. Collapsing constant and infinite into one "bounded" flag
// deletes true positives — see cache.go v99.
type javaLoopClass int

const (
	javaLoopScaling javaLoopClass = iota
	javaLoopConstant
	javaLoopInfinite
)

// scales reports whether the loop contributes a factor of n to Big-O.
func (c javaLoopClass) scales() bool { return c == javaLoopScaling }

// repeats reports whether the loop body runs a non-constant number of times, so a call
// inside it is an N+1 candidate.
func (c javaLoopClass) repeats() bool { return c != javaLoopConstant }

// javaSyntacticLoopClass classifies a for / enhanced-for / while / do-while statement.
func javaSyntacticLoopClass(node *sitter.Node, src []byte) javaLoopClass {
	switch kindOf(node) {
	case "for_statement":
		// Three-clause C-style for. No condition (`for (;;)`) is infinite; a condition
		// comparing against an integer literal (`i < 3`, `i <= 10`) runs a fixed number
		// of times → constant; anything data-derived (`i < n`, `i < xs.size()`) scales.
		cond := node.ChildByFieldName("condition")
		if cond == nil {
			return javaLoopInfinite
		}
		// Both ends have to be constant: `for (int i = n - 1; i >= 0; i--)` compares
		// against a literal and still walks all n. The condition alone was once
		// enough, which read every descending loop as constant.
		if javaConstantForCondition(cond, src) && javaForStartsAtConstant(node, src) {
			return javaLoopConstant
		}
	case "enhanced_for_statement":
		// for (T x : <iterable>) — constant iff the iterable is a collection/array
		// literal or an ALL_CAPS constant.
		if javaConstantIterable(node.ChildByFieldName("value"), src) {
			return javaLoopConstant
		}
	case "while_statement", "do_statement":
		if javaIsTrueCondition(node.ChildByFieldName("condition"), src) {
			return javaLoopInfinite
		}
	}
	return javaLoopScaling
}

// javaConstantForCondition reports whether a three-clause for's condition compares the
// loop variable against an integer literal (`i < 3`), so the loop runs a statically
// fixed number of times. A data-derived bound (`i < n`, `i < xs.size()`) or a compound
// condition (`i < 3 && ok`) is conservatively treated as scaling — so no genuine O(n)
// finding is ever deleted, only a clearly-constant one discounted.
func javaConstantForCondition(cond *sitter.Node, src []byte) bool {
	if cond == nil || kindOf(cond) != "binary_expression" {
		return false
	}
	hasCmp, hasConst := false, false
	for i := uint(0); i < uint(cond.ChildCount()); i++ {
		switch c := cond.Child(i); kindOf(c) {
		case "<", "<=", ">", ">=", "!=":
			hasCmp = true
		case "decimal_integer_literal", "hex_integer_literal", "octal_integer_literal", "binary_integer_literal":
			hasConst = true
		case "identifier":
			// `i < MAX_ATTEMPTS`: a static final by its name.
			hasConst = hasConst || javaIsScreamingConst(nodeText(c, src))
		case "field_access":
			// `i < Limits.MAX_ATTEMPTS`
			if f := c.ChildByFieldName("field"); f != nil {
				hasConst = hasConst || javaIsScreamingConst(nodeText(f, src))
			}
		}
	}
	return hasCmp && hasConst
}

// javaForStartsAtConstant reports whether a three-clause for initialises its
// counter to an integer literal or a named constant. A loop with no initialiser,
// or one starting from anything computed, does not qualify.
func javaForStartsAtConstant(node *sitter.Node, src []byte) bool {
	init := node.ChildByFieldName("init")
	if init == nil {
		return false
	}
	var value *sitter.Node
	switch kindOf(init) {
	case "local_variable_declaration":
		for i := uint(0); i < uint(init.NamedChildCount()); i++ {
			if d := init.NamedChild(i); kindOf(d) == "variable_declarator" {
				if value != nil {
					return false // two counters: not the simple form
				}
				value = d.ChildByFieldName("value")
			}
		}
	case "assignment_expression":
		value = init.ChildByFieldName("right")
	}
	if value == nil {
		return false
	}
	switch kindOf(value) {
	case "decimal_integer_literal", "hex_integer_literal", "octal_integer_literal", "binary_integer_literal":
		return true
	case "identifier":
		return javaIsScreamingConst(nodeText(value, src))
	case "field_access":
		if f := value.ChildByFieldName("field"); f != nil {
			return javaIsScreamingConst(nodeText(f, src))
		}
	}
	return false
}

// javaConstantIterable reports whether a for-each iterates a compile-time-fixed number
// of times: a collection-literal factory (`List.of(...)`, `Set.of(...)`, `Map.of(...)`,
// `Arrays.asList(...)`), an array literal (`new int[]{...}`), or an ALL_CAPS data
// constant (`STOP_CHARS`, `Screen.STOP_CHARS`). A variable receiver scales. Mirrors
// kotlinConstantIterable / pyIterableBounded.
func javaConstantIterable(value *sitter.Node, src []byte) bool {
	if value == nil {
		return false
	}
	switch kindOf(value) {
	case "array_creation_expression":
		return value.ChildByFieldName("value") != nil // has an array_initializer
	case "array_initializer":
		return true
	case "identifier":
		return javaIsScreamingConst(nodeText(value, src))
	case "field_access":
		if f := value.ChildByFieldName("field"); f != nil {
			return javaIsScreamingConst(nodeText(f, src))
		}
	case "method_invocation":
		name := ""
		if nn := value.ChildByFieldName("name"); nn != nil {
			name = nodeText(nn, src)
		}
		obj := ""
		if on := value.ChildByFieldName("object"); on != nil {
			obj = nodeText(on, src)
		}
		switch name {
		case "of":
			return obj == "List" || obj == "Set" || obj == "Map"
		case "asList":
			return obj == "Arrays"
		case "values":
			// `Scope.values()`: the constants of an enum. The receiver has to be a
			// type name and the call argument-less; `map.values()` is neither.
			args := value.ChildByFieldName("arguments")
			return javaTypeName(obj) && (args == nil || args.NamedChildCount() == 0)
		}
	}
	return false
}

// javaTypeName reports whether s is an UpperCamelCase simple name: an initial
// capital, no dots, and at least one lower-case letter (which a constant has not).
func javaTypeName(s string) bool {
	if s == "" || s[0] < 'A' || s[0] > 'Z' || strings.Contains(s, ".") {
		return false
	}
	return strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz")
}

// javaIsScreamingConst reports whether an identifier is SCREAMING_SNAKE_CASE — a
// conventional Java compile-time constant, whose iteration count is input-independent.
func javaIsScreamingConst(s string) bool {
	if s == "" {
		return false
	}
	hasLetter := false
	for _, r := range s {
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

// javaIsTrueCondition reports whether a loop condition is the literal `true`
// (`while (true)`, `do … while (true)`). A named constant that merely holds true
// (`while (RUNNING)`) is deliberately not matched — its trip count is not statically
// evident.
func javaIsTrueCondition(cond *sitter.Node, src []byte) bool {
	if cond == nil {
		return false
	}
	t := strings.TrimSpace(nodeText(cond, src))
	t = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(t, "("), ")"))
	return t == "true"
}

// javaStreamReceiverBounded reports whether a stream-iterator call's receiver is a
// constant iterable (`List.of(a, b).forEach(...)`), so the callback runs a fixed count.
func javaStreamReceiverBounded(call *sitter.Node, src []byte) bool {
	return javaConstantIterable(call.ChildByFieldName("object"), src)
}

func javaBooleanOp(node *sitter.Node) bool {
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		switch kindOf(node.Child(i)) {
		case "&&", "||":
			return true
		}
	}
	return false
}

func javaByteContains(outer, inner *sitter.Node) bool {
	return inner.StartByte() >= outer.StartByte() && inner.EndByte() <= outer.EndByte()
}

// javaStreamLambda returns the lambda argument of a stream-iterator call
// (items.forEach(x -> …)), or nil if the call is not an iterator with a lambda.
func javaStreamLambda(call *sitter.Node, src []byte) *sitter.Node {
	nameNode := call.ChildByFieldName("name")
	if nameNode == nil || !javaIterators[nodeText(nameNode, src)] {
		return nil
	}
	args := call.ChildByFieldName("arguments")
	if args == nil {
		return nil
	}
	for i := uint(0); i < uint(args.ChildCount()); i++ {
		if c := args.Child(i); kindOf(c) == "lambda_expression" {
			return c
		}
	}
	return nil
}

// walkJavaLambdaSubtree descends to a stream iterator's lambda and walks its BODY
// at +1 (it runs per element), while walking everything else (receiver, other args)
// at the current depth. Kind-checked so an ancestor with the same byte span isn't
// mistaken for the lambda.
// class says what the callback's loop is: constant over a collection literal
// (neither scales nor repeats), repeating without scaling over what an enclosing
// loop's element holds, or scaling.
func (w *astWalker) walkJavaLambdaSubtree(node, lambda *sitter.Node, class javaLoopClass) {
	if node == nil {
		return
	}
	w.noteFieldReads(node, kindOf(node), w.currentOwner())
	if kindOf(node) == "lambda_expression" && node.StartByte() == lambda.StartByte() && node.EndByte() == lambda.EndByte() {
		defer w.restoreLocals(len(w.localUndo))
		w.noteDeclaration(node, "lambda_expression")
		// The callback is a loop of its own: a call in it is made per element, not
		// once per round of whatever statement loop encloses it.
		scope := javaLoopScope{amortizes: class.repeats()}
		if p := node.ChildByFieldName("parameters"); p != nil && kindOf(p) == "identifier" {
			scope.add(nodeText(p, w.src))
		}
		w.loopScopes = append(w.loopScopes, scope)
		w.loopDepth++
		if class.scales() {
			w.scalingDepth++
		}
		if class.repeats() {
			w.repeatDepth++
		}
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.walkForCalls(node.Child(i))
		}
		w.loopDepth--
		if class.scales() {
			w.scalingDepth--
		}
		if class.repeats() {
			w.repeatDepth--
		}
		w.loopScopes = w.loopScopes[:len(w.loopScopes)-1]
		return
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); javaByteContains(c, lambda) {
			w.walkJavaLambdaSubtree(c, lambda, class)
		} else {
			w.walkForCalls(c)
		}
	}
}

// walkJavaLambdaOnce descends to the lambda of a reactive operator on a chain of one
// value and walks its body at the current depth: it runs as often as the chain does,
// not once per element, and not as a deferred callback outside the enclosing loops
// (the generic lambda_expression branch of walkForCalls would reset the depths).
func (w *astWalker) walkJavaLambdaOnce(node, lambda *sitter.Node) {
	if node == nil {
		return
	}
	w.noteFieldReads(node, kindOf(node), w.currentOwner())
	if kindOf(node) == "lambda_expression" && node.StartByte() == lambda.StartByte() && node.EndByte() == lambda.EndByte() {
		defer w.restoreLocals(len(w.localUndo))
		w.noteDeclaration(node, "lambda_expression")
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.walkForCalls(node.Child(i))
		}
		return
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); javaByteContains(c, lambda) {
			w.walkJavaLambdaOnce(c, lambda)
		} else {
			w.walkForCalls(c)
		}
	}
}

type routeScope struct {
	isController  bool
	isFeignClient bool
	feignHint     string
	basePath      string
	// isRepository is a Spring Data repository interface (extends JpaRepository/…):
	// every declared method is a DB round-trip. isDao is a Room @Dao interface.
	// Both feed the GAP-JV-02 io_direct seed in handleMethod.
	isRepository bool
	isDao        bool
	// isInterface: a method without a body here may be a MyBatis mapper
	// statement (mybatis.go).
	isInterface bool
	// springBeanHost: Spring scans the class, so it reads its @Bean methods.
	// springHandlerHost: a controller or advice, whose @ExceptionHandler methods
	// the dispatcher calls. isAspect: an @Aspect, whose advice Spring AOP runs.
	springBeanHost    bool
	springHandlerHost bool
	isAspect          bool
	// listenerHost: a class-level @KafkaListener/@RabbitListener, which delivers
	// to the class's @KafkaHandler/@RabbitHandler methods.
	listenerHost bool
}

func (w *astWalker) enclosingType() string { return strings.Join(w.typeStack, ".") }

func (w *astWalker) qualify(name string) string {
	if t := w.enclosingType(); t != "" {
		return t + "." + name
	}
	return name
}

func (w *astWalker) currentMethods() map[string]bool {
	if len(w.methodStack) == 0 {
		return nil
	}
	return w.methodStack[len(w.methodStack)-1]
}

func (w *astWalker) currentRoute() *routeScope {
	if len(w.routeStack) == 0 {
		return nil
	}
	return &w.routeStack[len(w.routeStack)-1]
}

func (w *astWalker) pushOwner(idx int) { w.ownerStack = append(w.ownerStack, idx) }
func (w *astWalker) popOwner()         { w.ownerStack = w.ownerStack[:len(w.ownerStack)-1] }

// noOwner is the owner index outside any declaration.
const noOwner = -1

func (w *astWalker) currentOwner() int {
	if len(w.ownerStack) == 0 {
		return noOwner
	}
	return w.ownerStack[len(w.ownerStack)-1]
}

// relate adds a relation to the fact at owner, addressed at the moment of the
// append, and nothing outside a declaration.
func (w *astWalker) relate(owner int, kind, target string) {
	if owner == noOwner {
		return
	}
	w.out[owner].Relations = append(w.out[owner].Relations, facts.Relation{Kind: kind, Target: target})
}

// canonicalName is the "<dir>.<QualifiedType>" fact name of a declaration.
func (w *astWalker) canonicalName(qualified string) string { return w.dir + "." + qualified }

// fqn is the fully-qualified "<package>.<QualifiedType>" name of a declaration.
func (w *astWalker) fqn(qualified string) string {
	if w.pkg == "" {
		return qualified
	}
	return w.pkg + "." + qualified
}

func (w *astWalker) findPackage(root *sitter.Node) string {
	if pd := findChildByKind(root, "package_declaration"); pd != nil {
		// The package name is the scoped_identifier / identifier child.
		for i := uint(0); i < uint(pd.ChildCount()); i++ {
			c := pd.Child(i)
			if kindOf(c) == "scoped_identifier" || kindOf(c) == "identifier" {
				return nodeText(c, w.src)
			}
		}
	}
	return ""
}

func (w *astWalker) walkProgram(root *sitter.Node) {
	for i := uint(0); i < uint(root.ChildCount()); i++ {
		w.walkTopLevel(root.Child(i))
	}
}

func (w *astWalker) walkTopLevel(node *sitter.Node) {
	switch kindOf(node) {
	case "import_declaration":
		w.handleImport(node)
	case "class_declaration":
		w.handleClassLike(node, facts.SymbolClass)
	case "interface_declaration":
		w.handleClassLike(node, facts.SymbolInterface)
	case "enum_declaration":
		w.handleClassLike(node, facts.SymbolEnum)
	case "record_declaration":
		w.handleClassLike(node, facts.SymbolClass)
	case "annotation_type_declaration":
		w.handleClassLike(node, facts.SymbolInterface)
	}
}

func (w *astWalker) handleImport(node *sitter.Node) {
	isStatic := false
	isWildcard := false
	var pathNode *sitter.Node
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		switch kindOf(c) {
		case "static":
			isStatic = true
		case "asterisk":
			isWildcard = true
		case "scoped_identifier", "identifier":
			pathNode = c
		}
	}
	if pathNode == nil {
		return
	}
	importPath := nodeText(pathNode, w.src)

	props := map[string]any{
		"language": "java",
		"import":   importPath,
		"source":   "external", // refined to "internal" in canonicalizeTargets
	}
	// Mark the import shape so resolveImport can apply the parent-FQN fallback to
	// static-member / un-indexed-type imports but NOT to wildcards (whose import
	// string is already the package — walking to the grandparent would mis-resolve).
	if isStatic {
		props["static"] = true
	}
	if isWildcard {
		props["wildcard"] = true
	}

	w.out = append(w.out, facts.Fact{
		Kind:  facts.KindDependency,
		Name:  w.dir + " -> " + importPath,
		File:  w.relFile,
		Line:  int(node.StartPosition().Row) + 1,
		Props: props,
		Relations: []facts.Relation{
			{Kind: facts.RelImports, Target: importPath},
		},
	})

	// Record a non-static, non-wildcard import's simple name so bare type
	// references resolve to its FQN. Static imports name a member, not a type;
	// wildcard imports carry no simple name.
	if isWildcard && !isStatic {
		w.wildcards = append(w.wildcards, importPath)
	}
	if isStatic {
		if isWildcard {
			w.staticHolders = append(w.staticHolders, importPath)
		} else if at := strings.LastIndexByte(importPath, '.'); at > 0 {
			if w.staticMembers == nil {
				w.staticMembers = make(map[string]string)
			}
			w.staticMembers[importPath[at+1:]] = importPath[:at]
		}
		w.noteStaticImport(importPath, isWildcard)
		return
	}
	if isWildcard {
		return
	}
	simple := importPath
	if i := strings.LastIndex(importPath, "."); i >= 0 {
		simple = importPath[i+1:]
	}
	if simple != "" {
		w.importMap[simple] = importPath
	}
}

func (w *astWalker) handleClassLike(node *sitter.Node, kind string) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)

	modifiers := findChildByKind(node, "modifiers")
	var annotations []javaAnnotation
	if modifiers != nil {
		annotations = parseAnnotations(modifiers, w.src)
	}
	// A top-level type is exported when public; nested types inherit visibility
	// loosely — treat anything not explicitly private as part of the surface. The
	// keywords are read from the modifiers node, not from its text: that span also
	// covers annotation arguments, so `@NamedQuery(name = "public.find")` says nothing
	// about visibility.
	exported := hasModifier(modifiers, "public") ||
		(!hasModifier(modifiers, "private") && len(w.typeStack) > 0)

	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.canonicalName(w.qualify(name)),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": kind,
			"exported":    exported,
			"language":    "java",
			"fqn":         w.fqn(w.qualify(name)),
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: w.dir},
		},
	}
	if doc := javaDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if hasModifier(modifiers, "private") {
		f.SetProp(facts.PropPrivate, true)
	}
	if hasModifier(modifiers, "abstract") {
		f.SetProp("abstract", true)
	}
	// `final` on a type is the inheritance ban javac enforces; the C++ extractor
	// emits the same prop for `class X final` and the final-inheritance explainer
	// verdicts edges that cross it.
	if hasModifier(modifiers, "final") {
		f.SetProp("final", true)
	}
	if kindOf(node) == "record_declaration" {
		f.SetProp("record", true)
	}
	if kindOf(node) == "annotation_type_declaration" {
		f.SetProp("annotation_class", true)
		markSpringEntryMeta(&f, annotations)
	}

	// Inheritance: `extends` superclass + `implements`/`extends` interfaces.
	for _, st := range w.supertypeTargets(node) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImplements, Target: st})
	}

	// Framework classification (Spring component / JPA / Dubbo SPI) mutates props
	// and may emit a companion storage fact.
	supers := w.supertypeSimpleNames(node)
	classifyComponent(&f, name, annotations, supers)
	w.classifyAxon(&f, annotations) // spring.go
	if sf := detectJpaStorage(name, annotations, w.relFile, int(node.StartPosition().Row)+1, w.dir); sf != nil {
		w.out = append(w.out, *sf)
	}

	if hasAnnotation(annotations, "FeignClient", "Dao") || isSpringDataRepository(supers) {
		f.SetProp(propIOType, true)
	}
	w.recordMyBatis(&f, kind, annotations)

	w.out = append(w.out, f)
	owner := len(w.out) - 1
	w.pushOwner(owner)
	savedTypeParams := len(w.typeParams)
	w.typeParams = append(w.typeParams, typeParamNames(node.ChildByFieldName("type_parameters"), w.src)...)

	// The type's own annotations, a record's components' included, are resolved
	// outside its scope: javac does not look up their names among its members.
	w.relateAnnotations(modifiers, owner)
	w.relateAnnotations(node.ChildByFieldName("parameters"), owner)
	w.relateParamTypes(node.ChildByFieldName("parameters"), owner)
	// A supertype's type arguments (`extends Base<Dto>`) are uses, resolved with the
	// type's own type parameters in scope but not its members.
	for _, st := range w.supertypeNodes(node) {
		w.relateTypeArguments(st, owner)
	}

	// Enter the type scope.
	body := classBody(node)
	w.noteFileType(w.qualify(name)) // a class a method body declares
	savedNames := w.typeNames
	w.typeNames = nil
	w.typeStack = append(w.typeStack, name)
	w.superStack = append(w.superStack, w.supertypeNamesAsWritten(node))
	fieldTypes := w.collectFieldTypes(body)
	w.fieldTypes = append(w.fieldTypes, fieldTypes)
	w.fieldNames = append(w.fieldNames, fieldNamesOf(body, w.src))
	if len(fieldTypes) > 0 {
		// For subclasses in other files, which call through these fields
		// (facts.PropFieldTypes, read by the inherited-calls binder).
		w.out[owner].SetProp(facts.PropFieldTypes, maps.Clone(fieldTypes))
	}
	w.methodStack = append(w.methodStack, collectMethodNames(body, w.src))
	w.routeStack = append(w.routeStack, routeScope{
		isController:  isSpringController(annotations),
		isFeignClient: hasAnnotation(annotations, "FeignClient"),
		feignHint:     feignServiceHint(annotations),
		basePath:      requestMappingPath(annotations),
		isRepository:  isSpringDataRepository(supers),
		isDao:         hasAnnotation(annotations, "Dao"),
		isInterface:   kind == facts.SymbolInterface,

		springBeanHost:    w.out[owner].PropString("component") != "",
		springHandlerHost: isSpringController(annotations) || hasAnnotation(annotations, "ControllerAdvice", "RestControllerAdvice"),
		isAspect:          hasAnnotation(annotations, "Aspect"),
		listenerHost:      hasAnnotation(annotations, springListenerClasses...),
	})

	// Constructor-based DI: a class with a single constructor, or one annotated
	// @Autowired/@Inject, injects each of that constructor's parameter types.
	w.handleConstructorInjection(node, body, owner, annotations)
	// Field-level @Autowired/@Inject and Lombok @RequiredArgsConstructor over
	// `private final` fields also produce injection edges; emitted while walking
	// the body below.

	if body != nil {
		w.walkBody(body, owner)
	}

	w.routeStack = w.routeStack[:len(w.routeStack)-1]
	w.fieldTypes = w.fieldTypes[:len(w.fieldTypes)-1]
	w.fieldNames = w.fieldNames[:len(w.fieldNames)-1]
	w.typeParams = w.typeParams[:savedTypeParams]
	w.typeStack = w.typeStack[:len(w.typeStack)-1]
	w.typeNames = savedNames
	w.superStack = w.superStack[:len(w.superStack)-1]
	w.methodStack = w.methodStack[:len(w.methodStack)-1]
	w.popOwner()
}

// walkBody iterates the direct members of a class/interface/enum body, handling
// nested declarations, methods, and fields. Non-declaration nodes are scanned for
// constructor calls attributed to `owner`.
func (w *astWalker) walkBody(body *sitter.Node, owner int) {
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		switch kindOf(c) {
		case "class_declaration":
			w.handleClassLike(c, facts.SymbolClass)
		case "interface_declaration":
			w.handleClassLike(c, facts.SymbolInterface)
		case "enum_declaration":
			w.handleClassLike(c, facts.SymbolEnum)
		case "record_declaration":
			w.handleClassLike(c, facts.SymbolClass)
		case "annotation_type_declaration":
			w.handleClassLike(c, facts.SymbolInterface)
		case "method_declaration", "constructor_declaration":
			w.handleMethod(c)
		case "field_declaration":
			w.handleField(c, owner)
		case "enum_body_declarations":
			// What an enum declares after its constants, which call its constructor.
			if findChildByKind(c, "constructor_declaration") != nil {
				w.relate(owner, facts.RelCalls, w.canonicalName(w.qualify(w.typeStack[len(w.typeStack)-1])))
			}
			w.walkBody(c, owner)
		default:
			// init blocks, enum constants, etc. — scan for constructor calls.
			w.walkInitializer(c)
		}
	}
}

func (w *astWalker) handleMethod(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)

	modifiers := findChildByKind(node, "modifiers")
	var annotations []javaAnnotation
	if modifiers != nil {
		annotations = parseAnnotations(modifiers, w.src)
	}
	exported := hasModifier(modifiers, "public")

	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.canonicalName(w.qualify(name)),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolMethod,
			"exported":    exported,
			"language":    "java",
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: w.dir},
		},
	}
	if doc := javaDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	if t := w.enclosingType(); t != "" {
		f.SetProp("receiver", t)
	}
	if hasModifier(modifiers, "private") {
		f.SetProp(facts.PropPrivate, true)
	}
	if hasModifier(modifiers, "static") {
		f.SetProp("static", true)
	}
	// `final` on a method means no override may shadow it — the same prop C++
	// members carry from their virtual_specifier.
	if hasModifier(modifiers, "final") {
		f.SetProp("final", true)
	}
	// `@Override` is a compiler-checked claim: javac rejects it on a method that
	// overrides nothing, so the annotation on its own is a fact rather than a guess,
	// and it is what keeps an override out of the dead-code report (an override is
	// reached through its supertype, never by its own name). Precision is total,
	// recall is not: the annotation is optional in Java, and inferring the rest from
	// the supertype graph would decide dead-code output on a bare name match.
	if hasAnnotation(annotations, "Override", "java.lang.Override") {
		f.SetProp("override", true)
	}
	if t := w.receiverTypeOf(node.ChildByFieldName("type")); t != "" {
		f.SetProp(propReturnType, t)
	}
	if rs := w.currentRoute(); rs != nil && rs.isInterface && node.ChildByFieldName("body") == nil {
		f.SetProp(propAbstractDecl, true)
	}

	// Request-mapping annotation on a method: a server route on a @Controller, or an
	// outbound client route on a @FeignClient interface (same annotations, the
	// class-level annotation is the discriminator).
	if rs := w.currentRoute(); rs != nil {
		line := int(node.StartPosition().Row) + 1
		switch {
		case rs.isFeignClient:
			w.out = append(w.out, feignClientFacts(rs.basePath, rs.feignHint, annotations, w.relFile, line, w.dir, w.canonicalName(w.qualify(name)))...)
		case rs.isController:
			w.out = append(w.out, springRouteFacts(rs.basePath, annotations, w.relFile,
				line, w.dir, w.canonicalName(w.qualify(name)))...)
		case rs.isInterface && w.retrofitConsts != nil && modifiers != nil:
			// A Retrofit endpoint, read by the rules the Kotlin extractor shares; the
			// interface method is the call, so it is the caller, as for Feign.
			caller := w.canonicalName(w.qualify(name))
			for _, ep := range retrofit.JavaEndpoints(nodeText(modifiers, w.src), int(modifiers.StartPosition().Row)+1, w.retrofitConsts) {
				if rf, ok := retrofit.RouteFact(ep, w.relFile, "java", caller); ok {
					w.out = append(w.out, rf)
				}
			}
		}
	}

	w.out = append(w.out, f)
	ownerIdx := len(w.out) - 1
	w.pushOwner(ownerIdx)
	savedTypeParams := len(w.typeParams)
	w.typeParams = append(w.typeParams, typeParamNames(node.ChildByFieldName("type_parameters"), w.src)...)
	defer func() { w.typeParams = w.typeParams[:savedTypeParams] }()
	w.relateAnnotations(modifiers, ownerIdx)
	w.relateAnnotations(node.ChildByFieldName("type"), ownerIdx)
	w.relateTypeUses(node.ChildByFieldName("type"), ownerIdx)
	w.relateAnnotations(node.ChildByFieldName("parameters"), ownerIdx)
	w.relateParamTypes(node.ChildByFieldName("parameters"), ownerIdx)
	w.relateTypeUses(findChildByKind(node, "throws"), ownerIdx)
	// What a method hides from a class declared in it, it hides from that class's methods.
	if w.scopeNode != nil {
		w.isLocalVariable("")
		w.bodyTypes = append(w.bodyTypes, typeBody{names: w.scopeVars})
		defer func() { w.bodyTypes = w.bodyTypes[:len(w.bodyTypes)-1] }()
	}
	savedScope, savedVars := w.scopeNode, w.scopeVars
	w.scopeNode, w.scopeVars = node, nil
	defer func() { w.scopeNode, w.scopeVars = savedScope, savedVars }()
	// Set up per-method complexity tracking. walkForCalls is re-entrant (it
	// dispatches nested type declarations back through handleMethod), so save and
	// restore the outer state.
	savedMetrics, savedDepth := w.metrics, w.loopDepth
	savedScaling, savedRepeat := w.scalingDepth, w.repeatDepth
	savedName, savedShort := w.selfName, w.selfShort
	savedParams := w.selfParams
	savedScopes := w.loopScopes
	w.loopScopes = nil
	defer func() { w.loopScopes = savedScopes }()
	w.metrics = &javaBodyMetrics{}
	savedLocals, savedUndo, savedLast := w.localTypes, w.localUndo, w.lastTypes
	w.localTypes, w.localUndo, w.lastTypes = make(map[string]string), nil, nil
	defer func() { w.localTypes, w.localUndo, w.lastTypes = savedLocals, savedUndo, savedLast }()
	w.bindParameters(node.ChildByFieldName("parameters"))
	w.loopDepth = 0
	w.scalingDepth = 0
	w.repeatDepth = 0
	w.selfName = f.Name
	w.selfShort = name
	w.selfParams = javaParamCount(node)
	if body := node.ChildByFieldName("body"); body != nil {
		w.walkForCalls(body)
	}
	m := w.metrics
	props := w.out[ownerIdx].Props
	if len(m.typedCalls) > 0 {
		props[propTypedCalls] = m.typedCalls
	}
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
		// "no call repeats" from "signal absent". An omitted key makes perf fall back to
		// the unfiltered calls_in_loop, defeating the discount in exactly the case it
		// exists for (every in-loop call sitting inside a constant loop).
		if m.callsInScalingLoop == nil {
			m.callsInScalingLoop = []string{}
		}
		props["calls_in_scaling_loop"] = m.callsInScalingLoop
		props["calls_in_scaling_loop_depth"] = callDepths(m.callsInScalingLoop, m.scalingCallDepth)
	}
	// A body that calls super.<self>() is an override delegating to a same-named
	// overload, not genuine recursion — clear the arity-matched self-call flag.
	if m.recursive && !m.sawSuperSelf {
		props["recursive_self"] = true
	}
	// GAP-JV-02: flag genuine DB/network round-trips so the performance analyzer's
	// isExpensiveJvmCall I/O index sees the in-loop callee. Seeded from type-level
	// signals (@FeignClient / Spring Data repository / @Dao) plus unambiguous query
	// annotations (@Query/@Modifying/@Procedure) — never a bare HTTP verb or
	// @GetMapping, which on server-side Java is an INBOUND handler, not I/O.
	// performs_io is set here for the round-trip itself; ioclosure.Propagate
	// carries it to the methods that reach one.
	if w.methodPerformsIO(annotations) {
		props["io_direct"] = true
		props["performs_io"] = true
	}
	springCalledMethod(&w.out[ownerIdx], w.currentRoute(), annotations,
		w.containerCalled(annotations, kindOf(node) == "constructor_declaration"))
	w.jmhMethod(ownerIdx, annotations) // jmh.go
	w.jacksonMethod(ownerIdx, annotations)
	w.metrics, w.loopDepth = savedMetrics, savedDepth
	w.scalingDepth, w.repeatDepth = savedScaling, savedRepeat
	w.selfName, w.selfShort = savedName, savedShort
	w.selfParams = savedParams
	w.popOwner()
}

func (w *astWalker) handleField(node *sitter.Node, owner int) {
	modifiers := findChildByKind(node, "modifiers")
	var annotations []javaAnnotation
	if modifiers != nil {
		annotations = parseAnnotations(modifiers, w.src)
	}
	exported := hasModifier(modifiers, "public")
	private := hasModifier(modifiers, "private")

	symbolKind := facts.SymbolVariable
	// `final` on a field is a keyword child of `modifiers`. Read from the node because
	// the text span covers annotation arguments, and `@Column(name = "final_price")`
	// used to turn an ordinary private String into a recorded constant.
	if hasModifier(modifiers, "final") {
		symbolKind = facts.SymbolConstant
	}

	// Field type — used for DI edges when @Autowired/@Inject is present.
	typeNode := node.ChildByFieldName("type")
	w.relateTypeUses(typeNode, owner)
	typeTarget := w.targetForType(typeNode)
	injected := hasAnnotation(annotations, "Autowired", "Inject", "Resource", "Reference")
	// A `static final String FOO = "literal"` constant exposes its value so that
	// references to it (e.g. @Table(name = FOO)) can be resolved in a later pass.
	captureValue := hasModifier(modifiers, "static") &&
		hasModifier(modifiers, "final") &&
		typeFullName(typeNode, w.src) == "String"

	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if kindOf(c) != "variable_declarator" {
			continue
		}
		nameNode := c.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		name := nodeText(nameNode, w.src)
		props := map[string]any{
			"symbol_kind": symbolKind,
			"exported":    exported,
			"language":    "java",
		}
		if private {
			props[facts.PropPrivate] = true
		}
		if captureValue && isScreamingSnake(name) {
			if val, ok := stringLiteralValue(c.ChildByFieldName("value"), w.src); ok {
				props["value"] = val
			}
		}
		w.out = append(w.out, facts.Fact{
			Kind:    facts.KindSymbol,
			Name:    w.canonicalName(w.qualify(name)),
			File:    w.relFile,
			Line:    int(c.StartPosition().Row) + 1,
			EndLine: tsutil.EndLine(c),
			Props:   props,
			Relations: []facts.Relation{
				{Kind: facts.RelDeclares, Target: w.dir},
			},
		})
	}

	if injected && typeTarget != "" {
		w.relate(owner, facts.RelInjects, typeTarget)
	}
	// A field initializer may contain a constructor call (`= new Foo()`).
	w.walkInitializer(node)
}

// handleConstructorInjection emits RelInjects edges from `owner` to each parameter
// type of an injectable constructor: a sole constructor, a constructor annotated
// @Autowired/@Inject, or (Lombok) when the class carries @RequiredArgsConstructor /
// @AllArgsConstructor.
func (w *astWalker) handleConstructorInjection(decl, body *sitter.Node, owner int, classAnns []javaAnnotation) {
	lombokInject := hasAnnotation(classAnns, "RequiredArgsConstructor", "AllArgsConstructor")

	// record_declaration parameters are constructor parameters too.
	if kindOf(decl) == "record_declaration" {
		if params := decl.ChildByFieldName("parameters"); params != nil && lombokInject {
			w.injectParams(params, owner)
		}
	}

	if lombokInject {
		// Inject each `private final` field's type.
		if body != nil {
			for i := uint(0); i < uint(body.ChildCount()); i++ {
				c := body.Child(i)
				if kindOf(c) != "field_declaration" {
					continue
				}
				mods := findChildByKind(c, "modifiers")
				if mods == nil || !strings.Contains(nodeText(mods, w.src), "final") {
					continue
				}
				if t := w.targetForType(c.ChildByFieldName("type")); t != "" {
					w.relate(owner, facts.RelInjects, t)
				}
			}
		}
	}

	if body == nil {
		return
	}
	var ctors []*sitter.Node
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		if c := body.Child(i); kindOf(c) == "constructor_declaration" {
			ctors = append(ctors, c)
		}
	}
	for _, ctor := range ctors {
		mods := findChildByKind(ctor, "modifiers")
		annotated := false
		if mods != nil {
			annotated = hasAnnotation(parseAnnotations(mods, w.src), "Autowired", "Inject")
		}
		if annotated || (len(ctors) == 1 && !lombokInject) {
			if params := ctor.ChildByFieldName("parameters"); params != nil {
				w.injectParams(params, owner)
			}
		}
	}
}

func (w *astWalker) injectParams(params *sitter.Node, owner int) {
	for i := uint(0); i < uint(params.ChildCount()); i++ {
		p := params.Child(i)
		if kindOf(p) != "formal_parameter" {
			continue
		}
		if t := w.targetForType(p.ChildByFieldName("type")); t != "" {
			w.relate(owner, facts.RelInjects, t)
		}
	}
}

// walkForCalls recursively scans a subtree for object_creation_expression (→
// RelInstantiates) and method_invocation (→ RelCalls for resolvable same-class
// calls), attributing each to the current owner. Nested type declarations are
// dispatched to their own handlers so their calls are attributed correctly.
func (w *astWalker) walkForCalls(node *sitter.Node) {
	if node == nil {
		return
	}
	kind := kindOf(node)
	if isLocalScope(kind) {
		if w.localTypes == nil { // outside a method
			w.localTypes = make(map[string]string)
			defer func() { w.localTypes, w.lastTypes = nil, nil }()
		}
		defer w.restoreLocals(len(w.localUndo))
	}
	w.noteDeclaration(node, kind)
	w.relateLocalType(node, kind)
	w.noteFieldReads(node, kind, w.currentOwner())

	// A lambda is a deferred scope: its body runs when invoked, NOT per-iteration of
	// the enclosing loops — so reset the loop depth for its subtree (e.g. a Runnable
	// or listener defined inside a loop). A stream iterator's OWN lambda is handled
	// in the method_invocation branch (its body walks at +1).
	// A local initialised from the current element is still the current element:
	// `List<Schema> parts = schema.getAllOf();` puts `parts` one step from it.
	if kind == "variable_declarator" && len(w.loopScopes) > 0 {
		if javaReachedThroughElement(node.ChildByFieldName("value"), w.src, w.loopScopes) {
			if name := node.ChildByFieldName("name"); name != nil && kindOf(name) == "identifier" {
				w.loopScopes[len(w.loopScopes)-1].add(nodeText(name, w.src))
			}
		}
	}

	if w.metrics != nil && kind == "lambda_expression" {
		saved, savedScaling, savedRepeat := w.loopDepth, w.scalingDepth, w.repeatDepth
		savedScopes := w.loopScopes
		w.loopScopes = nil
		defer func() { w.loopScopes = savedScopes }()
		w.loopDepth, w.scalingDepth, w.repeatDepth = 0, 0, 0
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.walkForCalls(node.Child(i))
		}
		w.loopDepth, w.scalingDepth, w.repeatDepth = saved, savedScaling, savedRepeat
		return
	}

	// Complexity metrics: count decision points so the single body walk doubles as
	// the cyclomatic pass.
	if w.metrics != nil {
		switch kind {
		case "if_statement", "ternary_expression", "switch_label", "catch_clause":
			w.metrics.decisions++
		case "binary_expression":
			if javaBooleanOp(node) {
				w.metrics.decisions++
			}
		}
	}

	switch kind {
	case "class_declaration":
		w.handleClassLike(node, facts.SymbolClass)
		return
	case "interface_declaration":
		w.handleClassLike(node, facts.SymbolInterface)
		return
	case "enum_declaration":
		w.handleClassLike(node, facts.SymbolEnum)
		return
	case "record_declaration":
		w.handleClassLike(node, facts.SymbolClass)
		return
	case "for_statement", "enhanced_for_statement", "while_statement", "do_statement":
		// Syntactic loops: everything in the body runs per iteration. A constant-count
		// loop raises loop_depth but not scaling_loop_depth (the Big-O exponent); an
		// infinite loop is discounted from the exponent but still repeats.
		class := javaSyntacticLoopClass(node, w.src)
		scope := javaLoopScope{amortizes: class.repeats()}
		if kind == "enhanced_for_statement" {
			// A loop over what belongs to an enclosing loop's element repeats
			// without scaling (hierarchy.go).
			if class.scales() && javaReachedThroughElement(node.ChildByFieldName("value"), w.src, w.loopScopes) {
				class = javaLoopInfinite
			}
			scope.amortizes = class.repeats()
			if name := node.ChildByFieldName("name"); name != nil {
				scope.add(nodeText(name, w.src))
			}
		}
		// A paging loop: what a round fetched is the round's element, so the loop
		// that drains it is that loop's hierarchical inner loop.
		for _, page := range javaBatchLoop(node, w.src) {
			scope.batch, scope.amortizes = true, true
			scope.add(page)
		}
		w.loopScopes = append(w.loopScopes, scope)
		defer func() { w.loopScopes = w.loopScopes[:len(w.loopScopes)-1] }()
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
		// What the loop draws from is evaluated once, before the first iteration:
		// the collection of a for-each, the initializer of a for. Walking it with
		// the body read `for (Schema s : schema.getAllOf())` as a call per element.
		var once *sitter.Node
		switch kind {
		case "enhanced_for_statement":
			once = node.ChildByFieldName("value")
		case "for_statement":
			once = node.ChildByFieldName("init")
		}
		if once != nil {
			w.walkForCalls(once)
		}
		w.loopDepth++
		if class.scales() {
			w.scalingDepth++
		}
		if class.repeats() {
			w.repeatDepth++
		}
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			if c := node.Child(i); once == nil || c.StartByte() != once.StartByte() || c.EndByte() != once.EndByte() {
				w.walkForCalls(c)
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
	case "annotation", "marker_annotation":
		// On a field, a local, a lambda parameter or an enum constant: a use by the
		// enclosing declaration. Its arguments are walked below, nested annotations
		// included.
		w.relateAnnotation(node, w.currentOwner())
	case "class_literal":
		w.relateClassLiteral(node, w.currentOwner())
	case "string_literal":
		w.relateNamedClass(node, w.currentOwner())
	case "instanceof_expression", "cast_expression", "type_pattern", "record_pattern", "catch_formal_parameter",
		"array_creation_expression":
		w.relateNamedTypes(node, kind, w.currentOwner())
	case "field_access":
		w.relateStaticRead(node, w.currentOwner())
	case "object_creation_expression":
		if t := w.targetForType(node.ChildByFieldName("type")); t != "" {
			w.relate(w.currentOwner(), facts.RelInstantiates, t)
		}
		w.relateTypeArguments(node.ChildByFieldName("type"), w.currentOwner())
	case "class_body":
		// `new Base() { … }`, `RED { … }`: a declaration's body is walked by walkBody.
		defer w.enterTypeBody(node, w.bodyTypeOf(node))()
	case "method_reference":
		w.handleMethodReference(node)
	case "method_invocation":
		w.handleInvocation(node)
		w.relateTypeUses(node.ChildByFieldName("type_arguments"), w.currentOwner()) // `Use.<Arg>make()`
		// A Stream/Collection iterator with a lambda (items.forEach(x -> …)) is a
		// loop: its lambda body runs per element, but the receiver/other args once.
		// An Rx operator on a chain of one value runs its lambda once each time the
		// chain runs (reactive.go): it is walked at the current depth, so a call in it
		// inside an enclosing loop is still made per element of that loop.
		if w.metrics != nil {
			if lambda := javaStreamLambda(node, w.src); lambda != nil && w.oneValueReactiveCall(node) {
				for i := uint(0); i < uint(node.ChildCount()); i++ {
					if c := node.Child(i); javaByteContains(c, lambda) {
						w.walkJavaLambdaOnce(c, lambda)
					} else {
						w.walkForCalls(c)
					}
				}
				return
			} else if lambda != nil {
				// A `List.of(a, b).forEach(...)` over a literal receiver iterates a fixed
				// count — it raises loop_depth but not the scaling depth. The depth bump
				// happens at the lambda body inside walkJavaLambdaSubtree; here we only
				// record the maxes.
				class := javaLoopScaling
				switch {
				case javaStreamReceiverBounded(node, w.src):
					class = javaLoopConstant
				case javaReachedThroughElement(node.ChildByFieldName("object"), w.src, w.loopScopes):
					// `page.getData().forEach(…)`, `schema.getAllOf().forEach(…)`:
					// over what belongs to an enclosing loop's element. It repeats
					// without scaling, as the statement form does (hierarchy.go).
					class = javaLoopInfinite
				}
				w.metrics.loopCount++
				w.metrics.decisions++
				if w.loopDepth+1 > w.metrics.loopDepth {
					w.metrics.loopDepth = w.loopDepth + 1
				}
				if class.scales() && w.scalingDepth+1 > w.metrics.scalingLoopDepth {
					w.metrics.scalingLoopDepth = w.scalingDepth + 1
				}
				for i := uint(0); i < uint(node.ChildCount()); i++ {
					if c := node.Child(i); javaByteContains(c, lambda) {
						w.walkJavaLambdaSubtree(c, lambda, class)
					} else {
						w.walkForCalls(c)
					}
				}
				return
			}
		}
	}

	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.walkForCalls(node.Child(i))
	}
}

func (w *astWalker) handleInvocation(node *sitter.Node) {
	owner := w.currentOwner()
	if owner == noOwner {
		return
	}
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	obj := node.ChildByFieldName("object")

	// HTTP client call site (RestTemplate). Emitted independently of the call-graph
	// edge below; guarded by a path-like literal argument so non-HTTP same-named
	// calls (map.put, list.delete) don't match.
	w.detectRestTemplateCall(node, name)

	// Resolve bare `foo()` and `this.foo()` calls against the enclosing class's
	// own methods. A call on another receiver is resolved where that receiver's
	// type is declared (receivers.go), and left as text otherwise.
	isThis := obj != nil && nodeText(obj, w.src) == "this"
	if obj != nil && w.metrics != nil && name == w.selfShort && nodeText(obj, w.src) == "super" {
		// super.<self>() — an override delegating to its supertype. Note it so an
		// arity-matched bare <self>(…) call is read as overload delegation, not recursion.
		w.metrics.sawSuperSelf = true
	}
	if obj == nil || isThis {
		if methods := w.currentMethods(); methods[name] {
			target := w.dir + "." + w.enclosingType() + "." + name
			w.relate(owner, facts.RelCalls, target)
			w.recordCallMetrics(target, javaArgCount(node))
		} else if t := w.enclosingType(); t != "" {
			// Not declared here: inherited, if a supertype of this repository
			// declares it (receivers.go settles that).
			w.noteTypedCall(name, w.fqn(t), name)
		}
		return
	}
	// A receiver whose type is declared: receivers.go.
	recvText := nodeText(obj, w.src)
	recvType := w.receiverType(obj)
	if kindOf(obj) == "super" {
		// `super.start()`: the supertype's method, looked up above this type's own.
		w.noteSuperCall(writtenCall(recvText, name), name, false)
	}
	w.noteTypedCall(writtenCall(recvText, name), recvType, name)
	if field := w.untypedField(obj); recvType == "" && field != "" {
		// A field a superclass may declare, in another file: the inherited-calls
		// binder reads its type there (facts.PropMemberCalls).
		w.out[owner].AddPropStrings(facts.PropMemberCalls, field+"."+name)
	}
	if w.metrics != nil && w.loopDepth > 0 && !javaCheapMethods[name] {
		// Method call on a non-this receiver inside a loop (repo.findById(), …). Its
		// text feeds the perf metric so the performance analyzer can flag
		// per-iteration JPA/JDBC/network I/O; where the receiver's type is declared
		// in this repository, resolveTypedCalls replaces the text with the method.
		tgt := name
		if recv := nodeText(obj, w.src); recv != "" {
			tgt = recv + "." + name
		}
		w.recordInLoop(tgt)
	}
}

// targetForType returns a relation target for a `_type` node: a simple name
// resolved by fqnForSimple, or the written FQN when the reference is already
// qualified. Returns "" for primitive/void/unresolvable types.
func (w *astWalker) targetForType(typeNode *sitter.Node) string {
	if typeNode == nil {
		return ""
	}
	full := typeFullName(typeNode, w.src)
	if full == "" {
		return ""
	}
	if isPrimitiveType(full) {
		return ""
	}
	if head, rest, dotted := strings.Cut(full, "."); dotted {
		// `Outer.Inner`: a type reached through a type, whose own name is resolved.
		if r := []rune(head); len(r) > 0 && unicode.IsUpper(r[0]) {
			if t := w.fqnForSimple(head); t != "" {
				return t + "." + rest
			}
		}
		// Already qualified in source: use as written.
		return full
	}
	return w.fqnForSimple(full)
}

// supertypeTargets returns canonicalization targets (FQNs) for a type's superclass
// and implemented/extended interfaces.
func (w *astWalker) supertypeTargets(node *sitter.Node) []string {
	var out []string
	for _, n := range w.supertypeNodes(node) {
		if t := w.targetForType(n); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// supertypeSimpleNames returns the simple names of a type's supertypes (used by
// component classification, e.g. detecting Spring Data repository interfaces).
func (w *astWalker) supertypeSimpleNames(node *sitter.Node) []string {
	var out []string
	for _, n := range w.supertypeNodes(node) {
		if s := lastTypeComponent(typeFullName(n, w.src)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (w *astWalker) supertypeNodes(node *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	if sc := node.ChildByFieldName("superclass"); sc != nil {
		out = append(out, firstTypeChild(sc))
	}
	// `interfaces` field (class/enum/record) or `extends_interfaces` child (interface).
	if iface := node.ChildByFieldName("interfaces"); iface != nil {
		out = append(out, typeListChildren(iface)...)
	}
	if ext := findChildByKind(node, "extends_interfaces"); ext != nil {
		out = append(out, typeListChildren(ext)...)
	}
	// Filter nils.
	kept := out[:0]
	for _, n := range out {
		if n != nil {
			kept = append(kept, n)
		}
	}
	return kept
}

// supertypeNamesAsWritten returns the names of the supertypes node declares, as
// written (`Decoder`, `Outer.Inner`, `com.x.Base`), type arguments dropped.
func (w *astWalker) supertypeNamesAsWritten(node *sitter.Node) []string {
	var out []string
	for _, st := range w.supertypeNodes(node) {
		if kindOf(st) == "generic_type" {
			if c := st.NamedChild(0); c != nil {
				st = c
			}
		}
		switch kindOf(st) {
		case "type_identifier", "scoped_type_identifier":
			out = append(out, strings.Join(strings.Fields(nodeText(st, w.src)), ""))
		}
	}
	return out
}

// --- tree-sitter / type helpers ---

func classBody(node *sitter.Node) *sitter.Node {
	if b := node.ChildByFieldName("body"); b != nil {
		return b
	}
	return nil
}

// typeListChildren returns the concrete `_type` children of a super_interfaces /
// extends_interfaces node, which wrap a single type_list.
func typeListChildren(node *sitter.Node) []*sitter.Node {
	tl := findChildByKind(node, "type_list")
	if tl == nil {
		return nil
	}
	var out []*sitter.Node
	for i := uint(0); i < uint(tl.ChildCount()); i++ {
		c := tl.Child(i)
		if c.IsNamed() && kindOf(c) != "annotation" && kindOf(c) != "marker_annotation" {
			out = append(out, c)
		}
	}
	return out
}

// firstTypeChild returns the first named, non-annotation child of a wrapper node
// (e.g. the `_type` under a superclass node).
func firstTypeChild(node *sitter.Node) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if c.IsNamed() && kindOf(c) != "annotation" && kindOf(c) != "marker_annotation" {
			return c
		}
	}
	return nil
}

// typeFullName returns the source-written dotted name of a `_type` node, stripping
// generic arguments and array dimensions. For `java.util.List<String>` it returns
// "java.util.List"; for `Map<K,V>` it returns "Map".
func typeFullName(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	switch kindOf(node) {
	case "type_identifier", "scoped_type_identifier":
		return nodeText(node, src)
	case "generic_type":
		// First named child is the base type (type_identifier or scoped_type_identifier).
		if base := firstNamedChild(node); base != nil {
			return typeFullName(base, src)
		}
	case "annotated_type":
		// The type follows the annotations.
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			c := node.Child(i)
			if c.IsNamed() && kindOf(c) != "annotation" && kindOf(c) != "marker_annotation" {
				return typeFullName(c, src)
			}
		}
	case "array_type":
		if el := node.ChildByFieldName("element"); el != nil {
			return typeFullName(el, src)
		}
	}
	// Primitive / void / fallback: take the raw text, stripped of generics/arrays.
	t := nodeText(node, src)
	if i := strings.IndexAny(t, "<[ "); i >= 0 {
		t = t[:i]
	}
	return strings.TrimSpace(t)
}

func lastTypeComponent(full string) string {
	if i := strings.LastIndex(full, "."); i >= 0 {
		return full[i+1:]
	}
	return full
}

func collectMethodNames(body *sitter.Node, src []byte) map[string]bool {
	methods := make(map[string]bool)
	if body == nil {
		return methods
	}
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		if kindOf(c) == "enum_body_declarations" {
			maps.Copy(methods, collectMethodNames(c, src))
			continue
		}
		if kindOf(c) != "method_declaration" {
			continue
		}
		if nameNode := c.ChildByFieldName("name"); nameNode != nil {
			methods[nodeText(nameNode, src)] = true
		}
	}
	return methods
}

// isScreamingSnake reports whether a name is an UPPER_SNAKE_CASE constant
// identifier (the convention for table/column name constants).
func isScreamingSnake(s string) bool {
	if s == "" {
		return false
	}
	hasLetter := false
	for _, r := range s {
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

// stringLiteralValue returns the unquoted contents of a string_literal node.
func stringLiteralValue(node *sitter.Node, src []byte) (string, bool) {
	if node == nil || kindOf(node) != "string_literal" {
		return "", false
	}
	return strings.Trim(nodeText(node, src), `"`), true
}

func isPrimitiveType(name string) bool {
	switch name {
	case "void", "boolean", "byte", "short", "int", "long", "char", "float", "double", "var":
		return true
	}
	return false
}

// javaLangTypes are implicitly imported java.lang types that appear as bare names
// without an import statement; resolving them would create dangling edges.
var javaLangTypes = map[string]bool{
	"Object": true, "String": true, "Integer": true, "Long": true, "Short": true,
	"Byte": true, "Character": true, "Boolean": true, "Float": true, "Double": true,
	"Number": true, "Math": true, "System": true, "Thread": true, "Runnable": true,
	"Exception": true, "RuntimeException": true, "Throwable": true, "Error": true,
	"IllegalArgumentException": true, "IllegalStateException": true,
	"NullPointerException": true, "UnsupportedOperationException": true,
	"Class": true, "Enum": true, "Iterable": true, "Comparable": true, "CharSequence": true,
	"StringBuilder": true, "StringBuffer": true, "Void": true, "Override": true,
	"Deprecated": true, "SuppressWarnings": true, "FunctionalInterface": true,
	"AutoCloseable": true, "Cloneable": true, "ClassLoader": true, "Process": true,
}

func findChildByKind(node *sitter.Node, kind string) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if kindOf(c) == kind {
			return c
		}
	}
	return nil
}

func firstNamedChild(node *sitter.Node) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if c.IsNamed() {
			return c
		}
	}
	return nil
}

func nodeText(node *sitter.Node, src []byte) string { return tsutil.Text(node, src) }

// hasModifier reports whether a `modifiers` node carries the given Java keyword as
// one of its children — `static`, `public`, `final`, and so on.
//
// The keyword has to come from the nodes rather than from the modifier text, because
// that text span also covers annotation arguments, and javac's lint categories are
// spelled like modifiers: `@SuppressWarnings("static")`, the routine way to silence
// "the static method … should be accessed in a static way", gave every method it
// annotates `static=true` — a fact no consumer can tell from a real modifier. Of the
// suppressible categories, `static` is the only one that collides with a Java
// modifier, which is why these are the only two substring sites in this file that
// bite in practice.
func hasModifier(modifiers *sitter.Node, keyword string) bool {
	if modifiers == nil {
		return false
	}
	for i := uint(0); i < modifiers.ChildCount(); i++ {
		if kindOf(modifiers.Child(i)) == keyword {
			return true
		}
	}
	return false
}
