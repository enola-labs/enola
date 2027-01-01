package pythonextractor

import (
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	python "github.com/tree-sitter/tree-sitter-python/bindings/go"
)

// extractFileAST parses a Python file with tree-sitter and emits architectural
// facts. It is a superset of extractFile: every symbol / import / route / storage
// fact is preserved, and RelCalls / RelInstantiates edges are added when call
// sites are observed inside function bodies.
//
// It also returns the file's FastAPI router wiring, which extractPython feeds to
// composeRouterPrefixes once every file is known — mount prefixes routinely cross
// module boundaries, so they cannot be folded per file.
func extractFileAST(src []byte, relFile string, isDjango, isFlask, isFastAPI bool, idx *pySymbolIndex) ([]facts.Fact, pyRouterTopology) {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(python.Language())); err != nil {
		return nil, pyRouterTopology{}
	}

	tree := parser.Parse(src, nil)
	defer tree.Close()

	module := strings.TrimSuffix(relFile, ".py")
	dir := factpath.Dir(relFile)

	w := &pyWalker{
		src:       src,
		relFile:   relFile,
		module:    module,
		dir:       dir,
		isDjango:  isDjango,
		isFlask:   isFlask,
		isFastAPI: isFastAPI,
		idx:       idx,
	}
	w.prepareHTTPClients(tree.RootNode())
	w.walkModule(tree.RootNode())

	// Collected after the walk so the import map is fully populated: a mount
	// argument is routinely a router imported from another module.
	imports := w.fileImports()
	topo := collectRouterTopology(tree.RootNode(), src, relFile, module, imports)
	topo.routes = w.routeRefs
	topo.paths = w.pathRefs
	topo.consts = collectConsts(tree.RootNode(), src, module, imports)
	return w.out, topo
}

// extractFileIndexed is extractFileAST for the extractor's own path: it parses the
// file ONCE and returns, besides the facts and the router topology, the index this
// file contributes and the implementor lookups that need the merged one.
//
// extractFileAST above keeps taking a ready-made index, because a single-file test
// supplies one directly and has no merge step to defer anything to.
//
// It also returns the file's module docstring: for an __init__.py, the package's doc.
func extractFileIndexed(src []byte, relFile string, isDjango, isFlask, isFastAPI bool, fileModules map[string]bool) ([]facts.Fact, pyRouterTopology, *pySymbolIndex, []pyImplCall, string) {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(python.Language())); err != nil {
		return nil, pyRouterTopology{}, nil, nil, ""
	}
	tree := parser.Parse(src, nil)
	defer tree.Close()
	root := tree.RootNode()

	module := strings.TrimSuffix(relFile, ".py")
	local := &pySymbolIndex{classes: make(map[string]*pyClassInfo), moduleDefs: make(map[string]map[string]bool)}
	indexTree(root, src, relFile, local)

	w := &pyWalker{
		src:               src,
		relFile:           relFile,
		module:            module,
		dir:               factpath.Dir(relFile),
		isDjango:          isDjango,
		isFlask:           isFlask,
		isFastAPI:         isFastAPI,
		idx:               local,
		deferImplementors: true,
		fileModules:       fileModules,
	}
	w.prepareHTTPClients(root)
	w.walkModule(root)

	imports := w.fileImports()
	topo := collectRouterTopology(root, src, relFile, module, imports)
	topo.routes = w.routeRefs
	topo.paths = w.pathRefs
	topo.consts = collectConsts(root, src, module, imports)
	topo.kafka = collectKafka(root, src, relFile, module, imports)
	if !facts.IsTestPath(relFile) {
		topo.assigned = assignedAttributes(src, module, imports)
	}
	local.globals = collectGlobalTypes(root, src, module, imports)
	local.returns = collectReturnTypes(root, src, module, factpath.Dir(relFile), imports)
	out := addSQLTables(root, src, relFile, w.dir, w.out)
	return out, topo, local, w.pendingImpl, pyBlockDocstring(root, src)
}

type pyWalker struct {
	// moduleNames are the names the module's top-level def and class statements
	// declare (see guardedDefs).
	moduleNames map[string]bool
	// selfRebound counts the nested scopes being walked in which self or cls is
	// bound anew (see noteSelfMemberRead).
	selfRebound int
	// nestedPath is the dotted path of definitions nested below the current owner.
	nestedPath string
	// httpClients are the names this file binds to an HTTP client instance, mapped
	// to its library (see collectHTTPClients).
	httpClients map[string]string
	// httpAliases are the local names this file imports from an HTTP library,
	// mapped to what they name ("hx" -> "httpx", "Session" -> "requests.Session").
	httpAliases map[string]string
	// httpCallSites maps a request call's start byte to its route in out, so a call
	// walked twice is emitted once.
	httpCallSites map[uint]int

	// callRouteHandlers pairs each route an add_api_route-style call emitted (by
	// index into out) with the handler it names. The handler may be defined further
	// down the file, so it is bound with handled_by only once the walk is done.
	callRouteHandlers []pyRouteHandler

	src       []byte
	relFile   string
	module    string
	dir       string
	isDjango  bool
	isFlask   bool
	isFastAPI bool

	// fileModules is every Python file's module path ("app/internal/admin"), so a
	// relative import can tell a submodule from a symbol. nil in single-file tests.
	fileModules map[string]bool

	out []facts.Fact

	// typeStack holds enclosing class names so methods get qualified names.
	typeStack []string

	// ownerStack: top element is the index into w.out of the fact that receives
	// RelCalls / RelInstantiates discovered while walking its body. Indices are
	// used instead of pointers because appending to w.out can reallocate the
	// backing array, invalidating any previously captured pointer.
	ownerStack []int

	// importMap maps a local name to its canonical fact target (empty = external).
	importMap map[string]string

	// importsShared says importMap still belongs to an enclosing scope, so setImport
	// copies it before writing. See openImportScope.
	importsShared bool

	// bodyImports holds the bindings of the function scopes already walked, and
	// bodyImportsDiffer the names two of them bound to different things. See imported.
	bodyImports       map[string]string
	bodyImportsDiffer map[string]bool

	// typeImports caches typeNames until an import changes it.
	typeImports map[string]string
	// typeAliases are the module's `Alias = Class` names, as written (see
	// collectTypeAliases); typeNames resolves them.
	typeAliases map[string]string

	// fromModules is every module a from-import of this file names. Python loads it,
	// so it can be written in full wherever its first segment is imported.
	fromModules map[string]bool

	// importsModal records whether the file imports Modal. Modal registers remote
	// functions with @app.function()/@app.cls(), decorator names far too generic to
	// match on their own — "function" would swallow any @x.function-decorated symbol
	// in any codebase. The import is the discriminator. Set during the walk, so it is
	// reliable for the module-level imports that precede the definitions it guards.
	importsModal bool

	// importsBDD records whether the file imports behave or pytest-bdd, whose step
	// decorators (@given, @when, @then) are too generic to match without it.
	importsBDD bool

	// emittedImports holds the start byte of every import statement that has already
	// produced a dependency fact. A method body is registered TWICE — once by
	// handleFunction, once by walkNestedScope reached through the class body's call
	// walk — and each pass needs the importMap binding, but the fact must be emitted
	// only once or the import is double-counted.
	emittedImports map[uint]bool

	// importDeferred is set while registering imports that do NOT run when the
	// module is imported: a function/class-body (lazy) import, or a
	// `if TYPE_CHECKING:` block, which never executes at runtime at all. Both are
	// off the import path, which is the distinction an import-closure walk needs
	// and the one indentation cannot draw — a module-level `try: import x` is
	// indented too, yet runs. Recorded as Props["deferred"], set only when true.
	importDeferred bool

	// importFallback is set while walking an except_clause: its imports are the
	// fallback arm of the try/except ImportError dual-import idiom and must not
	// clobber the try-branch binding (the relative/canonical form resolves to a
	// real path at walk time; the bare fallback would be dropped as external by
	// resolveCallTargetsWith, deleting the edge).
	importFallback bool

	// methodSets[i] is the set of methods declared directly in typeStack[i],
	// used to resolve bare same-class calls.
	methodSets []map[string]bool

	// idx is the symbol index the walk resolves against, nil when called from tests
	// that do not need cross-file resolution. All lookups must nil-check.
	//
	// On the extractor's own path this is the CURRENT FILE's index, not the merged
	// one: the two lookups made during the walk (resolveCall and the value-reference
	// check) only ever ask about w.module, which no other file contributes to. The
	// one lookup that is genuinely cross-file is deferred instead, below.
	idx *pySymbolIndex

	// deferImplementors records implementor-call lookups rather than answering them,
	// because they need the merged index. Answering them during the walk is what
	// forced a whole separate indexing pass, and with it a second parse of every
	// file in the repository.
	deferImplementors bool
	pendingImpl       []pyImplCall

	// moduleRegistries are the file's module-level dict literals, by name, and
	// regLocals the current body's locals a class registry flows through. See
	// classregistry.go.
	moduleRegistries map[string]*sitter.Node
	regLocals        pyRegistryLocals

	// localTypes maps a variable name in the current function scope to its
	// canonical qualified type. Reset at the entry of every handleFunction call.
	localTypes map[string]string

	// attrTypes maps, per enclosing class (innermost last), an attribute held in
	// `self` to its declared type. See selfattrs.go.
	attrTypes []map[string]string
	// clientAttrs are, per enclosing class (innermost last), the attributes that
	// hold a service client (see collectSelfClientAttrs).
	clientAttrs []map[string]bool
	// instanceTables are, per enclosing class (innermost last), the attributes that
	// hold a dispatch table (see instancetable.go).
	instanceTables []map[string]*pyInstanceTable

	// returnTypes maps, per enclosing class (innermost last), a method to the
	// type its return annotation names, and funcReturns a top-level function of
	// the file to its return annotation. See returntypes.go.
	returnTypes []map[string]string
	// queryLocals are the current function's locals bound to a SQLAlchemy Query
	// (see collectQueryLocals).
	queryLocals map[string]bool
	// fabBases holds, per enclosing class, the base path Flask-AppBuilder serves its
	// @expose routes under ("" when the class's own attributes do not say). See
	// fabRouteBase.
	fabBases    []string
	funcReturns map[string]string

	// callStart is where the call expression being walked begins.
	callStart uint
	// inIterable is set while a for statement's iterable is walked: it is
	// evaluated once, in the loop AROUND that statement. See callScope.
	inIterable bool

	// localBound is the set of names bound in the current function's own scope
	// (params + assigned/iterated/aliased names). Guards bare-identifier call
	// and value-reference resolution against shadowing. Reset per handleFunction call.
	localBound map[string]bool

	// ownName is the name of the method being walked, in localBound though its body does
	// not see it: `def paginator(self)` calls the module's paginator.
	ownName string

	// outerImports is importMap as the file's own scope has it, while a function's
	// import scope is open (inImportScope), for hidesImport.
	outerImports  map[string]string
	inImportScope bool

	// root is the file's tree, and kept what collectKeptImports finds in it, read once
	// when a name first hides an import (keptRead).
	root     *sitter.Node
	kept     []pyKeptImport
	keptRead bool

	// Per-function complexity state, set up by handleFunction around walkForCalls.
	// metrics is nil outside a function body walk. loopDepth is the current loop
	// nesting depth; selfName is the enclosing function's qualified name (for
	// direct-recursion detection).
	metrics      *pyBodyMetrics
	loopDepth    int
	scalingDepth int // current nesting counting only input-scaling (unbounded) loops
	// repeatDepth counts the enclosing loops that run a non-constant number of times.
	// It differs from scalingDepth for `while True:`, which adds no factor of n but whose
	// body still runs many times — so a query inside it is still an N+1 candidate.
	repeatDepth int
	// loopScopes are the enclosing loops' variables, for the rule in hierarchy.go.
	loopScopes []pyLoopScope
	// paramScope and paramIndex are the function's parameters, and lastCallTarget
	// the target the call being walked resolved to, for the cross-call rule in
	// hierarchy.go.
	paramScope     []pyLoopScope
	paramIndex     map[string]int
	lastCallTarget string
	// constLocals are the locals proven to be literal collections (constbound.go).
	constLocals map[string]bool
	// fixedCalls are the module's functions that return only literals (constbound.go).
	fixedCalls map[string]bool
	selfName   string

	// funcScope is the qualified name of the OUTERMOST enclosing function whose
	// body is being walked ("" at module/class level). Unlike selfName it is
	// saved and restored, and it survives walkNestedScope — so a decorator on a
	// def nested in a router factory still reports the factory as its scope.
	// Used to key a function-local router variable to its factory function.
	funcScope string

	// routeRefs ties each emitted route fact (by index into w.out) to the router
	// variable it was registered on, for composeRouterPrefixes.
	routeRefs []pyRouteRef

	// emittingPending is set while emitRouteAt emits a route whose path is not
	// known yet, whose "" is a placeholder rather than the router root.
	emittingPending bool

	// pathRefs holds the routes emitted with a computed path (a constant, an
	// f-string), for resolveRoutePaths.
	pathRefs []pyPathRef

	// routeDecorators is the set of decorator start byte offsets already turned
	// into route facts, so a decorator reached by two walks emits once. A class
	// body is walked twice by design (handleClass: walkBody for owners, then
	// walkForCalls for class-level expressions), which routes a method's
	// decorators through both handleDecoratedDefinition and walkNestedScope.
	// Offsets are unique within a file, and a pyWalker is per-file.
	routeDecorators map[uint]bool

	// fileRefs accumulates RelCalls edges made in file-scope (module-level) code
	// and by decorators — references with no enclosing symbol owner. They are
	// emitted as a single KindFileRef fact per file, which the dead-code detector
	// folds in so top-level/decorator use marks a production symbol used.
	fileRefs []facts.Relation
	// fileThroughModule lists the fileRefs calls on a `mod.Cls` receiver (see
	// propCallsThroughModule).
	fileThroughModule []string
	// commandAttaches are the click add_command calls of the file (noteAddCommand).
	commandAttaches []string
}

// pyBodyMetrics accumulates per-function complexity signals during the single
// walkForCalls body traversal — mirrors the Go extractor's bodyMetrics.
type pyBodyMetrics struct {
	loopDepth          int             // max loop nesting depth
	scalingLoopDepth   int             // max nesting counting only unbounded (input-scaling) loops
	loopCount          int             // number of loop/comprehension constructs
	decisions          int             // decision points (cyclomatic = 1 + decisions)
	callsInLoop        []string        // distinct call targets invoked at loop depth >= 1
	inLoopSeen         map[string]bool // dedup set for callsInLoop
	callsInScalingLoop []string        // distinct call targets invoked at scaling (unbounded) depth >= 1
	inScalingSeen      map[string]bool // dedup set for callsInScalingLoop
	scalingCallDepth   map[string]int  // deepest scaling nesting each of those is called at (calldepth.go)
	// The cross-call hierarchical rule (hierarchy.go): the calls handed a loop
	// element with the argument position that carries it, and the parameters a
	// scaling loop of this body walks.
	callsOnLoopElement    []string
	callsOnLoopElementArg []int
	onElementSeen         map[string]bool
	loopsOverParam        map[int]bool
	recursive             bool // body directly calls the enclosing function
	// written are the in-loop calls recorded as the source writes them, because
	// nothing types their receiver. See recordWrittenIOCall.
	written  map[string]bool
	ioDirect bool // body directly invokes a network/file/DB I/O primitive
	// dispatchSites are the calls through a dict of functions (dispatchtable.go).
	dispatchSites []pyDispatchSite
}

// recordCallMetrics notes a resolved call target against the current function's
// complexity metrics: flags direct recursion and records calls made inside loops.
func (w *pyWalker) recordCallMetrics(target string) {
	if w.metrics == nil || target == "" {
		return
	}
	if target == w.selfName {
		w.metrics.recursive = true
	}
	w.recordInLoopCall(target)
}

// noteLoopOverParam records that a scaling loop of this body walks what the named
// parameter (or self) holds. root is "" when the loop walks something else.
func (w *pyWalker) noteLoopOverParam(root string) {
	if w.metrics == nil || root == "" {
		return
	}
	i, ok := w.paramIndex[root]
	if !ok {
		return
	}
	if w.metrics.loopsOverParam == nil {
		w.metrics.loopsOverParam = make(map[int]bool)
	}
	w.metrics.loopsOverParam[i] = true
}

// noteCallOnLoopElement records a call, made inside a scaling loop, that hands its
// callee an element of an enclosing loop: as a positional argument, or as the
// receiver. A keyword argument is not followed: its position on the callee's side
// is not known here.
func (w *pyWalker) noteCallOnLoopElement(call, fn *sitter.Node, target string) {
	if w.metrics == nil || target == "" || w.scalingDepth == 0 || len(w.loopScopes) == 0 || w.metrics.onElementSeen[target] {
		return
	}
	pos, found := 0, false
	if kindOf(fn) == "attribute" && pyReachedThroughElement(fn.ChildByFieldName("object"), w.src, w.loopScopes) {
		pos, found = pyReceiverParam, true
	}
	if args := call.ChildByFieldName("arguments"); !found && args != nil {
		for i := uint(0); i < uint(args.NamedChildCount()); i++ {
			a := args.NamedChild(i)
			if kindOf(a) == "keyword_argument" {
				break // everything after it is by name too
			}
			if pyReachedThroughElement(a, w.src, w.loopScopes) {
				pos, found = int(i), true
				break
			}
		}
	}
	if !found {
		return
	}
	if w.metrics.onElementSeen == nil {
		w.metrics.onElementSeen = make(map[string]bool)
	}
	w.metrics.onElementSeen[target] = true
	w.metrics.callsOnLoopElement = append(w.metrics.callsOnLoopElement, target)
	w.metrics.callsOnLoopElementArg = append(w.metrics.callsOnLoopElementArg, pos)
}

// propCallsAsWritten lists, while a file's facts are being resolved, the in-loop
// calls that are source text and not import paths. resolveCallTargetsWith drops it.
const propCallsAsWritten = "calls_as_written"

// propCallsThroughModule lists, while a file's facts are being resolved, the calls
// on a `mod.Cls` receiver that only its capitalized second name made a class.
// resolveCallTargetsWith drops one whose name is a module constant (see
// moduleMemberIsClass), and the prop.
const propCallsThroughModule = "calls_through_module"

// propClassAttrs lists, on a class, the names its body assigns (`id = 1`,
// `id: Mapped[int] = ...`, an enum's members). An attribute read through the class
// (`User.id`) names one of them and no symbol, so resolveCallTargetsWith links it to the
// class. Working data, removed there.
const propClassAttrs = "class_attrs"

