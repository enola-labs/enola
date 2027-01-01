package kotlinextractor

import (
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	kotlin "github.com/tree-sitter-grammars/tree-sitter-kotlin/bindings/go"
)

// withTree parses and walks one file and hands the walk's facts to use while the
// tree is still open. use is not called when the grammar cannot be loaded.
func withTree(src []byte, relFile string, isAndroid bool, sourceRoot, basePackage string, packageIndex, declaredNames map[string]string,
	use func(root *sitter.Node, walked []facts.Fact)) {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(kotlin.Language())); err != nil {
		return
	}

	tree := parser.Parse(src, nil)
	if tree.RootNode().HasError() {
		tree = reparseRecovered(parser, src, tree)
	}
	defer tree.Close()

	root := tree.RootNode()
	dir := factpath.Dir(relFile)

	w := &astWalker{
		src:           src,
		relFile:       relFile,
		dir:           dir,
		isAndroid:     isAndroid,
		sourceRoot:    sourceRoot,
		basePackage:   basePackage,
		packageIndex:  packageIndex,
		declaredNames: declaredNames,
	}
	w.walkSourceFile(root)
	w.addKafkaTopics(root)
	use(root, w.out)
}

type astWalker struct {
	src         []byte
	relFile     string
	dir         string
	isAndroid   bool
	sourceRoot  string
	basePackage string
	// packageIndex maps a declared package FQN to its real directory (built across
	// all modules and both .kt/.java files); used to resolve internal imports to
	// the correct module in multi-module projects. See resolveKotlinImport.
	packageIndex map[string]string
	// declaredNames maps a name declared in a package split across directories to
	// the directory declaring it (jvmsrc.BuildDeclaredNames).
	declaredNames map[string]string

	// out is the accumulating fact list.
	out []facts.Fact

	// ownerStack[len-1] is the index in out of the symbol fact currently being
	// constructed. New RelInstantiates / RelInjects edges discovered while walking
	// that symbol's body are appended to its Relations slice. An index rather than
	// a pointer, because walking a body appends to out, and a pointer taken before
	// an append that grows out names a copy nobody reads.
	ownerStack []int

	// importMap maps an imported simple name to its canonical symbol fact name
	// (e.g. "helper" → "src/util.helper"). Internal imports map to a resolvable
	// fact name; external imports map to "" (imported, but no local fact exists).
	// Used to resolve bare function calls to imported top-level functions.
	importMap map[string]string
	// diImports are the DI framework annotations the file imports (metro.go).
	diImports map[string]bool

	// typeStack holds the simple names of the enclosing class/object declarations,
	// so methods declared inside them are named "<dir>.<Type>.<method>" (matching
	// the Go/TypeScript extractors). methodStack is parallel to typeStack and holds
	// the set of method names declared directly in each enclosing type, used to
	// resolve same-class bare calls to "<dir>.<Type>.<method>".
	typeStack   []string
	methodStack []map[string]bool

	// Per-function complexity state, set up by handleFunctionDeclaration around
	// walkForCalls and saved/restored across the re-entrant nested-function walk.
	// metrics is nil outside a function body walk. loopDepth is the current loop
	// nesting depth; selfName/selfShort are the enclosing function's full and short
	// names (for direct-recursion detection).
	metrics   *kotlinBodyMetrics
	loopDepth int
	// scalingLoopDepth counts only the enclosing loops whose iteration count grows with
	// the function's input; repeatDepth counts those that run a non-constant number of
	// times. They differ for an infinite loop: `while (true)` adds no factor of n (so it
	// is not scaling), but its body still runs many times (so it is repeating, and a
	// per-iteration DB call inside it is still an N+1 candidate). A constant loop
	// (`for (i in 0..2)`) is neither.
	scalingLoopDepth int
	repeatDepth      int
	selfName         string
	selfShort        string
	// selfParams is the enclosing function's declared parameter count. A resolved
	// self-call is only genuine recursion when its argument count matches — otherwise
	// it is delegation to a same-named overload (updateItem(x) → updateItem(i, x)).
	selfParams int
	// selfParamNames are that function's parameter names, for the other proof of
	// delegation: a call that passes an argument by a name the function does not
	// declare is a call to something else.
	selfParamNames map[string]bool
	// loopScopes are the enclosing loops' variables, for the rule in hierarchy.go.
	loopScopes []kotlinLoopScope
	// memberTypes are the declared types of the enclosing types' constructor
	// parameters and properties, innermost last; localTypes those of the current
	// function's parameters and locals (nil outside one). See receivers.go.
	memberTypes []map[string]string
	localTypes  map[string]string
	// localExt and memberExt hold the names whose declared type is an imported
	// library type, by its key (operators.go); memberExt parallels memberTypes.
	localExt  map[string]string
	memberExt []map[string]string
	// pkg is the file's package; extImports maps an imported library name to its
	// qualified name; wildcards are the packages imported with .*; scope shares
	// them with the operator notes (operators.go).
	pkg        string
	extImports map[string]string
	wildcards  []string
	// springStack parallels typeStack: what each enclosing type tells its methods
	// (spring.go). consts are the file's string constants, read once on demand.
	springStack []springScope
	consts      map[string]string
	constsRead  bool
	scope       *fileScope
	// extReceiver is set inside an extension function: the receiver's canonical
	// type name, "" when it is not the repository's (receivers.go).
	extReceiver string
	inExtension bool
	// scopeReceivers are the implicit receivers of the scope-function lambdas being
	// walked, innermost last: `with(viewModel) { load() }` calls viewModel's load.
	scopeReceivers []string
	// pending holds annotations the grammar split off the next top-level
	// declaration (misparsed.go).
	pending *pendingAnnotations
	// reactiveContext is true when the enclosing function is an RxJava / coroutine
	// Flow chain, so the ambiguous operators (map/flatMap/filter/…) are reactive
	// stream transforms — NOT per-element collection loops — and must not inflate
	// loop_depth.
	reactiveContext bool
}

// kotlinBodyMetrics accumulates per-function complexity signals during the single
// walkForCalls body traversal — mirrors the Go/Python/Ruby/Swift extractors.
type kotlinBodyMetrics struct {
	// typedCalls are the calls made on a receiver of declared type (receivers.go).
	typedCalls       []typedCall
	loopDepth        int             // max loop nesting depth
	scalingLoopDepth int             // max nesting depth counting only input-scaling loops
	loopCount        int             // number of loop constructs (syntactic + lambda iterators)
	decisions        int             // decision points (cyclomatic = 1 + decisions)
	callsInLoop      []string        // distinct call targets invoked at loop depth >= 1
	inLoopSeen       map[string]bool // dedup set for callsInLoop
	// callsInScalingLoop is the subset of callsInLoop made inside a loop that repeats a
	// non-constant number of times — the N+1 candidates. A call made only inside a
	// constant loop (`listOf(a, b).forEach { dao.insert(it) }`) runs a fixed number of
	// times and is excluded.
	callsInScalingLoop []string
	inScalingSeen      map[string]bool
	scalingCallDepth   map[string]int // deepest scaling nesting each of those is called at (calldepth.go)
	recursive          bool           // body directly calls the enclosing function
	// sawSuperSelf is set when the body calls super.<enclosingName>(). Such a method
	// is a framework/override that also makes a bare <enclosingName>(...) call to a
	// DIFFERENT same-named overload (a real self-call would be infinite recursion), so
	// its arity-matched bare self-call is delegation, not recursion — clear it.
	sawSuperSelf bool
}

// kotlinLoopClass partitions loops by how their iteration count relates to the
// function's input. The distinction matters because two different consumers read it:
// Big-O nesting depth cares whether the count grows with n, while N+1 detection cares
// whether the body runs more than a constant number of times. An infinite loop answers
// those two questions differently.
type kotlinLoopClass int

const (
	// kotlinLoopScaling — the iteration count grows with the input (`for (x in items)`,
	// `while (n > 0)`). Adds a factor of n; its calls are N+1 candidates.
	kotlinLoopScaling kotlinLoopClass = iota
	// kotlinLoopConstant — a compile-time-fixed count (`for (i in 0..2)`,
	// `listOf(a, b).forEach`). Adds no factor of n; its calls run a fixed number of
	// times and are not N+1 candidates.
	kotlinLoopConstant
	// kotlinLoopInfinite — `while (true)` / `do … while (true)`, exited by break/return.
	// Its trip count is driven by events or by walking a chain, not by the input size,
	// so it adds no factor of n — but the body still runs many times, so a per-iteration
	// query inside it IS an N+1 candidate (a parent-chain walk doing one SELECT per
	// level). Scaling and repeating are not the same property.
	kotlinLoopInfinite
)

// scales reports whether the loop contributes a factor of n to Big-O.
func (c kotlinLoopClass) scales() bool { return c == kotlinLoopScaling }

// repeats reports whether the loop body runs a non-constant number of times, so a call
// inside it is an N+1 candidate.
func (c kotlinLoopClass) repeats() bool { return c != kotlinLoopConstant }

// kotlinSyntacticLoopClass classifies a for/while/do-while statement.
func kotlinSyntacticLoopClass(node *sitter.Node, src []byte) kotlinLoopClass {
	switch kindOf(node) {
	case "for_statement":
		if kotlinConstantIterable(kotlinForCollection(node), src) {
			return kotlinLoopConstant
		}
	case "while_statement":
		// Named children are (condition, body).
		if kotlinIsTrueCondition(firstNamedChild(node), src) {
			return kotlinLoopInfinite
		}
	case "do_while_statement":
		// Named children are (body, condition) — the condition trails.
		if kotlinIsTrueCondition(lastNamedChild(node), src) {
			return kotlinLoopInfinite
		}
	}
	return kotlinLoopScaling
}

// kotlinForCollection returns the iterated expression of a `for (v in <expr>) { … }`:
// the first named child that is neither the loop variable nor the body.
func kotlinForCollection(node *sitter.Node) *sitter.Node {
	for i := uint(0); i < node.NamedChildCount(); i++ {
		switch c := node.NamedChild(i); kindOf(c) {
		case "variable_declaration", "multi_variable_declaration":
			continue
		case "block", "control_structure_body":
			return nil
		default:
			return c
		}
	}
	return nil
}

// kotlinIsTrueCondition reports whether a loop condition is the literal `true`. The
// Kotlin grammar parses `true` as an `identifier`, so this is a text match, not a node
// kind — and a named constant that merely happens to hold true (`while (RUNNING)`) is
// deliberately NOT matched.
func kotlinIsTrueCondition(cond *sitter.Node, src []byte) bool {
	if cond == nil {
		return false
	}
	if kindOf(cond) == "parenthesized_expression" && cond.NamedChildCount() > 0 {
		cond = cond.NamedChild(0)
	}
	return nodeText(cond, src) == "true"
}

// kotlinConstantIterable reports whether a `for … in <expr>` iterates a compile-time
// -fixed number of times: a literal integer range (`0..2`, `0 until 3`, `2 downTo 0`,
// `0..10 step 2`), a collection-literal factory call (`listOf(1, 2, 3)`), or an ALL-CAPS
// data constant (`STOP_CHARS`). A range with a variable endpoint (`0 until n`) or a
// mixed-case receiver (a var/property/parameter) scales with the input and is NOT
// constant. Mirrors pyIterableBounded / swiftBoundedForCollection.
func kotlinConstantIterable(it *sitter.Node, src []byte) bool {
	if it == nil {
		return false
	}
	switch kindOf(it) {
	case "range_expression": // 0..2
		return kotlinAllIntLiterals(it)
	case "infix_expression": // 0 until 3 · 2 downTo 0 · 0..10 step 2
		if it.NamedChildCount() != 3 {
			return false
		}
		left, op, right := it.NamedChild(0), nodeText(it.NamedChild(1), src), it.NamedChild(2)
		switch op {
		case "until", "downTo":
			return kotlinIsIntLiteral(left) && kotlinIsIntLiteral(right)
		case "step":
			return kotlinConstantIterable(left, src) && kotlinIsIntLiteral(right)
		}
		return false
	}
	return kotlinConstantBoundReceiver(it, src)
}

// kotlinConstantBoundReceiver reports whether an iterator's receiver holds a
// compile-time-fixed number of elements, so its lambda runs a fixed number of times
// regardless of the function's input: a collection-literal factory call
// (`listOf(a, b).forEach`), an ALL-CAPS data constant (`STOP_CHARS.forEach`, also
// through a type qualifier — `Screen.STOP_CHARS.forEach`), or a size-preserving chain
// (`listOf(1, 2).sorted().forEach`) unwrapped and re-checked. A mixed-case identifier is
// a var/property/parameter and is NOT constant — a local `val xs = listOf(1, 2)` is
// deliberately not folded, since the extractor does no constant propagation.
// Mirrors swiftConstantBoundReceiver.
func kotlinConstantBoundReceiver(recv *sitter.Node, src []byte) bool {
	if recv == nil {
		return false
	}
	switch kindOf(recv) {
	case "simple_identifier", "identifier":
		return isScreamingSnake(nodeText(recv, src))
	case "navigation_expression":
		// `Screen.STOP_CHARS` — the constant is the trailing member. This is also the
		// callee of a chain call (`listOf(1, 2).sorted()`), whose trailing member is the
		// chain method: unwrap to the chain's base and re-check.
		last := lastNamedChild(recv)
		if last == nil {
			return false
		}
		name := nodeText(last, src)
		if kotlinChainPreservesBound[name] {
			return kotlinConstantBoundReceiver(firstNamedChild(recv), src)
		}
		return isScreamingSnake(name)
	case "call_expression":
		callee := firstNamedChild(recv)
		if callee == nil {
			return false
		}
		if kindOf(callee) == "navigation_expression" {
			// A trailing size-preserving chain method: unwrap and re-check its base.
			return kotlinConstantBoundReceiver(callee, src)
		}
		return kotlinCollectionLiteralCall(recv, callee, src)
	}
	return false
}

// kotlinCollectionLiteralFactories build a collection whose element count is the
// literal argument count.
var kotlinCollectionLiteralFactories = map[string]bool{
	"listOf": true, "listOfNotNull": true, "mutableListOf": true, "arrayListOf": true,
	"setOf": true, "mutableSetOf": true, "sortedSetOf": true, "hashSetOf": true,
	"mapOf": true, "mutableMapOf": true, "hashMapOf": true, "linkedMapOf": true,
	"arrayOf": true, "sequenceOf": true,
	"intArrayOf": true, "longArrayOf": true, "shortArrayOf": true, "byteArrayOf": true,
	"floatArrayOf": true, "doubleArrayOf": true, "booleanArrayOf": true, "charArrayOf": true,
	"emptyList": true, "emptySet": true, "emptyMap": true,
}

// kotlinChainPreservesBound are methods that cannot grow a collection, so a bounded
// receiver stays bounded through them.
var kotlinChainPreservesBound = map[string]bool{
	"sorted": true, "sortedDescending": true, "reversed": true, "asReversed": true,
	"toList": true, "toSet": true, "toTypedArray": true, "asSequence": true,
	"asIterable": true, "distinct": true, "shuffled": true, "filterNotNull": true,
	"withIndex": true,
}

// kotlinCollectionLiteralCall reports whether call is `listOf(a, b, c)` and friends.
// A spread argument (`listOf(*xs)`) makes the element count data-derived, so it is not
// a literal.
func kotlinCollectionLiteralCall(call, callee *sitter.Node, src []byte) bool {
	if !kotlinCollectionLiteralFactories[nodeText(callee, src)] {
		return false
	}
	args := findChildByKind(call, "value_arguments")
	if args == nil {
		return true // `emptyList()` parsed without an argument list
	}
	for i := uint(0); i < args.NamedChildCount(); i++ {
		if strings.HasPrefix(nodeText(args.NamedChild(i), src), "*") {
			return false
		}
	}
	return true
}

func kotlinIsIntLiteral(n *sitter.Node) bool {
	return n != nil && (kindOf(n) == "integer_literal" || kindOf(n) == "number_literal")
}

// kotlinAllIntLiterals reports whether every named child of a range is an int literal.
func kotlinAllIntLiterals(n *sitter.Node) bool {
	if n.NamedChildCount() == 0 {
		return false
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if !kotlinIsIntLiteral(n.NamedChild(i)) {
			return false
		}
	}
	return true
}