// classBodyAttrs returns the names a class body assigns at its own level.
func classBodyAttrs(body *sitter.Node, src []byte) []string {
	if body == nil {
		return nil
	}
	var out []string
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		stmt := body.Child(i)
		if kindOf(stmt) == "expression_statement" && stmt.NamedChildCount() == 1 {
			stmt = stmt.NamedChild(0)
		}
		if kindOf(stmt) != "assignment" {
			continue
		}
		if left := stmt.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
			if name := pyText(left, src); !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// recordWrittenIOCall records a call in a loop whose receiver nothing types,
// when its method is one of pyIODirectMethods: `conn.execute(stmt)` on what
// `op.get_bind()` returned, `cursor.fetchall()`. Those names already make the
// function io_direct, on any receiver. But an in-loop call was recorded only
// where it resolved, so a loop that ran one statement per row on an untyped
// connection named no call at all, and was reported only if some other call in
// it happened to resolve. The call is named as written and rests on its name.
//
// Only a receiver that is a name or an attribute path is recorded: the text of
// anything longer is not a name a reader could find.
func (w *pyWalker) recordWrittenIOCall(objNode *sitter.Node, obj, attr string) {
	if w.metrics == nil || w.loopDepth == 0 || (!pyIODirectMethods[attr] && !w.isSelfClient(objNode)) || pyDrainMethods[attr] || !pyIsNamePath(objNode) {
		return
	}
	// `sys.stdout.flush()`: the receiver is reached through a module of the
	// standard library, and is no client.
	if root := firstSeg(obj); pyStdlib[root] && !w.localBound[root] {
		return
	}
	target := obj + "." + attr
	if w.metrics.written == nil {
		w.metrics.written = make(map[string]bool)
	}
	w.metrics.written[target] = true
	w.recordInLoopCall(target)
	// Not a target the cross-call rule can look up.
	w.lastCallTarget = ""
}

// pyDrainMethods read rows a statement already fetched. In a loop they are the
// loop's own cursor (`while rows := cur.fetchmany(n)`), which is the batched read
// and not a round trip per element; the statement is the `execute` beside them.
var pyDrainMethods = map[string]bool{"fetchone": true, "fetchmany": true, "fetchall": true}

// pyIsNamePath reports whether an expression is a name or an attribute path of
// names: `conn`, `self.cursor`.
func pyIsNamePath(n *sitter.Node) bool {
	for n != nil {
		switch kindOf(n) {
		case "identifier":
			return true
		case "attribute":
			n = n.ChildByFieldName("object")
		default:
			return false
		}
	}
	return false
}

// callScope returns the loop the call being walked runs in: the innermost one,
// or, for a call in a for statement's iterable, the one around that statement.
// The statement's own scope is pushed before its iterable is walked, and the
// iterable is evaluated once, outside it.
func (w *pyWalker) callScope() *pyLoopScope {
	n := len(w.loopScopes)
	if w.inIterable {
		n--
	}
	if n <= 0 {
		return nil
	}
	return &w.loopScopes[n-1]
}

// recordInLoopCall is recordCallMetrics without the recursion check, for a call
// whose edge names the enclosing function but whose form cannot reach it.
func (w *pyWalker) recordInLoopCall(target string) {
	if w.metrics == nil || target == "" {
		return
	}
	w.lastCallTarget = target
	if w.loopDepth > 0 {
		if w.metrics.inLoopSeen == nil {
			w.metrics.inLoopSeen = make(map[string]bool)
		}
		if !w.metrics.inLoopSeen[target] {
			w.metrics.inLoopSeen[target] = true
			w.metrics.callsInLoop = append(w.metrics.callsInLoop, target)
		}
	}
	// A call inside a loop that repeats a non-constant number of times is an N+1
	// candidate. Only a genuinely constant loop (literal collection / range(<const>))
	// excludes its calls; `while True` repeats, so its calls stay candidates even though
	// its depth is discounted from the Big-O exponent.
	//
	// A call made once per round of a batch loop is the batched call, not an N+1
	// (batchloop.go). One inside its drain loop has a different innermost loop.
	scope := w.callScope()
	if scope != nil && scope.batch {
		return
	}
	// The same for a call made once per round of a poll, a retry or a cursor
	// (pollloop.go), unless a loop around it walks data: a retry per element is
	// still a request per element, at that loop's depth.
	if scope != nil && scope.round && w.scalingDepth == 0 {
		return
	}
	// Nor is a call in a block that ends by leaving the loop (terminal.go).
	if scope != nil && scope.holdsTerminal(w.callStart) {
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

func (w *pyWalker) pushOwner(idx int) { w.ownerStack = append(w.ownerStack, idx) }
func (w *pyWalker) popOwner() {
	if len(w.ownerStack) > 0 {
		w.ownerStack = w.ownerStack[:len(w.ownerStack)-1]
	}
}
func (w *pyWalker) currentOwner() *facts.Fact {
	if len(w.ownerStack) == 0 {
		return nil
	}
	return &w.out[w.ownerStack[len(w.ownerStack)-1]]
}

// currentOwnerIdx is currentOwner as an index into w.out, for edges resolved after
// the walk: a *Fact would dangle as soon as a later append reallocates w.out.
func (w *pyWalker) currentOwnerIdx() int {
	if len(w.ownerStack) == 0 {
		return -1
	}
	return w.ownerStack[len(w.ownerStack)-1]
}

func (w *pyWalker) enclosingType() string { return strings.Join(w.typeStack, ".") }

func (w *pyWalker) qualify(name string) string {
	if t := w.enclosingType(); t != "" {
		return t + "." + name
	}
	return name
}

func (w *pyWalker) pushType(name string, methods map[string]bool) {
	w.typeStack = append(w.typeStack, name)
	w.methodSets = append(w.methodSets, methods)
}

func (w *pyWalker) popType() {
	if len(w.typeStack) > 0 {
		w.typeStack = w.typeStack[:len(w.typeStack)-1]
	}
	if len(w.methodSets) > 0 {
		w.methodSets = w.methodSets[:len(w.methodSets)-1]
	}
	if len(w.attrTypes) > len(w.typeStack) {
		w.attrTypes = w.attrTypes[:len(w.attrTypes)-1]
	}
	if len(w.clientAttrs) > len(w.typeStack) {
		w.clientAttrs = w.clientAttrs[:len(w.clientAttrs)-1]
	}
	if len(w.instanceTables) > len(w.typeStack) {
		w.instanceTables = w.instanceTables[:len(w.instanceTables)-1]
	}
	if len(w.returnTypes) > len(w.typeStack) {
		w.returnTypes = w.returnTypes[:len(w.returnTypes)-1]
	}
	if len(w.fabBases) > len(w.typeStack) {
		w.fabBases = w.fabBases[:len(w.fabBases)-1]
	}
}

// fabRouteBase is the path Flask-AppBuilder serves a class's @expose routes under,
// read from the class's own attributes: `route_base` when set, otherwise a REST API's
// `/api/<version>/<resource_name>` (version "v1" unless the class sets one). "" when
// the class sets neither: an inherited base, or a view's class-name default, is not
// read, and the route keeps its bare path.
func fabRouteBase(body *sitter.Node, src []byte) string {
	if body == nil {
		return ""
	}
	attrs := map[string]string{}
	for i := uint(0); i < uint(body.NamedChildCount()); i++ {
		stmt := body.NamedChild(i)
		if kindOf(stmt) != "expression_statement" || stmt.NamedChildCount() == 0 {
			continue
		}
		as := stmt.NamedChild(0)
		if kindOf(as) != "assignment" {
			continue
		}
		left, right := as.ChildByFieldName("left"), as.ChildByFieldName("right")
		if left == nil || right == nil || kindOf(left) != "identifier" || kindOf(right) != "string" {
			continue
		}
		switch name := pyText(left, src); name {
		case "route_base", "resource_name", "version":
			attrs[name] = strings.Trim(pyText(right, src), `"'`)
		}
	}
	if base, ok := attrs["route_base"]; ok {
		return base
	}
	if res := attrs["resource_name"]; res != "" {
		version := attrs["version"]
		if version == "" {
			version = "v1"
		}
		return "/api/" + version + "/" + res
	}
	return ""
}

// currentFabBase is the Flask-AppBuilder base of the innermost enclosing class.
func (w *pyWalker) currentFabBase() string {
	if len(w.fabBases) == 0 || len(w.fabBases) != len(w.typeStack) {
		return ""
	}
	return w.fabBases[len(w.fabBases)-1]
}

// inClassBody says whether the walk is in the body of the innermost class itself,
// where its members are in scope, and not in one of its methods.
func (w *pyWalker) inClassBody() bool {
	i := w.currentOwnerIdx()
	return i >= 0 && len(w.typeStack) > 0 && w.out[i].Name == w.module+"."+w.enclosingType()
}

func (w *pyWalker) currentMethods() map[string]bool {
	if len(w.methodSets) == 0 {
		return nil
	}
	return w.methodSets[len(w.methodSets)-1]
}

// walkModule iterates the top-level statements of a module node.
func (w *pyWalker) walkModule(root *sitter.Node) {
	w.root = root
	w.funcReturns = collectFuncReturnAnnotations(root, w.src)
	w.fixedCalls = fixedLiteralFunctions(root, w.src)
	w.moduleNames = moduleLevelNames(root, w.src)
	w.typeAliases = collectTypeAliases(root, w.src, w.moduleNames)
	w.moduleRegistries = collectModuleRegistries(root, w.src)
	if path.Base(w.relFile) == "__main__.py" {
		// `python -m pkg` runs the whole file as the program: its module-level code is
		// the main, and a main guard in it is always true, so it is part of that body.
		for i := uint(0); i < uint(root.ChildCount()); i++ {
			w.walkStatement(root.Child(i))
		}
		w.walkMainBody(root, root)
	} else {
		for i := uint(0); i < uint(root.ChildCount()); i++ {
			child := root.Child(i)
			w.walkStatement(child)
			if isMainGuard(child, w.src) {
				w.walkMainGuard(child)
				continue
			}
			// Collect module-scope call edges (e.g. `app = cached_app(...)`), which have
			// no enclosing symbol owner and are otherwise invisible to the dead-code
			// detector. Nested class/function bodies are skipped — they own their calls.
			w.walkTopLevelCalls(child)
		}
	}
	w.bindCallRouteHandlers()
	table := w.argparseCommands(root)
	if len(w.fileRefs) > 0 || len(w.commandAttaches) > 0 || len(table) > 0 {
		props := map[string]any{"language": "python"}
		if len(w.commandAttaches) > 0 {
			props[propCommandAttaches] = w.commandAttaches
		}
		if len(table) > 0 {
			props[propCommandTable] = table
		}
		if len(w.fileThroughModule) > 0 {
			props[propCallsThroughModule] = w.fileThroughModule
		}
		w.out = append(w.out, facts.Fact{
			Kind:      facts.KindFileRef,
			Name:      w.relFile,
			File:      w.relFile,
			Line:      1,
			Props:     props,
			Relations: w.fileRefs,
		})
	}
}

// noteAddCommand records `group.add_command(cmd)` and `group.add_command(cmd,
// name="x")` in a click file, both names as targets, for composeCommandNames.
func (w *pyWalker) noteAddCommand(call *sitter.Node) {
	fn := call.ChildByFieldName("function")
	args := call.ChildByFieldName("arguments")
	if fn == nil || args == nil || kindOf(fn) != "attribute" {
		return
	}
	obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
	if obj == nil || attr == nil || kindOf(obj) != "identifier" || pyText(attr, w.src) != "add_command" {
		return
	}
	// Last: it scans the whole file, and this runs for every attribute call.
	if !importsCommandLibrary(w.src) {
		return
	}
	var cmd, name string
	for i := uint(0); i < args.NamedChildCount(); i++ {
		a := args.NamedChild(i)
		switch kindOf(a) {
		case "identifier":
			if cmd == "" {
				cmd = pyText(a, w.src)
			}
		case "keyword_argument":
			k, v := a.ChildByFieldName("name"), a.ChildByFieldName("value")
			if k != nil && v != nil && pyText(k, w.src) == "name" && kindOf(v) == "string" {
				name = unquotePyType(pyText(v, w.src))
			}
		}
	}
	group, target := w.valueRefTarget(pyText(obj, w.src)), w.valueRefTarget(cmd)
	if group == "" || target == "" {
		return
	}
	w.commandAttaches = append(w.commandAttaches, group+"\t"+target+"\t"+name)
}

// walkTopLevelCalls scans a module-level statement subtree for call sites,
// recording each as a file-scope RelCalls edge. It descends through compound
// statements (if/for/with/try blocks) but stops at nested class/function
// definitions, whose calls are attributed to their own symbol owner, and at
// import statements, which are not calls.
func (w *pyWalker) walkTopLevelCalls(node *sitter.Node) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "class_definition", "function_definition", "decorated_definition",
		"import_statement", "import_from_statement":
		return
	case "call":
		if rel, ok := w.getattrRefRelation(node); ok {
			w.fileRefs = append(w.fileRefs, rel)
		}
		if fn := node.ChildByFieldName("function"); fn != nil {
			w.emitFileRefCall(fn)
		}
		w.emitCallRoute(node)
		w.noteAddCommand(node)
		if args := node.ChildByFieldName("arguments"); args != nil {
			w.fileRefs = append(w.fileRefs, w.argRefRelations(args)...)
		}
	case "assignment":
		// A module-level assignment whose RHS carries def names installs those
		// symbols as values (the click monkeypatch idiom `click.echo = handler`,
		// dispatch-table entries, alias exports, or `run, label = handler, "x"`).
		// Fold every bare identifier value so the referenced defs are not
		// mis-flagged dead. resolveCall (via emitFileRefCall) gates on moduleDefs,
		// so ordinary variables and tuple literals resolve to nothing. Nested calls
		// in the RHS are still caught by the generic recursion below.
		right := node.ChildByFieldName("right")
		if kindOf(right) == "boolean_operator" {
			w.emitFallbackRefs(right)
			break
		}
		for _, ident := range collectRefValueIdents(right) {
			w.emitFileRef(ident, false)
		}
	case "string":
		if rel, ok := w.stringRefRelation(node); ok {
			w.fileRefs = append(w.fileRefs, rel)
		}
	case "dictionary", "list", "set", "tuple":
		w.emitCollectionValueRefs(node)
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.walkTopLevelCalls(node.Child(i))
	}
}

// emitFileRefCall resolves a module-level callee node and records a file-scope
// reference. Mirrors emitCallEdge but without an owner, self/cls handling, or
// complexity metrics (none apply at module scope). KindFileRef carries only
// RelCalls, so capitalized constructors are folded in as calls too.
func (w *pyWalker) emitFileRefCall(fn *sitter.Node) {
	w.emitFileRef(fn, true)
}

// emitFileRef is emitFileRefCall for a node that is called, or one only read as a
// value (called=false), where a name in capitals is a constant and not a class.
func (w *pyWalker) emitFileRef(fn *sitter.Node, called bool) {
	switch kindOf(fn) {
	case "identifier":
		name := pyText(fn, w.src)
		if pyBuiltins[name] {
			return
		}
		if pyCapitalized(name) {
			target := name
			if called || !pyConstantName(name) {
				target = w.constructedTarget(name)
			}
			w.fileRefs = append(w.fileRefs, facts.Relation{Kind: facts.RelCalls, Target: target})
			return
		}
		if target := w.resolveCall(name); target != "" {
			w.fileRefs = append(w.fileRefs, facts.Relation{Kind: facts.RelCalls, Target: target})
		}
	case "attribute":
		objNode := fn.ChildByFieldName("object")
		attrNode := fn.ChildByFieldName("attribute")
		if objNode == nil || attrNode == nil {
			return
		}
		obj := pyText(objNode, w.src)
		attr := pyText(attrNode, w.src)
		if qualType := w.resolveVarType(obj); qualType != "" {
			w.fileRefs = append(w.fileRefs, facts.Relation{Kind: facts.RelCalls, Target: qualType + "." + attr})
			if w.throughModuleStep(obj) {
				w.fileThroughModule = append(w.fileThroughModule, qualType+"."+attr)
			}
		}
	}
}

// emitDecoratorRef records a use of a decorator function so `@my_decorator`
// (which never appears as a call node) marks the decorator used. The decorator
// root is resolved via the import map (absolute imports) or same-module
// fallback; unresolved builtins (`@property`, `@staticmethod`) are skipped.
func (w *pyWalker) emitDecoratorRef(dec string) {
	if dec == "" {
		return
	}
	if i := strings.IndexByte(dec, '.'); i >= 0 {
		root := dec[:i]
		tail := dec[i+1:]
		if qt := w.resolveVarType(root); qt != "" {
			w.fileRefs = append(w.fileRefs, facts.Relation{Kind: facts.RelCalls, Target: qt + "." + tail})
		}
		return
	}
	if pyBuiltins[dec] {
		return
	}
	if target := w.resolveCall(dec); target != "" {
		w.fileRefs = append(w.fileRefs, facts.Relation{Kind: facts.RelCalls, Target: target})
	}
}

func (w *pyWalker) walkStatement(node *sitter.Node) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "import_statement":
		w.handleImport(node)
	case "import_from_statement":
		w.handleFromImport(node)
	case "class_definition":
		w.handleClass(node, nil)
	case "function_definition":
		w.handleFunction(node, nil)
	case "decorated_definition":
		w.handleDecoratedDefinition(node)
	case "expression_statement":
		// __tablename__ = "foo" (SQLAlchemy) lives here at class body level.
		// urlpatterns = [...] (Django) lives at module level.
		w.handleExprStatement(node)
	case "assignment":
		// tree-sitter may parse assignments as "assignment" nodes at module level.
		w.handleAssignment(node)
	case "block":
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.walkStatement(node.Child(i))
		}
	case "try_statement", "if_statement":
		// Module-level compound statements are module scope at runtime: the
		// try/except ImportError dual-import idiom, `if __name__ == "__main__":`
		// imports, and `if TYPE_CHECKING:` type-level imports all live here.
		// registerBodyImports descends the whole subtree registering those
		// imports (handling the except-branch fallback) and stops at nested
		// def/class nodes. Those are emitted by walkConditionalDefs, once per name,
		// except where an import in the statement binds the name: that def is an
		// ImportError shim's fallback, and a symbol for it would only be a dead-code
		// false positive. Module-level *calls* and assignment value refs in these
		// blocks are still collected by walkTopLevelCalls, which descends through
		// compound statements.
		// `if TYPE_CHECKING:` is the one module-level conditional that never runs:
		// its imports exist for the type checker only, so they are off the import
		// path even though every other module-level if/try is on it.
		prevDeferred := w.importDeferred
		if isTypeCheckingGuard(node, w.src) {
			w.importDeferred = true
		}
		w.registerBodyImports(node)
		w.importDeferred = prevDeferred
		if !isTypeCheckingGuard(node, w.src) {
			w.walkGuardedRoutes(node)
			w.walkConditionalDefs(node)
		}
	}
}

// walkMainGuard gives the body of `if __name__ == "__main__":` to a function
// `<module>.__main__`: it runs when the file is run as a program, so its calls belong
// to an entry the flows start from, not to the file. The name cannot be a def's, so it
// never merges with the module's own main. An else branch runs on import and stays
// module scope. A body that calls nothing gets no symbol.
func (w *pyWalker) walkMainGuard(guard *sitter.Node) {
	for _, field := range []string{"condition", "alternative"} {
		for i := uint(0); i < uint(guard.ChildCount()); i++ {
			if guard.FieldNameForChild(uint32(i)) == field {
				w.walkTopLevelCalls(guard.Child(i))
			}
		}
	}
	if body := guard.ChildByFieldName("consequence"); body != nil {
		w.walkMainBody(guard, body)
	}
}

// walkMainBody makes body, spanning span, the function <module>.__main__ and walks
// its calls into it. At module scope the definitions keep their own walk and are
// skipped. A body that calls nothing gets no symbol.
func (w *pyWalker) walkMainBody(span, body *sitter.Node) {
	qualName := w.module + "." + mainGuardName
	props := map[string]any{
		"symbol_kind": facts.SymbolFunc,
		"language":    "python",
		"exported":    false,
		mainGuardProp: true,
	}
	w.out = append(w.out, facts.Fact{
		Kind:      facts.KindSymbol,
		Name:      qualName,
		File:      w.relFile,
		Line:      int(span.StartPosition().Row) + 1,
		EndLine:   tsutil.EndLine(span),
		Props:     props,
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	idx := len(w.out) - 1
	w.pushOwner(idx)
	w.walkOwnedBody(nil, body, qualName, props, false)
	w.popOwner()
	// Only while it is the last fact: a walk that emitted after it holds indexes into
	// w.out.
	if idx == len(w.out)-1 && len(w.out[idx].Relations) == 1 {
		w.out = w.out[:idx]
	}
}

// mainGuardName is the function a main guard's body is (walkMainGuard).
const mainGuardName = "__main__"

// mainGuardProp marks the fact walkMainBody made until dropCalllessMainGuards has
// seen it: a call on a typed receiver keeps the body at walk time and can still
// resolve to nothing.
const mainGuardProp = "main_guard_pending"

// dropCalllessMainGuards removes the main-guard functions that resolution left
// without a call, and the working prop from the others.
func dropCalllessMainGuards(allFacts []facts.Fact) []facts.Fact {
	out := allFacts[:0]
	for _, f := range allFacts {
		if f.Kind == facts.KindSymbol && f.Props[mainGuardProp] == true {
			delete(f.Props, mainGuardProp)
			if len(f.Relations) == 1 && f.Relations[0].Kind == facts.RelDeclares {
				continue
			}
		}
		out = append(out, f)
	}
	return out
}

// isMainGuard reports whether an if_statement is the `if __name__ == "__main__":`
// block of a script.
func isMainGuard(node *sitter.Node, src []byte) bool {
	if kindOf(node) != "if_statement" {
		return false
	}
	cond := node.ChildByFieldName("condition")
	if cond == nil {
		return false
	}
	text := pyText(cond, src)
	return strings.Contains(text, "__name__") && strings.Contains(text, "__main__")
}

// walkConditionalDefs emits the classes and functions guardedDefs reads from a
// module-level if/else or try/except. A decorated definition whose decorator
// declares a route is left to walkGuardedRoutes, which emits it.
func (w *pyWalker) walkConditionalDefs(stmt *sitter.Node) {
	for _, d := range guardedDefs(stmt, w.src, w.moduleNames) {
		switch {
		case kindOf(d) == "decorated_definition":
			if !hasRouteDecorator(d, w.src) {
				w.handleDecoratedDefinition(d)
			}
		case kindOf(d) == "class_definition":
			w.handleClass(d, nil)
		default:
			w.handleFunction(d, nil)
		}
	}
}

// guardedDefs returns the definitions a module-level if/else or try/except binds at
// module scope: `if PROVIDER == "a": class Graph ... else: class Graph ...` binds
// Graph whichever branch runs, and an importer names it. Each name is returned once,
// from its first declaration, and not at all when the module declares it outside the
// statement (moduleNames) or an import in the statement binds it: then the definition
// is the fallback of a shim (`try: from fast import parse except ImportError: def
// parse`), and the name means the import. `if TYPE_CHECKING:` and the `__main__`
// block bind nothing here.
func guardedDefs(stmt *sitter.Node, src []byte, moduleNames map[string]bool) []*sitter.Node {
	if isTypeCheckingGuard(stmt, src) || isMainGuard(stmt, src) {
		return nil
	}
	imported := map[string]bool{}
	var defs []*sitter.Node
	var collect func(n *sitter.Node)
	collect = func(n *sitter.Node) {
		switch kindOf(n) {
		case "function_definition", "class_definition", "decorated_definition":
			defs = append(defs, n)
			return
		case "import_statement", "import_from_statement":
			for name := range importedNames(n, src) {
				imported[name] = true
			}
			return
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			collect(n.Child(i))
		}
	}
	collect(stmt)
	seen := map[string]bool{}
	out := defs[:0]
	for _, d := range defs {
		name := pyFuncName(definitionOf(d), src)
		if name == "" || imported[name] || moduleNames[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, d)
	}
	return out
}

// definitionOf is the class or function a decorated definition wraps, or n.
func definitionOf(n *sitter.Node) *sitter.Node {
	if kindOf(n) == "decorated_definition" {
		if def := n.ChildByFieldName("definition"); def != nil {
			return def
		}
	}
	return n
}

// hasRouteDecorator reports whether a decorated definition carries a decorator
// walkGuardedRoutes emits from.
func hasRouteDecorator(n *sitter.Node, src []byte) bool {
	for i := uint(0); i < uint(n.ChildCount()); i++ {
		if c := n.Child(i); kindOf(c) == "decorator" {
			text := pyText(c, src)
			if routeMethodRe.MatchString(text) || exposeDecoratorRe.MatchString(text) {
				return true
			}
		}
	}
	return false
}

// importedNames returns the local names an import statement binds.
func importedNames(n *sitter.Node, src []byte) map[string]bool {
	out := map[string]bool{}
	for i := uint(0); i < uint(n.NamedChildCount()); i++ {
		c := n.NamedChild(i)
		if n.FieldNameForNamedChild(uint32(i)) == "module_name" {
			continue
		}
		switch kindOf(c) {
		case "dotted_name":
			out[firstSeg(pyText(c, src))] = true
			if kindOf(n) == "import_from_statement" {
				out[lastComponent(pyText(c, src))] = true
			}
		case "aliased_import":
			if a := c.ChildByFieldName("alias"); a != nil {
				out[pyText(a, src)] = true
			}
		}
	}
	return out
}

// moduleLevelNames returns the names a module's top-level statements declare with
// def or class.
func moduleLevelNames(root *sitter.Node, src []byte) map[string]bool {
	out := map[string]bool{}
	for i := uint(0); i < uint(root.ChildCount()); i++ {
		c := root.Child(i)
		if kindOf(c) == "decorated_definition" {
			c = c.ChildByFieldName("definition")
		}
		switch kindOf(c) {
		case "class_definition", "function_definition":
			if name := pyFuncName(c, src); name != "" {
				out[name] = true
			}
		}
	}
	return out
}

// isTypeCheckingGuard reports whether an if_statement is guarded by
// typing.TYPE_CHECKING, whose body is never executed at runtime.
func isTypeCheckingGuard(node *sitter.Node, src []byte) bool {
	if kindOf(node) != "if_statement" {
		return false
	}
	cond := node.ChildByFieldName("condition")
	if cond == nil {
		return false
	}
	return strings.Contains(pyText(cond, src), "TYPE_CHECKING")
}

// handleImport handles `import foo.bar` — emits KindDependency + RelImports.
func (w *pyWalker) handleImport(node *sitter.Node) {
	emit := w.claimImport(node)
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if kindOf(c) == "dotted_name" || kindOf(c) == "aliased_import" {
			var name, alias string
			if kindOf(c) == "aliased_import" {
				nameNode := c.ChildByFieldName("name")
				aliasNode := c.ChildByFieldName("alias")
				if nameNode == nil {
					continue
				}
				name = pyText(c.ChildByFieldName("name"), w.src)
				if aliasNode != nil {
					alias = pyText(aliasNode, w.src)
				}
			} else {
				name = pyText(c, w.src)
			}
			w.noteModalImport(name)
			target := w.module + " -> " + name
			if emit {
				w.out = append(w.out, facts.Fact{
					Kind:  facts.KindDependency,
					Name:  target,
					File:  w.relFile,
					Line:  int(node.StartPosition().Row) + 1,
					Props: w.importProps(nil),
					Relations: []facts.Relation{
						{Kind: facts.RelImports, Target: name},
					},
				})
			}
			local := alias
			if local == "" {
				if dot := strings.LastIndex(name, "."); dot >= 0 {
					local = name[dot+1:]
				} else {
					local = name
				}
			}
			// Record the dotted module path (e.g. "a.b.c") so attribute calls on the
			// bound name emit an edge. resolveCallTargetsWith (post-pass) rewrites internal
			// targets to slash symbol names and drops genuinely-external ones.
			w.setImport(local, name)
			// Without an alias the module is written in full where it is used, and so
			// is each package on the way to it.
			if alias == "" {
				for end := len(name); strings.IndexByte(name[:end], '.') >= 0; end = strings.LastIndexByte(name[:end], '.') {
					w.setImport(name[:end], name[:end])
				}
			}
		}
	}
}

// handleFromImport handles `from foo.bar import Baz, Qux`.
func (w *pyWalker) handleFromImport(node *sitter.Node) {
	moduleNode := node.ChildByFieldName("module_name")
	if moduleNode == nil {
		return
	}
	moduleName := pyText(moduleNode, w.src)
	w.noteModalImport(moduleName)

	if !strings.HasPrefix(moduleName, ".") {
		if w.fromModules == nil {
			w.fromModules = make(map[string]bool)
		}
		w.fromModules[moduleName] = true
	}

	// Determine if this is an intra-project import (relative or same-tree dotted).
	isRelative := strings.HasPrefix(moduleName, ".") ||
		strings.HasPrefix(pyText(node, w.src), "from .")

	target := w.module + " -> " + moduleName
	depProps := w.importProps(map[string]any{"from": true})
	if w.claimImport(node) {
		w.out = append(w.out, facts.Fact{
			Kind:  facts.KindDependency,
			Name:  target,
			File:  w.relFile,
			Line:  int(node.StartPosition().Row) + 1,
			Props: depProps,
			Relations: []facts.Relation{
				{Kind: facts.RelImports, Target: moduleName},
			},
		})
	}

	// For __init__.py, record the imported short names so the dead-code tool can
	// treat them as re-exported (part of the package's public surface) and not
	// flag them as orphans. Kept only here to avoid bloating every from-import.
	isInit := w.relFile == "__init__.py" || strings.HasSuffix(w.relFile, "/__init__.py")
	var reexported []string
	bindings := make(map[string]string)

	// Map each imported name to a resolvable target or "" (external).
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if kindOf(c) != "dotted_name" && kindOf(c) != "identifier" && kindOf(c) != "aliased_import" {
			continue
		}
		// The module the names come from is a dotted_name too, and binds nothing.
		if c.StartByte() == moduleNode.StartByte() {
			continue
		}
		var localName, importedName string
		if kindOf(c) == "aliased_import" {
			n := c.ChildByFieldName("name")
			a := c.ChildByFieldName("alias")
			if n == nil {
				continue
			}
			importedName = pyText(n, w.src)
			if a != nil {
				localName = pyText(a, w.src)
			} else {
				localName = importedName
			}
		} else {
			importedName = pyText(c, w.src)
			localName = importedName
		}
		if localName != "" && importedName != "" && importedName != "*" {
			bindings[localName] = importedName
		}

		if isInit && importedName != "" && importedName != "*" {
			reexported = append(reexported, importedName)
		}

		if isRelative {
			w.setImport(localName, w.relativeImportTarget(moduleName, importedName))
		} else {
			// Absolute import (e.g. `from airflow.models import DAG`): record the
			// dotted module path so calls to this name emit an edge. resolveCallTargetsWith
			// (post-pass) rewrites internal targets to slash symbol names and drops
			// genuinely-external ones. Relative imports are handled above.
			w.setImport(localName, moduleName+"."+importedName)
		}
	}

	if len(bindings) > 0 {
		depProps["bindings"] = bindings
	}
	if len(reexported) > 0 {
		depProps["reexports"] = reexported
	}
	if isInit && firstChildOfKind(node, "wildcard_import") != nil {
		depProps[propReexportsStar] = true
	}
}

// propReexportsStar marks a package's `from .mod import *`: the package hands on
// every public name mod defines (see buildReexportIndex).
const propReexportsStar = "reexports_star"

// noteModalImport records that this file imports Modal, gating the generic
// @app.function()/@app.cls() decorators (see pyWalker.importsModal).
func (w *pyWalker) noteModalImport(module string) {
	if module == "modal" || strings.HasPrefix(module, "modal.") {
		w.importsModal = true
	}
	if module == "behave" || strings.HasPrefix(module, "behave.") || module == "pytest_bdd" || strings.HasPrefix(module, "pytest_bdd.") {
		w.importsBDD = true
	}
}

// applyBDDStep marks a behave or pytest-bdd step definition: the runner matches
// a feature file's step text to it, and nothing calls it by name.
func applyBDDStep(props map[string]any, decoratorName string, importsBDD bool) {
	if !importsBDD {
		return
	}
	last := decoratorName
	if i := strings.LastIndex(last, "."); i >= 0 {
		last = last[i+1:]
	}
	switch last {
	case "given", "when", "then", "step", "Given", "When", "Then", "Step", "scenario", "scenarios":
		props["framework_registered"] = true
	}
}

// relativeImportTarget binds a name imported by a relative from-import. Each dot
// past the first climbs one package (`from ..deps import f` in app/routers is
// app/deps.f). An imported name that is itself a module file (`from .internal
// import admin`, the usual way an application imports its routers) binds to that
// module's path, so `admin.router` names the router it defines rather than a
// symbol "admin" inside app/internal.
func (w *pyWalker) relativeImportTarget(moduleName, importedName string) string {
	base, _ := resolveRelative(moduleName, w.dir)
	if base == "." {
		return importedName // imported from the root package: nothing to qualify it with
	}
	if sub := base + "/" + importedName; w.fileModules[sub] || w.fileModules[sub+"/__init__"] {
		return sub // a submodule, or a subpackage (`from . import explore`)
	}
	return base + "." + importedName
}

func (w *pyWalker) setImport(local, target string) {
	if local == "" || local == "*" {
		return
	}
	if w.importMap == nil {
		w.importMap = make(map[string]string)
	}
	if w.importFallback {
		if _, exists := w.importMap[local]; exists {
			return
		}
	}
	if w.importsShared {
		w.importMap = maps.Clone(w.importMap)
		w.importsShared = false
	}
	w.importMap[local] = target
	w.typeImports = nil
}

// openImportScope starts a function scope: an import registered until the returned
// function runs binds its name in that function only. `from a import Cart` in one
// function must not answer for the `Cart` of the next.
func (w *pyWalker) openImportScope() func() {
	outer, shared := w.importMap, w.importsShared
	outermost := !w.inImportScope
	if outermost {
		w.inImportScope, w.outerImports = true, outer
	}
	w.importsShared = outer != nil
	return func() {
		for name, target := range w.importMap {
			if outer[name] == target {
				continue
			}
			if w.bodyImports == nil {
				w.bodyImports = make(map[string]string)
				w.bodyImportsDiffer = make(map[string]bool)
			}
			if prev, ok := w.bodyImports[name]; ok && prev != target {
				w.bodyImportsDiffer[name] = true
			}
			w.bodyImports[name] = target
		}
		if w.importsShared != (outer != nil) || len(w.importMap) != len(outer) {
			w.typeImports = nil
		}
		w.importMap, w.importsShared = outer, shared
		if outermost {
			w.inImportScope, w.outerImports = false, nil
		}
	}
}

// imported returns what an import binds name to, and whether one does. A name nothing
// in scope binds is a module-level one that some function installs (`global load`
// before `from x import load`, or the names it imports and returns), so it falls back
// to what the functions of the file import under it, when they agree. A definition of
// the file comes before that. Whether a local hides the name is the caller's to ask.
func (w *pyWalker) imported(name string) (string, bool) {
	if t, ok := w.importMap[name]; ok {
		return t, true
	}
	t, ok := w.bodyImports[name]
	switch {
	case !ok:
		return "", false
	case w.idx != nil && w.idx.moduleDefs[w.module][name]:
		return w.module + "." + name, true
	case w.bodyImportsDiffer[name]:
		return "", false
	}
	return t, true
}

// typeNames is imported as one map, for the passes that read the types a function or
// class declares.
func (w *pyWalker) typeNames() map[string]string {
	if len(w.bodyImports) == 0 && len(w.typeAliases) == 0 {
		return w.importMap
	}
	if w.typeImports == nil {
		out := maps.Clone(w.bodyImports)
		if out == nil {
			out = make(map[string]string, len(w.importMap)+len(w.typeAliases))
		}
		for name := range w.bodyImports {
			if t, ok := w.imported(name); ok {
				out[name] = t
			} else {
				delete(out, name)
			}
		}
		maps.Copy(out, w.importMap)
		// An alias names its class, unless an import binds the name too.
		for alias, class := range w.typeAliases {
			if _, bound := out[alias]; bound {
				continue
			}
			if t := resolveTypeNamePy(class, w.module, out); t != "" {
				out[alias] = t
			}
		}
		w.typeImports = out
	}
	return w.typeImports
}

// fileImports is every import of the file, for the passes that read it without
// scopes. A module-level binding wins over one made inside a function.
func (w *pyWalker) fileImports() map[string]string {
	if len(w.bodyImports) == 0 {
		return w.importMap
	}
	out := maps.Clone(w.bodyImports)
	maps.Copy(out, w.importMap)
	return out
}

// handleDecoratedDefinition unwraps `@decorator\ndef/class ...` nodes.
func (w *pyWalker) handleDecoratedDefinition(node *sitter.Node) {
	var decorators []string
	var pendingApiViewMethods []string
	// pendingRouteIndices holds w.out indices of route facts emitted from
	// decorators before we see the handler name. Indices are used (not pointers)
	// because subsequent appends to w.out may reallocate its backing array.
	var pendingRouteIndices []int
	// isRouteHandler is set when a route-method decorator (@r.get/post/…) is present
	// in any form (literal, path= keyword, or computed path). The handler is
	// dispatched by the framework, so it is tagged as an entry point.
	var isRouteHandler bool
	// commandDecorator is the text of a click or typer @<group>.command(...) on
	// this definition, "" when there is none.
	var commandDecorator string
	// groupDecorator is the text of a click @<group>.group(...) on this definition.
	var groupDecorator string
	// toolDecorator is the text of an MCP @<server>.tool(...) or @tool(...) on this
	// definition, "" when there is none.
	var toolDecorator string

	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		switch kindOf(c) {
		case "decorator":
			text := pyText(c, w.src)
			if commandDecoratorRe.MatchString(text) {
				commandDecorator = text
			}
			if groupDecoratorRe.MatchString(text) {
				groupDecorator = text
			}
			if toolDecoratorRe.MatchString(text) {
				toolDecorator = text
			}
			// Walk decorator-call arguments for nested calls / value refs, e.g.
			// @router.get(dependencies=[Depends(requires_access_asset(method="GET"))]).
			// These expressions are evaluated at import time but live inside the
			// signature node, so no other pass reaches them. Done before the route/
			// apiview branches below (which `continue`) so it runs for every decorator.
			if call := firstChildOfKind(c, "call"); call != nil {
				if args := call.ChildByFieldName("arguments"); args != nil {
					w.walkTopLevelCalls(args)
					// walkTopLevelCalls finds nested CALLS; a function handed to a
					// decorator as a VALUE (@override_run_tasks(run_tasks_distributed),
					// @register(handler)) is a bare identifier and slips past it. That is
					// a real use — the decorator stores the function and the framework
					// invokes it — so without this the referenced function reads as dead.
					w.fileRefs = append(w.fileRefs, w.argRefRelations(args)...)
				}
			}
			// A route-method decorator in any path form (literal, path= keyword, or a
			// computed expression the route regex below cannot parse) marks this a
			// framework-dispatched handler. Covers @r.get / @app.route and Flask-AppBuilder
			// @expose (which has no receiver dot, so routeMethodRe alone misses it).
			isRoute, emitted := w.emitDecoratorRoute(c, text, &pendingRouteIndices)
			if isRoute {
				isRouteHandler = true
			}
			if emitted {
				continue
			}
			// DRF @api_view(['GET','POST']).
			if m := apiViewRe.FindStringSubmatch(text); m != nil {
				pendingApiViewMethods = append(pendingApiViewMethods, httpMethodWordRe.FindAllString(m[1], -1)...)
				continue
			}
			// Generic decorator name capture.
			if m := decoratorRe.FindStringSubmatch(text); m != nil {
				decorators = append(decorators, m[1])
			}

		case "function_definition":
			// @overload stubs are type-checker-only annotations with no runtime
			// body — skip them to avoid duplicate symbol facts.
			if hasDecorator(decorators, "overload") {
				continue
			}
			fnIdx := len(w.out)
			w.handleFunction(c, decorators)
			if commandDecorator != "" && fnIdx < len(w.out) && w.out[fnIdx].Kind == facts.KindSymbol && importsCommandLibrary(w.src) {
				if name := commandName(commandDecorator, pyFuncName(c, w.src)); name != "" {
					w.out[fnIdx].SetProp("command", name)
					w.out[fnIdx].SetProp(propCommandLeaf, declaredCommandName(commandDecorator, pyFuncName(c, w.src)))
					if t := w.valueRefTarget(decoratorGroup(commandDecorator, commandDecoratorRe)); t != "" {
						w.out[fnIdx].SetProp(propCommandParent, t)
					}
				}
			}
			if groupDecorator != "" && fnIdx < len(w.out) && w.out[fnIdx].Kind == facts.KindSymbol && importsCommandLibrary(w.src) {
				w.out[fnIdx].SetProp(propCommandGroup, declaredCommandName(groupDecorator, pyFuncName(c, w.src)))
				if t := w.valueRefTarget(decoratorGroup(groupDecorator, groupDecoratorRe)); t != "" {
					w.out[fnIdx].SetProp(propCommandParent, t)
				}
			}
			if toolDecorator != "" && fnIdx < len(w.out) && w.out[fnIdx].Kind == facts.KindSymbol && importsMCP(w.src, toolDecorator) {
				w.out[fnIdx].SetProp("tool", toolName(toolDecorator, pyFuncName(c, w.src)))
				w.out[fnIdx].SetProp("framework_registered", true)
			}
			// Tag a route handler as an entry point (framework-dispatched, no in-code
			// caller). Covers computed/keyword paths the route-fact regex can't parse.
			if isRouteHandler && fnIdx < len(w.out) && w.out[fnIdx].Kind == facts.KindSymbol {
				w.out[fnIdx].SetProp("web_component", "route_handler")
			}
			handlerName := w.module + "." + w.qualify(pyFuncName(c, w.src))
			// The routes name the handler with handled_by only when handleFunction
			// emitted the symbol under exactly that name: a wrong edge feeds
			// impact_analysis and find_path, a missing one only leaves them short.
			var handledBy []facts.Relation
			if fnIdx < len(w.out) && w.out[fnIdx].Kind == facts.KindSymbol && w.out[fnIdx].Name == handlerName {
				handledBy = []facts.Relation{{Kind: facts.RelHandledBy, Target: handlerName}}
			}
			// Back-fill handler into pending FastAPI route facts.
			for _, idx := range pendingRouteIndices {
				w.out[idx].SetProp("handler", handlerName)
				w.out[idx].Relations = append(w.out[idx].Relations, handledBy...)
			}
			// A framework-registration decorator (@compiles, @x.register, @sig.connect,
			// @event.listens_for, Flask hooks) dispatches the function — mark it used.
			for _, dec := range decorators {
				if registrationDecorators[lastComponent(dec)] {
					w.fileRefs = append(w.fileRefs, facts.Relation{Kind: facts.RelCalls, Target: handlerName})
					break
				}
			}
			// @api_view routes — emit after we know the handler name.
			if len(pendingApiViewMethods) > 0 {
				for _, meth := range pendingApiViewMethods {
					w.out = append(w.out, facts.Fact{
						Kind: facts.KindRoute,
						Name: meth + " (view) " + handlerName,
						File: w.relFile,
						Line: int(c.StartPosition().Row) + 1,
						Props: map[string]any{
							facts.PropRole: facts.RoleServer,
							"method":       meth,
							"framework":    "django",
							"handler":      handlerName,
							"language":     "python",
						},
						Relations: handledBy,
					})
				}
			}

		case "class_definition":
			w.handleClass(c, decorators)
		}
	}

	// Record decorator applications as file-scope uses so decorator helpers
	// (`@provide_session`, custom decorators) are not flagged dead.
	for _, dec := range decorators {
		w.emitDecoratorRef(dec)
	}
}