// isScreamingSnake reports whether s is SCREAMING_SNAKE_CASE — only uppercase letters,
// digits, and underscores, with at least one letter (`STOP_CHARS`, `MAX_RETRIES`). A
// data constant with a fixed element count, unlike a mixed-case property (`ratings`)
// whose `.forEach` is not bounded.
func isScreamingSnake(s string) bool {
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

// kotlinIterators are higher-order methods whose lambda runs once per element —
// i.e. a loop. A trailing lambda on a method NOT in this set (runBlocking, launch,
// withContext, let/also/apply/run/with) runs once and is not treated as a loop.
// Aggregate-or-iterate names (count/any/first…) are safe to include because a
// trailing lambda must be present before any of these counts as a loop.
var kotlinIterators = map[string]bool{
	"map": true, "mapNotNull": true, "mapIndexed": true, "flatMap": true,
	"forEach": true, "forEachIndexed": true, "onEach": true,
	"filter": true, "filterNot": true, "filterIndexed": true,
	"fold": true, "reduce": true, "sumOf": true, "count": true,
	"any": true, "all": true, "none": true, "find": true, "first": true,
	"firstOrNull": true, "last": true, "lastOrNull": true, "single": true,
	"sortedBy": true, "sortedByDescending": true, "groupBy": true,
	"associate": true, "associateBy": true, "associateWith": true,
	"partition": true, "maxByOrNull": true, "minByOrNull": true,
	"maxOfOrNull": true, "minOfOrNull": true, "takeWhile": true, "dropWhile": true,
}

// kotlinCheapMethods are obviously-cheap methods that are not I/O. No-arg-ish
// instance calls to these inside loops are not recorded in calls_in_loop, keeping
// it focused (the analyzer's keyword gate is the real precision filter).
var kotlinCheapMethods = map[string]bool{
	"toString": true, "let": true, "also": true, "apply": true, "run": true,
	"with": true, "takeIf": true, "takeUnless": true, "size": true, "count": true,
	"isEmpty": true, "isNotEmpty": true, "length": true, "first": true, "last": true,
	"keys": true, "values": true, "trim": true, "trimEnd": true, "trimStart": true,
	"uppercase": true, "lowercase": true, "toInt": true, "toLong": true,
	"toDouble": true, "toFloat": true, "add": true, "append": true, "contains": true,
	"plus": true, "joinToString": true, "indexOf": true, "hashCode": true, "equals": true,
}

// kotlinReactiveOps are the iterator names that are ALSO RxJava / coroutine-Flow
// stream operators. In a reactive function (see reactiveContext) their lambda runs
// per emission of a stream, not per element of an in-memory collection, so they must
// not be counted as loops — that was the largest source of false O(n²)/O(n³) findings
// on this RxJava-heavy codebase (a `Single.flatMap { … .map { } }` is not nested
// iteration). Collection-only iterators (forEach, groupBy, sortedBy, …) are absent
// here and stay loops even in a reactive function.
var kotlinReactiveOps = map[string]bool{
	"map": true, "mapNotNull": true, "flatMap": true,
	"filter": true, "filterNot": true, "fold": true, "reduce": true, "onEach": true,
}

// kotlinReactiveMarkers are RxJava / Flow operators that appear (as source text) only
// in reactive chains, never in plain collection code — their presence in a function
// body identifies it as a reactive context. Matched as substrings of the body source.
var kotlinReactiveMarkers = []string{
	"subscribeOn", "observeOn", "applySchedulers", "andThen", "blockingGet",
	"flatMapCompletable", "flatMapSingle", "flatMapObservable", "flatMapMaybe",
	"doOnSuccess", "doAfterSuccess", "doOnNext", "doOnError", "doOnComplete",
	".subscribe(", "toSingle", "toObservable", "toFlowable", "toMaybe",
	"flowOn", ".collect(", ".collectLatest(", "stateIn", "shareIn", "launchIn", "asFlow",
}

// reactiveReturnTypes are the reactive stream types a function returns when its whole
// body is a reactive chain — a high-confidence signal independent of body markers.
var reactiveReturnTypes = []string{
	"Single<", "Observable<", "Maybe<", "Flowable<", "Completable", "Flow<",
	"Single ", "Completable ", // trailing forms before a where/newline
}

// detectReactiveContext reports whether a function body is an RxJava / Flow chain,
// from its declared return type or the reactive operators used in its body.
func detectReactiveContext(returnType, bodyText string) bool {
	for _, rt := range reactiveReturnTypes {
		if strings.HasPrefix(returnType, rt) || returnType == strings.TrimRight(rt, "< ") {
			return true
		}
	}
	for _, m := range kotlinReactiveMarkers {
		if strings.Contains(bodyText, m) {
			return true
		}
	}
	return false
}

// kotlinCallArgCount returns the number of value arguments of a call_expression node,
// used to distinguish a genuine self-recursive call from a same-named-overload call.
func kotlinCallArgCount(callExpr *sitter.Node) int {
	args := findChildByKind(callExpr, "value_arguments")
	if args == nil {
		return 0
	}
	n := 0
	for i := uint(0); i < uint(args.ChildCount()); i++ {
		if kindOf(args.Child(i)) == "value_argument" {
			n++
		}
	}
	return n
}

// recordCallMetrics notes a resolved call target against the current function's
// complexity metrics: flags direct recursion and records calls made inside loops.
// argCount is the call's value-argument count; recursion is flagged only when it
// matches the enclosing function's parameter count, so a call to a same-named overload
// (updateItem(neighbour) → updateItem(i, neighbour)) is not mistaken for self-recursion.
func (w *astWalker) recordCallMetrics(target string, argCount int) {
	if w.metrics == nil || target == "" {
		return
	}
	if (target == w.selfShort || target == w.selfName || target == "this."+w.selfShort) &&
		argCount == w.selfParams {
		w.metrics.recursive = true
	}
	w.recordInLoopCall(target)
}

// recordInLoopCall adds a target to calls_in_loop (deduped) when inside a loop,
// without the recursion check — used for raw instance-method names whose name must
// not be mistaken for self-recursion. A target inside a loop that repeats a
// non-constant number of times is additionally recorded as an N+1 candidate.
func (w *astWalker) recordInLoopCall(target string) {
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
	if w.repeatDepth == 0 {
		return
	}
	if w.metrics.inScalingSeen == nil {
		w.metrics.inScalingSeen = make(map[string]bool)
	}
	w.metrics.scalingCallDepth = noteCallDepth(w.metrics.scalingCallDepth, target, w.scalingLoopDepth)
	if !w.metrics.inScalingSeen[target] {
		w.metrics.inScalingSeen[target] = true
		w.metrics.callsInScalingLoop = append(w.metrics.callsInScalingLoop, target)
	}
}

// pushLoop / popLoop enter and leave a loop body, maintaining the three nesting
// counters. Every loop bumps loopDepth; only an input-scaling one bumps
// scalingLoopDepth; every non-constant one bumps repeatDepth.
func (w *astWalker) pushLoop(class kotlinLoopClass) {
	w.loopDepth++
	if class.scales() {
		w.scalingLoopDepth++
	}
	if class.repeats() {
		w.repeatDepth++
	}
}

func (w *astWalker) popLoop(class kotlinLoopClass) {
	w.loopDepth--
	if class.scales() {
		w.scalingLoopDepth--
	}
	if class.repeats() {
		w.repeatDepth--
	}
}

func (w *astWalker) pushType(name string, methods map[string]bool) {
	w.typeStack = append(w.typeStack, name)
	w.springStack = append(w.springStack, springScope{})
	w.methodStack = append(w.methodStack, methods)
	w.memberTypes = append(w.memberTypes, make(map[string]string))
	w.memberExt = append(w.memberExt, make(map[string]string))
}

func (w *astWalker) popType() {
	w.typeStack = w.typeStack[:len(w.typeStack)-1]
	w.springStack = w.springStack[:len(w.springStack)-1]
	w.methodStack = w.methodStack[:len(w.methodStack)-1]
	w.memberTypes = w.memberTypes[:len(w.memberTypes)-1]
	w.memberExt = w.memberExt[:len(w.memberExt)-1]
}

// enclosingType returns the dotted path of enclosing type names (e.g. "Outer.Inner"),
// or "" when not inside a type.
func (w *astWalker) enclosingType() string {
	return strings.Join(w.typeStack, ".")
}

// currentMethods returns the set of method names declared in the innermost
// enclosing type, or nil when not inside a type.
func (w *astWalker) currentMethods() map[string]bool {
	if len(w.methodStack) == 0 {
		return nil
	}
	return w.methodStack[len(w.methodStack)-1]
}

// qualify prepends the enclosing type path to a declaration's name when inside a
// type, producing the canonical "<Type>.<name>" suffix; at top level it returns
// name unchanged.
func (w *astWalker) qualify(name string) string {
	if t := w.enclosingType(); t != "" {
		return t + "." + name
	}
	return name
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

func (w *astWalker) walkSourceFile(root *sitter.Node) {
	for i := uint(0); i < uint(root.ChildCount()); i++ {
		child := root.Child(i)
		switch kindOf(child) {
		case "package_header":
			// no fact emitted; package is implied by `dir`
			if q := findChildByKind(child, "qualified_identifier"); q != nil {
				w.pkg = nodeText(q, w.src)
			}
		case "import":
			w.handleImport(child)
		case "class_declaration":
			w.handleClassDeclaration(child)
		case "object_declaration":
			w.handleObjectDeclaration(child)
		case "function_declaration":
			w.handleFunctionDeclaration(child)
		case "property_declaration":
			w.handlePropertyDeclaration(child)
		case "type_alias":
			w.handleTypeAlias(child)
		case "annotated_expression":
			before := len(w.out)
			w.handleMisparsedDeclaration(child)
			// A function the shapes above do not cover: parsed alone, it is one.
			if len(w.out) == before && w.recoverMisreadDeclaration(child) {
				w.pending = nil
			}
			continue
		case "assignment":
			w.recoverMisreadDeclaration(child)
		}
		// Split-off annotations belong to the declaration right after them.
		if k := kindOf(child); k != "line_comment" && k != "block_comment" {
			w.pending = nil
		}
	}
}

func (w *astWalker) handleImport(node *sitter.Node) {
	qid := findChildByKind(node, "qualified_identifier")
	if qid == nil {
		return
	}
	importPath := nodeText(qid, w.src)
	w.noteDIImport(importPath, strings.HasSuffix(strings.TrimSpace(nodeText(node, w.src)), ".*")) // metro.go
	resolved, isExternal := resolveKotlinImport(importPath, w.packageIndex, w.declaredNames, w.sourceRoot, w.basePackage)
	importSource := "internal"
	if isExternal {
		importSource = "external"
	}
	w.out = append(w.out, facts.Fact{
		Kind: facts.KindDependency,
		Name: w.dir + " -> " + resolved,
		File: w.relFile,
		Line: int(node.StartPosition().Row) + 1,
		Props: map[string]any{
			"language": "kotlin",
			"source":   importSource,
		},
		Relations: []facts.Relation{
			{Kind: facts.RelImports, Target: resolved},
		},
	})

	if strings.HasSuffix(strings.TrimSpace(nodeText(node, w.src)), ".*") {
		w.wildcards = append(w.wildcards, importPath) // operators.go
	}

	// Record the imported simple name so bare calls to imported top-level
	// functions can be resolved to a canonical fact name.
	simple := importPath
	if i := strings.LastIndex(importPath, "."); i >= 0 {
		simple = importPath[i+1:]
	}
	if simple == "" || simple == "*" {
		return // wildcard imports carry no simple name to resolve
	}
	if w.importMap == nil {
		w.importMap = make(map[string]string)
	}
	if isExternal {
		// Imported, but the target lives in an external dependency — no local
		// fact will match, so record the empty sentinel to suppress the edge.
		w.importMap[simple] = ""
		if w.extImports == nil {
			w.extImports = make(map[string]string)
		}
		w.extImports[simple] = importPath
	} else {
		w.importMap[simple] = symbolNameFromResolvedPath(resolved)
	}
}

// symbolNameFromResolvedPath converts a "/"-separated resolved import path (e.g.
// "src/util/helper") into the canonical symbol fact name "<dir>.<name>" (e.g.
// "src/util.helper") used by declaration facts.
func symbolNameFromResolvedPath(resolved string) string {
	if i := strings.LastIndex(resolved, "/"); i >= 0 {
		return resolved[:i] + "." + resolved[i+1:]
	}
	return resolved
}

func (w *astWalker) handleClassDeclaration(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)

	modifiers := findChildByKind(node, "modifiers")
	modifierText := ""
	annotations := []string{}
	if modifiers != nil {
		modifierText = nodeText(modifiers, w.src)
		annotations = annotationNames(modifiers, w.src)
	}
	split := w.takePendingAnnotations()
	if split != nil {
		annotations = append(annotations, split.names...)
	}

	// `class` vs `interface` — keyword sits as an anonymous child between modifiers and name.
	keyword := "class"
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if kindOf(c) == "interface" || (!c.IsNamed() && nodeText(c, w.src) == "interface") {
			keyword = "interface"
			break
		}
	}

	supertypes := supertypesFromDelegationSpecifiers(node, w.src)

	symbolKind := facts.SymbolClass
	if keyword == "interface" {
		symbolKind = facts.SymbolInterface
	}
	exported := !privateOrInternalRe.MatchString(modifierText)

	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": symbolKind,
			"exported":    exported,
			"language":    "kotlin",
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: w.dir},
		},
	}
	if doc := kotlinDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}

	if strings.Contains(modifierText, "data") {
		f.SetProp("data_class", true)
	}
	if strings.Contains(modifierText, "sealed") {
		f.SetProp("sealed", true)
		// A sealed class/interface is non-instantiable — its subclasses are the
		// concrete types — so it is an abstraction in Martin's sense. Mark it
		// abstract so package-metrics abstractness (A) counts it, matching how
		// interfaces and `abstract` classes are treated. (For a sealed interface
		// this is redundant with symbol_kind=interface but harmless.)
		f.SetProp("abstract", true)
	}
	if strings.Contains(modifierText, "enum") {
		f.SetProp("enum", true)
	}
	if strings.Contains(modifierText, "abstract") {
		f.SetProp("abstract", true)
	}
	if strings.Contains(modifierText, "annotation") {
		f.SetProp("annotation_class", true)
		markSpringEntryMeta(&f, annotations)
	}

	for _, st := range supertypeNames(supertypes) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImplements, Target: st})
	}
	if cands := w.superCandidates(supertypes); len(cands) > 0 {
		f.SetProp(propSuperCandidates, cands)
	}

	w.addDIContainerProps(&f, annotations)
	if w.isAndroid {
		// addAndroidProps uses the raw supertype clause text; reconstruct as a comma-joined
		// string so its supertypeMatches helper continues to work.
		addAndroidProps(&f, name, annotations, strings.Join(supertypeNames(supertypes), ", "))
		if sf := detectRoomStorage(name, annotations, w.relFile, int(node.StartPosition().Row)+1, w.dir); sf != nil {
			w.out = append(w.out, *sf)
		}
	}
	w.addSpringProps(&f, symbolKind, annotations, supertypeNames(supertypes)) // spring.go

	// Push this class as the current owner so any constructor calls / @Inject params
	// found while walking its primary constructor + body attach back to it.
	w.out = append(w.out, f)
	w.pushOwner(len(w.out) - 1)
	w.noteAnnotationRefs(modifiers)
	w.noteSplitAnnotations(split)

	// Enter the type scope: nested methods/classes are named "<dir>.<Type>.<...>",
	// and bare same-class calls resolve against this class's declared method names.
	body := findChildByKind(node, "class_body")
	if body == nil {
		body = findChildByKind(node, "enum_class_body")
	}
	w.pushType(name, collectMethodNames(body, w.src))
	w.setSpringScope(&f, modifiers, split) // spring.go
	w.bindMembers(node)
	w.recordMemberTypes()

	// Primary constructor parameters → RelInjects when @Inject is on the class,
	// on the primary constructor itself (e.g., `class Foo @Inject constructor(...)`),
	// or directly on the parameter.
	classInjected := containsAnnotation(annotations, "Inject")
	if pc := findChildByKind(node, "primary_constructor"); pc != nil {
		if pcMods := findChildByKind(pc, "modifiers"); pcMods != nil {
			if containsAnnotation(annotationNames(pcMods, w.src), "Inject") {
				classInjected = true
			}
		}
		w.handleClassParameters(pc, classInjected)
	}

	// Walk class body for constructor calls (e.g., property initializers, init blocks,
	// method bodies). Calls discovered here attribute to the enclosing class symbol.
	if body != nil {
		w.walkForCalls(body)
	}

	// Also walk the delegation_specifiers — a `: Base(npeEntity(id))` supertype clause
	// can contain calls in its constructor arguments that would otherwise be missed.
	// The base type is a constructor_invocation (not a call_expression), so walking
	// here credits the argument calls without double-counting the base type, which is
	// already recorded as an implements edge.
	if ds := findChildByKind(node, "delegation_specifiers"); ds != nil {
		w.walkForCalls(ds)
	}

	w.popType()
	w.popOwner()
}