// emitDecoratorRoute emits the server-route facts carried by a single decorator
// node, if it is a route decorator in a form the path regexes can parse.
//
// isRoute reports whether the decorator is a route-method decorator in ANY form
// (literal, path= keyword, or a computed path the regexes cannot read) — the
// caller uses it to tag the handler as a framework-dispatched entry point.
// emitted reports whether route facts were actually appended.
//
// Shared by handleDecoratedDefinition (module- and class-level defs) and
// walkNestedScope (defs nested in a function body), so the two paths cannot
// drift in which decorator forms they recognize.
func (w *pyWalker) emitDecoratorRoute(c *sitter.Node, text string, pending *[]int) (isRoute, emitted bool) {
	// Covers @r.get / @app.route and Flask-AppBuilder @expose (which has no
	// receiver dot, so routeMethodRe alone misses it).
	isRoute = routeMethodRe.MatchString(text) || exposeDecoratorRe.MatchString(text)
	if w.routeDecorators == nil {
		w.routeDecorators = map[uint]bool{}
	}
	if w.routeDecorators[c.StartByte()] {
		return isRoute, true // already emitted by an earlier walk of this decorator
	}
	// FastAPI/Starlette verb decorator (@r.get) or Flask @app.route / @bp.route.
	if m := routeDecoratorRe.FindStringSubmatch(text); m != nil {
		// Flask @X.route takes its verbs from methods=[...] (default GET) and is
		// labelled flask by the idiom itself; the verb shorthand (@r.get) is shared
		// by FastAPI and Flask 2.0, so its label comes from project detection.
		// m[1] is the receiver the route was registered on (the `router` in
		// `@router.get`); emitRouteAt ties the facts to it so composeRouterPrefixes
		// can fold on the prefix it is mounted at.
		methods, framework, websocket := w.decoratorVerbs(m[2], text)
		w.emitRouteAt([]pyPathPart{{lit: m[3]}}, methods, framework, websocket, m[1], int(c.StartPosition().Row)+1, pending)
		w.routeDecorators[c.StartByte()] = true
		return isRoute, true
	}
	// Flask-AppBuilder @expose("/path", methods=[...]).
	if m := exposeDecoratorRe.FindStringSubmatch(text); m != nil {
		path := m[1]
		if base := w.currentFabBase(); base != "" {
			path = facts.JoinRoutePath(base, path)
		}
		w.emitRoutes(path, routeMethods(text), "flask", int(c.StartPosition().Row)+1, pending)
		w.routeDecorators[c.StartByte()] = true
		return isRoute, true
	}
	// A path the literal regex cannot read: a constant, an f-string, a `+`
	// concatenation. Emitted pending, resolved repo-wide by resolveRoutePaths.
	if isRoute && w.emitComputedDecoratorRoute(c, pending) {
		w.routeDecorators[c.StartByte()] = true
		return isRoute, true
	}
	return isRoute, false
}

// emitRoutes appends one KindRoute fact per HTTP method for a server route.
// Name is the bare path (like every other extractor) so the cross-repo linker,
// which treats route Name as the path, can match it; multiple methods on one path
// produce same-Name facts disambiguated by the method prop (the linker indexes by
// (path, method)). Blueprint url_prefix folding is GAP-PY-06; Flask-AppBuilder's
// route_base is folded by the caller (fabRouteBase).
// Each new fact's index is appended to *pending so handleDecoratedDefinition can
// back-fill the handler prop once the function name is known.
func (w *pyWalker) emitRoutes(path string, methods []string, framework string, line int, pending *[]int) {
	if path == "" && !w.emittingPending {
		// `@router.get("")` is the router's own root; composing a mount prefix
		// onto it yields the same as onto "/", and unmounted it must not be "".
		path = "/"
	}
	for _, method := range methods {
		w.out = append(w.out, facts.Fact{
			Kind: facts.KindRoute,
			Name: path,
			File: w.relFile,
			Line: line,
			Props: map[string]any{
				facts.PropRole: facts.RoleServer,
				"method":       method,
				"path":         path,
				"framework":    framework,
				"language":     "python",
			},
		})
		*pending = append(*pending, len(w.out)-1)
	}
}

// verbShorthandFramework picks the framework prop for a bare verb decorator
// (@r.get), shared by FastAPI and Flask 2.0. FastAPI wins when present (preserving
// the historical default); a Flask-only project relabels to flask.
func (w *pyWalker) verbShorthandFramework() string {
	switch {
	case w.isFastAPI:
		return "fastapi"
	case w.isFlask:
		return "flask"
	default:
		return "fastapi"
	}
}

// routeMethods reads the HTTP verbs from a Flask route/expose decorator's
// methods=[...] kwarg, defaulting to GET when absent (Flask's own default).
func routeMethods(decoratorText string) []string {
	if m := routeMethodsListRe.FindStringSubmatch(decoratorText); m != nil {
		if verbs := httpMethodWordRe.FindAllString(m[1], -1); len(verbs) > 0 {
			return verbs
		}
	}
	return []string{"GET"}
}

// handleClass emits a KindSymbol fact for a class and walks its body.
func (w *pyWalker) handleClass(node *sitter.Node, decorators []string) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := pyText(nameNode, w.src)
	qualName := w.module + "." + w.qualify(name)

	props := map[string]any{
		"symbol_kind": facts.SymbolClass,
		"language":    "python",
		// Python has no access keyword; the leading-underscore convention marks
		// a name as private/internal. Lets the dead-code visibility filter work.
		"exported": !strings.HasPrefix(name, "_"),
	}
	if doc := pyDocstring(node, w.src); doc != "" {
		facts.SetDocProp(props, doc)
	}
	rels := []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}}

	// Superclasses.
	var bases []string
	abstract := false
	if args := node.ChildByFieldName("superclasses"); args != nil {
		for i := uint(0); i < uint(args.ChildCount()); i++ {
			c := args.Child(i)
			switch kindOf(c) {
			case "identifier":
				base := pyText(c, w.src)
				bases = append(bases, base)
				rels = append(rels, facts.Relation{Kind: facts.RelImplements, Target: base})
			case "attribute":
				base := pyText(c, w.src)
				bases = append(bases, base)
				rels = append(rels, facts.Relation{Kind: facts.RelImplements, Target: base})
			case "subscript":
				// Generic base: CRUDBase[ModelType, IdType] — strip the type params.
				valueNode := c.ChildByFieldName("value")
				if valueNode != nil {
					base := pyText(valueNode, w.src)
					bases = append(bases, base)
					rels = append(rels, facts.Relation{Kind: facts.RelImplements, Target: base})
				}
			case "keyword_argument":
				// metaclass=ABCMeta makes the class abstract.
				nameNode := c.ChildByFieldName("name")
				valueNode := c.ChildByFieldName("value")
				if nameNode != nil && valueNode != nil &&
					pyText(nameNode, w.src) == "metaclass" &&
					lastComponent(pyText(valueNode, w.src)) == "ABCMeta" {
					abstract = true
				}
			}
		}
	}
	// A class is abstract if it inherits ABC/ABCMeta/Protocol, uses metaclass=ABCMeta,
	// declares any @abstractmethod, or follows the idiomatic duck-typed abstract
	// pattern (a method whose whole body is `raise NotImplementedError`). Recorded so
	// package-metrics abstractness (A) is meaningful for Python (which has no
	// interface keyword and where formal ABCs are the exception, not the rule).
	// A class is also classified as an enum (concrete value enumeration, excluded
	// from N) or a data holder (DTO/schema/record — Pydantic/NamedTuple/TypedDict,
	// concrete by design) so package-metrics does not mislabel such packages.
	enum := false
	dataHolder := false
	for _, base := range bases {
		last := lastComponent(base)
		if pyAbstractBases[last] {
			abstract = true
		}
		if pyEnumBases[last] {
			enum = true
		}
		if isDataHolderBase(last) {
			dataHolder = true
		}
	}
	if !abstract && bodyHasAbstractMethod(node.ChildByFieldName("body"), w.src) {
		abstract = true
	}
	if !abstract && bodyHasNotImplementedMethod(node.ChildByFieldName("body"), w.src) {
		abstract = true
	}
	if abstract {
		props["abstract"] = true
	}
	if len(bases) > 1 {
		props[facts.PropBaseOrder] = slices.Clone(bases)
	}
	if enum {
		props["enum"] = true
	}
	if dataHolder {
		props["data_class"] = true
	}

	for _, dec := range decorators {
		applyDecoratorProps(props, dec, w.importsModal)
		applyBDDStep(props, dec, w.importsBDD)
	}

	// Django classification.
	if w.isDjango {
		for _, base := range bases {
			last := lastComponent(base)
			if djangoModelBases[last] {
				props["framework"] = "django"
				tableName := camelToSnake(name)
				w.out = append(w.out, facts.Fact{
					Kind: facts.KindStorage,
					Name: tableName,
					File: w.relFile,
					Line: int(node.StartPosition().Row) + 1,
					Props: map[string]any{
						"storage_kind": "table",
						"framework":    "django",
						"class":        qualName,
					},
				})
				break
			}
			if djangoCBVBases[last] {
				props["django_component"] = "view"
				props["framework"] = "django"
				break
			}
			if djangoSerializerBases[last] {
				props["django_component"] = "serializer"
				props["framework"] = "django"
				break
			}
		}
	}

	f := facts.Fact{
		Kind:      facts.KindSymbol,
		Name:      qualName,
		File:      w.relFile,
		Line:      int(node.StartPosition().Row) + 1,
		EndLine:   tsutil.EndLine(node),
		Props:     props,
		Relations: rels,
	}

	setDecoratedStart(&f, node)
	w.out = append(w.out, f)
	classIdx := len(w.out) - 1
	w.pushOwner(classIdx)

	bodyNode := node.ChildByFieldName("body")
	w.pushType(name, collectPyMethodNames(bodyNode, w.src))
	w.fabBases = append(w.fabBases, fabRouteBase(bodyNode, w.src))
	attrTypes := collectSelfAttrTypes(bodyNode, w.src, w.typeNames(), w.module, w.bodyImportNames)
	w.attrTypes = append(w.attrTypes, attrTypes)
	w.clientAttrs = append(w.clientAttrs, collectSelfClientAttrs(bodyNode, w.src))
	w.instanceTables = append(w.instanceTables, collectInstanceTables(bodyNode, w.src))
	if len(attrTypes) > 0 {
		// For subclasses in other files, which call through these attributes
		// (facts.PropFieldTypes, read by the inherited-calls binder).
		w.out[len(w.out)-1].SetProp(facts.PropFieldTypes, maps.Clone(attrTypes))
	}
	if attrs := classBodyAttrs(bodyNode, w.src); len(attrs) > 0 {
		w.out[classIdx].SetProp(propClassAttrs, attrs)
	}
	w.returnTypes = append(w.returnTypes, collectMethodReturnTypes(bodyNode, w.src, w.typeNames(), w.module, qualName))
	if bodyNode != nil {
		w.walkBody(bodyNode)
		// Walk class-body statements for call / value-reference edges (attrs/pydantic/
		// SQLAlchemy field defaults, `x = Depends(dep)` class attrs). These run at
		// class-definition time and are attributed to the class (the current owner);
		// walkForCalls stops at nested defs, so methods keep their own owners. Metrics
		// are nil here, so complexity is unaffected.
		w.walkForCalls(bodyNode)
		// Its annotated fields (`order: Order`, `items: list[Item]`) use the types
		// they name: a dataclass, pydantic model or TypedDict field is the commonest
		// way one model refers to another.
		owner := &w.out[classIdx]
		for i := uint(0); i < uint(bodyNode.ChildCount()); i++ {
			stmt := bodyNode.Child(i)
			if kindOf(stmt) == "expression_statement" && stmt.NamedChildCount() == 1 {
				stmt = stmt.NamedChild(0)
			}
			if kindOf(stmt) == "assignment" {
				owner.Relations = append(owner.Relations, w.annotationRelations(stmt.ChildByFieldName("type"))...)
			}
		}
	}
	w.popType()
	w.popOwner()
}

// handleFunction emits a KindSymbol fact for a function/method.
func (w *pyWalker) handleFunction(node *sitter.Node, decorators []string) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := pyText(nameNode, w.src)
	qualName := w.module + "." + w.qualify(name)

	// Determine if this is a method (inside a class) or a top-level function.
	symbolKind := facts.SymbolFunc
	if len(w.typeStack) > 0 {
		symbolKind = facts.SymbolMethod
	}

	props := map[string]any{
		"symbol_kind": symbolKind,
		"language":    "python",
		// Leading-underscore convention marks a name as private/internal.
		"exported": !strings.HasPrefix(name, "_"),
	}
	if len(w.typeStack) > 0 {
		props["receiver"] = w.typeStack[len(w.typeStack)-1]
		// Working data for the structural Protocol match (protocols.go), removed there.
		props[propParamShape] = pyParamShape(node.ChildByFieldName("parameters"), w.src)
	}

	// async keyword: look for it as a sibling before the `def` keyword.
	fullText := pyText(node, w.src)
	if strings.HasPrefix(strings.TrimSpace(fullText), "async ") {
		props["async"] = true
	}

	// Return type.
	if retNode := node.ChildByFieldName("return_type"); retNode != nil {
		rt := strings.TrimSpace(pyText(retNode, w.src))
		if strings.HasPrefix(rt, "->") {
			rt = strings.TrimSpace(rt[2:])
		}
		if rt != "" {
			props["return_type"] = rt
		}
	}

	for _, dec := range decorators {
		applyDecoratorProps(props, dec, w.importsModal)
		applyBDDStep(props, dec, w.importsBDD)
	}
	noteFixtures(props, node, name, decorators, w.src)
	if doc := pyDocstring(node, w.src); doc != "" {
		facts.SetDocProp(props, doc)
	}

	rels := []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}}
	// The types its signature names are used by it: a request model a route takes, the
	// dataclass a function returns.
	rels = append(rels, w.signatureTypeRelations(node)...)

	f := facts.Fact{
		Kind:      facts.KindSymbol,
		Name:      qualName,
		File:      w.relFile,
		Line:      int(node.StartPosition().Row) + 1,
		EndLine:   tsutil.EndLine(node),
		Props:     props,
		Relations: rels,
	}

	setDecoratedStart(&f, node)
	w.out = append(w.out, f)
	w.pushOwner(len(w.out) - 1)
	if bodyNode := node.ChildByFieldName("body"); bodyNode != nil {
		w.walkOwnedBody(node.ChildByFieldName("parameters"), bodyNode, qualName, props, true)
	}
	// Walk parameter-default expressions (e.g. `body = Depends(parse_login_body)`)
	// for call and value-reference edges. Metrics are already finalized/nil here, so
	// this adds edges without perturbing complexity.
	if params := node.ChildByFieldName("parameters"); params != nil {
		w.walkForCalls(params)
	}
	w.popOwner()
}

// walkOwnedBody walks body for the symbol on top of the owner stack, named qualName,
// whose props take its complexity and loop signals. params may be nil. lazyImports
// registers the body's own imports as function-local ones; a main guard's imports
// are module scope and already registered.
func (w *pyWalker) walkOwnedBody(params, body *sitter.Node, qualName string, props map[string]any, lazyImports bool) {
	closeImports := w.openImportScope()
	// Register function-local (lazy) imports before resolving calls, so a call
	// through a name imported inside the body (a common circular-import
	// workaround) resolves to an edge. Must run before collectParamTypes/
	// collectLocalTypes so those see the local imports too.
	if lazyImports {
		prevDeferred := w.importDeferred
		w.importDeferred = true
		w.registerBodyImports(body)
		w.importDeferred = prevDeferred
	}
	w.localTypes = collectParamTypes(params, w.src, w.typeNames(), w.module)
	for k, v := range collectLocalTypes(body, w.src, w.typeNames(), w.module) {
		w.localTypes[k] = v
	}
	// A whole file binds module names, which are what its calls resolve to, not locals
	// that hide them.
	w.localBound = nil
	if kindOf(body) != "module" {
		w.localBound = collectLocalBoundNames(params, body, w.src)
	}
	w.inferLocalTypes(params, body)
	w.queryLocals = w.collectQueryLocals(body)
	w.regLocals = w.collectRegistryLocals(body)
	// Set up per-function complexity tracking for this body walk. The props
	// map is shared by reference with the fact in w.out, so writing to it
	// after the walk updates the emitted fact.
	w.metrics = &pyBodyMetrics{}
	w.loopDepth = 0
	w.scalingDepth = 0
	w.loopScopes = nil
	paramScope, paramIndex := pyParamScope(params, w.src)
	w.paramScope, w.paramIndex = []pyLoopScope{paramScope}, paramIndex
	w.constLocals = pyConstLiteralLocals(body, w.src, w.fixedCalls)
	w.selfName = qualName
	// Only the outermost function establishes the router scope: a router
	// variable is local to the factory that builds it, and collectRouterTopology
	// keys assignments the same way.
	savedFuncScope := w.funcScope
	if w.funcScope == "" {
		w.funcScope = qualName
	}
	if kindOf(body) == "module" {
		// A whole file: its definitions are walked as symbols of their own.
		for i := uint(0); i < uint(body.ChildCount()); i++ {
			switch child := body.Child(i); kindOf(child) {
			case "class_definition", "function_definition", "decorated_definition":
			default:
				w.walkForCalls(child)
			}
		}
	} else {
		w.walkForCalls(body)
	}
	w.funcScope = savedFuncScope
	props["cyclomatic"] = 1 + w.metrics.decisions
	if w.metrics.loopDepth > 0 {
		props["loop_depth"] = w.metrics.loopDepth
		// Always emit the scaling depth (bounded loops discounted) alongside — even
		// when it is 0 — so the consumer can tell "all loops are bounded" (discount to
		// O(1)) from "no signal emitted" and fall back correctly.
		props["scaling_loop_depth"] = w.metrics.scalingLoopDepth
	}
	if w.metrics.loopCount > 0 {
		props["loop_count"] = w.metrics.loopCount
	}
	if len(w.metrics.callsInLoop) > 0 {
		props["calls_in_loop"] = w.metrics.callsInLoop
		// Always emit the N+1 subset alongside — even when EMPTY — for the same
		// reason: an omitted key means "signal absent" and makes the consumer fall
		// back to the unfiltered calls_in_loop, defeating the discount in exactly the
		// case it exists for (every in-loop call sitting inside a constant loop).
		if w.metrics.callsInScalingLoop == nil {
			w.metrics.callsInScalingLoop = []string{}
		}
		props["calls_in_scaling_loop"] = w.metrics.callsInScalingLoop
		props["calls_in_scaling_loop_depth"] = callDepths(w.metrics.callsInScalingLoop, w.metrics.scalingCallDepth)
	}
	if len(w.metrics.callsOnLoopElement) > 0 {
		props["calls_on_loop_element"] = w.metrics.callsOnLoopElement
		props["calls_on_loop_element_arg"] = w.metrics.callsOnLoopElementArg
	}
	if len(w.metrics.loopsOverParam) > 0 {
		props["loops_over_param"] = true
		idx := make([]int, 0, len(w.metrics.loopsOverParam))
		for i := range w.metrics.loopsOverParam {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		props["loops_over_param_index"] = idx
	}
	if len(w.metrics.written) > 0 {
		props[propCallsAsWritten] = sortedKeys(w.metrics.written)
	}
	if len(w.metrics.dispatchSites) > 0 {
		props[propDispatchPending] = w.metrics.dispatchSites
	}
	if w.metrics.recursive {
		props["recursive_self"] = true
	}
	if w.metrics.ioDirect {
		props["io_direct"] = true
	}
	w.metrics = nil
	w.selfName = ""
	w.localTypes = nil
	w.localBound = nil
	w.queryLocals = nil
	w.regLocals = pyRegistryLocals{}
	closeImports()
}

// registerBodyImports scans a function body for import statements (including those
// nested in if/try/with blocks — the common lazy-import pattern) and registers them
// into importMap so calls through the imported names resolve. Nested function/class
// bodies are skipped; each registers its own.
func (w *pyWalker) registerBodyImports(node *sitter.Node) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "function_definition", "class_definition", "decorated_definition":
		return
	case "import_statement":
		w.handleImport(node)
		return
	case "import_from_statement":
		w.handleFromImport(node)
		return
	case "except_clause":
		// Same fallback rule as module scope: the except arm of a lazy
		// try/except ImportError dual-import must not clobber the try binding.
		prev := w.importFallback
		w.importFallback = true
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.registerBodyImports(node.Child(i))
		}
		w.importFallback = prev
		return
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.registerBodyImports(node.Child(i))
	}
}

// argRefRelations returns reference edges for functions/classes passed by name as
// call arguments (positional or keyword value), e.g. Depends(get_user),
// add_command(cmd), register_error_handler(404, views.not_found). Only names that
// resolve to an internal target emit an edge. This captures value-passed callables
// that are never invoked at the call site and so have no callee edge.
func (w *pyWalker) argRefRelations(args *sitter.Node) []facts.Relation {
	var rels []facts.Relation
	for i := uint(0); i < uint(args.ChildCount()); i++ {
		c := args.Child(i)
		var val *sitter.Node
		switch kindOf(c) {
		case "identifier", "attribute":
			val = c
		case "keyword_argument":
			val = c.ChildByFieldName("value")
		}
		if val == nil {
			continue
		}
		if rel, ok := w.valueRefRelation(val); ok {
			rels = append(rels, rel)
		}
	}
	return rels
}

// valueRefRelation resolves a node used in a VALUE position (call argument, dict
// value, collection element) to a reference edge. A bare identifier resolves via
// the strict valueRefTarget (imported / same-module def / same-class, param-guarded);
// a capitalized identifier is an instantiation (constructedTarget); a simple obj.attr
// resolves via resolveVarType. Returns ok=false when nothing internal resolves.
func (w *pyWalker) valueRefRelation(node *sitter.Node) (facts.Relation, bool) {
	switch kindOf(node) {
	case "identifier":
		name := pyText(node, w.src)
		if pyBuiltins[name] {
			return facts.Relation{}, false
		}
		// MAX_RETRIES, DEFAULT_PAGE_SIZE: by convention a constant, which a value
		// position reads and nothing constructs.
		if pyConstantName(name) {
			if target := w.valueRefTarget(name); target != "" {
				return facts.Relation{Kind: facts.RelNames, Target: target}, true
			}
			return facts.Relation{}, false
		}
		if w.localBound[name] {
			return facts.Relation{}, false
		}
		if pyCapitalized(name) {
			return facts.Relation{Kind: facts.RelInstantiates, Target: w.constructedTarget(name)}, true
		}
		if target := w.valueRefTarget(name); target != "" {
			return facts.Relation{Kind: facts.RelCalls, Target: target}, true
		}
	case "attribute":
		obj := node.ChildByFieldName("object")
		attr := node.ChildByFieldName("attribute")
		if obj == nil || attr == nil || kindOf(obj) != "identifier" {
			return facts.Relation{}, false
		}
		if qt := w.resolveVarType(pyText(obj, w.src)); qt != "" {
			return facts.Relation{Kind: facts.RelCalls, Target: qt + "." + pyText(attr, w.src)}, true
		}
	}
	return facts.Relation{}, false
}

// emitValueRef records a value-reference edge for node against the current owner
// (function/class body) or, at module scope, the file-scope refs.
func (w *pyWalker) emitValueRef(node *sitter.Node) {
	rel, ok := w.valueRefRelation(node)
	if !ok {
		return
	}
	if owner := w.currentOwner(); owner != nil {
		owner.Relations = append(owner.Relations, rel)
	} else {
		w.fileRefs = append(w.fileRefs, rel)
	}
}

// A value selected by a fallback or inspected for metadata is referenced, not
// called or constructed. Resolve bare names strictly, so uppercase constants do
// not become invented constructor edges.
func (w *pyWalker) emitNamedValueRef(node *sitter.Node) {
	if kindOf(node) != "identifier" {
		return
	}
	target := w.valueRefTarget(pyText(node, w.src))
	if target == "" {
		return
	}
	rel := facts.Relation{Kind: facts.RelNames, Target: target}
	if owner := w.currentOwner(); owner != nil {
		owner.Relations = append(owner.Relations, rel)
	} else {
		w.fileRefs = append(w.fileRefs, rel)
	}
}

func (w *pyWalker) emitFallbackRefs(node *sitter.Node) {
	for _, ident := range collectRefValueIdents(node) {
		w.emitNamedValueRef(ident)
	}
}

// emitCollectionValueRefs records value-reference edges for the values of a dict
// literal or the elements of a list/set/tuple — dispatch tables / registries such
// as {"ds": ds_filter} or [handler_a, handler_b].
func (w *pyWalker) emitCollectionValueRefs(node *sitter.Node) {
	switch kindOf(node) {
	case "dictionary":
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			if p := node.Child(i); kindOf(p) == "pair" {
				if v := p.ChildByFieldName("value"); v != nil {
					w.emitValueRef(v)
				}
			}
		}
	case "list", "set", "tuple":
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			w.emitValueRef(node.Child(i))
		}
	}
}

// valueRefTarget resolves a bare name used as a VALUE (a call argument, not a
// callee) to an internal target. Unlike resolveCall it deliberately omits the
// same-module bare fallback: a value-position name is usually a parameter or local
// (e.g. get_user(user_id)), and crediting a same-module symbol of that name would
// be wrong. Only imported names and same-class methods — which are unambiguously
// real symbol references — resolve.
func (w *pyWalker) valueRefTarget(name string) string {
	// A name bound in the enclosing function's own scope — a param or a local
	// assigned/iterated/aliased name — shadows a same-class method or same-module def
	// (e.g. self.x = x in __init__ passing the param, not the same-named property).
	if w.localBound[name] {
		return ""
	}
	if methods := w.currentMethods(); methods[name] {
		return w.module + "." + w.enclosingType() + "." + name
	}
	if t, ok := w.imported(name); ok && t != "" {
		return t
	}
	// Same-module top-level def (function or class) referenced by name.
	if w.idx != nil && w.idx.moduleDefs[w.module][name] {
		return w.module + "." + name
	}
	return ""
}

// stringRefRelation returns a reference edge for a string literal that names an
// internal symbol by dotted path (e.g. lazy_load_command("airflow.cli.commands.x.y")
// or a provider "class-name": "airflow.providers….short_circuit_task"). Only plain
// strings whose content is an identifier-dotted path of ≥3 segments or a
// module:factory import path qualify;
// f-strings (which have interpolation children, not a single string_content) and
// hyphenated/spaced strings are skipped. resolveCallTargetsWith resolves the dotted
// target to a slash symbol and drops non-internal ones.
func (w *pyWalker) stringRefRelation(node *sitter.Node) (facts.Relation, bool) {
	content := firstChildOfKind(node, "string_content")
	if content == nil || firstChildOfKind(node, "interpolation") != nil {
		return facts.Relation{}, false
	}
	s := pyText(content, w.src)
	if colon := strings.IndexByte(s, ':'); colon >= 0 {
		if target := configuredPythonSymbol(s); target != "" {
			// Keep factory notation until resolution: a colon-delimited data
			// value such as "en:Japan" is not a call just because "en" happens
			// to name an internal namespace (e.g. docs/source/en/).
			return facts.Relation{Kind: facts.RelCalls, Target: s}, true
		}
		return facts.Relation{}, false
	}
	if !dottedPathRe.MatchString(s) {
		return facts.Relation{}, false
	}
	kind := facts.RelCalls
	if args := node.Parent(); kindOf(args) == "argument_list" && kindOf(args.Parent()) == "call" && replacesByPath(args.Parent(), w.src) {
		kind = facts.RelNames
	}
	return facts.Relation{Kind: kind, Target: s + pyLiteralMark}, true
}

// pyLiteralMark ends, in a target not yet resolved, a path written in a string. A span
// or event name looks like one ("pkg.api.improve"), so resolveCallTargetsWith binds it
// where the path itself leads and does not follow what packages re-export.
const pyLiteralMark = "\x01"

// Literal reflection is a reference when its receiver resolves through imports
// or type information. Computed attribute names and shadowed builtins are skipped.
func (w *pyWalker) getattrRefRelation(node *sitter.Node) (facts.Relation, bool) {
	fn := node.ChildByFieldName("function")
	if kindOf(fn) != "identifier" || pyText(fn, w.src) != "getattr" || w.localBound["getattr"] || w.importMap["getattr"] != "" || (w.idx != nil && w.idx.moduleDefs[w.module]["getattr"]) {
		return facts.Relation{}, false
	}
	args := node.ChildByFieldName("arguments")
	if args == nil || args.NamedChildCount() < 2 {
		return facts.Relation{}, false
	}
	obj, attr := args.NamedChild(0), args.NamedChild(1)
	if kindOf(obj) != "identifier" || kindOf(attr) != "string" || firstChildOfKind(attr, "interpolation") != nil {
		return facts.Relation{}, false
	}
	content := firstChildOfKind(attr, "string_content")
	if content == nil {
		return facts.Relation{}, false
	}
	name := pyText(content, w.src)
	if !configuredPythonPath.MatchString(name) || strings.Contains(name, ".") {
		return facts.Relation{}, false
	}
	target := w.resolveVarType(pyText(obj, w.src))
	if target == "" {
		return facts.Relation{}, false
	}
	return facts.Relation{Kind: facts.RelNames, Target: target + "." + name}, true
}

// firstChildOfKind returns the first direct child of node with the given kind.
func firstChildOfKind(node *sitter.Node, kind string) *sitter.Node {
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); kindOf(c) == kind {
			return c
		}
	}
	return nil
}

// handleExprStatement checks for SQLAlchemy __tablename__ assignments and
// Django urlpatterns at module/class level.
func (w *pyWalker) handleExprStatement(node *sitter.Node) {
	text := pyText(node, w.src)
	if m := tableNameRe.FindStringSubmatch(text); m != nil {
		// Find the enclosing class name for the storage fact.
		className := ""
		if len(w.typeStack) > 0 {
			className = w.module + "." + w.enclosingType()
		}
		sf := facts.Fact{
			Kind: facts.KindStorage,
			Name: m[1],
			File: w.relFile,
			Line: int(node.StartPosition().Row) + 1,
			Props: map[string]any{
				"storage_kind": "table",
				"framework":    "sqlalchemy",
			},
		}
		if className != "" {
			sf.SetProp("class", className)
			sf.Relations = []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}}
		}
		w.out = append(w.out, sf)
		return
	}
	// Django urls.py: urlpatterns = [...].
	if w.isDjango && filepath.Base(w.relFile) == "urls.py" {
		for _, m := range urlPathRe.FindAllStringSubmatch(text, -1) {
			w.out = append(w.out, facts.Fact{
				Kind: facts.KindRoute,
				Name: "* " + m[1],
				File: w.relFile,
				Line: int(node.StartPosition().Row) + 1,
				Props: map[string]any{
					facts.PropRole: facts.RoleServer,
					"path":         m[1],
					"handler":      m[2],
					"framework":    "django",
				},
			})
		}
	}
}

// handleAssignment handles module-level assignment statements (tree-sitter
// sometimes emits these as "assignment" nodes rather than "expression_statement").
func (w *pyWalker) handleAssignment(node *sitter.Node) {
	text := pyText(node, w.src)
	// Django urls.py: urlpatterns = [...].
	if w.isDjango && filepath.Base(w.relFile) == "urls.py" {
		for _, m := range urlPathRe.FindAllStringSubmatch(text, -1) {
			w.out = append(w.out, facts.Fact{
				Kind: facts.KindRoute,
				Name: "* " + m[1],
				File: w.relFile,
				Line: int(node.StartPosition().Row) + 1,
				Props: map[string]any{
					facts.PropRole: facts.RoleServer,
					"path":         m[1],
					"handler":      m[2],
					"framework":    "django",
				},
			})
		}
	}
}

// walkBody walks a class body, dispatching each statement.
func (w *pyWalker) walkBody(body *sitter.Node) {
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		w.walkStatement(body.Child(i))
	}
}

// walkForCalls recursively scans a function body for call nodes and emits
// RelCalls / RelInstantiates on the current owner.
func (w *pyWalker) walkForCalls(node *sitter.Node) {
	if node == nil {
		return
	}
	kind := kindOf(node)
	if kind == "lambda" {
		// Its parameters hide the body's names while it is walked.
		outer := w.localBound
		w.localBound = maps.Clone(outer)
		if w.localBound == nil {
			w.localBound = make(map[string]bool)
		}
		pyParamBoundNames(node.ChildByFieldName("parameters"), w.src, w.localBound)
		defer func() { w.localBound = outer }()
	}
	if kind == "call" {
		w.callStart = node.StartByte()
		if rel, ok := w.getattrRefRelation(node); ok {
			if owner := w.currentOwner(); owner != nil {
				owner.Relations = append(owner.Relations, rel)
			}
		}
		w.emitCallRoute(node)
		w.emitHTTPClientRoute(node)
		w.noteAddCommand(node)
		if fn := node.ChildByFieldName("function"); fn != nil {
			w.lastCallTarget = ""
			w.emitCallEdge(fn)
			w.noteCallOnLoopElement(node, fn, w.lastCallTarget)
			w.emitPartialCall(node, fn)
			// Tag the body io_direct when it directly invokes a DB/network/file primitive
			// (session.execute, requests.get, open(...)); ioclosure.Propagate then
			// propagates it transitively into performs_io across the call graph.
			queryRun := w.metrics != nil && w.isQueryRun(node, fn)
			if w.metrics != nil && !w.metrics.ioDirect && (queryRun || pyIsIODirectCall(fn, w.src) || w.isSelfClientCall(fn)) {
				w.metrics.ioDirect = true
			}
			if queryRun && w.loopDepth > 0 {
				w.recordQueryRunInLoop(fn)
			}
		}
		if args := node.ChildByFieldName("arguments"); args != nil {
			if owner := w.currentOwner(); owner != nil {
				owner.Relations = append(owner.Relations, w.argRefRelations(args)...)
			} else {
				w.fileRefs = append(w.fileRefs, w.argRefRelations(args)...)
			}
		}
	}
	if kind == "attribute" {
		attr := node.ChildByFieldName("attribute")
		if name := pyText(attr, w.src); name == "__module__" || name == "__name__" {
			w.emitNamedValueRef(node.ChildByFieldName("object"))
		}
		w.noteSelfMemberRead(node)
	}
	if kind == "string" {
		if rel, ok := w.stringRefRelation(node); ok {
			if owner := w.currentOwner(); owner != nil {
				owner.Relations = append(owner.Relations, rel)
			} else {
				w.fileRefs = append(w.fileRefs, rel)
			}
		}
	}
	if kind == "dictionary" || kind == "list" || kind == "set" || kind == "tuple" {
		w.emitCollectionValueRefs(node)
	}
	if kind == "assignment" {
		value := node.ChildByFieldName("right")
		if kindOf(value) == "boolean_operator" {
			w.emitFallbackRefs(value)
		} else {
			for _, ident := range collectRefValueIdents(value) {
				w.emitValueRef(ident)
			}
		}
		// A local assigned from the current element is still the current element:
		// `tasks = dag.tasks or []` puts `tasks` one step from `dag`.
		if len(w.loopScopes) > 0 && pyReachedThroughElement(node.ChildByFieldName("right"), w.src, w.loopScopes) {
			pyBindTargetNames(node.ChildByFieldName("left"), w.src, &w.loopScopes[len(w.loopScopes)-1])
		}
		// The same for a parameter: `tasks = dag.tasks or []` is still dag's.
		if len(w.paramScope) > 0 {
			if root := pyElementRoot(node.ChildByFieldName("right"), w.src, w.paramScope); root != "" {
				var bound pyLoopScope
				pyBindTargetNames(node.ChildByFieldName("left"), w.src, &bound)
				for name := range bound.vars {
					w.paramScope[0].add(name)
					w.paramIndex[name] = w.paramIndex[root]
				}
			}
		}
	}
	if kind == "default_parameter" || kind == "typed_default_parameter" {
		// A default is evaluated when the def is executed and may install a
		// function as a callback without calling it: `def walk(fetch=fetch_page)`.
		// Calls inside the default were already collected above, but a bare value
		// has no call node and must still keep the referenced definition live.
		value := node.ChildByFieldName("value")
		if kindOf(value) == "boolean_operator" {
			w.emitFallbackRefs(value)
		} else {
			for _, ident := range collectRefValueIdents(value) {
				w.emitValueRef(ident)
			}
		}
	}
	if kind == "return_statement" {
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			value := node.Child(i)
			if kindOf(value) == "boolean_operator" {
				w.emitFallbackRefs(value)
			} else {
				for _, ident := range collectRefValueIdents(value) {
					w.emitValueRef(ident)
				}
			}
		}
	}

	// Complexity metrics: count decision points so the single body walk doubles
	// as the cyclomatic/loop pass (mirrors the Go extractor).
	if w.metrics != nil {
		switch kind {
		case "if_statement", "elif_clause", "conditional_expression",
			"except_clause", "case_clause", "boolean_operator":
			w.metrics.decisions++
		}
	}

	// Nested class/function definitions get no symbol of their own, so walk them
	// in a shadowed scope that credits their references to the enclosing symbol
	// (metrics suppressed) instead of dropping them — see walkNestedScope.
	switch kind {
	case "class_definition", "function_definition", "decorated_definition":
		w.walkNestedScope(node)
		return
	}

	// Comprehensions and generator expressions carry an implicit loop, but the
	// first for-clause's iterable is evaluated once (not per-iteration), so they
	// need special handling — see walkComprehension.
	switch kind {
	case "list_comprehension", "dictionary_comprehension", "set_comprehension", "generator_expression":
		w.walkComprehension(node)
		return
	}

	// Statement loops raise the nesting depth for calls within their body. A loop over
	// a literal/constant collection or range(<const>), or an infinite while(true)
	// event/retry loop, runs a fixed number of times — it does not scale in "n", so it
	// raises loop_depth (still a real loop) but not scaling_loop_depth (the Big-O exponent).
	// Only the CONSTANT loop also stops its calls being N+1 candidates: `while True`
	// repeats, so it raises repeatDepth.
	isLoop := kind == "for_statement" || kind == "while_statement"
	bounded, repeats := false, false
	var once *sitter.Node // the part of a loop statement evaluated before it starts
	if isLoop {
		bounded = pyLoopBounded(node, w.src, w.constLocals)
		repeats = pyLoopRepeats(node, w.src, w.constLocals)
		scope := pyLoopScope{amortizes: repeats}
		// A poll, a retry or a cursor goes round on what it fetched, not over
		// data: no factor of n, and its own calls are the round's (pollloop.go).
		if pyRoundLoop(node, w.src) {
			bounded, scope.round = true, true
		}
		scope.terminal = pyTerminalBlocks(node.ChildByFieldName("body"))
		if kind == "for_statement" {
			if !bounded {
				w.noteLoopOverParam(pyElementRoot(node.ChildByFieldName("right"), w.src, w.paramScope))
			}
			// A loop over what belongs to an enclosing loop's element repeats
			// without scaling (hierarchy.go).
			if pyReachedThroughElement(node.ChildByFieldName("right"), w.src, w.loopScopes) {
				bounded = true
			}
			pyBindTargetNames(node.ChildByFieldName("left"), w.src, &scope)
		}
		// What a round of a batch loop binds is the round's element, so the loop
		// draining it is hierarchical (batchloop.go).
		if pageVars, isBatch := pyBatchLoop(node, w.src); isBatch {
			scope.batch, scope.amortizes = true, true
			for _, v := range pageVars {
				scope.add(v)
			}
		}
		w.loopScopes = append(w.loopScopes, scope)
		// A for statement evaluates its iterable once, before the first iteration.
		// Walking it with the body read `for spec in load_engine_specs():` as a
		// load per spec. (The scope pushed above binds only this loop's own
		// targets, which the iterable cannot mention.)
		if kind == "for_statement" {
			if once = node.ChildByFieldName("right"); once != nil {
				was := w.inIterable
				w.inIterable = true
				w.walkForCalls(once)
				w.inIterable = was
			}
		}
		if w.metrics != nil {
			w.metrics.loopCount++
			w.metrics.decisions++
			if w.loopDepth+1 > w.metrics.loopDepth {
				w.metrics.loopDepth = w.loopDepth + 1
			}
			if !bounded && w.scalingDepth+1 > w.metrics.scalingLoopDepth {
				w.metrics.scalingLoopDepth = w.scalingDepth + 1
			}
		}
		w.loopDepth++
		if !bounded {
			w.scalingDepth++
		}
		if repeats {
			w.repeatDepth++
		}
	}

	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); once == nil || c.StartByte() != once.StartByte() || c.EndByte() != once.EndByte() {
			w.walkForCalls(c)
		}
	}

	if isLoop {
		w.loopScopes = w.loopScopes[:len(w.loopScopes)-1]
		w.loopDepth--
		if !bounded {
			w.scalingDepth--
		}
		if repeats {
			w.repeatDepth--
		}
	}
}