func (w *astWalker) handleObjectDeclaration(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)

	modifiers := findChildByKind(node, "modifiers")
	modifierText := ""
	annotations := []string{}
	if modifiers != nil {
		modifierText = nodeText(modifiers, w.src)
		annotations = annotationNames(modifiers, w.src)
	}
	split := w.takePendingAnnotations()
	if split != nil {
		annotations = append(annotations, split.names...)
	}

	supertypes := supertypesFromDelegationSpecifiers(node, w.src)
	exported := !privateOrInternalRe.MatchString(modifierText)

	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + w.qualify(name),
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolClass,
			"exported":    exported,
			"language":    "kotlin",
			"object":      true,
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: w.dir},
		},
	}
	if doc := kotlinDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	for _, st := range supertypeNames(supertypes) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImplements, Target: st})
	}
	if cands := w.superCandidates(supertypes); len(cands) > 0 {
		f.SetProp(propSuperCandidates, cands)
	}
	w.addDIContainerProps(&f, annotations)
	if w.isAndroid {
		addAndroidProps(&f, name, annotations, strings.Join(supertypeNames(supertypes), ", "))
	}

	w.out = append(w.out, f)
	w.pushOwner(len(w.out) - 1)
	w.noteAnnotationRefs(modifiers)
	w.noteSplitAnnotations(split)
	body := findChildByKind(node, "class_body")
	w.pushType(name, collectMethodNames(body, w.src))
	w.bindMembers(node)
	w.recordMemberTypes()
	if body != nil {
		w.walkForCalls(body)
	}
	// Walk supertype constructor arguments (`object Foo : Base(bar())`), as in
	// handleClassDeclaration — the base type stays an implements edge, its argument
	// calls are credited here.
	if ds := findChildByKind(node, "delegation_specifiers"); ds != nil {
		w.walkForCalls(ds)
	}
	w.popType()
	w.popOwner()
}

func (w *astWalker) handleFunctionDeclaration(node *sitter.Node) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)

	modifiers := findChildByKind(node, "modifiers")
	modifierText := ""
	annotations := []string{}
	if modifiers != nil {
		modifierText = nodeText(modifiers, w.src)
		annotations = annotationNames(modifiers, w.src)
	}
	split := w.takePendingAnnotations()
	if split != nil {
		annotations = append(annotations, split.names...)
	}
	exported := !privateOrInternalRe.MatchString(modifierText)

	// A `fun` declared inside a class/object is a method, not a free function
	// (parity with the Go/Java extractors, which set SymbolMethod for members).
	// This keeps member functions out of the high-confidence orphan bucket, which
	// is reserved for plain functions whose incoming calls are reliably tracked as
	// edges — member functions are reached via receiver dispatch, overrides, and
	// reflection, which are not.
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
			"exported":    exported,
			"language":    "kotlin",
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: w.dir},
		},
	}
	if doc := kotlinDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}
	// When declared inside a class/object, record the enclosing type as the
	// receiver (parity with Go/TypeScript method facts).
	if len(w.typeStack) > 0 {
		f.SetProp("receiver", w.typeStack[len(w.typeStack)-1])
	}
	// An `override` is dispatched polymorphically — Android/framework lifecycle
	// callbacks (onCreate, onBind, …) and interface implementations are invoked
	// through the supertype, never by the override's own literal name, so it must
	// not be reported as an orphan.
	if strings.Contains(modifierText, "override") {
		f.SetProp("override", true)
	}
	// Dagger/Hilt @Provides / @Binds methods are invoked reflectively by the DI
	// container, never by name.
	if containsAnnotation(annotations, "Provides") || containsAnnotation(annotations, "Binds") {
		f.SetProp("di_provider", true)
	}
	if strings.Contains(modifierText, "suspend") {
		f.SetProp("suspend", true)
	}
	if w.isAndroid && containsAnnotation(annotations, "Composable") {
		f.SetProp("android_component", "composable")
		f.SetProp("framework", "android")
	}
	// Direct I/O leaf: a Retrofit endpoint (@GET/@POST/…) or a Room DAO operation
	// (@Query/@Insert/@Update/@Delete/…) is a real network/DB round-trip. Marking it
	// performs_io lets analyze_performance flag a per-iteration call to it as a genuine
	// N+1 (and rank it high) via the method's real I/O identity — a precise signal that
	// does not depend on the cross-language keyword guess.
	if kotlinIODirectFromAnnotations(annotations) {
		f.SetProp("io_direct", true)
		f.SetProp("performs_io", true)
	}
	owner := ""
	if len(w.typeStack) > 0 {
		owner = strings.TrimSuffix(f.Name, "."+name)
	}
	if t := w.functionReturnType(node, owner); t != "" {
		f.SetProp(propReturnType, t)
	}
	w.noteOperatorDecl(&f, node, modifierText)
	w.springMethod(&f, modifiers, annotations, int(node.StartPosition().Row)+1) // spring.go
	w.jmhMethod(&f, annotations)                                                // jmh.go

	w.out = append(w.out, f)
	ownerIdx := len(w.out) - 1
	w.pushOwner(ownerIdx)
	w.noteAnnotationRefs(modifiers)
	w.noteSplitAnnotations(split)
	// Set up per-function complexity tracking. walkForCalls is re-entrant (it
	// dispatches nested function_declarations back here), so save and restore the
	// outer state rather than clearing it.
	savedMetrics, savedDepth := w.metrics, w.loopDepth
	savedScaling, savedRepeat := w.scalingLoopDepth, w.repeatDepth
	savedName, savedShort := w.selfName, w.selfShort
	savedParams, savedReactive := w.selfParams, w.reactiveContext
	savedParamNames, savedScopes := w.selfParamNames, w.loopScopes
	w.loopScopes = nil
	w.metrics = &kotlinBodyMetrics{}
	savedLocals, savedLocalExt := w.localTypes, w.localExt
	w.localTypes, w.localExt = make(map[string]string), make(map[string]string)
	if savedLocals != nil {
		// A local function, or a method of a local object, sees the locals around it.
		w.localTypes, w.localExt = maps.Clone(savedLocals), maps.Clone(savedLocalExt)
	}
	savedExt, savedInExt := w.extReceiver, w.inExtension
	defer func() {
		w.localTypes, w.extReceiver, w.inExtension = savedLocals, savedExt, savedInExt
		w.localExt = savedLocalExt
	}()
	w.extReceiver, w.inExtension = w.extensionReceiver(node)
	w.bindParameters(node)
	w.noteSignatureTypes(node)
	w.loopDepth = 0
	w.scalingLoopDepth, w.repeatDepth = 0, 0
	w.selfName = f.Name
	w.selfShort = name
	w.selfParams = kotlinParamCount(node)
	w.selfParamNames = kotlinParamNames(node, w.src)
	body := findChildByKind(node, "function_body")
	bodyText := ""
	if body != nil {
		bodyText = nodeText(body, w.src)
	}
	w.reactiveContext = detectReactiveContext(kotlinReturnType(node, w.src), bodyText)
	if body != nil {
		w.walkForCalls(body)
	}
	// Default parameter values (`fun f(x: T = helper())`) live outside the function
	// body, but their calls run when the function is invoked without that argument —
	// walk them under this function as owner so the referenced helper isn't
	// mis-reported as unused. (Class-constructor param defaults are already walked in
	// handleClassParameters.)
	if params := findChildByKind(node, "function_value_parameters"); params != nil {
		w.walkForCalls(params)
	}
	m := w.metrics
	props := w.out[ownerIdx].Props
	if len(m.typedCalls) > 0 {
		props[propTypedCalls] = m.typedCalls
	}
	props["cyclomatic"] = 1 + m.decisions
	if m.loopDepth > 0 {
		props["loop_depth"] = m.loopDepth
		// Emit the scaling depth (constant and infinite loops discounted) alongside —
		// even when 0 — so the consumer distinguishes "all loops discounted" from
		// "signal absent". perf.funcInfo.HasScalingDepth is keyed on the prop's
		// PRESENCE, and its absence falls back to the raw loop_depth.
		props["scaling_loop_depth"] = m.scalingLoopDepth
	}
	if m.loopCount > 0 {
		props["loop_count"] = m.loopCount
	}
	if len(m.callsInLoop) > 0 {
		props["calls_in_loop"] = m.callsInLoop
		// Likewise emitted even when EMPTY: an omitted key means "this extractor never
		// computed the subset" and makes perf.scalingLoopCalls() fall back to the
		// unfiltered calls_in_loop — silently defeating the discount in exactly the case
		// it exists for (every in-loop call sitting inside a constant loop).
		if m.callsInScalingLoop == nil {
			m.callsInScalingLoop = []string{}
		}
		props["calls_in_scaling_loop"] = m.callsInScalingLoop
		props["calls_in_scaling_loop_depth"] = callDepths(m.callsInScalingLoop, m.scalingCallDepth)
	}
	// A body that calls super.<self>() is a framework override delegating to a
	// same-named overload, not genuine recursion — the arity-matched bare self-call is
	// delegation (a true self-call would be infinite recursion). Clear the flag.
	if m.recursive && !m.sawSuperSelf {
		props["recursive_self"] = true
	}
	w.metrics, w.loopDepth = savedMetrics, savedDepth
	w.scalingLoopDepth, w.repeatDepth = savedScaling, savedRepeat
	w.selfName, w.selfShort = savedName, savedShort
	w.selfParams, w.reactiveContext = savedParams, savedReactive
	w.selfParamNames, w.loopScopes = savedParamNames, savedScopes
	w.popOwner()
}