// walkNestedScope walks a function/class definition nested inside a function
// body, crediting its references (calls, decorators, value/string refs) to the
// enclosing symbol. Nested defs get no symbol of their own, so without this
// walk their calls are attributed to nobody and every helper reached only from
// a closure reads as dead — the FastAPI router-factory pattern (`def
// get_x_router(): @router.post(...) async def handler(): helper()`) being the
// canonical false positive. Mirrors how lambdas have always been walked, with
// two scope adjustments:
//   - metrics are suppressed: a closure's branches and loops are not the
//     enclosing function's complexity, and its calls must not seed the
//     enclosing function's N+1 candidates (every metrics write and
//     recordCallMetrics is nil-guarded);
//   - the nested scope's bindings (its name, params, and body locals) extend
//     the enclosing bound-name set, so bare calls through them cannot
//     fabricate edges to same-named module-level defs.
//
// Decorators on the nested def are walked with the ENCLOSING scope's bindings
// (Python evaluates them there), before the nested name shadows anything.
func (w *pyWalker) walkNestedScope(node *sitter.Node) {
	// Unwrap decorated_definition and walk its decorators in the current scope:
	// a decorator applied inside a function body is a real reference (a bare
	// @retry_on_exception as much as a @log_usage(...) call).
	def := node
	var nestedRoutes []int
	if kindOf(node) == "decorated_definition" {
		if d := node.ChildByFieldName("definition"); d != nil {
			def = d
		}
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			c := node.Child(i)
			if kindOf(c) != "decorator" {
				continue
			}
			if call := firstChildOfKind(c, "call"); call != nil {
				w.walkForCalls(call)
			} else if ident := firstChildOfKind(c, "identifier"); ident != nil {
				w.emitValueRef(ident)
			}
			// A route decorator inside a function body is the FastAPI router-factory
			// pattern (`def get_x_router(): router = APIRouter(); @router.post("/")
			// async def handler(): ...`), which module-level walkStatement never
			// reaches. Emit its routes here, after the reference walk above so the
			// edges that walk produces are unchanged. The handler becomes a symbol of
			// its own below. Mounted prefixes are folded on afterwards by
			// composeRouterPrefixes.
			w.emitDecoratorRoute(c, pyText(c, w.src), &nestedRoutes)
		}
		if def == node {
			return // malformed decorated_definition with no definition field
		}
	}

	// Inside a nested class, or a nested def taking its own self or cls, self is
	// not the enclosing method's object.
	if pyRebindsSelf(def, w.src) {
		w.selfRebound++
		defer func() { w.selfRebound-- }()
	}

	defer w.openImportScope()()
	savedMetrics := w.metrics
	savedBound := w.localBound
	savedTypes := w.localTypes
	savedLoop, savedScaling, savedRepeat := w.loopDepth, w.scalingDepth, w.repeatDepth
	w.metrics = nil
	w.loopDepth, w.scalingDepth, w.repeatDepth = 0, 0, 0

	bound := make(map[string]bool, len(savedBound)+8)
	for k := range savedBound {
		bound[k] = true
	}
	body := def.ChildByFieldName("body")
	if kindOf(def) == "class_definition" {
		pyBindTargets(def.ChildByFieldName("name"), w.src, bound)
	}
	if kindOf(def) == "function_definition" {
		params := def.ChildByFieldName("parameters")
		pyParamBoundNames(params, w.src, bound)
		if body != nil {
			walkLocalBoundNames(body, w.src, bound)
		}
		savedOwn := w.ownName
		defer func() { w.ownName = savedOwn }()
		w.ownName = ""
		// A function in a function binds its name there. A method's name is its class's.
		if name := pyText(def.ChildByFieldName("name"), w.src); !bound[name] {
			w.ownName = name
			bound[name] = true
		}
		if body != nil {
			// Function-local (lazy) imports resolve for this subtree, matching
			// registerBodyImports' treatment of top-level function bodies — including
			// their deferral, since this is a nested function body by construction.
			// Without the flag a method-local import is emitted once here and once
			// from handleFunction, and the two facts disagree about `deferred`.
			prevDeferred := w.importDeferred
			w.importDeferred = true
			w.registerBodyImports(body)
			w.importDeferred = prevDeferred
		}
		types := make(map[string]string, len(savedTypes)+4)
		for k, v := range savedTypes {
			types[k] = v
		}
		for k, v := range collectParamTypes(params, w.src, w.typeNames(), w.module) {
			types[k] = v
		}
		if body != nil {
			for k, v := range collectLocalTypes(body, w.src, w.typeNames(), w.module) {
				types[k] = v
			}
		}
		w.localTypes = types
	}
	w.localBound = bound

	// A route handler is the one nested def the framework calls by itself, so it is
	// the one that gets a symbol: its body's calls are credited to it rather than to
	// the factory, and the route names it. Any other nested def stays part of its
	// enclosing symbol.
	handlerIdx := -1
	if len(nestedRoutes) > 0 && kindOf(def) == "function_definition" {
		handlerIdx = w.emitNestedRouteHandler(def, nestedRoutes)
	}
	savedPath := w.nestedPath
	if handlerIdx >= 0 {
		w.pushOwner(handlerIdx)
		w.nestedPath = ""
	} else {
		w.enterNested(def)
	}

	// Walk the definition subtree: parameter defaults and the body. Deeper
	// nested defs re-enter walkNestedScope with a further-extended scope.
	for i := uint(0); i < uint(def.ChildCount()); i++ {
		child := def.Child(i)
		if kindOf(child) == "parameters" {
			// A default runs where the def is, and sees none of the names it binds.
			inner := w.localBound
			w.localBound = savedBound
			w.walkForCalls(child)
			w.localBound = inner
			continue
		}
		w.walkForCalls(child)
	}
	if handlerIdx >= 0 {
		w.popOwner()
	}
	w.nestedPath = savedPath

	w.metrics = savedMetrics
	w.localBound = savedBound
	w.localTypes = savedTypes
	w.loopDepth, w.scalingDepth, w.repeatDepth = savedLoop, savedScaling, savedRepeat
}

// walkComprehension handles list/set/dict comprehensions and generator
// expressions. They carry an implicit loop (counted as one nesting level), but
// the iterable of the FIRST for-clause is evaluated exactly once — so a call
// there (e.g. `[x for x in session.query(...)]`) must NOT be counted as in-loop,
// otherwise it reads as a false N+1. The element expression, if-conditions, and
// any subsequent for-clauses do run per-iteration and are walked at inner depth.
//
// Simplification: a comprehension counts as a single loop level even when it has
// multiple for-clauses (which are really nested); this keeps depth attribution
// conservative rather than over-counting.
func (w *pyWalker) walkComprehension(node *sitter.Node) {
	// Identify the first for-clause's iterable (its "right" field).
	var firstIter *sitter.Node
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); kindOf(c) == "for_in_clause" {
			firstIter = c.ChildByFieldName("right")
			break
		}
	}
	// A comprehension over a literal/constant iterable (`[f(x) for x in (A, B, C)]`) is
	// bounded, so it does not add a scaling loop level.
	bounded := firstIter != nil && pyConstantIterable(firstIter, w.src, w.constLocals)
	// `[t.id for t in dag.tasks]` under a loop over dags repeats without scaling
	// (hierarchy.go).
	repeats := !bounded
	if !bounded {
		w.noteLoopOverParam(pyElementRoot(firstIter, w.src, w.paramScope))
	}
	if pyReachedThroughElement(firstIter, w.src, w.loopScopes) {
		bounded = true
	}
	scope := pyLoopScope{amortizes: repeats}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); kindOf(c) == "for_in_clause" {
			pyBindTargetNames(c.ChildByFieldName("left"), w.src, &scope)
		}
	}

	if w.metrics != nil {
		w.metrics.loopCount++
		w.metrics.decisions++
		if w.loopDepth+1 > w.metrics.loopDepth {
			w.metrics.loopDepth = w.loopDepth + 1
		}
		if !bounded && w.scalingDepth+1 > w.metrics.scalingLoopDepth {
			w.metrics.scalingLoopDepth = w.scalingDepth + 1
		}
	}

	if firstIter != nil {
		w.walkForCalls(firstIter) // evaluated once → stays at outer depth
	}

	// A comprehension's iterable is either constant or input-scaling — never infinite —
	// so repeating and scaling coincide here.
	w.loopDepth++
	if !bounded {
		w.scalingDepth++
	}
	if repeats {
		w.repeatDepth++
	}
	w.loopScopes = append(w.loopScopes, scope)
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		child := node.Child(i)
		if kindOf(child) == "for_in_clause" {
			// Walk the clause's children at inner depth, skipping the already
			// handled first iterable (matched by byte range).
			for j := uint(0); j < uint(child.ChildCount()); j++ {
				cc := child.Child(j)
				if firstIter != nil && cc.StartByte() == firstIter.StartByte() && cc.EndByte() == firstIter.EndByte() {
					continue
				}
				w.walkForCalls(cc)
			}
			continue
		}
		w.walkForCalls(child)
	}
	w.loopScopes = w.loopScopes[:len(w.loopScopes)-1]
	w.loopDepth--
	if !bounded {
		w.scalingDepth--
	}
	if repeats {
		w.repeatDepth--
	}
}

// --- Complexity: bounded-loop and direct-I/O classification ---

// pyLoopBounded reports whether a for/while statement's trip count is independent of the
// input size, so it contributes no factor of n to Big-O: a for-loop over a literal
// collection or range(<int literal>), or an infinite while(true)/while(1) event/retry
// loop (driven by external events, not data).
//
// It does NOT mean the loop runs a constant number of times — see pyLoopRepeats.
func pyLoopBounded(node *sitter.Node, src []byte, consts map[string]bool) bool {
	return pyLoopConstant(node, src, consts) || pyLoopInfinite(node, src)
}

// pyLoopRepeats reports whether the loop body runs a non-constant number of times, so a
// call inside it is an N+1 candidate. Every loop repeats except a genuinely constant one:
// `while True: row = fetch(id)` is a retry / chain walk that queries once per iteration,
// even though its depth is discounted from the Big-O exponent. Scaling and repeating are
// not the same property.
func pyLoopRepeats(node *sitter.Node, src []byte, consts map[string]bool) bool {
	return !pyLoopConstant(node, src, consts)
}

// pyLoopConstant reports whether a for-loop iterates a compile-time-fixed number of
// times. A while-loop never qualifies: `while True` repeats indefinitely.
func pyLoopConstant(node *sitter.Node, src []byte, consts map[string]bool) bool {
	if kindOf(node) != "for_statement" {
		return false
	}
	if consts[pyLoopKey(node)] {
		return true // the binding of its iterable that reaches it is fixed (constbound.go)
	}
	it := node.ChildByFieldName("right")
	return it != nil && pyConstantIterable(it, src, consts)
}

// pyLoopInfinite reports whether a while-loop is the `while True:` / `while 1:` form,
// exited by break/return rather than by exhausting the input.
func pyLoopInfinite(node *sitter.Node, src []byte) bool {
	if kindOf(node) != "while_statement" {
		return false
	}
	cond := node.ChildByFieldName("condition")
	if cond == nil {
		return false
	}
	switch kindOf(cond) {
	case "true":
		return true
	case "integer":
		return pyText(cond, src) != "0"
	}
	return false
}

// pyIODirectMethods are Python method names that are unambiguously a DB/session
// round-trip (SQLAlchemy / DBAPI). Ambiguous verbs (get/save/update/merge) are
// intentionally excluded — they collide with in-memory helpers — and covered by
// receiver matching (pyIOReceivers) instead.
var pyIODirectMethods = map[string]bool{
	"execute": true, "executemany": true, "scalars": true, "scalar": true,
	"fetchone": true, "fetchall": true, "fetchmany": true,
	"commit": true, "flush": true,
	"bulk_create": true, "bulk_update": true, "bulk_save_objects": true,
	"bulk_insert_mappings": true, "add_all": true,
	"get_or_create": true, "update_or_create": true, "urlopen": true,
	// Object-store client methods (boto3 S3, google-cloud-storage). They are
	// called on a client an untyped accessor returned (`self.get_conn().
	// upload_fileobj(…)`), so no receiver says what they are; the names do, being
	// the API's own and nobody else's. Without them a hook's upload method carried
	// no flag, and once the call to it resolved it read as a call that does none.
	"upload_fileobj": true, "upload_file": true, "download_fileobj": true, "download_file": true,
	"put_object": true, "get_object": true, "delete_object": true, "delete_objects": true,
	"head_object": true, "copy_object": true, "list_objects_v2": true,
	"upload_from_filename": true, "upload_from_file": true, "upload_from_string": true,
	"download_to_filename": true, "download_to_file": true, "download_as_bytes": true,
	// SQLAlchemy's own name for running a query for at most one row (Query, Result).
	"one_or_none": true,
}

// pyIOReceivers are module/object roots whose calls are network I/O regardless of method.
var pyIOReceivers = map[string]bool{
	"requests": true, "httpx": true, "aiohttp": true, "urllib": true, "urllib2": true,
}

// pyIsIODirectCall reports whether a call's function node names a direct network/file/DB
// I/O primitive — a builtin open()/urlopen(), an unambiguous DB method (session.execute,
// cursor.fetchall), or a call on a known HTTP-client module (requests.get, httpx.post).
func pyIsIODirectCall(fn *sitter.Node, src []byte) bool {
	switch kindOf(fn) {
	case "identifier":
		name := pyText(fn, src)
		return name == "open" || name == "urlopen"
	case "attribute":
		if attr := fn.ChildByFieldName("attribute"); attr != nil && pyIODirectMethods[pyText(attr, src)] {
			return true
		}
		obj := fn.ChildByFieldName("object")
		if obj == nil {
			return false
		}
		// A member named with a capital is a class (`requests.Response`,
		// `httpx.Timeout`): calling it builds an object and does no I/O. A client
		// (`requests.Session`, `aiohttp.ClientSession`, `httpx.AsyncClient`) is
		// still read as I/O: a body opens one to make requests through it, on a
		// name (`with ... as session`) whose calls nothing types.
		if attr := pyText(fn.ChildByFieldName("attribute"), src); attr != "" && unicode.IsUpper(rune(attr[0])) &&
			!strings.Contains(attr, "Session") && !strings.Contains(attr, "Client") {
			return false
		}
		root := pyText(obj, src)
		if i := strings.IndexByte(root, '.'); i >= 0 {
			root = root[:i]
		}
		return pyIOReceivers[root]
	}
	return false
}

// emitCallEdge resolves the callee node and appends a relation to the current owner.
func (w *pyWalker) emitCallEdge(fn *sitter.Node) {
	owner := w.currentOwner()
	if owner == nil {
		return
	}

	switch kindOf(fn) {
	case "subscript", "call":
		if classes := w.registryCallee(fn); classes != nil {
			w.emitRegistryCall(classes, "")
		} else if p, ok := w.dispatchPick(fn, w.regLocals.fdicts); ok {
			w.recordDispatch(fn, p, "")
		}

	case "identifier":
		name := pyText(fn, w.src)
		if pyBuiltins[name] {
			return
		}
		if classes := w.regLocals.ctors[name]; classes != nil {
			w.emitRegistryCall(classes, "")
			return
		}
		if p, ok := w.regLocals.fpicks[name]; ok {
			w.recordDispatch(fn, p, name)
			return
		}
		if w.localBound[name] {
			return // shadowed by a param/local — not the module-level def of this name
		}
		if pyCapitalized(name) {
			owner.Relations = append(owner.Relations, facts.Relation{
				Kind:   facts.RelInstantiates,
				Target: w.constructedTarget(name),
			})
			return
		}
		if target := w.resolveCall(name); target != "" {
			owner.Relations = append(owner.Relations, facts.Relation{
				Kind:   facts.RelCalls,
				Target: target,
			})
			w.recordCallMetrics(target)
		}

	case "attribute":
		objNode := fn.ChildByFieldName("object")
		attrNode := fn.ChildByFieldName("attribute")
		if objNode == nil || attrNode == nil {
			return
		}
		obj := pyText(objNode, w.src)
		attr := pyText(attrNode, w.src)
		if obj == "self" || obj == "cls" {
			if methods := w.currentMethods(); methods[attr] {
				target := w.module + "." + w.enclosingType() + "." + attr
				owner.Relations = append(owner.Relations, facts.Relation{
					Kind:   facts.RelCalls,
					Target: target,
				})
				w.recordCallMetrics(target)
			} else if w.enclosingType() != "" {
				// Declared on a base class, likely in another file: the
				// inherited-calls binder looks it up through the class's bases.
				owner.AddPropStrings(facts.PropMemberCalls, attr)
			}
			return
		}
		if w.superReceiver(objNode) {
			// The next class in the MRO declares it, often in another file: the
			// inherited-calls binder walks the bases (facts.PropSuperCalls).
			owner.AddPropStrings(facts.PropSuperCalls, attr)
		}
		// Resolve the receiver to a qualified type via localTypes or importMap, or,
		// for `self.x`, by what the class declares it holds there.
		if classes := w.registryReceiver(objNode); classes != nil {
			w.emitRegistryCall(classes, attr)
			w.recordWrittenIOCall(objNode, obj, attr)
			return
		}
		qualType := w.resolveVarType(obj)
		if qualType == "" {
			qualType = w.selfAttrType(objNode)
		}
		if qualType == "" {
			qualType = w.callResultType(objNode)
		}
		if qualType == "" {
			qualType = w.receiverChainType(objNode)
		}
		if qualType == "" {
			if name := selfAttrName(objNode, w.src); name != "" && w.enclosingType() != "" {
				// An attribute a base class may type, in another file: the
				// inherited-calls binder reads it there (facts.PropMemberCalls).
				owner.AddPropStrings(facts.PropMemberCalls, name+"."+attr)
			}
			w.recordWrittenIOCall(objNode, obj, attr)
			return
		}
		if isCallMarked(qualType + ".") {
			// What a call returned, typed once every file is merged (see
			// factoryreturns.go). Until then the receiver is untyped, as it was for
			// the loop metrics, which read the call as written.
			owner.Relations = append(owner.Relations, facts.Relation{Kind: facts.RelCalls, Target: qualType + "." + attr})
			w.recordWrittenIOCall(objNode, obj, attr)
			return
		}
		target := qualType + "." + attr
		owner.Relations = append(owner.Relations, facts.Relation{
			Kind:   facts.RelCalls,
			Target: target,
		})
		if w.throughModuleStep(obj) {
			owner.AddPropStrings(propCallsThroughModule, target)
		}
		w.recordCallMetrics(target)
		w.emitImplementorCalls(w.currentOwnerIdx(), attr, qualType)
	}
}

// superReceiver says whether obj is `super()` in a method, or `super(Cls, self)`
// naming the method's own class (also as `type(self)` or `self.__class__`): the receiver
// of a call to the next class in the MRO.
// In the class body, or a nested def that binds self anew, it is not.
func (w *pyWalker) superReceiver(obj *sitter.Node) bool {
	if kindOf(obj) != "call" || len(w.typeStack) == 0 || w.selfRebound > 0 || w.inClassBody() {
		return false
	}
	fn, args := obj.ChildByFieldName("function"), obj.ChildByFieldName("arguments")
	if fn == nil || args == nil || kindOf(fn) != "identifier" || pyText(fn, w.src) != "super" ||
		w.localBound["super"] {
		return false
	}
	switch n := args.NamedChildCount(); n {
	case 0:
		return true
	case 2:
		cls, inst := args.NamedChild(0), args.NamedChild(1)
		if kindOf(inst) != "identifier" {
			return false
		}
		self := pyText(inst, w.src)
		if kindOf(cls) == "identifier" {
			return pyText(cls, w.src) == w.typeStack[len(w.typeStack)-1] && (self == "self" || self == "cls")
		}
		// The instance's class is read as the method's own, though in a subclass that
		// inherits the method it is the subclass.
		switch pyText(cls, w.src) {
		case "self.__class__":
			return self == "self"
		case "type(self)":
			return self == "self" && !w.localBound["type"]
		}
	}
	return false
}

// pyConstructedMark separates, in a target not yet resolved, the class a capitalized
// name resolves to from the name as written. resolveCallTargetsWith keeps one of the two,
// so a class that turns out not to be in the repository keeps its bare name.
const pyConstructedMark = "\x00"

// constructedTarget resolves a capitalized name used as a class: an import of it, or
// this module's definition. A name neither binds (a star import, an undeclared name) is
// returned as written, and is not guessed from its short name. The caller has already
// asked whether a local hides it.
func (w *pyWalker) constructedTarget(name string) string {
	target, ok := w.imported(name)
	if !ok && w.idx != nil && w.idx.moduleDefs[w.module][name] {
		target = w.module + "." + name
	}
	if class := w.typeAliases[name]; class != "" && target == "" && !strings.Contains(class, ".") {
		target = w.module + "." + name
	}
	if target == "" || target == name {
		return name
	}
	return target + pyConstructedMark + name
}

// resolveVarType returns the canonical qualified type for a local variable name,
// checking localTypes first, then importMap and the module's own classes (for
// class-level references).
// Returns "" when the type cannot be statically determined.
func (w *pyWalker) resolveVarType(obj string) string {
	if w.localTypes != nil {
		if t, ok := w.localTypes[obj]; ok {
			return t
		}
	}
	if strings.IndexByte(obj, '.') >= 0 {
		return w.importedModulePath(obj)
	}
	if w.hidesImport(obj) {
		return ""
	}
	if t, _ := w.imported(obj); t != "" {
		return t
	}
	return w.moduleClass(obj)
}