// kotlinParamCount returns the declared parameter count of a function_declaration.
func kotlinParamCount(node *sitter.Node) int {
	params := findChildByKind(node, "function_value_parameters")
	if params == nil {
		return 0
	}
	n := 0
	for i := uint(0); i < uint(params.ChildCount()); i++ {
		if kindOf(params.Child(i)) == "parameter" {
			n++
		}
	}
	return n
}

// kotlinParamNames returns a function's declared parameter names.
func kotlinParamNames(node *sitter.Node, src []byte) map[string]bool {
	params := findChildByKind(node, "function_value_parameters")
	if params == nil {
		return nil
	}
	var out map[string]bool
	for i := uint(0); i < uint(params.ChildCount()); i++ {
		p := params.Child(i)
		if kindOf(p) != "parameter" {
			continue
		}
		// The parameter's name is its first identifier; the type follows it.
		for j := uint(0); j < uint(p.ChildCount()); j++ {
			if kotlinIsIdentifier(p.Child(j)) {
				if out == nil {
					out = make(map[string]bool)
				}
				out[nodeText(p.Child(j), src)] = true
				break
			}
		}
	}
	return out
}

// kotlinIsIdentifier accepts both names the grammar has used for a plain identifier.
func kotlinIsIdentifier(n *sitter.Node) bool {
	k := kindOf(n)
	return k == "identifier" || k == "simple_identifier"
}

// kotlinNotSelfCall is an argument count no function has, standing in for the
// real one when a call is proven not to be the enclosing function calling itself.
const kotlinNotSelfCall = -1

// kotlinCallNamesForeignParam reports whether a call passes an argument by a name
// the enclosing function does not declare, which makes it a call to a different
// function however the name and the arity line up.
//
// The arity check alone reads every Gradle convention plugin as recursive:
//
//	override fun apply(target: Project) {
//	    with(target) { apply(plugin = "com.android.library") }
//	}
//
// One argument each, same name, and the inner one is Project.apply, reached through
// the `with` receiver. `plugin` is not a parameter of the outer function, so it
// cannot be the callee. An unnamed call stays as it was.
func kotlinCallNamesForeignParam(callExpr *sitter.Node, params map[string]bool, src []byte) bool {
	args := findChildByKind(callExpr, "value_arguments")
	if args == nil {
		return false
	}
	for i := uint(0); i < uint(args.ChildCount()); i++ {
		a := args.Child(i)
		if kindOf(a) != "value_argument" {
			continue
		}
		// A named argument is `name = expr`: an identifier directly followed by "=".
		for j := uint(0); j+1 < uint(a.ChildCount()); j++ {
			if kotlinIsIdentifier(a.Child(j)) && kindOf(a.Child(j+1)) == "=" {
				if !params[nodeText(a.Child(j), src)] {
					return true
				}
				break
			}
		}
	}
	return false
}

// kotlinReturnType returns the source text of a function's declared return type, or ""
// when it has none. The return type is the named child that sits after the value
// parameters and before the function body (a user_type, nullable_type, etc.).
func kotlinReturnType(node *sitter.Node, src []byte) string {
	seenParams := false
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		switch kindOf(c) {
		case "function_value_parameters":
			seenParams = true
		case "function_body", "modifiers", "type_parameters", "type_constraints":
			// not a return type
		default:
			if seenParams && c.IsNamed() {
				return nodeText(c, src)
			}
		}
	}
	return ""
}

func (w *astWalker) handlePropertyDeclaration(node *sitter.Node) {
	// Find variable_declaration child; first identifier inside it is the name.
	vd := findChildByKind(node, "variable_declaration")
	if vd == nil {
		return
	}
	nameNode := findFirstIdentifier(vd, w.src)
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)
	if name == "_" {
		return
	}

	modifiers := findChildByKind(node, "modifiers")
	modifierText := ""
	if modifiers != nil {
		modifierText = nodeText(modifiers, w.src)
	}
	exported := !privateOrInternalRe.MatchString(modifierText)

	// val => constant, var => variable.
	symbolKind := facts.SymbolVariable
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if !c.IsNamed() && nodeText(c, w.src) == "val" {
			symbolKind = facts.SymbolConstant
			break
		}
	}

	f := facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + name,
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": symbolKind,
			"exported":    exported,
			"language":    "kotlin",
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: w.dir},
		},
	}
	if doc := kotlinDoc(node, w.src); doc != "" {
		facts.SetDoc(&f, doc)
	}

	w.noteValueType(&f, node)
	w.out = append(w.out, f)
	w.pushOwner(len(w.out) - 1)
	// Property initializer may contain a constructor call.
	w.walkForCalls(node)
	w.popOwner()
}

func (w *astWalker) handleTypeAlias(node *sitter.Node) {
	nameNode := node.ChildByFieldName("type")
	if nameNode == nil {
		return
	}
	name := nodeText(nameNode, w.src)

	modifiers := findChildByKind(node, "modifiers")
	modifierText := ""
	if modifiers != nil {
		modifierText = nodeText(modifiers, w.src)
	}
	exported := !privateOrInternalRe.MatchString(modifierText)

	w.out = append(w.out, facts.Fact{
		Kind:    facts.KindSymbol,
		Name:    w.dir + "." + name,
		File:    w.relFile,
		Line:    int(node.StartPosition().Row) + 1,
		EndLine: tsutil.EndLine(node),
		Props: map[string]any{
			"symbol_kind": facts.SymbolType,
			"exported":    exported,
			"language":    "kotlin",
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: w.dir},
		},
	})
	f := &w.out[len(w.out)-1]
	if doc := kotlinDoc(node, w.src); doc != "" {
		facts.SetDoc(f, doc)
	}
	if ut := namedType(firstTypeChild(node)); ut != nil {
		if segs := kotlinTypeSegments(ut, w.src); len(segs) > 0 {
			if cands := w.superCandidates([][]string{segs}); len(cands) > 0 {
				f.SetProp(propAliasOf, cands[0])
			}
		}
	}
}

// handleClassParameters walks the primary_constructor's parameters and emits
// RelInjects edges from the enclosing class to each parameter's type when the
// class is annotated @Inject or the parameter itself carries @Inject.
//
// It also walks each parameter's default-value expression for constructor calls,
// so `private val x: Foo = Foo()` attributes a RelInstantiates Foo edge to the class.
func (w *astWalker) handleClassParameters(pc *sitter.Node, classInjected bool) {
	cps := findChildByKind(pc, "class_parameters")
	if cps == nil {
		return
	}
	owner := w.currentOwner()
	if owner == noOwner {
		return
	}
	for i := uint(0); i < uint(cps.ChildCount()); i++ {
		cp := cps.Child(i)
		if kindOf(cp) != "class_parameter" {
			continue
		}
		paramInjected := classInjected
		if mods := findChildByKind(cp, "modifiers"); mods != nil {
			if containsAnnotation(annotationNames(mods, w.src), "Inject") {
				paramInjected = true
			}
		}
		// Resolve the parameter type. `type` is inlined (supertype rule), so
		// look for one of its concrete child kinds.
		if paramInjected {
			for _, name := range w.injectedTypes(firstTypeChild(cp)) {
				w.relate(owner, facts.RelInjects, name)
			}
		}
		// Walk default expression (anything after `=`) for constructor calls.
		w.walkForCalls(cp)
	}
}

// walkForCalls recursively scans the subtree for call_expression and
// constructor_invocation nodes, emitting RelInstantiates on the current owner
// when the callee identifier looks like a type name (starts with uppercase).
func (w *astWalker) walkForCalls(node *sitter.Node) {
	if node == nil {
		return
	}
	kind := kindOf(node)
	if kind == "property_declaration" && w.localTypes != nil {
		w.bindProperty(w.localTypes, w.localExt, node)
	}
	if w.localTypes != nil {
		if leave := w.enterScope(node, kind); leave != nil { // values.go
			defer leave()
		}
	}
	w.noteValueRef(node)
	w.noteOperatorUse(node, kind)
	if kind == "string_literal" {
		w.noteNamedClass(node)
	}

	// A lambda is a deferred scope: its body runs when the lambda is invoked, NOT
	// per-iteration of the enclosing loops — so reset the loop depth for its
	// subtree (e.g. a click handler defined inside a `forEach { … }` must not be
	// counted as a per-iteration call). The iterator's OWN lambda is handled in the
	// call_expression branch (its body walks at +1).
	// A local initialised from the current element is still the current element:
	// `val deps = config.dependencies ?: emptyList()` puts `deps` one step from it.
	if kind == "property_declaration" && len(w.loopScopes) > 0 && node.NamedChildCount() >= 2 {
		if kotlinReachedThroughElement(lastNamedChild(node), w.src, w.loopScopes) {
			top := &w.loopScopes[len(w.loopScopes)-1]
			for i := uint(0); i < node.NamedChildCount(); i++ {
				kotlinBindDeclared(node.NamedChild(i), w.src, top)
			}
		}
	}

	if w.metrics != nil && kind == "lambda_literal" {
		savedLoop, savedScaling, savedRepeat := w.loopDepth, w.scalingLoopDepth, w.repeatDepth
		savedLambdaScopes := w.loopScopes
		w.loopScopes = nil
		defer func() { w.loopScopes = savedLambdaScopes }()
		w.loopDepth, w.scalingLoopDepth, w.repeatDepth = 0, 0, 0
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.walkForCalls(node.Child(i))
		}
		w.loopDepth, w.scalingLoopDepth, w.repeatDepth = savedLoop, savedScaling, savedRepeat
		return
	}

	// Complexity metrics: count decision points so the single body walk doubles as
	// the cyclomatic pass. (Statement node kinds don't collide with the anonymous
	// keyword tokens, so no IsNamed guard is needed.)
	if w.metrics != nil {
		switch kind {
		case "if_expression", "when_entry", "catch_block":
			w.metrics.decisions++
		case "binary_expression":
			if kotlinBooleanOp(node) {
				w.metrics.decisions++
			}
		}
	}

	// Syntactic loops: everything in the body runs per iteration.
	switch kind {
	case "for_statement", "while_statement", "do_while_statement":
		class := kotlinSyntacticLoopClass(node, w.src)
		scope := kotlinLoopScope{amortizes: class.repeats()}
		if kind == "for_statement" {
			// A loop over what belongs to an enclosing loop's element repeats
			// without scaling (hierarchy.go).
			if class.scales() && kotlinReachedThroughElement(kotlinForCollection(node), w.src, w.loopScopes) {
				class = kotlinLoopInfinite
			}
			scope = kotlinForScope(node, w.src, class.repeats())
		}
		if w.metrics != nil {
			w.metrics.loopCount++
			w.metrics.decisions++
			if w.loopDepth+1 > w.metrics.loopDepth {
				w.metrics.loopDepth = w.loopDepth + 1
			}
			if class.scales() && w.scalingLoopDepth+1 > w.metrics.scalingLoopDepth {
				w.metrics.scalingLoopDepth = w.scalingLoopDepth + 1
			}
		}
		// A for statement evaluates its collection once, before the first
		// iteration; walking it with the body read `for (x in load())` as a load
		// per element.
		var once *sitter.Node
		if kind == "for_statement" {
			if once = kotlinForCollection(node); once != nil {
				w.walkChild(once)
			}
			if w.localTypes != nil {
				defer w.enterLoop(node, once)()
			}
		}
		w.pushLoop(class)
		w.loopScopes = append(w.loopScopes, scope)
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			if c := node.Child(i); once == nil || c.StartByte() != once.StartByte() || c.EndByte() != once.EndByte() {
				w.walkChild(c)
			}
		}
		w.loopScopes = w.loopScopes[:len(w.loopScopes)-1]
		w.popLoop(class)
		return
	}

	if kind == "call_expression" {
		var iterLambda *sitter.Node
		iterClass := kotlinLoopScaling
		argCount := kotlinCallArgCount(node)
		if kotlinCallNamesForeignParam(node, w.selfParamNames, w.src) {
			argCount = kotlinNotSelfCall
		}
		// First named child is the callee expression.
		if callee := kotlinUnprefixed(firstNamedChild(node)); callee != nil {
			if name, isNav := calleeName(callee, w.src); name != "" {
				// A receiver whose type is declared: receivers.go.
				if isNav && !isCapitalized(name) {
					if r := kotlinUnprefixed(firstNamedChild(callee)); r != nil {
						t := w.receiverType(r)
						w.noteTypedCall(nodeText(r, w.src)+"."+name, t, name)
						// A name read as a top-level property may be a member another
						// file declares instead.
						if t == "" || (strings.HasSuffix(t, valueMark) && kotlinIsIdentifier(r)) {
							w.noteExtensionMemberCall(r, name)
							if member := w.untypedMember(r); member != "" {
								// A member a supertype may declare, in another file:
								// the inherited-calls binder reads its type there.
								if owner := w.currentOwner(); owner != noOwner {
									w.out[owner].AddPropStrings(facts.PropMemberCalls, member+"."+name)
								}
							}
						}
					}
				} else if !isNav && !isCapitalized(name) {
					w.noteInvokedValue(name)
					if n := len(w.scopeReceivers); n > 0 {
						w.noteTypedCall(name, w.scopeReceivers[n-1], name)
					}
				}
				if owner := w.currentOwner(); owner != noOwner {
					switch {
					case isCapitalized(name):
						// Kotlin convention: a capitalized callee is a constructor.
						w.relate(owner, facts.RelInstantiates, name)
						// In Compose it is as often a function; resolveCapitalCalls
						// keeps the candidate where a function is declared under it.
						if !isNav {
							notes, _ := w.out[owner].PropAny(propCapitalCalls).([]string)
							for _, c := range w.typeCandidates(name) {
								if !slices.Contains(notes, c) {
									notes = append(notes, c)
								}
							}
							if len(notes) > 0 {
								w.out[owner].SetProp(propCapitalCalls, notes)
							}
						}
					case !isNav:
						// Bare lowercase call: a same-class method, a same-package
						// function, or an imported top-level function.
						if q := w.extImports[name]; strings.HasPrefix(q, "uniffi.") && w.importMap[name] == "" && !w.currentMethods()[name] {
							// A function UniFFI generated from a Rust export: the uniffi
							// binder joins it to the Rust function.
							w.out[owner].AddPropStrings(facts.PropUniFFICalls, q)
						}
						if target := w.resolveCall(name); target != "" {
							w.relate(owner, facts.RelCalls, target)
							w.recordCallMetrics(target, argCount)
							if w.inExtension && target == w.dir+"."+name {
								w.noteReceiverCall(owner, target, name)
							}
							// Inside a class, a name the class does not declare may be a
							// member it inherits: noted on the class, resolveTypedCalls
							// climbs its supertypes and drops the package guess when it
							// finds the member and the guess names nothing.
							if target == w.dir+"."+name && len(w.typeStack) > 0 {
								w.noteTypedCall(target, w.dir+"."+w.enclosingType(), name)
							}
						}
					case navReceiverIsThis(callee, w.src):
						// `this.method()` resolves to a sibling method of the
						// enclosing class. Other navigation calls (method calls on a
						// receiver of unknown type) are left unresolved.
						if methods := w.currentMethods(); methods[name] {
							t := w.dir + "." + w.enclosingType() + "." + name
							w.relate(owner, facts.RelCalls, t)
							w.recordCallMetrics(t, argCount)
						} else if len(w.typeStack) > 0 {
							// Inherited: resolveTypedCalls climbs the supertypes.
							w.noteTypedCall(name, w.dir+"."+w.enclosingType(), name)
						}
					case navReceiverIsSuper(callee, w.src):
						// `super.<self>()` — an override delegating to its supertype. Note
						// it so an arity-matched bare `<self>(…)` call elsewhere in the body
						// is read as delegation to a same-named overload (invisible parent
						// method), not self-recursion.
						if w.metrics != nil && name == w.selfShort {
							w.metrics.sawSuperSelf = true
						}
						// The call is to the method the supertypes declare, looked up
						// above this type's own override (resolveTypedCalls).
						if w.metrics != nil && len(w.typeStack) > 0 {
							w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{
								written: "super." + name, typ: w.dir + "." + w.enclosingType(), method: name, above: true})
						}
					case w.loopDepth > 0 && isNav && !kotlinCheapMethods[name]:
						// Method call on a non-this receiver inside a loop (dao.insert,
						// repo.getAll). No graph edge today, but its name feeds the perf
						// metric so the performance analyzer can flag per-iteration I/O.
						tgt := name
						if r := kotlinUnprefixed(firstNamedChild(callee)); r != nil {
							if recv := nodeText(r, w.src); recv != "" {
								tgt = recv + "." + name
							}
						}
						w.recordInLoopCall(tgt)
					}
				}
				// An iterator method with a trailing lambda (items.map { … }) is a
				// loop: its lambda body runs per element. But in a reactive function an
				// ambiguous operator (map/flatMap/filter/…) is an RxJava / Flow stream
				// transform, not a collection loop, so it must not add a loop level.
				if w.metrics != nil && kotlinIterators[name] &&
					(!w.reactiveContext || !kotlinReactiveOps[name]) {
					iterLambda = findChildByKind(node, "annotated_lambda")
					// A literal / ALL-CAPS-constant receiver runs the lambda a fixed
					// number of times (`listOf(a, b).forEach`), so it is a loop for
					// cyclomatic purposes but adds no Big-O exponent and yields no N+1
					// candidates. An iterator is never infinite.
					if isNav && kotlinConstantBoundReceiver(firstNamedChild(callee), w.src) {
						iterClass = kotlinLoopConstant
					} else if isNav && kotlinReachedThroughElement(firstNamedChild(callee), w.src, w.loopScopes) {
						// `config.dependencies.forEach { … }` under a loop over
						// configurations repeats without scaling (hierarchy.go).
						iterClass = kotlinLoopInfinite
					}
				}
			}
		}
		if t := w.scopeFunctionReceiver(node); t != "" {
			w.scopeReceivers = append(w.scopeReceivers, t)
			defer func() { w.scopeReceivers = w.scopeReceivers[:len(w.scopeReceivers)-1] }()
		}
		if iterLambda != nil {
			w.metrics.loopCount++
			w.metrics.decisions++
			if w.loopDepth+1 > w.metrics.loopDepth {
				w.metrics.loopDepth = w.loopDepth + 1
			}
			if iterClass.scales() && w.scalingLoopDepth+1 > w.metrics.scalingLoopDepth {
				w.metrics.scalingLoopDepth = w.scalingLoopDepth + 1
			}
			for i := uint(0); i < uint(node.ChildCount()); i++ {
				if c := node.Child(i); byteContains(c, iterLambda) {
					w.walkLambdaSubtree(c, iterLambda, iterClass)
				} else {
					w.walkChild(c)
				}
			}
			return
		}
	}

	// A navigation expression (`recv.member` — a method call `recv.method()` or a
	// property/field access `recv.uniqueId`) references its trailing member by short
	// name. The receiver's static type is unknown without a type system, so we cannot
	// resolve it to a canonical fact name — but the orphan detector matches references
	// by short name, so emitting the bare member name is enough to mark the target
	// member used. This covers the dominant Kotlin/Android call form (viewModel.load(),
	// repo.getUser()) and property access (slot.uniqueId), none of which produced a
	// usage edge before, which is why live members were reported as orphans.
	//
	// A class literal is the exception: `Foo::class` names the keyword `class`, and
	// a property read off one (`Foo::class.java`, `.simpleName`) is reflection on
	// KClass, never a member of the repository. A call on one is kept: it can be
	// the repository's own extension (`Worker::class.delegatedData()`).
	readOffLiteral := kotlinIsClassLiteral(firstNamedChild(node), w.src) && !kotlinIsCallee(node)
	if kind == "navigation_expression" && !kotlinIsClassLiteral(node, w.src) && !readOffLiteral {
		if member, _ := calleeName(node, w.src); member != "" {
			w.relate(w.currentOwner(), facts.RelCalls, member)
			// `viewModel::onAction`, a bound reference handed on as a callback, is the
			// receiver's method.
			if kotlinIsMemberReference(node, w.src) {
				if r := kotlinUnprefixed(firstNamedChild(node)); r != nil {
					if t := w.receiverType(r); t != "" {
						w.noteTypedCall(nodeText(r, w.src)+"."+member, t, member)
					}
				}
			}
		}
	}

	// A callable reference (`::foo`, `Type::foo`) uses the referenced function by
	// short name without calling it directly — capture it so a function referenced
	// only as a method reference (e.g. `onClick = ::doNothing`, `.map(::helper)`) is
	// not mis-reported as an orphan. The trailing identifier is the callable name.
	if kind == "callable_reference" {
		var last *sitter.Node
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			if c := node.Child(i); c.IsNamed() {
				last = c
			}
		}
		if last != nil {
			if name := nodeText(last, w.src); name != "" {
				w.relate(w.currentOwner(), facts.RelCalls, name)
			}
		}
	}

	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.walkChild(node.Child(i))
	}
}