// hidesImport says whether a parameter, a local or a comprehension's variable hides what
// the file imports under name. A name a function imports itself (`try: from .x
// import y`, `except: y = None`) is still that import, and so is one that holds its value
// (see keepsImport).
func (w *pyWalker) hidesImport(name string) bool {
	target := w.outerImports[name]
	if target == "" || w.importMap[name] != target || name == w.ownName {
		return false
	}
	if !w.localBound[name] && !slices.ContainsFunc(w.loopScopes, func(sc pyLoopScope) bool { return sc.vars[name] }) {
		return false
	}
	return !w.keepsImport(name)
}

// moduleClass is the class this module declares under name, as a receiver:
// `K.make()` in the module that declares K is the call an importer of K makes. A
// local of the body hides it.
func (w *pyWalker) moduleClass(name string) string {
	if w.idx == nil || w.localBound[name] {
		return ""
	}
	if _, ok := w.idx.classes[w.module+"."+name]; ok {
		return w.module + "." + name
	}
	return ""
}

// importedModulePath resolves a dotted receiver that starts with an imported
// module: `pkg.mod` and `pkg.mod.Cls` after `import pkg.mod`, `chart.ChartDAO`
// after `from app.daos import chart`, or `pkg.mod.Cls` after `import pkg` and a
// `from pkg.mod import x`. Returns "" when the first segment is a local.
func (w *pyWalker) importedModulePath(obj string) string {
	dot := strings.LastIndexByte(obj, '.')
	if dot < 0 || !isPyDottedName(obj) || w.localBound[firstSeg(obj)] {
		return ""
	}
	return w.fullModulePath(obj)
}

// fullModulePath is importedModulePath without asking whether a local hides the first
// segment.
func (w *pyWalker) fullModulePath(obj string) string {
	head := firstSeg(obj)
	// Longest prefix first, down to the first segment alone: that is the bound
	// name of a module a from-import brought in (`chart` in `chart.ChartDAO`).
	// That last step is only for a class reached through the module, so the
	// receiver must be exactly `mod.Cls`: the first name a module, the second
	// reading as a class. A longer chain (`mod.Cls.objects`, `Cls.Inner.CONST`)
	// names a member of the class, not the class, and binding it would invent
	// a target that does not exist; `sys.stdout` is an attribute of a module,
	// not a class in it, and binding it would guess. Whether a CONSTANT_CASE
	// second name is a class is known only once every file is read: a call
	// through it is listed for resolveCallTargetsWith to check.
	for cut := len(obj); cut > 0; cut = strings.LastIndexByte(obj[:cut], '.') {
		if cut == len(head) && !w.moduleStepReceiver(obj) {
			return ""
		}
		if t := w.importMap[obj[:cut]]; t != "" {
			return t + obj[cut:]
		}
		if w.fromModules[obj[:cut]] && w.importMap[head] == head {
			return obj
		}
	}
	return ""
}

// moduleStepReceiver says whether fullModulePath may bind obj through its first
// segment alone: exactly `mod.Cls`, the first name a bound module, the second
// capitalized. A capitalized name may still be a module constant or instance
// (`settings.MAX_SIZE`), so a call through such a receiver is listed in
// propCallsThroughModule.
func (w *pyWalker) moduleStepReceiver(obj string) bool {
	head, name, ok := strings.Cut(obj, ".")
	return ok && !strings.Contains(name, ".") && pyCapitalized(name) && w.boundModuleName(head)
}

// throughModuleStep says whether a call on obj resolved its receiver by the
// single-segment step of fullModulePath: no local types obj, no import binds a
// longer prefix of it, and the step admits it.
func (w *pyWalker) throughModuleStep(obj string) bool {
	if w.localTypes != nil && w.localTypes[obj] != "" {
		return false
	}
	head := firstSeg(obj)
	if w.localBound[head] || w.importMap[obj] != "" || w.fromModules[obj] && w.importMap[head] == head {
		return false
	}
	return w.moduleStepReceiver(obj) && w.importMap[head] != ""
}

// boundModuleName says whether the name an import bound is a module, as
// opposed to a class or function imported by name. A target that is a file
// in this repo is a module; one whose parent is, is a symbol in that module.
// Otherwise the bound name's own case is the tell, as elsewhere: modules read
// lowercase, classes imported by name do not.
func (w *pyWalker) boundModuleName(head string) bool {
	t := w.importMap[head]
	if t == "" {
		return false
	}
	slash := strings.ReplaceAll(t, ".", "/")
	if w.fileModules[slash] || w.fileModules[slash+"/__init__"] {
		return true
	}
	if i := strings.LastIndexByte(slash, '/'); i >= 0 && (w.fileModules[slash[:i]] || w.fileModules[slash[:i]+"/__init__"]) {
		return false
	}
	return !pyCapitalized(head)
}

// emitImplementorCalls emits additional RelCalls edges to all concrete classes
// that implement qualType, when a matching method exists on each implementor.
func (w *pyWalker) emitImplementorCalls(ownerIdx int, methodName, qualType string) {
	if ownerIdx < 0 {
		return
	}
	if w.deferImplementors {
		w.pendingImpl = append(w.pendingImpl, pyImplCall{owner: ownerIdx, method: methodName, qualType: qualType})
		return
	}
	if w.idx == nil {
		return
	}
	addImplementorCalls(&w.out[ownerIdx], methodName, qualType, w.idx)
}

// pyImplCall is one implementor lookup held back until the merged index exists.
type pyImplCall struct {
	owner    int // index into the file's fact slice
	method   string
	qualType string
	// registry, when set, makes this a class-registry binding instead: method
	// called on (or, when "", a construction of) each class. See classregistry.go.
	registry []pyRegClass
}

// applyPendingImplementors answers the held-back lookups against the merged index.
func applyPendingImplementors(ff []facts.Fact, pending []pyImplCall, idx *pySymbolIndex) {
	if idx == nil {
		return
	}
	for _, p := range pending {
		if p.owner < 0 || p.owner >= len(ff) {
			continue
		}
		if p.registry != nil {
			applyRegistryCall(&ff[p.owner], p, idx)
			continue
		}
		addImplementorCalls(&ff[p.owner], p.method, p.qualType, idx)
	}
}

// addImplementorCalls appends a RelCalls edge to every concrete implementor of
// qualType that declares methodName.
func addImplementorCalls(owner *facts.Fact, methodName, qualType string, idx *pySymbolIndex) {
	bare := lastComponent(qualType)
	seen := make(map[string]bool)
	for _, key := range []string{bare, qualType} {
		for _, concreteQual := range idx.implMap[key] {
			if seen[concreteQual] {
				continue
			}
			seen[concreteQual] = true
			info, ok := idx.classes[concreteQual]
			if !ok || !info.methods[methodName] {
				continue
			}
			owner.Relations = append(owner.Relations, facts.Relation{
				Kind:   facts.RelCalls,
				Target: concreteQual + "." + methodName,
			})
		}
	}
}

// resolveCall maps a bare call name to a canonical fact target.
func (w *pyWalker) resolveCall(name string) string {
	// A bare name that shadows a param/local/loop-var is that local binding, not a
	// same-class method or module-level def (e.g. def wrapper(cb): cb()), so this must
	// gate every branch below, not just the same-module fallback.
	if w.localBound[name] {
		return ""
	}
	// Same-class method, only in the class body itself: a method's body does not
	// see class scope, so a bare `f()` there is the module's (or an import's) f,
	// and the method is reached only as `self.f()` or `Cls.f()`.
	if methods := w.currentMethods(); methods[name] && w.inClassBody() {
		return w.module + "." + w.enclosingType() + "." + name
	}
	// Imported name.
	if target, ok := w.imported(name); ok {
		return target // "" means external → no edge
	}
	// Same-module top-level function. When an index is available, resolve only names
	// that are actually module-level defs, so callable locals/params/loop vars don't
	// fabricate edges. Without an index (single-file extraction) fall back to
	// best-effort; production always supplies one.
	if w.idx != nil {
		if w.idx.moduleDefs[w.module][name] {
			return w.module + "." + name
		}
		return ""
	}
	return w.module + "." + name
}

// pyBindTargets recursively binds an assignment/parameter target node into out:
// identifier -> itself; unpacking forms -> recurse into elements. attribute
// (self.x) and subscript (d[k]) targets are not name bindings and are skipped.
func pyBindTargets(node *sitter.Node, src []byte, out map[string]bool) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "identifier":
		out[pyText(node, src)] = true
	case "pattern_list", "tuple_pattern", "list_pattern", "list_splat_pattern", "dictionary_splat_pattern":
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			pyBindTargets(node.Child(i), src, out)
		}
	}
}

// pyParamBoundNames adds every name a `parameters` node binds to out, covering
// all parameter shapes (x, x=1, x: T, x: T = 1, *args, **kwargs).
func pyParamBoundNames(params *sitter.Node, src []byte, out map[string]bool) {
	if params == nil {
		return
	}
	for i := uint(0); i < uint(params.ChildCount()); i++ {
		c := params.Child(i)
		switch kindOf(c) {
		case "identifier", "list_splat_pattern", "dictionary_splat_pattern":
			pyBindTargets(c, src, out)
		case "default_parameter", "typed_default_parameter":
			pyBindTargets(c.ChildByFieldName("name"), src, out)
		case "typed_parameter":
			for j := uint(0); j < uint(c.ChildCount()); j++ {
				pyBindTargets(c.Child(j), src, out)
			}
		}
	}
}

// collectLocalBoundNames returns every name bound in a function's own scope:
// its parameters plus every name assigned, iterated, or aliased in its body.
// Used to guard bare-identifier call resolution — a name bound here refers to
// a local value, not a same-module def of the same name.
func collectLocalBoundNames(params, body *sitter.Node, src []byte) map[string]bool {
	bound := make(map[string]bool)
	pyParamBoundNames(params, src, bound)
	walkLocalBoundNames(body, src, bound)
	return bound
}

// walkLocalBoundNames walks a function body collecting bound names, stopping
// at nested function/class/lambda scopes (their bindings belong to them).
func walkLocalBoundNames(node *sitter.Node, src []byte, bound map[string]bool) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "function_definition", "class_definition":
		// The nested def's NAME is bound in this scope (its params/locals are
		// not — they belong to the nested scope, which walkNestedScope rebinds).
		// Without this, a closure named like a module-level def makes bare calls
		// resolve to the module symbol — a fabricated edge that can rescue
		// genuinely dead code.
		pyBindTargets(node.ChildByFieldName("name"), src, bound)
		return
	case "decorated_definition":
		if d := node.ChildByFieldName("definition"); d != nil {
			pyBindTargets(d.ChildByFieldName("name"), src, bound)
		}
		return
	case "lambda":
		return
	case "assignment", "augmented_assignment":
		pyBindTargets(node.ChildByFieldName("left"), src, bound)
	case "for_statement":
		pyBindTargets(node.ChildByFieldName("left"), src, bound)
	case "named_expression":
		pyBindTargets(node.ChildByFieldName("name"), src, bound)
	case "with_item":
		if v := node.ChildByFieldName("value"); v != nil && kindOf(v) == "as_pattern" {
			pyBindTargets(v.ChildByFieldName("alias"), src, bound)
		}
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		walkLocalBoundNames(node.Child(i), src, bound)
	}
}

// collectRefValueIdents returns the bare identifier(s) a value expression
// resolves to: a plain identifier, tuple elements or boolean fallback operands,
// e.g. `cb = handler`, `a, b = f, g`, or `cb = provided or default_handler`.
func collectRefValueIdents(node *sitter.Node) []*sitter.Node {
	if node == nil {
		return nil
	}
	switch kindOf(node) {
	case "identifier":
		return []*sitter.Node{node}
	case "expression_list", "boolean_operator":
		var out []*sitter.Node
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			out = append(out, collectRefValueIdents(node.Child(i))...)
		}
		return out
	}
	return nil
}

// collectPyMethodNames returns the set of function names declared directly in a
// class body node.
func collectPyMethodNames(body *sitter.Node, src []byte) map[string]bool {
	methods := make(map[string]bool)
	if body == nil {
		return methods
	}
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		var fn *sitter.Node
		switch kindOf(c) {
		case "function_definition":
			fn = c
		case "decorated_definition":
			for j := uint(0); j < uint(c.ChildCount()); j++ {
				if kindOf(c.Child(j)) == "function_definition" {
					fn = c.Child(j)
					break
				}
			}
		}
		if fn != nil {
			if nameNode := fn.ChildByFieldName("name"); nameNode != nil {
				methods[pyText(nameNode, src)] = true
			}
		}
	}
	return methods
}

// bodyHasAbstractMethod reports whether a class body declares at least one
// method decorated with @abstractmethod (or @abc.abstractmethod), a reliable
// signal that the class is abstract.
func bodyHasAbstractMethod(body *sitter.Node, src []byte) bool {
	if body == nil {
		return false
	}
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		if kindOf(c) != "decorated_definition" {
			continue
		}
		for j := uint(0); j < uint(c.ChildCount()); j++ {
			d := c.Child(j)
			if kindOf(d) != "decorator" {
				continue
			}
			if m := decoratorRe.FindStringSubmatch(pyText(d, src)); m != nil {
				if lastComponent(m[1]) == "abstractmethod" {
					return true
				}
			}
		}
	}
	return false
}

// bodyHasNotImplementedMethod reports whether a class body declares at least one
// method whose entire body is `raise NotImplementedError` (optionally preceded by
// a docstring). This is the idiomatic Python "abstract base" pattern for code that
// does not use ABC/@abstractmethod, so treating it as abstract makes package-metrics
// abstractness (A) meaningful for duck-typed hierarchies. Conservative on purpose:
// bare `pass` / `...` bodies are NOT treated as abstract (too many concrete stubs
// use them), only an explicit NotImplementedError raise.
func bodyHasNotImplementedMethod(body *sitter.Node, src []byte) bool {
	if body == nil {
		return false
	}
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		fn := funcDefOf(body.Child(i))
		if fn == nil {
			continue
		}
		if funcBodyOnlyRaisesNotImplemented(fn.ChildByFieldName("body"), src) {
			return true
		}
	}
	return false
}

// funcDefOf returns the function_definition node for a class-body child, unwrapping
// a decorated_definition; returns nil for non-function children.
func funcDefOf(n *sitter.Node) *sitter.Node {
	switch kindOf(n) {
	case "function_definition":
		return n
	case "decorated_definition":
		if d := n.ChildByFieldName("definition"); d != nil && kindOf(d) == "function_definition" {
			return d
		}
	}
	return nil
}

// funcBodyOnlyRaisesNotImplemented reports whether a function body consists solely
// of a `raise NotImplementedError` (with an optional leading docstring). Any other
// statement means the method has a real implementation.
func funcBodyOnlyRaisesNotImplemented(fnBody *sitter.Node, src []byte) bool {
	if fnBody == nil {
		return false
	}
	sawRaise := false
	for i := uint(0); i < uint(fnBody.ChildCount()); i++ {
		c := fnBody.Child(i)
		switch kindOf(c) {
		case "comment":
			continue
		case "expression_statement":
			if stmtIsDocstring(c) { // leading docstring is allowed
				continue
			}
			return false
		case "raise_statement":
			if !strings.Contains(pyText(c, src), "NotImplementedError") {
				return false
			}
			sawRaise = true
		default:
			return false
		}
	}
	return sawRaise
}

// stmtIsDocstring reports whether an expression_statement is a bare string literal
// (a docstring), as opposed to a call, assignment, or other expression. The first
// child holds the statement's expression, so a string there means a docstring.
func stmtIsDocstring(stmt *sitter.Node) bool {
	if stmt.ChildCount() == 0 {
		return false
	}
	return kindOf(stmt.Child(0)) == "string"
}

// pyDocstring returns the first paragraph of a function's or class's docstring:
// the bare string literal that opens its body. Comments before it are skipped,
// as the interpreter skips them; anything else first means there is none.
func pyDocstring(def *sitter.Node, src []byte) string {
	return pyBlockDocstring(def.ChildByFieldName("body"), src)
}

// pyBlockDocstring returns the first paragraph of the docstring opening a block:
// a def's or class's body, or a whole module.
func pyBlockDocstring(body *sitter.Node, src []byte) string {
	if body == nil {
		return ""
	}
	for i := uint(0); i < uint(body.NamedChildCount()); i++ {
		stmt := body.NamedChild(i)
		if kindOf(stmt) == "comment" {
			continue
		}
		if kindOf(stmt) != "expression_statement" || !stmtIsDocstring(stmt) {
			return ""
		}
		return facts.DocText(pyStringBody(pyText(stmt.Child(0), src)))
	}
	return ""
}

// pyStringBody strips a string literal's prefix letters and quotes, leaving its
// text as written. Escapes are left alone: a docstring is read, not evaluated.
func pyStringBody(literal string) string {
	literal = strings.TrimLeft(literal, "rRuUbBfF")
	for _, quote := range []string{`"""`, "'''", `"`, "'"} {
		if len(literal) >= 2*len(quote) && strings.HasPrefix(literal, quote) && strings.HasSuffix(literal, quote) {
			return literal[len(quote) : len(literal)-len(quote)]
		}
	}
	return literal
}

// hasDecorator reports whether any name in decorators has last as its
// last dot-separated component (e.g. "overload" matches both "overload"
// and "typing.overload").
func hasDecorator(decorators []string, last string) bool {
	for _, d := range decorators {
		if lastComponent(d) == last {
			return true
		}
	}
	return false
}

func pyFuncName(node *sitter.Node, src []byte) string {
	if n := node.ChildByFieldName("name"); n != nil {
		return pyText(n, src)
	}
	return ""
}

func pyText(node *sitter.Node, src []byte) string { return tsutil.Text(node, src) }

// pyConstantName reports whether a name follows the constant convention: two or
// more characters, an uppercase letter first and no lowercase letter (MAX_SIZE,
// HTTP2). A single capital (`Q`) is as often a class.
func pyConstantName(s string) bool {
	if len(s) < 2 || !pyCapitalized(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsLower(r) {
			return false
		}
	}
	return true
}

func pyCapitalized(s string) bool {
	if s == "" {
		return false
	}
	return unicode.IsUpper([]rune(s)[0])
}

// --- Type resolution helpers ---

// resolveTypeNamePy converts a raw annotation string to a canonical qualified name
// using the file's importMap. Returns "" for external/unresolvable/built-in types,
// and for anything stripGenericWrapper does not reduce to a dotted name.
func resolveTypeNamePy(typeStr, module string, importMap map[string]string) string {
	typeStr = stripGenericWrapper(typeStr)
	if typeStr == "" || pyBuiltinTypes[typeStr] || !isPyDottedName(typeStr) {
		return ""
	}
	if strings.Contains(typeStr, ".") {
		parts := strings.SplitN(typeStr, ".", 2)
		if importMap != nil {
			if t, ok := importMap[parts[0]]; ok && t != "" {
				return t + "." + parts[1]
			}
		}
		// Dotted name not in importMap — treat as external, skip.
		return ""
	}
	if importMap != nil {
		if t, ok := importMap[typeStr]; ok {
			return t // "" means external → caller drops it
		}
	}
	// Not imported and not a built-in — assume same-module class.
	return module + "." + typeStr
}

// stripGenericWrapper reduces an annotation to the one type name it is read as,
// the way pyValueType reads a return annotation. A union is its first part that
// is not None (X | None, Union[X, None], Optional[X]), type[X] and a qualifier
// such as Annotated[X, ...] or ClassVar[X] are X, and any other generic is its
// base: Queue[Job] is a Queue and dict[str, X] a dict. A forward
// reference is read without its quotes, whether the whole annotation is quoted or
// only a name inside it.
func stripGenericWrapper(s string) string {
	s = firstNonNonePy(splitTopLevelPy(unquotePyType(s), '|'))
	for {
		base, args, ok := splitGenericPy(s)
		if !ok {
			return s
		}
		switch lastComponent(base) {
		case "Optional", "Union", "type", "Type", "Annotated", "Final", "ClassVar",
			"Required", "NotRequired", "ReadOnly":
			s = firstNonNonePy(splitTopLevelPy(firstNonNonePy(args), '|'))
		default:
			return base
		}
	}
}

func unquotePyType(s string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"'`))
}

// firstNonNonePy is the first part, unquoted, that is neither empty nor None.
func firstNonNonePy(parts []string) string {
	for _, p := range parts {
		if p = unquotePyType(p); p != "" && p != "None" {
			return p
		}
	}
	return ""
}