// kotlinIsMemberReference reports whether a navigation is a bound reference,
// `receiver::member`.
func kotlinIsMemberReference(n *sitter.Node, src []byte) bool {
	for i := uint(0); i < n.ChildCount(); i++ {
		if c := n.Child(i); !c.IsNamed() && nodeText(c, src) == "::" {
			return true
		}
	}
	return false
}

// kotlinIsClassLiteral reports whether n is `Type::class`: the grammar reads it as a
// navigation whose operator is `::` and whose member is the keyword.
func kotlinIsClassLiteral(n *sitter.Node, src []byte) bool {
	if n == nil || kindOf(n) != "navigation_expression" {
		return false
	}
	last := lastNamedChild(n)
	if last == nil || nodeText(last, src) != "class" {
		return false
	}
	for i := uint(0); i < n.ChildCount(); i++ {
		if c := n.Child(i); !c.IsNamed() && nodeText(c, src) == "::" {
			return true
		}
	}
	return false
}

// kotlinIsCallee reports whether n is the callee of the call it stands in.
func kotlinIsCallee(n *sitter.Node) bool {
	p := n.Parent()
	return p != nil && kindOf(p) == "call_expression" && firstNamedChild(p) != nil && firstNamedChild(p).Id() == n.Id()
}

// walkChild recurses into a child, dispatching nested declarations to their own
// handlers (so their calls are attributed to their own owner, not the enclosing
// function).
func (w *astWalker) walkChild(c *sitter.Node) {
	switch kindOf(c) {
	case "class_declaration":
		w.handleClassDeclaration(c)
	case "object_declaration":
		w.handleObjectDeclaration(c)
	case "function_declaration":
		w.handleFunctionDeclaration(c)
	default:
		w.walkForCalls(c)
	}
}

// kotlinBooleanOp reports whether a binary_expression's operator is a logical
// connective or the Elvis operator — each adds a path for cyclomatic complexity.
func kotlinBooleanOp(node *sitter.Node) bool {
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		switch kindOf(node.Child(i)) {
		case "&&", "||", "?:":
			return true
		}
	}
	return false
}

func byteContains(outer, inner *sitter.Node) bool {
	return inner.StartByte() >= outer.StartByte() && inner.EndByte() <= outer.EndByte()
}

// walkLambdaSubtree descends toward an iterator's trailing lambda, bumping the loop
// depth exactly at the lambda (its body is per-iteration) while walking everything
// else (the receiver, sibling arguments) at the current depth.
func (w *astWalker) walkLambdaSubtree(node, lambda *sitter.Node, class kotlinLoopClass) {
	if node == nil {
		return
	}
	if node.StartByte() == lambda.StartByte() && node.EndByte() == lambda.EndByte() {
		// The iterator invokes this lambda per element: walk its BODY at +1. Descend
		// to the inner lambda_literal and walk ITS children directly, rather than
		// walkForCalls(node), which would treat the lambda as a deferred scope and
		// reset the depth.
		body := node
		if lit := findChildByKind(node, "lambda_literal"); lit != nil {
			body = lit
		}
		if w.localTypes != nil && kindOf(body) == "lambda_literal" {
			defer w.enterLambda(body)()
		}
		w.pushLoop(class)
		w.loopScopes = append(w.loopScopes, kotlinLambdaScope(body, w.src, class.repeats()))
		for i := uint(0); i < uint(body.ChildCount()); i++ {
			w.walkChild(body.Child(i))
		}
		w.loopScopes = w.loopScopes[:len(w.loopScopes)-1]
		w.popLoop(class)
		return
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); byteContains(c, lambda) {
			w.walkLambdaSubtree(c, lambda, class)
		} else {
			w.walkChild(c)
		}
	}
}

// calleeName inspects a call_expression's callee and returns its simple name
// (the trailing identifier for navigation expressions) along with whether the
// call was made through a navigation expression (e.g. `a.b.foo()`). Callers use
// the name's capitalization to decide between a constructor (RelInstantiates) and
// a function/method call (RelCalls), and isNav to decide whether the call target
// is resolvable.
func calleeName(callee *sitter.Node, src []byte) (string, bool) {
	switch kindOf(callee) {
	case "simple_identifier", "identifier":
		return nodeText(callee, src), false
	case "navigation_expression":
		// Last named child is the trailing identifier.
		var last *sitter.Node
		for i := uint(0); i < uint(callee.ChildCount()); i++ {
			c := callee.Child(i)
			if c.IsNamed() {
				last = c
			}
		}
		if last != nil {
			return nodeText(last, src), true
		}
	}
	return "", false
}

// collectMethodNames returns the set of method names declared directly in a
// class/object body. It is used to resolve bare same-class calls to qualified
// "<dir>.<Type>.<method>" fact names.
func collectMethodNames(body *sitter.Node, src []byte) map[string]bool {
	methods := make(map[string]bool)
	if body == nil {
		return methods
	}
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		if kindOf(c) != "function_declaration" {
			continue
		}
		if nameNode := c.ChildByFieldName("name"); nameNode != nil {
			methods[nodeText(nameNode, src)] = true
		}
	}
	return methods
}

// kotlinBuiltins are Kotlin standard-library functions that are auto-imported
// (kotlin.*, kotlin.collections.*, kotlin.io.*, etc.) and so appear as bare calls
// without an explicit import statement. They are not project symbols, so resolving
// them would produce dangling phantom call edges (the Kotlin analog of goBuiltins).
var kotlinBuiltins = map[string]bool{
	// Scope & control functions.
	"let": true, "run": true, "with": true, "apply": true, "also": true,
	"takeIf": true, "takeUnless": true, "repeat": true, "synchronized": true,
	"lazy": true, "lazyOf": true,
	// Preconditions & errors.
	"require": true, "requireNotNull": true, "check": true, "checkNotNull": true,
	"error": true, "TODO": true, "assert": true, "runCatching": true,
	// IO.
	"print": true, "println": true, "readLine": true, "readln": true,
	"readlnOrNull": true,
	// Collection / array / sequence / string builders.
	"listOf": true, "listOfNotNull": true, "mutableListOf": true, "arrayListOf": true,
	"setOf": true, "setOfNotNull": true, "mutableSetOf": true, "hashSetOf": true,
	"linkedSetOf": true, "sortedSetOf": true, "mapOf": true, "mutableMapOf": true,
	"hashMapOf": true, "linkedMapOf": true, "sortedMapOf": true, "emptyList": true,
	"emptySet": true, "emptyMap": true, "emptyArray": true, "emptySequence": true,
	"arrayOf": true, "arrayOfNulls": true, "booleanArrayOf": true, "byteArrayOf": true,
	"charArrayOf": true, "doubleArrayOf": true, "floatArrayOf": true, "intArrayOf": true,
	"longArrayOf": true, "shortArrayOf": true, "sequenceOf": true, "buildList": true,
	"buildMap": true, "buildSet": true, "buildString": true,
	// Numeric helpers.
	"maxOf": true, "minOf": true,
}