// splitTopLevelPy splits s on sep where it is outside any brackets.
func splitTopLevelPy(s string, sep byte) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[', '(':
			depth++
		case ']', ')':
			depth--
		case sep:
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// splitGenericPy splits "Base[a, b]" into its base and top-level arguments.
func splitGenericPy(s string) (string, []string, bool) {
	i := strings.IndexByte(s, '[')
	if i <= 0 || !strings.HasSuffix(s, "]") {
		return "", nil, false
	}
	return unquotePyType(s[:i]), splitTopLevelPy(s[i+1:len(s)-1], ','), true
}

// isPyDottedName reports whether s is an identifier or a dotted run of them.
func isPyDottedName(s string) bool {
	for _, part := range strings.Split(s, ".") {
		if part == "" {
			return false
		}
		for i, r := range part {
			ok := r == '_' || unicode.IsLetter(r) || (i > 0 && unicode.IsDigit(r))
			if !ok {
				return false
			}
		}
	}
	return true
}

// pyBuiltinTypes is the set of Python built-in and standard-library primitive
// type names that should not be resolved to project facts.
var pyBuiltinTypes = map[string]bool{
	"str": true, "int": true, "float": true, "bool": true, "bytes": true,
	"bytearray": true, "list": true, "dict": true, "set": true, "tuple": true,
	"frozenset": true, "type": true, "object": true, "complex": true,
	"None": true, "NoneType": true, "Any": true, "Optional": true, "Union": true,
	"List": true, "Dict": true, "Set": true, "Tuple": true, "FrozenSet": true,
	"Type": true, "Callable": true, "ClassVar": true, "Final": true,
	"Literal": true, "TypeVar": true, "Generic": true, "NamedTuple": true,
	"TypedDict": true, "Iterator": true, "Generator": true, "Iterable": true,
	"AsyncIterator": true, "AsyncGenerator": true, "AsyncIterable": true,
	"Sequence": true, "MutableSequence": true, "Mapping": true,
	"MutableMapping": true, "IO": true, "TextIO": true, "BinaryIO": true,
	"Pattern": true, "Match": true, "AnyStr": true, "Text": true,
	"Awaitable": true, "Coroutine": true, "T": true,
}

// collectParamTypes scans a function parameter list and returns a map of
// param name → qualified type for all typed parameters (skipping self/cls).
func collectParamTypes(params *sitter.Node, src []byte, importMap map[string]string, module string) map[string]string {
	result := make(map[string]string)
	if params == nil {
		return result
	}
	for i := uint(0); i < uint(params.ChildCount()); i++ {
		c := params.Child(i)
		var paramName string
		var typeNode *sitter.Node
		switch kindOf(c) {
		case "typed_parameter":
			// The identifier is the first child; type is a named field.
			if first := c.Child(0); first != nil && kindOf(first) == "identifier" {
				paramName = pyText(first, src)
			}
			typeNode = c.ChildByFieldName("type")
		case "typed_default_parameter":
			if n := c.ChildByFieldName("name"); n != nil {
				paramName = pyText(n, src)
			}
			typeNode = c.ChildByFieldName("type")
		}
		if paramName == "" || paramName == "self" || paramName == "cls" || typeNode == nil {
			continue
		}
		if resolved := resolveTypeNamePy(pyText(typeNode, src), module, importMap); resolved != "" {
			result[paramName] = resolved
		}
	}
	return result
}

// collectLocalTypes scans a function body for type-inferable assignments and
// returns a map of local variable name → qualified type.
func collectLocalTypes(body *sitter.Node, src []byte, importMap map[string]string, module string) map[string]string {
	result := make(map[string]string)
	collectLocalTypesNode(body, src, importMap, module, result)
	return result
}

func collectLocalTypesNode(node *sitter.Node, src []byte, importMap map[string]string, module string, result map[string]string) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "function_definition", "class_definition", "decorated_definition":
		return // do not cross scope boundaries
	case "annotated_assignment":
		// x: Type  or  x: Type = value
		leftNode := node.ChildByFieldName("left")
		annotNode := node.ChildByFieldName("annotation")
		if leftNode != nil && kindOf(leftNode) == "identifier" && annotNode != nil {
			name := pyText(leftNode, src)
			if resolved := resolveTypeNamePy(pyText(annotNode, src), module, importMap); resolved != "" {
				result[name] = resolved
			}
		}
		return
	case "assignment":
		// x = MyClass()
		leftNode := node.ChildByFieldName("left")
		rightNode := pyUnparen(node.ChildByFieldName("right"))
		if leftNode != nil && kindOf(leftNode) == "identifier" && rightNode != nil {
			if kindOf(rightNode) == "call" {
				if fnNode := rightNode.ChildByFieldName("function"); fnNode != nil && kindOf(fnNode) == "identifier" {
					ctorName := pyText(fnNode, src)
					if pyCapitalized(ctorName) && !pyBuiltins[ctorName] {
						if resolved := resolveTypeNamePy(ctorName, module, importMap); resolved != "" {
							result[pyText(leftNode, src)] = resolved
						}
					}
				}
			}
		}
		return
	default:
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			collectLocalTypesNode(node.Child(i), src, importMap, module, result)
		}
	}
}

// --- Multi-file symbol index ---

// pyClassInfo records what was learned about a class during the index pass.
type pyClassInfo struct {
	qualName   string
	bases      []string
	isAbstract bool
	methods    map[string]bool
}

// pySymbolIndex is the global symbol table built by the index pass.
type pySymbolIndex struct {
	classes map[string]*pyClassInfo // "module.ClassName" → info
	implMap map[string][]string     // base name → concrete implementor qual names
	// moduleDefs maps a module path → set of its top-level def short names (functions
	// and classes). Used to safely credit a same-module symbol passed by name as a
	// value (a param/local of the same name is never in this set).
	moduleDefs map[string]map[string]bool
	// globals maps a module-level name (`pkg/mod.name`) to its declared type.
	// See collectGlobalTypes.
	globals map[string]string
	// returns maps a function or method (`pkg/mod.f`, `pkg/mod.Cls.m`) to the type
	// its return annotation names. See factoryreturns.go.
	returns map[string]pyReturn
	// exported maps a module-level `Alias = Class` (`pkg/mod.Alias`), which has no symbol,
	// to the class name as written (see exportedAliases).
	exported map[string]string
	// bareClasses is the set of class names without their module, built on first
	// use by applyRegistryCall from the merged classes.
	bareClasses map[string]bool
}

// indexTree is buildFileIndex over a tree the caller already parsed, so the
// extractor contributes to the index from the same parse that emits the facts.
func indexTree(root *sitter.Node, src []byte, relFile string, idx *pySymbolIndex) {
	module := strings.TrimSuffix(relFile, ".py")
	topNames := moduleLevelNames(root, src)
	for i := uint(0); i < uint(root.ChildCount()); i++ {
		node := root.Child(i)
		switch kindOf(node) {
		case "class_definition":
			indexClass(node, src, module, idx)
			indexModuleDef(node, src, module, idx)
		case "function_definition":
			indexModuleDef(node, src, module, idx)
		case "decorated_definition":
			for j := uint(0); j < uint(node.ChildCount()); j++ {
				inner := node.Child(j)
				if kindOf(inner) == "class_definition" {
					indexClass(inner, src, module, idx)
					indexModuleDef(inner, src, module, idx)
					break
				}
				if kindOf(inner) == "function_definition" {
					indexModuleDef(inner, src, module, idx)
					break
				}
			}
		case "if_statement", "try_statement":
			// The definitions the walker emits from a conditional (guardedDefs), and
			// only those: indexing a shim's fallback would resolve a same-module
			// call to a symbol that never exists.
			for _, d := range guardedDefs(node, src, topNames) {
				def := definitionOf(d)
				if kindOf(def) == "class_definition" {
					indexClass(def, src, module, idx)
				}
				indexModuleDef(def, src, module, idx)
			}
		}
	}
	for alias, class := range exportedAliases(root, src, topNames) {
		if idx.exported == nil {
			idx.exported = map[string]string{}
		}
		idx.exported[module+"."+alias] = class
	}
}

// indexModuleDef records a top-level function/class short name under its module in
// idx.moduleDefs, so a same-module reference by name can be resolved safely.
func indexModuleDef(node *sitter.Node, src []byte, module string, idx *pySymbolIndex) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil || idx.moduleDefs == nil {
		return
	}
	set := idx.moduleDefs[module]
	if set == nil {
		set = make(map[string]bool)
		idx.moduleDefs[module] = set
	}
	set[pyText(nameNode, src)] = true
}

// indexClass records a class from the index pass into idx.
func indexClass(node *sitter.Node, src []byte, module string, idx *pySymbolIndex) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	name := pyText(nameNode, src)
	qualName := module + "." + name

	var bases []string
	isAbstract := false

	if args := node.ChildByFieldName("superclasses"); args != nil {
		for i := uint(0); i < uint(args.ChildCount()); i++ {
			c := args.Child(i)
			var base string
			switch kindOf(c) {
			case "identifier":
				base = pyText(c, src)
			case "attribute":
				base = pyText(c, src)
			case "subscript":
				if valueNode := c.ChildByFieldName("value"); valueNode != nil {
					base = pyText(valueNode, src)
				}
			}
			if base != "" {
				last := lastComponent(base)
				if last == "ABC" || last == "ABCMeta" || last == "Protocol" {
					isAbstract = true
				}
				bases = append(bases, base)
			}
		}
	}

	bodyNode := node.ChildByFieldName("body")
	methods := collectPyMethodNames(bodyNode, src)

	if !isAbstract && bodyNode != nil && hasAbstractMethod(bodyNode, src) {
		isAbstract = true
	}

	idx.classes[qualName] = &pyClassInfo{
		qualName:   qualName,
		bases:      bases,
		isAbstract: isAbstract,
		methods:    methods,
	}
}

// hasAbstractMethod reports whether any method in a class body has @abstractmethod.
func hasAbstractMethod(body *sitter.Node, src []byte) bool {
	for i := uint(0); i < uint(body.ChildCount()); i++ {
		c := body.Child(i)
		if kindOf(c) != "decorated_definition" {
			continue
		}
		for j := uint(0); j < uint(c.ChildCount()); j++ {
			d := c.Child(j)
			if kindOf(d) == "decorator" {
				text := pyText(d, src)
				if m := decoratorRe.FindStringSubmatch(text); m != nil {
					if lastComponent(m[1]) == "abstractmethod" {
						return true
					}
				}
			}
		}
	}
	return false
}

// finalizeImplMap populates idx.implMap by inverting the implements edges:
// for each concrete class C that lists base B, C is appended to implMap[B].
func finalizeImplMap(idx *pySymbolIndex) {
	idx.implMap = make(map[string][]string)
	for qualName, info := range idx.classes {
		if info.isAbstract {
			continue
		}
		for _, base := range info.bases {
			idx.implMap[base] = append(idx.implMap[base], qualName)
		}
	}
}

// pyBuiltins are Python built-in functions that appear as bare calls without
// an import and have no local fact — resolving them would produce phantom edges.
var pyBuiltins = map[string]bool{
	"print": true, "len": true, "range": true, "enumerate": true, "zip": true,
	"map": true, "filter": true, "sorted": true, "reversed": true, "list": true,
	"dict": true, "set": true, "tuple": true, "str": true, "int": true,
	"float": true, "bool": true, "bytes": true, "type": true, "isinstance": true,
	"issubclass": true, "hasattr": true, "getattr": true, "setattr": true,
	"delattr": true, "callable": true, "repr": true, "hash": true, "id": true,
	"abs": true, "round": true, "min": true, "max": true, "sum": true,
	"any": true, "all": true, "next": true, "iter": true, "open": true,
	"super": true, "object": true, "property": true, "staticmethod": true,
	"classmethod": true, "vars": true, "dir": true, "globals": true,
	"locals": true, "exec": true, "eval": true, "compile": true,
	"input": true, "format": true, "chr": true, "ord": true, "hex": true,
	"oct": true, "bin": true, "pow": true, "divmod": true, "slice": true,
	"NotImplemented": true, "Exception": true, "ValueError": true,
	"TypeError": true, "KeyError": true, "IndexError": true,
	"AttributeError": true, "RuntimeError": true, "StopIteration": true,
	"GeneratorExit": true, "SystemExit": true, "KeyboardInterrupt": true,
}

// importProps builds the Props for an import dependency fact, carrying `deferred`
// only when the import does not run at module-import time. Following `from`, the
// prop is written only when true: absence means the import IS on the import path,
// which is the overwhelming majority.
func (w *pyWalker) importProps(extra map[string]any) map[string]any {
	p := map[string]any{"language": "python"}
	for k, v := range extra {
		p[k] = v
	}
	if w.importDeferred {
		p["deferred"] = true
	}
	return p
}

// claimImport reports whether this import statement should emit a dependency fact,
// recording it so a second registration pass over the same body does not emit a
// duplicate. Both passes still register the importMap binding, which is what they
// are each there for; only the fact is once-per-statement.
func (w *pyWalker) claimImport(node *sitter.Node) bool {
	if node == nil {
		return true
	}
	if w.emittedImports == nil {
		w.emittedImports = map[uint]bool{}
	}
	start := uint(node.StartByte())
	if w.emittedImports[start] {
		return false
	}
	w.emittedImports[start] = true
	return true
}

// pyRouteHandler is one call-registered route awaiting its handled_by edge.
type pyRouteHandler struct {
	idx     int
	handler string
}

// bindCallRouteHandlers adds handled_by to each call-registered route whose handler
// this file declares as a symbol under exactly that name. A handler imported from
// another module, or one the call names in a form the walker does not declare,
// keeps only its handler prop: a wrong edge feeds impact_analysis and find_path, a
// missing one only leaves them short.
func (w *pyWalker) bindCallRouteHandlers() {
	if len(w.callRouteHandlers) == 0 {
		return
	}
	declared := map[string]bool{}
	for _, f := range w.out {
		if f.Kind == facts.KindSymbol {
			declared[f.Name] = true
		}
	}
	for _, rh := range w.callRouteHandlers {
		if declared[rh.handler] {
			w.out[rh.idx].Relations = append(w.out[rh.idx].Relations,
				facts.Relation{Kind: facts.RelHandledBy, Target: rh.handler})
		}
	}
	w.callRouteHandlers = nil
}

// enterNested extends the path of nested definitions below the current symbol and, for a
// function, emits the symbol that says a line is in it: "<owner>.<path>" with member_of,
// carrying a span and no edges. Its calls stay credited to the owner, so the graph sees what
// it saw without it. Framework-registered, because a nested function is usually reached as a
// value (a callback, a decorator's wrapper), which the dead-code analysis cannot see.
func (w *pyWalker) enterNested(def *sitter.Node) {
	owner := w.currentOwner()
	nameNode := def.ChildByFieldName("name")
	if owner == nil || nameNode == nil {
		return
	}
	// A class body is walked for its references with the class as owner, methods included;
	// those are symbols already, and what they nest is reached again under the method.
	if k := owner.PropString("symbol_kind"); k != facts.SymbolFunc && k != facts.SymbolMethod {
		return
	}
	if w.nestedPath != "" {
		w.nestedPath += "."
	}
	w.nestedPath += pyText(nameNode, w.src)
	if kindOf(def) != "function_definition" {
		return
	}
	props := map[string]any{
		"symbol_kind":          facts.SymbolFunc,
		"exported":             false,
		"language":             "python",
		"framework_registered": true,
		facts.PropMemberOf:     owner.Name,
	}
	if doc := pyDocstring(def, w.src); doc != "" {
		facts.SetDocProp(props, doc)
	}
	w.out = append(w.out, facts.Fact{
		Kind:      facts.KindSymbol,
		Name:      owner.Name + "." + w.nestedPath,
		File:      w.relFile,
		Line:      int(def.StartPosition().Row) + 1,
		EndLine:   tsutil.EndLine(def),
		Props:     props,
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	setDecoratedStart(&w.out[len(w.out)-1], def)
}

// emitNestedRouteHandler emits the symbol for a route handler defined inside a
// function (the router-factory pattern), named under its enclosing symbol, and
// names it on the routes its decorators emitted. Returns the symbol's index in out,
// or -1 when there is no enclosing symbol to name it under.
//
// The symbol is tagged route_handler, the entry-point tag decorated module-level
// handlers carry: the framework calls it, nothing in the code does, and the helpers
// it calls are now credited to it rather than to the factory. It carries no
// complexity metrics; walkNestedScope suppresses them for every nested scope.
func (w *pyWalker) emitNestedRouteHandler(def *sitter.Node, routes []int) int {
	owner := w.currentOwner()
	name := pyFuncName(def, w.src)
	if owner == nil || name == "" {
		return -1
	}
	qualName := owner.Name + "." + name
	props := map[string]any{
		"symbol_kind":   facts.SymbolFunc,
		"exported":      false,
		"language":      "python",
		"web_component": "route_handler",
	}
	if strings.HasPrefix(strings.TrimSpace(pyText(def, w.src)), "async ") {
		props["async"] = true
	}
	if doc := pyDocstring(def, w.src); doc != "" {
		facts.SetDocProp(props, doc)
	}
	w.out = append(w.out, facts.Fact{
		Kind:      facts.KindSymbol,
		Name:      qualName,
		File:      w.relFile,
		Line:      int(def.StartPosition().Row) + 1,
		EndLine:   tsutil.EndLine(def),
		Props:     props,
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	setDecoratedStart(&w.out[len(w.out)-1], def)
	for _, idx := range routes {
		w.out[idx].SetProp("handler", qualName)
		w.out[idx].Relations = append(w.out[idx].Relations, facts.Relation{Kind: facts.RelHandledBy, Target: qualName})
	}
	return len(w.out) - 1
}

// setDecoratedStart records the decorators above a definition, which the grammar keeps in
// a wrapper around it.
func setDecoratedStart(f *facts.Fact, def *sitter.Node) {
	if p := def.Parent(); p != nil && kindOf(p) == "decorated_definition" {
		facts.SetSpanStart(f, int(p.StartPosition().Row)+1)
	}
}

// signatureTypeRelations returns a names edge to every internal type a function's
// parameter and return annotations name.
func (w *pyWalker) signatureTypeRelations(fn *sitter.Node) []facts.Relation {
	var rels []facts.Relation
	if params := fn.ChildByFieldName("parameters"); params != nil {
		for i := uint(0); i < uint(params.ChildCount()); i++ {
			switch c := params.Child(i); kindOf(c) {
			case "typed_parameter", "typed_default_parameter":
				rels = append(rels, w.annotationRelations(c.ChildByFieldName("type"))...)
			}
		}
	}
	return append(rels, w.annotationRelations(fn.ChildByFieldName("return_type"))...)
}

// annotationRelations returns a names edge to every internal type an annotation
// names: a bare name, a dotted name through an imported module (`models.Order`), and
// a string forward reference ("Order"), at any depth of Optional[...], list[...] or
// a union. A name resolves only as a value reference does: an import, or a
// definition of this module. Builtins and typing's own names resolve to nothing.
func (w *pyWalker) annotationRelations(n *sitter.Node) []facts.Relation {
	if n == nil {
		return nil
	}
	var rels []facts.Relation
	seen := map[string]bool{}
	add := func(target string) {
		if target != "" && !seen[target] {
			seen[target] = true
			rels = append(rels, facts.Relation{Kind: facts.RelNames, Target: target})
		}
	}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		switch kindOf(n) {
		case "identifier":
			if name := pyText(n, w.src); !pyBuiltins[name] {
				add(w.annotationName(name))
			}
			return
		case "attribute":
			add(w.annotationDotted(pyText(n, w.src)))
			return
		case "string":
			if c := firstChildOfKind(n, "string_content"); c != nil && firstChildOfKind(n, "interpolation") == nil {
				// A forward reference is an annotation written as a string:
				// "Order", "models.Order", "Order | None", "list[Line]".
				for _, ref := range pyAnnotationRef.FindAllString(pyText(c, w.src), -1) {
					if strings.Contains(ref, ".") {
						add(w.annotationDotted(ref))
					} else if !pyBuiltins[ref] {
						add(w.annotationName(ref))
					}
				}
			}
			return
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(n)
	return rels
}

// annotationName resolves a bare name in an annotation: an imported name, or a
// definition of this module. A type is not a local, so the enclosing scope's
// bindings do not shadow it.
func (w *pyWalker) annotationName(name string) string {
	if t, ok := w.imported(name); ok && t != "" {
		return t
	}
	if w.idx != nil && w.idx.moduleDefs[w.module][name] {
		return w.module + "." + name
	}
	return ""
}

// annotationDotted resolves `alias.Name` (or `pkg.mod.Name`) whose first segment is
// an imported module.
func (w *pyWalker) annotationDotted(dotted string) string {
	head, rest, ok := strings.Cut(dotted, ".")
	if !ok || rest == "" {
		return ""
	}
	if t := w.fullModulePath(dotted); t != "" {
		return t
	}
	if t, ok := w.imported(head); ok && t != "" {
		return t + "." + rest
	}
	return ""
}

// pyAnnotationRef matches each name, dotted or bare, in a string annotation.
var pyAnnotationRef = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*`)