// resolveCall maps a bare call name to a canonical symbol fact name, in order of
// preference:
//  1. a sibling method of the enclosing class → "<dir>.<Type>.<name>"
//  2. an imported top-level function → its mapped target ("" when external)
//  3. a Kotlin stdlib/scope function (auto-imported) → "" (no project symbol)
//  4. otherwise a same-package top-level function → "<dir>.<name>"
func (w *astWalker) resolveCall(name string) string {
	if methods := w.currentMethods(); methods[name] {
		return w.dir + "." + w.enclosingType() + "." + name
	}
	if target, ok := w.importMap[name]; ok {
		return target
	}
	if kotlinBuiltins[name] {
		return ""
	}
	return w.dir + "." + name
}

// kotlinUnprefixed returns n without a prefix operator. The grammar binds a prefix
// operator tighter than a call: `!canRetry(e)` parses as a call whose callee is
// the unary `!canRetry`, and `!a.b(c)` puts the `!` on the receiver `a`. Kotlin
// reads both as the operator applied to the call's result, so the callee and the
// receiver are what the operator wraps.
func kotlinUnprefixed(n *sitter.Node) *sitter.Node {
	for n != nil && kindOf(n) == "unary_expression" {
		arg := n.ChildByFieldName("argument")
		if arg == nil || n.ChildCount() == 0 || n.Child(0).IsNamed() {
			return n // a postfix form: the operand comes first
		}
		n = arg
	}
	return n
}

// navReceiverIsThis reports whether a navigation_expression callee's receiver is
// the bare `this` keyword (e.g. `this.foo()`), so the call can be resolved against
// the enclosing class's methods.
func navReceiverIsThis(callee *sitter.Node, src []byte) bool {
	if kindOf(callee) != "navigation_expression" {
		return false
	}
	first := kotlinUnprefixed(firstNamedChild(callee))
	return first != nil && nodeText(first, src) == "this"
}

// navReceiverIsSuper reports whether a navigation-expression callee's receiver is
// `super` (a `super.method()` call).
func navReceiverIsSuper(callee *sitter.Node, src []byte) bool {
	if kindOf(callee) != "navigation_expression" {
		return false
	}
	first := kotlinUnprefixed(firstNamedChild(callee))
	return first != nil && nodeText(first, src) == "super"
}

func isCapitalized(s string) bool {
	if s == "" {
		return false
	}
	r := []rune(s)[0]
	return unicode.IsUpper(r)
}

// supertypesFromDelegationSpecifiers reads the supertypes a class or object
// declaration writes, each as the segments of its path: `Base<D>()` is [Base],
// `Outer.Inner<D>` is [Outer Inner]. A function type has no name and is left out.
//
// Grammar:
//
//	delegation_specifier: repeat(annotation) (constructor_invocation | explicit_delegation | type)
//	constructor_invocation: type value_arguments
//	type: user_type | nullable_type | function_type | non_nullable_type | parenthesized_type | 'dynamic'
//
// Because `type` is declared as a tree-sitter supertype rule, it gets inlined:
// instead of a literal `type` node we see one of its choices (most commonly
// `user_type`) directly under the parent.
func supertypesFromDelegationSpecifiers(decl *sitter.Node, src []byte) [][]string {
	ds := findChildByKind(decl, "delegation_specifiers")
	if ds == nil {
		return nil
	}
	var out [][]string
	for i := uint(0); i < uint(ds.ChildCount()); i++ {
		spec := ds.Child(i)
		if kindOf(spec) != "delegation_specifier" {
			continue
		}
		typ := firstTypeChild(spec)
		if typ == nil {
			typ = firstTypeChild(findChildByKind(spec, "constructor_invocation"))
		}
		if typ == nil {
			typ = firstTypeChild(findChildByKind(spec, "explicit_delegation"))
		}
		if ut := namedType(typ); ut != nil {
			if segs := kotlinTypeSegments(ut, src); len(segs) > 0 {
				out = append(out, segs)
			}
		}
	}
	return out
}

// supertypeNames returns the simple names of the supertypes.
func supertypeNames(supertypes [][]string) []string {
	names := make([]string, 0, len(supertypes))
	for _, segs := range supertypes {
		names = append(names, segs[len(segs)-1])
	}
	return names
}

// firstTypeChild finds the first child of `parent` that is one of the inlined
// `type` choices.
func firstTypeChild(parent *sitter.Node) *sitter.Node {
	if parent == nil {
		return nil
	}
	for i := uint(0); i < uint(parent.ChildCount()); i++ {
		c := parent.Child(i)
		switch kindOf(c) {
		case "user_type", "nullable_type", "non_nullable_type", "function_type", "parenthesized_type":
			return c
		}
	}
	return nil
}

// namedType unwraps `T?`, `(T)` and `T & Any` to the user_type they hold; nil for a
// type without a name (a function type, `dynamic`).
func namedType(typeNode *sitter.Node) *sitter.Node {
	for typeNode != nil {
		switch kindOf(typeNode) {
		case "user_type":
			return typeNode
		case "nullable_type", "non_nullable_type", "parenthesized_type":
			typeNode = firstTypeChild(typeNode)
		default:
			return nil
		}
	}
	return nil
}

// lastTypeIdentifier returns the simple (rightmost) name of a type node: "Foo" for
// `com.example.Foo<Bar>`. A user_type holds the segments of its path as identifiers,
// with the annotations before them and each segment's type arguments beside it, so a
// name inside the arguments is never the type's own.
func lastTypeIdentifier(typeNode *sitter.Node, src []byte) string {
	ut := namedType(typeNode)
	if ut == nil {
		return ""
	}
	if id := lastIdentifierChild(ut); id != nil {
		return nodeText(id, src)
	}
	return ""
}

// kotlinInjectedContainers are the types a dependency injection framework fills with
// instances of their last type argument.
var kotlinInjectedContainers = map[string]bool{
	"Provider": true, "Lazy": true, "Optional": true, "MembersInjector": true, "Producer": true,
	"Set": true, "List": true, "Collection": true, "Iterable": true, "Map": true, "Function0": true,
}

// injectedTypes returns the names of the types a class is given through a declared
// type: the type itself, or what a container of the framework holds, or, of a generic
// type imported from a library (`DataStore<Settings>`), both, since the library hands
// over instances of its argument.
func (w *astWalker) injectedTypes(typeNode *sitter.Node) []string {
	ut := namedType(typeNode)
	name := lastTypeIdentifier(ut, w.src)
	if name == "" {
		return nil
	}
	var held []string
	if proj := lastNamedChild(findChildByKind(ut, "type_arguments")); proj != nil {
		held = w.injectedTypes(firstTypeChild(proj))
	}
	_, library := w.extImports[kotlinTypeSegments(ut, w.src)[0]]
	switch {
	case len(held) > 0 && kotlinInjectedContainers[name]:
		return held
	case library:
		return append([]string{name}, held...)
	}
	return []string{name}
}

// annotationNames extracts the annotation simple-names from a `modifiers` node.
// For `@HiltViewModel @Inject` it returns ["HiltViewModel", "Inject"]. Use-site
// targets and arguments are ignored.
//
// Grammar: annotation -> '@' optional(use_site_target) _unescaped_annotation;
// _unescaped_annotation is a hidden choice of constructor_invocation | type, so
// the annotation's named children are the type itself (inlined as user_type,
// nullable_type, etc.) or a constructor_invocation that wraps such a type.
func annotationNames(modifiers *sitter.Node, src []byte) []string {
	if modifiers == nil {
		return nil
	}
	var out []string
	for i := uint(0); i < uint(modifiers.ChildCount()); i++ {
		c := modifiers.Child(i)
		if kindOf(c) != "annotation" {
			continue
		}
		var nameNode *sitter.Node
		for j := uint(0); j < uint(c.ChildCount()); j++ {
			cc := c.Child(j)
			switch kindOf(cc) {
			case "constructor_invocation":
				nameNode = firstTypeChild(cc)
			case "user_type", "nullable_type", "non_nullable_type":
				nameNode = cc
			}
			if nameNode != nil {
				break
			}
		}
		if nameNode != nil {
			if n := lastTypeIdentifier(nameNode, src); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

// --- tree-sitter helpers ---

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

// lastNamedChild returns the trailing named child — the member of a navigation
// expression (`Screen.STOP_CHARS` → `STOP_CHARS`) or the condition of a do-while.
func lastNamedChild(node *sitter.Node) *sitter.Node {
	if node == nil {
		return nil
	}
	var last *sitter.Node
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); c.IsNamed() {
			last = c
		}
	}
	return last
}

// findFirstIdentifier returns the first descendant identifier-ish node. It
// prefers a direct `simple_identifier` or `identifier` child; otherwise drills
// into the first named child recursively.
func findFirstIdentifier(node *sitter.Node, src []byte) *sitter.Node {
	if node == nil {
		return nil
	}
	if kindOf(node) == "identifier" || kindOf(node) == "simple_identifier" {
		return node
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if !c.IsNamed() {
			continue
		}
		if kindOf(c) == "identifier" || kindOf(c) == "simple_identifier" {
			return c
		}
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if !c.IsNamed() {
			continue
		}
		if found := findFirstIdentifier(c, src); found != nil {
			return found
		}
	}
	return nil
}

func nodeText(node *sitter.Node, src []byte) string { return tsutil.Text(node, src) }
