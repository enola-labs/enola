package engine

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/enola-labs/enola/internal/extractors"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/version"
	"github.com/enola-labs/enola/pkg/plugin"
)

// v318: loop shapes. Python: a call in a block that ends by leaving the loop
// (break, return, raise, and no continue before it) runs at most once and is not
// a call per element (pythonextractor/terminal.go, as goextractor/terminal.go);
// a `while` over a counter its body steps by more than one is a page loop; and
// a call in a for statement's iterable belongs to the loop AROUND that statement,
// so a batch or round loop's rule now sees it. Go: a loop whose condition
// advances a cursor (`for rows.Next()`) is never a batch loop, so a query per row
// in its body is a query per row.
// v317: Java and C#. A call on a receiver whose declared type is a LIBRARY's is
// classed by that library's member (javaextractor/ioprim.go, dotnetextractor/
// ioprim.go): `jdbcTemplate.update`, `entityManager.find`, `query.ToListAsync`
// and `_tmdb.GetMovieAsync` make the method io_direct and are named in io_calls;
// an in-loop call on a collection, a JSON tree or a logger is named in
// pure_calls. Before, I/O was seeded only from types the repository declares
// (Java) or from method names on any receiver (C#). A library call makes an
// overloaded name io_direct only when every overload makes one or delegates.
// Java: a call on the result of a method of the class is typed by that method's
// return type (`getJdbcTemplate().execute(…)`), and an interface every extender
// of which is a repository is an io_type. C#: `base.M(…)` is an edge to the
// declaration the override extends.
// v316: Python round loops (pythonextractor/pollloop.go). A poll (`while` with a
// sleep, or `while True` left by a test of what the round fetched), a retry (`for`
// over a counter with a sleep, or over a retry library's attempts) and a cursor
// (`while request is not None`, moved on by the response) add no nesting, and a
// call at their own level is the round's, not a call per element. A loop that
// takes an element each round, a chain walk and a walk that stops early are not
// round loops.
// v315: Python. A library call is classed by its member (v313) also where the
// library's import root is a directory name of the repository, which made its
// targets read as internal: a provider tree holding `providers/google/…` kept
// every `google.cloud.…Client` call dotted and unclassed.
// v314: Python receivers typed by what the source declares
// (pythonextractor/returntypes.go). A call on the result of a method of the same
// class or a function of the same file resolves by its return annotation
// (`self.get_conn().delete_blob(…)`), and so does a local bound to one, when every
// binding of the name agrees. A call on an imported module-level name resolves by
// the annotation or constructor it is declared with (`security_manager.x(…)`).
// The generated clients of google-cloud and kubernetes, and the SFTP clients of
// paramiko and asyncssh, are I/O by type. And an in-loop call whose receiver
// nothing types is recorded as written when its method is I/O by name
// (`conn.execute`): before, a loop named only the calls that resolved.
// v313: Python. A call that resolution placed in a library is classed by the
// member it names (pythonextractor/ioprim.go): `sqlalchemy.orm.Session.execute`,
// `requests.get` and `os.path.exists` make the function io_direct and are named in
// io_calls; `Session.delete`, `sqlalchemy.update` and `re.search` are named in
// pure_calls, which the performance analyzer takes over a reading of the name.
// v312: a Rails association declared inside `with_options class_name: 'X' do … end`
// takes that class. It had been derived from the association's own name, which
// named a class no model has, and the association was dropped as unresolved, along
// with every `through:` that passes over it. On one application that was the
// follow, block and mute relationships of its account model.
// v311: TypeScript I/O that the callee's name does not show. A resolved call on
// Angular's HttpClient (`this.http.post(…)`, through the declared type of the
// constructor parameter property) is io_direct and named in io_calls. A call that
// hands the global fetch to a wrapper (`fetchRetry(fetch, opts)`) is io_direct. And
// a call on the result of one of the file's own functions resolves by that
// function's declared return type, where it is a plain class name
// (`getInstance().delete(x)`).
// v310: Python. The in-loop call lists are resolved with the calls relations: they
// were left dotted, so a callee under a source root or behind a re-export never
// matched a symbol. A call on `self.x` resolves by what the class declares it
// holds there (an annotation, the constructor or the typed parameter it is
// assigned from, the return annotation of a property of that name). And the
// object-store client methods of boto3 and google-cloud-storage are io_direct by
// name, since they are called on a client no receiver type describes.
// v309: Kotlin calls on a receiver of declared type are calls edges, as in Java
// (v307) and C# (v308): a constructor property, a property, a parameter, a typed
// local, a local constructed with `Type(…)`, an object named by its type. And a
// supertype written by its simple name is an implements edge to the type it names
// where this repository declares one; the target used to be the bare name, which
// matched no fact, so nothing could follow a Kotlin interface to its implementers.
// v308: C# calls on a receiver of declared type are calls edges, as in Java since
// v307: a field, a property, a primary-constructor parameter, a parameter, a typed
// local, `var x = new T()`. The bare method name such a call has always emitted is
// still emitted; beside it there is now an edge to the method the declared type or
// one of its base types declares, and the in-loop lists carry that name. A call on
// a receiver whose type is not written down is unchanged.
// v307: Java calls on a receiver of declared type are calls edges. The receiver's
// type is read where the source writes it (a field, a parameter, a typed local,
// `var x = new T()`, a for-each variable, a capitalised static receiver), and the
// edge is made when this repository declares the type and it or a supertype
// declares the method. A call was an edge only on `this` before, so the graph
// stopped at every injected dependency. The in-loop lists carry the resolved name.
// A type every method of which is a round trip (Spring Data repository, Feign
// client, Room DAO) carries io_type, and a call on one that lands on no declaration
// (an inherited `save`) is named in the caller's io_calls.
// v306: paging loops in Java. A while or do-while whose body binds a local from a
// call, loops over that local, and goes round again depending on it (its condition
// reads it, or an `if` that breaks or returns does) takes its input a page at a
// time: the loop that drains the page adds no factor, and the fetch, made once per
// round, leaves calls_in_scaling_loop. The third condition is what keeps an
// iterator walk that queries per element out. A stream callback is now a loop under
// the same rules as a statement loop: over what an enclosing loop's element holds it
// repeats without scaling. And in Go, a call in a block that ends by leaving the
// innermost loop (a return, a panic, the loop's own break) is made at most once per
// entry: it leaves calls_in_loop and calls_in_scaling_loop, as a call in the loop's
// head does.
// v305: Ruby methods carry scaling_loop_depth, calls_in_scaling_loop and
// calls_in_scaling_loop_depth. loop_depth already left out a loop over a literal or
// a constant; what was missing is the nest around each call (a call-in-loop finding
// took its exponent from the method's deepest nest, wherever the call sat), a loop
// over what an enclosing loop bound (`list.accounts.each` inside `lists.each` visits
// each account once, and adds no factor), and the batch iterators: a call made
// directly in an each_slice / in_groups_of block runs once per batch and is not
// listed.
// v304: Go functions carry io_direct, io_calls and performs_io. A body that calls an
// I/O entry point (by package MEMBER: net/http.Client.Do and not
// ResponseWriter.Header, xorm Session.Find and not Session.Where) is io_direct and
// names the call in io_calls; the shared closure carries it on. Three things make a
// project's own wrappers readable: an interface assertion (`var _ Engine =
// (*xorm.Session)(nil)`) ties an interface to what implements it; a call on a method
// promoted from an embedded type is rewritten to the method's declaration, in the
// calls relation and in the calls_in_loop family, so the edge no longer dangles; and
// a builder chain of a known query library resolves through to the call that runs
// it. Two things keep the flag from meaning "everything": a logging, tracing or
// metrics package is opaque to the closure, and a call made only inside a once.Do
// (calls_once) is not followed.
// v303: performs_io is propagated by one shared closure (internal/extractors/ioclosure)
// in place of seven copies, and it follows a call on an interface method or an
// abstract method to the implementers' methods of that name. A caller holding an
// injected interface used to stop there, one hop short of the I/O. Java and Kotlin
// run it too, over the calls edges they have: their performs_io had been the
// round-trip method alone.
// v302: a C-style for is fixed-count only when it both starts and stops at a constant,
// in C/C++, C# and PHP as in TypeScript and Java since v300. The condition alone used
// to decide, so `for (i = n - 1; i >= 0; i--)` was read as constant for comparing
// against a literal: it left scaling_loop_depth and its calls left
// calls_in_scaling_loop. A loop the analysis had been ignoring is counted again.
// v301: batch loops in Go and Python. A loop that takes its input a batch at a time
// (a paging `for {}` / `while`, a stepped range, a call named for chunking) and
// drains what each round fetched is one pass over the rows: the drain loop adds no
// scaling depth, and a call made once per round leaves calls_in_scaling_loop, since
// it is the batched call and not an N+1. A call inside the drain loop is unaffected,
// and so is a loop that walks a chain or queries per element of a range.
// v300: loops fixed by name add no scaling depth, as loops over a literal already did.
// TypeScript, Python and Rust recognise an ALL_CAPS constant as a collection or a
// bound (Java and Kotlin already did), views of one (`Object.entries(X)`, `X.items()`,
// `X.iter()`), and in TypeScript and Python a local bound once to a literal and never
// grown. TypeScript's C-style for is constant against a literal or constant bound,
// which it never was. Python and Java read an enum (`for s in State`,
// `State.values()`), and Java a named bound (`i < MAX_ATTEMPTS`).
// v299: the cross-call hierarchical facts, until now Go's alone, in TypeScript and
// Python: calls_on_loop_element (a call inside a scaling loop is handed the loop's
// element) and loops_over_param (a scaling loop walks what a parameter or the
// receiver holds). Both languages also say WHERE: calls_on_loop_element_arg is the
// argument position carrying the element, loops_over_param_index the parameter
// positions walked, -1 for the receiver, so the analyzer can require that the two
// meet. A callee looping over a different parameter multiplies.
// v298: calls_in_scaling_loop_depth, a slice parallel to calls_in_scaling_loop giving
// the deepest scaling nesting each of those calls sits in. scaling_loop_depth is the
// function's deepest nest anywhere; a call-in-loop finding needs the nesting around
// the call, and the two differ whenever a deeper nest elsewhere does not contain it.
// Go, TypeScript, Python, PHP, Kotlin, Java, Rust, C# and C/C++.
// v297: what a loop draws from is evaluated once, so it is walked outside the loop:
// a range operand and for-init in Go, the collection of a for..of / foreach / for-each
// / for-in in TypeScript, PHP, Python, Java, Kotlin and Rust (C# already did). A call
// there is no longer in calls_in_loop and an iterator there no longer nests. Java's
// Map.computeIfAbsent lambda, which runs at most once, is no longer a loop.
// v296: the hierarchical-loop rule, until now Go's alone, in TypeScript, PHP, Python,
// Kotlin, Rust, Java and C#. A loop over what belongs to the element an enclosing loop
// is on (`for job of jobs { for need of job.needs }`) visits each child once, so it
// raises loop_depth and leaves scaling_loop_depth alone; its calls stay N+1 candidates.
// The collection has to be reached through the element: a member, a method, a
// subscript or a lookup keyed by it, directly or through a local assigned from it. A
// call on another receiver that only takes the variable (`xs.slice(i + 1)`) is the
// all-pairs loop and keeps counting. Java and C# cover statement loops only.
// v295: recursive_self needs a call written in a form that can reach the enclosing
// function, not just an edge that names it. Rust: a bare `f()` inside a method is the
// free function (`drop(x)` in `Drop::drop`), and a parameter named like its method is
// a value. Kotlin: a call passing an argument by a name the function does not declare
// (`apply(plugin = …)` inside `apply(target)`) is another function. PHP: `parent::m()`
// and `$other->m()` are not `$this->m()`. C#: `base.M()` is the parent's. Python: a
// bare name inside a method is never that method. Edges are unchanged.
// v294: C/C++ extracts the definitions tree-sitter's error recovery displaced. A
// function it could not close swallows every later definition into its body; those
// are now extracted in the enclosing scope, and their calls and decision points no
// longer count for the function that swallowed them (one 125-line function had
// reported a cyclomatic complexity of 714). Definitions left under an ERROR node,
// which were dropped whole, are extracted too; loose declarations and expression
// fragments in the region are not. A local class's inline methods stay with their
// function, and a statement recovery misread as a definition named `if` stays a
// statement.
// v293: a Go struct's field edges name every declared type its field types mention,
// through slices, arrays, maps, channels, pointers, generic arguments and function
// signatures, so a struct used only as `[]T` or `map[K]T` is no longer edge-less.
// A predeclared type, a type parameter and an unnamed type emit nothing; they used
// to emit `pkg.string` and `pkg.`. A bare call whose name the package does not
// declare (a parameter, a closure bound to a local) is no longer recorded as a
// call to `pkg.<name>`, in the call edges or in the loop-call lists.
// v292: C/C++ resolves a type name declared in several directories (vendored copies
// of one header, two modules that each define a Config) per referencing fact: the
// only copy with the member, else the caller's own directory, else the one copy its
// includes reach. It used to take whichever declaration was indexed last, for
// receiver calls, Type::method() calls, base classes and constructors alike. A name
// no rule can tell apart is left unresolved. Once the directory is known, a type or
// member inside a namespace is reached by its simple name (a base class `Surface`
// lands on dir.geo::Surface instead of a dir.Surface nothing declares), and a
// receiver declared as a reference (`T &x`, `const T &x`) is typed like a pointer
// or a local, so calls through it are edges.
// v291: Rust keeps test-local declarations out of production facts, records calls
// evaluated by tracing::instrument, marks ABI/framework and ctor/divan/starlark
// registrations, and tags const-local functions as compile-time context. It also
// recognizes callback values across wildcard imports, shorthand fields and casts,
// excludes foreign declarations, and classifies attributes structurally.
// v290: a Go type alias (`type Store = facts.Store`) resolves to the type it names
// wherever a type is read: a parameter, field, result or literal declared under the
// alias reaches the methods of the aliased type instead of naming them under the
// alias, where nothing declares them. A defined type keeps its own name.
// v289: Go method calls resolve where the source declares the type of what they are
// called on: a parameter or named result, a variable assigned from a call into this
// module (one result or several), and a call on a call's result or on a type
// assertion. These were recorded as the literal "r.Method", or not at all when the
// callee passed over a call, so a method read as having no callers. A parameter the
// body declares again under another type resolves to neither.
// v288: Python function references in parameter defaults and module-level assignment
// values, plus C++ function references in file-scope static_assert declarations and
// non-type template defaults, emit edges. Functions reached only through those forms
// no longer appear dead.
// v287: Python requests/httpx/aiohttp calls are client routes (python-http-client):
// module calls through the file's imports and calls on a client instance it binds,
// with the URL reduced to a path, and the enclosing function as caller.
//
// v286: a TypeScript function held by an object literal in a top-level declaration
// is a symbol, "<dir>.<decl>.<key path>" (object_member), framework_registered when
// the literal was handed to a call. `x.member()` resolves when x is such a
// declaration or a name imported from the repository; package imports stay
// unresolved.
//
// v285: a Go route whose handler is a package function (`Home`, or `repo.Home`
// through the file's imports) carries handler_target, the function's fact name; the
// http-handler binder binds it to the function symbol of exactly that name.
//
// v284: Java and Dart client call sites name their caller. Java reads the walker's
// owning method (a Feign route names the interface method declaring it); Dart
// records each function's extent as it emits it, its signature and body being
// sibling nodes, and assigns callers from those spans.
//
// v283: an Angular HttpClient request names its caller, the service member making
// it. Those requests are emitted repo-wide after the per-file caller pass, so they
// are attributed where the collector walks the class.
//
// v282: a TypeScript call on this.<field>.<method>() names the method of the field's
// stated type: a constructor parameter property, an annotated field, or a `new` /
// inject() initializer. It was left unresolved, which hid every call a class makes
// through the services it is handed.
//
// v281: a TypeScript name imported from a package is called by "<package>.<name>",
// the specifier as written, where it used to fall through to "<dir>.<name>" and name
// a symbol of the importing module. A framework alias ($lib, ~, @/, #) or a baseUrl
// path that exactly one repository file ends in resolves to that file's directory. The import-aliases binder resolves such a
// target to the declaring symbol when a loaded repository declares the package.
//
// v280: Kotlin and Swift client call sites name their caller too, through the shared
// callsite pass the TypeScript extractor now uses. A Retrofit route's caller is the
// interface method it annotates; a URLSession request's is the method building it.
//
// v279: a TypeScript hand-written client call site names the symbol whose body makes
// it (caller): the innermost function containing the call that the file emitted a
// symbol for, paired to its node by line through wrapping declarations only. A
// callback with no symbol credits the enclosing function; module scope and
// object-literal properties get no caller.
//
// v278: a Python route handler defined inside a function (the router-factory
// pattern) is a symbol, named under its enclosing symbol and tagged route_handler.
// Its routes carry handler and handled_by, and its body's calls are credited to it
// instead of to the factory. Other nested defs stay part of their enclosing symbol.
//
// v277: server routes name their handler method with handled_by at extraction, for
// the decorator and annotation frameworks where the method is the one the route sits
// on: NestJS/Inversify (dir.Class.method), Spring (the handler prop, already the
// method's symbol name), Python route decorators and @api_view, add_api_route when
// the file declares the named function, and Symfony Route attributes when the file
// declares Class::method. Registration-style routes (Go, axum, Django urls.py,
// Laravel, Play) are unchanged: their handler is the call-site expression.
//
// v276: Scala reads capture-checking syntax. The grammar moves from
// tree-sitter-scala v0.24.1 to v0.26.2, vendored and regenerated at ABI 14 the
// way the Dart grammar is, because v0.25.0+ ship ABI 15. v0.24.1 had no
// capture sets: on `() ->{this} Unit`, `T^{C}` or `class Box[T, C^]` its error
// recovery re-synced past the set, so methods vanished, a class's members were
// hoisted to the enclosing object and whole objects' members to package scope,
// all under `parse_errors: 0`. Measured on a capture-checked Scala 3 codebase
// of 318 files: 33 parsed with errors before and none after, 94 symbols move
// to their correct owner and 19 that were dropped reappear, and the dependency
// facts are unchanged.
// v275: Python router mounts follow the application layout FastAPI documents.
// A relative from-import binds a submodule (`from .internal import admin`) to its
// module path, so `admin.router` resolves to its group and its include_router
// prefix applies; dots past the first climb packages (`from ..deps import f`
// had resolved one package too shallow, leaving the reference dangling). A
// computed include_router or APIRouter prefix (`settings.API_V1_STR`,
// `API + "/v1"`) resolves through the v274 constant table, including a class
// default read through a module-level instance (`settings = Settings()`). A
// module-level `router = build_router()` names its factory's router, and a
// router defined in a package __init__ resolves from `pkg.router`, including one
// imported relatively (`from . import explore`). A router built from an APIRouter
// subclass the repository declares (`UserAPIRouter(prefix=...)`) is a router. A
// route registered on "" is named "/" when no mount composes onto it.
// v274: Python reads the FastAPI/Starlette route forms beyond `@router.get("/x")`:
// @x.api_route (verbs from methods=, default GET), @x.websocket/@x.websocket_route
// (GET, protocol=websocket), add_api_route/add_route and their websocket forms
// (module level and in controller methods, `self.router` keyed to its class), and
// route-decorated defs under a module-level if/try. A path held in a constant, an
// f-string or a `+` concatenation resolves repo-wide against module- and class-level
// string constants, through imports; a route whose path does not resolve is dropped,
// never emitted half-known. The engine also keeps a build/, tmp/ or dist/ directory
// that holds an __init__.py: it is a Python package, not build output.
// v273: the hierarchical rule crosses call boundaries. Go records, per in-loop call,
// whether the callee is handed an element of the caller's loop (calls_on_loop_element)
// and, per function, whether its own loops walk something a caller passed it
// (loops_over_param). `for _, x := range xs { g(x) }` where g loops over what it
// received visits each element of each x once across the whole nest, so the callee is
// finishing the caller's walk rather than running one per element, and its depth no
// longer compounds. Both halves are required: passing the element proves nothing when
// the callee loops over package state, and looping over a parameter proves nothing
// when the caller passes something else.
//
// A value computed from the element counts as the element (`rel := norm(f); use(rel)`),
// or the rule would only ever fire on a bare loop variable, which is the minority of
// call sites. That taint also reaches the LOCAL hierarchical rule, which is why nested
// loops over derived collections stopped counting too.
//
// On this repository the high tier fell from 250 to 103. A second labeled sample, ten
// of the 170 findings that stopped being high, was read to check the direction: all
// ten were over-counts (internal/perf/testdata/high_tier_labels.jsonl, sample
// "removed"). The two paths that compute effective depth had to be changed together;
// they answer the same question, once memoised per name and once recomputed per fact.
//
// v272: Go's scaling_loop_depth gains three bounded-loop rules, so nesting that
// cannot grow with the input stops entering the Big-O exponent. A loop with a literal
// trip count (`for d := 1; d <= 10; d++`), a loop that advances an index its enclosing
// loop already advances (one scan of a buffer, not a scan per byte), and a range over
// a collection rebuilt from a composite literal on every iteration (at most a couple
// of entries, however large the graph) are each proved constant syntactically.
//
// The hierarchical discount that already existed had to be split from the new ones:
// reaching a collection through an outer loop's variable cancels a factor only when
// the outer loop contributed one, so under a constant outer it must not apply, or a
// plain walk reads as O(1). A hierarchical loop still passes the hierarchy on.
//
// Measured on this repository: a hand-labeled sample of 35 of its 250 high findings
// held 3 that scale and 32 that count a loop which cannot
// (internal/perf/testdata/high_tier_labels.jsonl). Every rule fails closed, so a loop
// it cannot prove bounded keeps counting.
//
// v271: Go records a function used as a VALUE. analyzeBody walked bodies for CallExpr
// only, so `"go.mod": readGoMod` in a dispatch table and `rc.lock(f, "yarn.lock",
// yarnLock)` as an argument left the callee with no incoming edge; package-level var
// and const initializers were not walked at all, so `var repoRoot = findRepoRoot()`
// was invisible too. Both read as dead code at HIGH confidence — the tier documented
// as the safest to delete. On enola itself, 23 of 27 first-party high-confidence
// findings were one of these two shapes, every one false. Package-level references
// hang on the package fact, because the table holding them is usually an unexported
// var with no symbol of its own. Resolution stays narrow (a bare identifier naming
// this package's own top-level function) and a redeclared name suppresses the edge,
// so a shadow costs a reference rather than inventing one.
// cacheVersion is mixed into every cache key. Bump it whenever the fact schema or
// an extractor's output format changes in a way that invalidates stored facts.
// v2: Swift URLSession extractor precision (file-URL exclusion, interpolation fix).
// v3: Python route facts use method/role/bare-path Name (was http_method, verb-in-name).
// v4: Java HTTP client detection (RestTemplate call sites + @FeignClient interfaces).
// v5: PHP HTTP client detection + Laravel/Symfony route DSLs (attributes, YAML/XML config).
// v6: Ruby bare-constant references emitted as RelCalls edges (dead-code precision).
// v7: Ruby skips builtin-constant edges (god-class noise) + serializer attribute/include_ folding.
// v8: C/C++ file-scope registration-macro args (module_init/EXPORT_SYMBOL/DEVICE_ATTR) emitted as module-fact call edges.
// v9: C/C++ function-pointer field assignments (obj->cb = fn) + macro-body call references (IDENT( inside #define) emitted as call edges.
// v10: C/C++ qualifier-prefixed registration macros (static DEFINE_*_PM_OPS(name, suspend, resume)) record their function-name args as call edges.
// v11: C/C++ in-body compound-literal designated initializers (cfg = (struct X){ .cb = fn }) record their function-pointer fields as call edges.
// v12: C/C++ macro-body scan also captures value-position function pointers (.field = fn / = &fn inside #define), e.g. ops tables defined via a macro.
// v13: C/C++ in-extractor macro expansion of file-scope invocations recovers token-pasted callbacks (CONFIGFS_ATTR/DEVICE_ATTR_RO -> name##_show).
// v14: C/C++ static single-arg DEVICE_ATTR/BUS_ATTR expansion, all-ident scan of expanded macros (DEFINE_SHOW_ATTRIBUTE), capitalized C callee resolution.
// v15: C/C++ salvage function-pointer refs from file-scope ERROR regions (macro-opened structs like MACHINE_START/DT_MACHINE_START ... MACHINE_END).
// v16: extend that salvage to file-scope assignment_expression/field_expression fragments (machine_desc blocks parse that way when surrounded by other code).
// v17: full-tree salvage of `.field = fn` macro-struct debris (machine_desc) regardless of where tree-sitter scatters it (skips function bodies).
// v18: Ruby records custom class-body macro names + resolves self/self.class receivers as call edges (dead-code precision). KindTestRef facts index outbound refs from spec/test files.
// v19: Ruby captures call edges outside method bodies — class/module-body qualified & argument-position calls attach to the class fact; top-level/file-scope calls (fixtures, after_initialize blocks) attach to a new KindFileRef fact folded by the orphan collector.
// v20: Ruby call capture outside method bodies generalized to a per-scope pass (whole class/module body + top-level program), so assignment RHS and all non-`call` statements — e.g. `x = GlobalSetting.foo`, `CONST = { Proc.new { Group.bar } }` — are covered, not just bare call statements.
// v21: Ruby records the static prefix of interpolated symbols (`:"report_#{type}"` -> "report_") as a KindFileRef prop, so the dead-code detector treats dynamically dispatched (public_send/send) same-prefix methods as used.
// v22: Ruby records `super` as a call to the same-named ancestor method, and literal-symbol dispatch args (`obj.try(:foo)`, `send(:bar)`, `respond_to?(:baz)`) as calls to the named method.
// v23: Ruby captures no-arg calls on a chained receiver (ActiveRecord scope/class-method chains `Model.scope.final`, `assoc.class_method`, `x.class.method`; cheap attribute reads skipped) and indexes .rake/Rakefile files.
// v24: Ruby walks method default-parameter values for calls (`def f(x = self.class.foo)`) and records single-level predicate/bang calls (`viewer.rich?`, `x.save!`) which — unlike plain attribute reads — are unambiguously method invocations.
// v25: Ruby folds `delegate :a, :b, ..., to: X` method names as calls, and records calls on a bare-method (non-local identifier) receiver when the method name is scope-like (`some_relation.pluck_job_id`).
// v26: Ruby records scope-like (underscored) method calls on ANY identifier receiver, including local relation variables (`items = ...; items.preload_relations`).
// v27: Ruby resolves underscored calls on @ivar/@@cvar/$gvar receivers (`@klass.bo_search_fields`) and indexes view templates (ERB/Slim/HAML) for embedded Ruby calls (helpers/class methods), emitting KindFileRef references.
// v28: Ruby records method calls on a `klass`/`clazz`/`klazz` (or @klass) receiver as class-method dispatch (`klass.inline`), regardless of the method name.
// v29: Ruby extends the interpolated-prefix dispatch heuristic to strings (`"present_#{idx}"`), not just symbols, so send()-by-computed-string-name marks same-prefix methods used.
// v30: interpolated-string prefixes are now gated on dispatcher-proximity (committed only when the enclosing scope also calls send/public_send/…), so cache/Redis-key strings (`"fetch_#{id}"`) no longer hide genuine orphans; interpolated symbols remain unconditional.
// v31: Ruby block parameters (`each do |user| … end`) are now treated as locals, so a bare block var whose name matches an association no longer records a spurious in-loop call (N+1 false positive); and find_in_batches/in_batches are no longer counted as element loops (their block yields a batch, so the inner .each/.map is the real per-element loop) — fixing O(n²) mislabels of single-pass batch scans.
// v32: Ruby no longer flags `super` (climbs the inheritance chain, terminates) or a same-named call on an explicit non-self receiver (SimpleDelegator/decorator, `@delegate.render`/`new.call`) as self-recursion — both set recursive_self spuriously, the dominant recursion false positive.
// v33: Ruby recursion is now gated to same-object self dispatch — `self.class.foo` (instance method calling its sibling class method) and `obj.try(:foo)` (dispatch to a different object) no longer set recursive_self; receiverless calls, `self.foo`, and `Const.foo` matching the method's own full name still do.
// v34: Ruby constant-bounded iterators (`6.times`, `[…].each`, `%w[…]`, ALL-CAPS `CONST.each`) no longer add scaling loop_depth — they run a fixed number of times, so they no longer inflate a genuine O(n) into a false O(n²)/O(n³).
// v35: constant-bounded-loop detection now unwraps trailing size-preserving chain methods (`[a,b].compact.all?`, `%w[…].map.each`), so a bounded literal/constant behind `.compact`/`.uniq`/`.map`/… is still recognized as bounded.
// v36: Ruby module symbols now carry an `abstract` bool prop — true for mixins (modules that define instance methods) and ActiveSupport::Concerns, false for namespace/utility modules — so package-metrics abstractness (A) no longer counts Rails namespaces as abstractions. Bare-constant coupling resolution is also namespace-aware now.
// v37: Swift resolves modules at the SPM/XcodeGen *target* level instead of by leaf directory — it parses project.yml (and its include: files) so each product target's files form one module (Sources/<Name>), and routes SPM package sources into their target module; symbol names, module facts, and inter-target dependency edges all change accordingly.
// v38: Swift XcodeGen targets sharing one primary source root (e.g. the app plus its SwiftUI-preview and unit-test host targets) now collapse to a single module — the first target by sorted name owns the identity, shadow targets emit no duplicate module fact.
// v39: Swift emits SymbolMethod (not SymbolFunc) for functions declared inside a type, and records member-call edges for any receiver — self?.method() cross-extension/closure dispatch, and lowercase/property-chain receivers (coordinator?.foo(), delegate?.bar()) — resolved against a project-wide method index in a serial post-pass (unique→qualified, ambiguous→bare short name, unmatched→dropped). Also credits the method in Type.foo() and suppresses the phantom `defer` call edge. Fixes coordinator-pattern dead-code false positives.
// v40: Swift captures top-level/file-scope calls (bare `foo()` and `let x = foo()` in #!/usr/bin/swift scripts) as a KindFileRef fact so file-scope-invoked functions aren't flagged dead, and emits call edges for custom-operator usage (infix/prefix `custom_operator`, e.g. `a <- b`) resolved against operator overloads now added to the method index. (Standard-token operators like +/+=/^ are intentionally not tracked to avoid fan-in flooding.)
// v41: Swift custom-operator usage now excludes stdlib operators that the scanner emits as `custom_operator` tokens (multi-char `<=`, `>=`, `??`, `..<`, …) — only genuinely user-defined operators (`<-`) get usage edges, so comparison overloads (Time.<=/>=) no longer collect spurious fan-in / false recursion.
// v42: Swift resolves member calls to top-level functions (funcIndex fallback in resolveMethodCalls) so methods of a type whose body tree-sitter fails to parse — flattened to top-level functions, e.g. ImageUploadModel with a tuple-metatype `(T,U).self` — are no longer seen as dead; and property initializer/computed-getter calls now attach to the property as owner (essential inside `extension` blocks, which push no type owner), so a helper called only from an extension property is no longer flagged dead.
// v43: the v42 property-owner change is now scoped to the ownerless (extension) case only — class/struct property init edges stay attributed to the enclosing type as before, avoiding a broad re-attribution of the coupling graph while still fixing extension-property call capture.
// v44: Swift constant-bounded loops (`for i in 0..<10`, literal-bound `stride(...)`, and iterator closures over an array/dictionary literal or ALL-CAPS constant like `STOP_CHARS.forEach`) no longer add scaling loop_depth — they run a fixed number of times, so they stop inflating a genuine O(n) into a false O(n²)/O(n³) (Swift parity with Ruby v34/v35). Also: computed-property getters and willSet/didSet observers now emit complexity metrics (cyclomatic/loop_depth/loop_count/calls_in_loop/recursive_self), so a loop or per-iteration I/O inside `var x: [T] { … }` or `didSet { for … }` is visible to analyze_performance.
// v45: Swift subscript access (`dict[key]`, `parameters["x"] = 1`) is no longer mistaken for a function call — the tree-sitter grammar models it as a call_expression whose `[...]` is a call_suffix, so a subscript on a local/property whose name collides with a method (`parameters["x"]` inside `func parameters()`) was recorded as a self-call, producing a phantom RelCalls edge and a false `recursive_self` flag. Subscript call-expressions are now detected by their `[` call-suffix delimiter and skipped (their receiver/key are still walked for real calls), removing false recursion findings and phantom call-graph edges.
// v46: Swift `recursive_self` is now argument-label aware — a call that shares the enclosing function's bare name is flagged as recursion only when its argument labels match the function's parameter labels. This stops a call to a DIFFERENT overload/override/stdlib method of the same name being read as self-recursion: an `override func setSelected(_:animated:)` calling `super.setSelected(_:animated:)`, a `decode(key:)` extension calling stdlib `decode(_:forKey:)`, or `loadMore(completion:)` delegating to a sibling `loadMore(service:)`. Call edges are unchanged (dead-code/coupling unaffected); only the recursion signal is refined.
// v47: Swift methods now carry an `io_direct` prop when their body invokes a network/file I/O primitive (URLSession/dataTask/.data(for:), Alamofire request/download/upload, Data(contentsOf:)/String(contentsOf:)), and a transitive `performs_io` prop computed by a serial closure that propagates io_direct up the call graph — crossing ambiguous kept-bare member-call edges by expanding them through the methodIndex candidate sets (bounded), without adding edges to the shared graph. Lets the enterprise analyzer flag a genuine per-iteration network N+1 (a loop calling a method that transitively hits the network) that was previously invisible because the I/O sat behind wrapper layers and ambiguous edges.
// v48: Swift resolves inherited-method calls — a subclass (or protocol conformer) calling a base-class / protocol-extension method used to leave a dangling edge (`dir.runRequest`) because the callee isn't in the enclosing type's own method set. A serial post-pass now rewrites such dangling call targets to the declaring ancestor's method fact (`dir.DataModel.runRequest`) by walking the caller type's supertype chain (nearest-first), so class/protocol hierarchies are traversable for impact_analysis, dead-code, coupling, and the performs_io closure. Only dangling targets whose short name an ancestor declares are rewritten; already-resolved edges are untouched.
// v49: Swift models XcodeGen test-bundle targets (bundle.unit-test/bundle.ui-testing) as one module each, so a test bundle's files (e.g. Tests/Core/**) collapse into a single module instead of exploding into per-leaf-directory modules; and every module fact now carries a normalized `module_role` prop (production/test/tooling/unknown) — derived from the XcodeGen target type, the SPM target vs testTarget call, or a path heuristic for leaf-directory fallback — so package-metrics and other analyses can measure the production population without re-parsing manifests.
// v50: the `module_role` prop is now emitted by the Ruby extractor too (packwerk packages → production; leaf-directory modules → path heuristic), and the path heuristic was hoisted to facts.ModuleRoleForPath and broadened to common cross-language conventions (spec/test/tests + scripts/bin/fastlane/ci_scripts), so Ruby build-tooling modules (fastlane/, Scripts/) are classified as tooling rather than defaulting to the production population.
// v51: Swift no longer emits type-reference-derived module→module dependency edges for files that belong to a resolved SPM/XcodeGen target — those files' cross-module deps are captured completely by their `import X` statements plus the declared target graph, whereas the type-reference pass resolved bare short names through a collision-prone global index (Swift namespaces nested types, so names like Event/State/Coordinator recur across targets) and fabricated impossible back-edges (a Foundation-level target "importing" a feature target) that produced a false module cycle. For loose Swift projects (leaf-directory fallback, no target graph) the pass still runs but now skips any type name defined in more than one module. Fixes the false Swift dependency cycle.
// v52: Kotlin emits SymbolMethod (not SymbolFunc) for functions declared inside a class/object (parity with Go/Java), keeping member functions out of the high-confidence orphan bucket; records a short-name RelCalls edge for every navigation expression (receiver method call `repo.getUser()` and property/field access `slot.uniqueId`), which the short-name-matching dead-code detector needs to see live members as used; and tags `override` methods and Dagger/Hilt `@Provides`/`@Binds` methods with `override`/`di_provider` props so framework/DI entry points are excluded from orphan reporting. Fixes the mass Kotlin/Android dead-code false positives (thousands of live Retrofit/lifecycle/interface members reported as high-confidence orphans).
// v53: Kotlin base-package detection now matches Groovy build scripts (`namespace 'x'`, single quotes) in addition to Kotlin-DSL (`namespace = "x"`). A double-quote-only regex left the base package empty for `.gradle` (Groovy) projects, so every in-repo import resolved as external and bare calls to imported top-level/extension functions (`formatPrettyDate(...)`, `setMargin(...)`) emitted no call edge — reporting live utilities as high-confidence orphans.
// v54: Kotlin now walks calls that live OUTSIDE a function body — function default-parameter values (`fun f(x = helper())`) and supertype constructor-delegation arguments (`class NpeId(id) : Enrichment(npeEntity(id))`, and the object equivalent). These were previously skipped, so a helper/factory referenced only from a default value or a base-class initializer was mis-reported as a high-confidence orphan (e.g. Snowplow entity builders, Compose default-arg providers).
// v55: Kotlin captures callable references (`::foo`, `Type::foo`, e.g. `onClick = ::doNothing`, `.map(::helper)`) as short-name RelCalls edges. A function referenced only as a method reference (never called directly) was previously mis-reported as a high-confidence orphan.
// v56: Kotlin/Java perf-fact precision — (1) recursion (`recursive_self`) is now argument-count aware: a call sharing the enclosing function's name is only flagged recursion when its arg count matches the parameter count, so a call to a same-named overload (`updateItem(x)` → `updateItem(i, x)`, `onChangeStarted(2)` override → `onChangeStarted(3)`) is no longer read as self-recursion — the dominant Kotlin/Android recursion false positive (Conductor `onChange*` lifecycle). (2) Kotlin RxJava/coroutine-Flow chains no longer inflate loop_depth: in a reactive function (reactive return type Single/Observable/Maybe/Flowable/Completable/Flow, or body reactive operators subscribeOn/observeOn/applySchedulers/andThen/.subscribe/flowOn/.collect/…), the ambiguous operators (map/flatMap/filter/fold/reduce/onEach) are stream transforms, not per-element collection loops, so a `Single.flatMap { … .map { } }` is no longer a false O(n²)/O(n³). Fixes the analyze_performance false positives on this RxJava-heavy codebase.
// v57: Kotlin/Java recursion also clears the arity-matched case where an `override` delegates to a same-name, same-arity overload declared in a parent (invisible here): a body that calls `super.<self>()` marks the sibling `<self>(…)` call as delegation, not recursion (fixes the residual Conductor `onChangeEnded` false positives). And Kotlin methods now carry `io_direct`/`performs_io` when annotated as a Retrofit endpoint (@GET/@POST/@PUT/@DELETE/@PATCH/@HEAD/@OPTIONS/@HTTP) or a Room DAO op (@Query/@Insert/@Update/@Upsert/@Delete/@RawQuery) — a precise per-method I/O identity that lets analyze_performance flag a per-iteration call to a real network/DB method as a genuine N+1 (ranked high) without relying on the cross-language keyword guess.
// v58: Kotlin/Java multi-module import resolution — imports are now resolved via a
// cross-language declared-package→directory index (built from every non-test .kt AND
// .java file) instead of assuming a single global source root. In a multi-module
// Gradle project where several modules root packages at the same prefix (app/, api/,
// business/ all under de.foo.*), the old Kotlin resolver mapped every internal import
// under the single most common source root (the app module), collapsing all
// cross-module afferent coupling onto the app package (bogus Ca god-package) and
// starving library modules of Ca (falsely "useless" in package-metrics). Now an
// import resolves to the module that actually declares the package. The Java extractor
// seeds its FQN resolver with the same cross-language index so Java→Kotlin imports no
// longer drop. Kotlin & Java module facts now carry `module_role` (test for
// src/test & src/androidTest, else production) so package-metrics excludes test source
// sets; and Kotlin `sealed` classes are marked `abstract` so abstractness (A) counts
// them (they are non-instantiable), fixing inflated Distance / false "rigid" findings.
// v59: the package index now prefers a main source set (…/src/main/…) over a Gradle
// build-variant source set (src/debug, src/release, src/staging) when both declare the
// same package. An Android app's src/main and src/debug both declare the root
// application package; the v58 lexicographic tie-break wrongly mapped it to src/debug
// ('d' < 'm'), misrouting the whole app's afferent coupling onto the debug variant
// (a bogus Ca god-package). Imports of the root package now resolve to the main module.
// v60: package-metrics precision — (1) module_role now sub-token-matches compound test
// module names (split each path segment on -/_ and match an exact `test`/`tests` token),
// so Gradle test-automation modules that compile as src/main (release-tests, ui-test-utils,
// test-lab) are classified test rather than leaking into the production population, without
// misfiring on latest/contest/abtest. (2) Dagger/Hilt DI infrastructure is now tagged:
// @Component/@Subcomponent interfaces get `di_component`, @Module classes get `di_module`
// (Java & Kotlin); a Dagger @Component interface is no longer mislabeled a Spring component
// (disambiguated by interface-vs-class). Lets package-metrics exclude DI wiring from
// abstractness/type counts (a Dagger component package was falsely "useless").
// v61: TS/JS extractor now emits file-scope reference facts (KindFileRef) for JSX
// component rendering (<Foo/>), imported-identifier values (route configs like
// `{ component: Foo }`), namespace member access (`ns.foo`), require()-bound names,
// and `export … from` re-exports — plus require()/dynamic-import() dependency edges.
// Fixes massive dead-code false positives on React/CommonJS codebases, where a
// component used only via JSX or a route table previously had no incoming edge.
// v62: the TS/JS file-scope reference pass now also records same-module use
// positions — a bare call callee and identifier call arguments — so a function used
// only at module scope (`startSession()` at file top level) or passed as a value to
// an HOC (`connect(mapStateToProps)`) is no longer falsely reported dead.
// v63: a default import now also references the target module's default-export symbol
// (resolved via the known-files set + fileSymbolName), so an anonymous folder-index
// default like `export default connect(...)(X)` — named "<Folder>Index" — is no longer
// falsely reported dead when imported by the component's own name.
// v64: a `this.<member>` reference inside a class method now records a use of that
// member, so a React class-component event handler bound as a prop value
// (onClick={this.handleClick}) — never called by name — is no longer falsely dead.
// v65: the TypeScript extractor now skips minified/bundled files (any line longer
// than ~2000 chars), so checked-in vendor bundles emit no facts — invalidates
// caches that still hold the obfuscated symbols.
// v66: the TypeScript extractor now emits io_direct (body calls a network/file
// primitive or a network-module import binding) and a transitively-propagated
// performs_io prop, so cached TS facts must be re-extracted to carry them.
// v67: tightened TS io_direct — only DEFAULT/NAMESPACE network-module imports are
// I/O bindings (not named imports), and types/utils submodules are excluded, so pure
// helpers (e.g. `resolved` from network/types) no longer mislabel callers.
// v68: the TypeScript extractor now sets abstract:true on `abstract class`
// declarations (was previously indistinguishable from a concrete class), so
// package-metrics abstractness for TS must re-extract to pick up the flag.
// v69: HTTP-client detection expanded — TS options-object/openapi-fetch clients,
// Swift endpoint-enum (APIEndpoint/TargetType) clients, Rails draw(:pkg) routes now
// carry their /api/vN scope prefix, and Swift URLSession skips test/fixture sources.
// v70: Swift endpoint extractor resolves the version prefix — repo-wide default
// (protocol-extension urlPrefixComponent), single-value/switch-default overrides,
// and version-constant interpolation — so prefix-less endpoints match backend routes.
// v71: Swift endpoint extractor resolves stored-method endpoint structs (path/prefix
// computed, `method` a stored property) by reading the HTTP verb from each
// instantiation site's `method:` argument, emitting one client route per (path, verb).
// v72: Swift extractor also resolves request-wrapper endpoints (path supplied at the
// call site's `urlPathComponent:` arg, verb from `method:`/`httpMethod:` or a type
// default); Ruby extractor fixes nested Rails resource paths — a singular `resource`
// gets no `:id`, and children of a plural `resources` nest under `:<singular>_id`.
// v73: new gRPC extractor emits a server-role KindRoute per proto RPC (Name
// "/pkg.Service/Method", method POST) plus service/rpc/message symbols; the TS
// extractor detects gRPC-web client call sites as client-role routes
// (source "ts-grpc-client"), so gRPC flows through the cross-repo linker and
// unused-routes like HTTP.
// v74: Go extractor detects gRPC client call sites (NewXxxClient(...) +
// client.Method(...)) and emits client-role routes (source "go-grpc-client"),
// resolving the wire path from the generated concrete client's Invoke/NewStream
// literal. Documentation-only bump — goextractor is not a FileOwner, so its
// facts are never cached; recorded for changelog continuity.
// v75: broadened gRPC client detection — Go now resolves struct-field-injected
// clients (via the field-type map) and connect-go (procedure-const paths); the
// TypeScript extractor detects connect-es createClient/createPromiseClient(...)
// call sites. Bump required because the TS extractor is a FileOwner (cached).
// v76: classic grpc-web clients recognized (TS extractor derives service+methods
// from MethodDescriptor/rpcCall path literals); Go extractor resolves gRPC
// clients held in package-level vars. Bump required for the TS (FileOwner) change.
// v77: Ruby extractor detects Gemfile-less repos via a loose .rb/shebang scan and
// indexes extensionless Ruby executables. Bump so snapshots that cached an empty
// (undetected) Ruby result re-extract instead of serving stale zero facts.
// v78: Python extractor now emits call edges for ABSOLUTE intra-project imports
// (previously only relative imports resolved, so functions reached via
// `from pkg.mod import fn` had no incoming edge and read as dead code). A post-pass
// (resolveCallTargets) rewrites the dotted targets to canonical slash symbol names
// and drops stdlib/third-party edges; the extractor also emits KindFileRef edges for
// module-level (top-level) calls and records decorator applications as uses. Bump so
// cached Python snapshots re-extract with the new edges.
// v79: Python extractor tracks more reference mechanisms — function-local (lazy)
// imports are registered so calls through them resolve; functions/classes passed by
// name as call arguments (Depends(fn), add_command(cmd)) emit reference edges;
// parameter-default and decorator-call-argument expressions are walked (FastAPI
// Depends(...) in signatures and route-decorator dependencies); and click/Typer
// @command/@group functions are tagged cli_command. Reduces Python dead-code false
// positives; bump so cached snapshots re-extract.
// v80: Python extractor tracks three more reference mechanisms — FastAPI route
// decorators declared with the path= keyword (and empty paths) now emit route facts
// (so their handlers are rescued); pyproject.toml entry-points / console-scripts emit
// reference edges to the registered module:function; and dotted-path string literals
// (>=3 identifier segments) that name an internal symbol (lazy_load_command targets,
// provider "class-name" metadata) emit reference edges. Reduces Python dead-code
// false positives; bump so cached snapshots re-extract.
// v81: Python extractor closes three more reference gaps — class-body statements are
// walked for calls/value-refs (attrs/pydantic/SQLAlchemy field wiring like
// factory=_helper(...) and default=Factory(fn)); same-module functions/classes passed
// by name as a value are credited (via a per-module top-level-def index, excluding
// shadowing params); and FastAPI route handlers declared with a non-literal/computed
// path are tagged web_component=route_handler (framework entry points). Reduces Python
// dead-code false positives; bump so cached snapshots re-extract.
// v82: Python extractor closes the last registration gaps — functions decorated with a
// framework-registration decorator (@compiles, @x.register singledispatch, @sig.connect,
// @event.listens_for, Flask hooks) are marked used via a self file-ref edge; value
// references now also resolve attribute args (register_error_handler(404, m.handler))
// and dict/list/set/tuple values (dispatch tables like {"ds": ds_filter}). Reduces
// Python dead-code false positives; bump so cached snapshots re-extract.
// v83: complexity signals gain a new prop scaling_loop_depth (loop nesting counting only
// input-scaling loops — literal/constant/range(<const>) iterables and infinite
// while(true)/for{} event loops are discounted), emitted by the Python, TypeScript, and Go
// extractors; the Python extractor also now emits io_direct/performs_io (transitive
// DB/network/file I/O). Consumed by the enterprise performance analyzer to deflate the
// O(n^k) tail and tighten call-in-loop precision; bump so cached snapshots re-extract.
// v84: complexity signals gain calls_in_scaling_loop — the subset of calls_in_loop made
// inside an input-scaling (unbounded) loop — emitted by the Python, TypeScript, and Go
// extractors. Lets the performance analyzer treat a call in a bounded loop (literal /
// range(<const>) / while(true)) as a fixed count, not an N+1; bump so cached snapshots
// re-extract with the new signal.
// v85: Python extractor emits two new structural props so package-metrics stops
// mislabeling idiomatic-Python packages. (1) `enum` on Enum/IntEnum/StrEnum/Flag/IntFlag
// subclasses (excluded from N like Kotlin enums) and `data_class` on DTO/schema/record
// classes — @dataclass/@attrs-decorated, Pydantic BaseModel, NamedTuple, TypedDict —
// so DTO/model packages (e.g. OpenAPI-generated Pydantic "datamodels") are no longer
// flagged "rigid — extract interfaces". data_class covers Pydantic BaseModel, NamedTuple,
// and TypedDict subclasses plus @dataclass/@attrs-decorated classes. (2) `abstract` now
// also covers the duck-typed abstract pattern (a method whose whole body is
// `raise NotImplementedError`), so abstractness (A) is meaningful for Python base classes
// that don't use ABC. Bump so cached Python snapshots re-extract with the new props.
// v86: Python data_class detection broadened to Pydantic RootModel/GenericModel/BaseSettings
// and any "*BaseModel" subclass — covers project-local Pydantic bases (StrictBaseModel,
// <App>BaseModel) used by hand-written schema packages, which v85 missed because BaseModel
// wasn't a direct base (so those datamodels packages were still flagged "rigid"). Bump so
// snapshots cached under v85 re-extract with the widened detection.
// v87: Python resolveCall no longer fabricates same-module RelCalls edges for callable
// parameters, locals, and loop variables — it now resolves a bare callee only when the name
// is a known module-level def and not shadowed by a parameter (mirrors valueRefTarget). Drops
// spurious call edges; bump so cached Python snapshots re-extract with the tightened resolver.
// v88: Python extractor now emits gRPC client-role routes (source=python-grpc-client) for
// stub.Method(...) call sites, detected from source. New facts, so cached Python snapshots must
// re-extract to pick them up.
// v89: Swift HTTP-client extractor widens method inference (symmetric scan window + enum/
// .rawValue/Alamofire .method forms) and tags calls to hardcoded absolute hosts with
// external=true + host. Changes route methods and props, so cached Swift snapshots must
// re-extract.
// v90: Kotlin Retrofit extractor tags absolute-URL annotations external=true + host; Ruby
// route extractor adds `match ... via:` verbs and reads `scope`/`namespace path:` keyword
// prefixes. New/changed route facts, so cached Kotlin and Ruby snapshots must re-extract.
// v91: Ruby route extractor emits both PATCH and PUT for the resources/resource update
// action (Rails routes both verbs to update), so a client calling PUT resolves. New route
// facts, so cached Ruby snapshots must re-extract.
// v92: Ruby route extractor handles symbol path args (`get :cities_by_zip`), a bare-symbol
// `scope :users` path prefix, and the `resource(s) ..., path:` segment override. New/
// corrected route paths, so cached Ruby snapshots must re-extract.
// v93: Swift endpoint extractor's switchReturns now collects case labels that wrap across
// multiple lines, so a `case .a,\n .b: return .post` maps every label (not just the first)
// — correcting HTTP methods that previously defaulted to GET. Cached Swift snapshots must
// re-extract.
// v94: Swift endpoint extractor reads a single-value method property (`var method:
// HTTPMethod { return .post }`, no switch) and applies its lone verb to every case, instead
// of defaulting to GET. Cached Swift snapshots must re-extract.
// v95: Ruby extractor tags synthetic coupling edges with a coupling_kind prop (so the cycles
// explainer can exclude ActiveRecord associations) and adds common Rails framework constants
// (I18n, Rails, Logger, ...) to the builtin-const ignore list. Cached Ruby snapshots must
// re-extract to pick up the new edge props and suppressed references.
// v96: Python value-ref resolution now records assignment-RHS and return-statement bare-name
// references (cb = handler; return cb / return handler) as RelCalls edges, not just call
// args/decorator args/collection literals; and its shadow guard (previously param-only, shared
// with resolveCall's v87 fix) now covers any name bound in the enclosing function's own scope —
// assigned/iterated/aliased locals, not just parameters — so a loop var or local reusing a
// same-named top-level def's name no longer fabricates a same-module edge. Cached Python
// snapshots must re-extract.
// v97: the Ruby ignore/test globs are directory-scoped ("**/spec/**/*_spec.rb" rather than
// "**/*_spec.rb"), so a production file whose basename merely ends in the token _test/_spec
// (a job named cache_warmup_ab_test.rb) is indexed as source instead of being ignored and
// misrouted to reference-only test-ref extraction. The glob matcher gained the
// "<prefix>/**/<fileglob>" form to express it. Cached Ruby snapshots must re-extract: the
// file set reaching the extractor changes.
// v98: the Kotlin extractor learned bounded-loop discounting and now emits
// scaling_loop_depth (and calls_in_scaling_loop) alongside loop_depth, joining the
// Go/Python/TypeScript convention. A constant-count loop — a literal integer range
// (0..2, 0 until 3, 2 downTo 0, 0..10 step 2), a collection-literal receiver
// (listOf(a, b).forEach), an ALL_CAPS data constant, or a size-preserving chain over
// either — no longer inflates the Big-O exponent, and neither does an infinite
// while (true) / do-while (true). Previously perf.scalingDepth() silently substituted the
// raw loop_depth for Kotlin, so `for (ring in 1..6) { for (i in 0 until sides) }` reported
// O(n2) at full confidence. Cached Kotlin snapshots must re-extract.
// v99: calls_in_scaling_loop now means "calls inside a loop that repeats a NON-CONSTANT
// number of times", not "calls inside an input-scaling loop", and is emitted by the Go,
// Python, TypeScript and Kotlin extractors whenever calls_in_loop is — even when empty.
// Two bugs, one cause: `for {}` / `while (true)` were classed bounded, which is right for
// the Big-O exponent (they add no factor of n) but wrong for N+1 detection (a parent-chain
// walk runs one query per level), and an omitted empty subset was read by
// perf.scalingLoopCalls() as "extractor never computed it", falling back to the unfiltered
// calls_in_loop. The second bug masked the first: fixing only the emptiness would have
// deleted true-positive N+1 findings on infinite loops. Cached Go/Python/TypeScript/Kotlin
// snapshots must re-extract.
// v100: the Go extractor implements plugin.TestRefExtractor and config.Default().TestGlobs
// gained "**/*_test.go", so a production function whose only caller is its own _test.go is
// no longer reported as high-confidence dead code. Both gates were needed: the glob alone
// is a no-op (runTestRefExtractors skips non-implementers), and the interface alone never
// sees the files (walkRepo collects an ignored file only when it matches a test glob). Go
// was the sharpest case of GAP-XL-02 — _test.go is ignored under BOTH shipped configs and a
// plain function's orphan tier is `high`. Test refs are resolved with the production
// resolvers (flattenSelector/collectLocalTypes/resolveChain), so a reference from a test is
// spelled exactly as one from production and inherits goBuiltins filtering: a package-level
// `min` shadowing the Go 1.21 builtin is still not credited, from either side. The file set
// reaching the extractors changes, so cached snapshots must re-extract.
// v101: the Go HTTP-client extractor recovers the host that `baseURL + "/path"`
// concatenation discards. It resolves the base identifier through a package-scoped
// string-literal index (const/var/assignment/composite-field bindings) and, when
// every binding is an absolute http(s) URL, tags the route external=true (plus a
// host prop when the bindings agree on one host). Before this, a service calling
// only third-party APIs via base-URL concats accumulated phantom "unresolved
// internal edges" and was misclassified
// coverage_gap. A config-injected base (options.BaseURL, no literal binding) stays
// an internal client route. Route facts gain external/host props, so cached Go
// snapshots must re-extract. (The paired linker change — matching a client route
// before bucketing it external, so a hardcoded internal host still resolves — runs
// post-extraction and needs no cache bump; it is covered by TestGolden here.)
// v102: the Swift extractor folds a typealias's aliased type into the alias fact
// as a RelInstantiates edge. `typealias FooViewModel = FooEditorState` used to
// leave FooEditorState with no incoming edge, so a type reached only through its
// alias name was mis-reported as unreferenced dead code (GAP-SW-09). handleTypeAlias
// now emits the edge (guarded like handleInit — system types and function/tuple/
// optional RHS shapes, which have no simple type name, emit nothing). Swift symbol
// facts gain a relation, so cached Swift snapshots must re-extract.
// v103: the TypeScript extractor implements plugin.TestRefExtractor, and
// config.Default().TestGlobs gains the four *.test.ts(x)/*.spec.ts(x) globs, so a
// production symbol whose only caller is its co-located test keeps an incoming
// edge and is no longer reported dead (GAP-XL-02 TS half — the last language
// affected under config.Default(), after Go at v100). ExtractTestRefs reuses the
// file-ref walk's production resolvers so targets are fully qualified (no bare-name
// over-crediting via orphans' lastSeg fold). TS test files now emit test_ref facts,
// so cached TS snapshots must re-extract; the bump is required because the TS
// extractor is a FileOwner (cached).
// v104: the Java extractor learned bounded-loop discounting and now emits
// scaling_loop_depth (and calls_in_scaling_loop) alongside loop_depth, joining the
// Go/Python/TypeScript/Kotlin convention (GAP-JV-01, the Java third of GAP-XL-01). A
// constant-count loop — a literal-bounded for (for (int i = 0; i < 3; i++)), a for-each
// over a collection literal (List.of(...)) or an ALL_CAPS constant, or a stream iterator
// over such a receiver — no longer inflates the Big-O exponent; an infinite for (;;) /
// while (true) is likewise discounted from the exponent but keeps its per-iteration calls
// as N+1 candidates (three-valued classification: constant / infinite / scaling — see
// v99). Previously perf.scalingDepth() silently substituted the raw loop_depth for Java,
// so a fixed-count for reported O(n2)/O(n3) at full confidence. Cached Java snapshots must
// re-extract. C/C++ and PHP remain undiscounted (GAP-XL-01 stays open for them).
// v105: the C/C++ extractor learned bounded-loop discounting and now emits
// scaling_loop_depth (and calls_in_scaling_loop) alongside loop_depth, joining the
// convention (GAP-CP-01). A constant-count loop — a literal-bounded for
// (for (int i = 0; i < 3; i++)) or a range-for over a braced init-list ({1, 2, 3}) —
// no longer inflates the Big-O exponent; an infinite for (;;) / while (true) / while (1)
// is discounted from the exponent but keeps its per-iteration calls as N+1 candidates
// (three-valued classification, cache.go v99). STL algorithms (std::for_each over
// [begin, end)) scale with the container and count toward scaling_loop_depth. C/C++ was
// the worst-affected language — fixed-size array iteration is idiomatic. Cached C/C++
// snapshots must re-extract.
// v106: the PHP extractor learned bounded-loop discounting and now emits
// scaling_loop_depth (and calls_in_scaling_loop) alongside loop_depth, joining the
// convention (GAP-PH-01, the last of GAP-XL-01). A constant-count loop — a
// literal-bounded for ($i = 0; $i < 3; $i++) or a foreach over an array literal
// ([1, 2, 3]) / ALL_CAPS constant — no longer inflates the Big-O exponent; an infinite
// while (true) / for (;;) is discounted from the exponent but keeps its per-iteration
// calls as N+1 candidates. Cached PHP snapshots must re-extract. With this, all seven
// AST extractors that discount bounded loops (Go, Python, TS, Kotlin, Java, C/C++, PHP)
// plus Ruby/Swift (inline) are complete — GAP-XL-01 is fully closed.
// v107: the Swift extractor now emits the `override` prop on a method declared with the
// `override` modifier, mirroring the Kotlin extractor (kotlin_ast.go). An override is
// dispatched polymorphically through its supertype — UIKit/SwiftUI lifecycle callbacks
// (viewDidLoad, viewWillAppear, …) are invoked by the framework, never by the override's
// own literal name — so the enterprise dead-code detector (orphans.go, which already
// consumes the prop and documented it as Kotlin/Swift) now excludes them as framework
// entry points instead of flagging them as orphans. Cached Swift snapshots must
// re-extract (GAP-SW-01).
// v108: the Swift extractor now emits `conditional: true` on every symbol declared
// inside a #if/#elseif/#else conditional-compilation branch. Tree-sitter walks both
// branches (the compile-time condition is not evaluated), so a type declared once per
// branch yields two same-name symbol facts; tagging them lets the counting consumers
// (exported-surface, complexity-outliers, package-metrics, via facts.CanonicalSymbols)
// collapse the duplicate while both declarations stay individually queryable. Cached
// Swift snapshots must re-extract (GAP-SW-10).
// v109: the Python extractor now detects Flask routes. Classic @app.route / @bp.route
// (verbs read from methods=[...], default GET) and Flask-AppBuilder @expose — which has
// no receiver dot and was invisible to the FastAPI verb regex — now emit KindRoute facts
// tagged framework="flask". The @app.get verb shorthand is labeled from project detection
// (detectFlask/detectFastAPI) instead of a hardcoded "fastapi", so a Flask 2.0 app is no
// longer mislabeled. Cached Python snapshots must re-extract (GAP-PY-01).
// v110: the Java extractor now emits `io_direct`/`performs_io` on methods that are
// genuine DB/network round-trips — every method of a @FeignClient interface or a
// Spring Data repository interface (extends JpaRepository/CrudRepository/…), any
// @Query/@Modifying/@Procedure method, and Room ops inside a @Dao interface. This
// populates the performance analyzer's isExpensiveJvmCall I/O index, which was empty on
// pure-Java Spring/JPA repos (v57 wired the prop for Kotlin only), so a per-iteration
// repository call now ranks a confirmed N+1 `high` instead of a keyword guess. The
// seed is deliberately type-level and never keys off a bare HTTP verb (@GET/@GetMapping),
// which on server-side Java is an inbound JAX-RS/Spring handler, not I/O; and there is
// no transitive fixpoint (performs_io == io_direct), matching the Kotlin design. Cached
// Java snapshots must re-extract (GAP-JV-02).
// v111: the Go extractor now emits `http_handler: true` on any func or method whose
// signature is exactly func(http.ResponseWriter, *http.Request) — net/http's handler
// contract, decidable from the AST. It exists so a route can be bound to the symbol that
// actually serves it: goextractor renders a route's `handler` prop from the REGISTRATION
// site, so it is the receiver VARIABLE chain ("h.fooHandler.DoThing")
// while the symbol is named by its receiver TYPE (".../foo.HandlerV2.DoThing").
// The two key spaces are disjoint — in a real service the handler props barely
// intersected the symbol names at all — so every consumer keyed on the handler (the
// enterprise route-handler escalation, orphans' handler rescue) matched nothing, and
// almost no routes carried a handled_by edge. The method name is all the two sides share, and
// it is ambiguous: a service can have several same-named methods (the handler, a service, a mock, and
// a null-object stub in the WIRING package where the routes are registered), so a
// name-only or package-scoped binder resolves the route to the stub — and a wrong
// handled_by edge feeds impact_analysis and find_path. The signature is the structural
// discriminator that rejects the stub by construction. Consumed by the new engine pass
// bindHTTPHandlers (post-extraction, outside the cache). Cached Go snapshots must
// re-extract (new/18).
// v112: the TypeScript extractor now emits `storage` facts for the three mainstream TS
// ORMs — a TypeORM `@Entity()` class (the extractor's first decorator support; it read
// none before), a Drizzle `pgTable("orders", …)` const, and every `model` in a Prisma
// `schema.prisma` (read off-glob, as package.json and tsconfig.json already are, since
// the schema is a separate DSL that tree-sitter never sees). Facts are named after the
// declaration with the physical table in a `table` prop, matching Kotlin/Room and
// Java/JPA. TypeScript was the ONLY backend language in enola that modelled no storage
// at all — Go, Java, Kotlin, Python and Ruby all do — so a database-backed Node service
// reported zero tables in explore, impact_analysis, llm_context and --explain.
//
// The same change adds the distinctive ORM query methods (findMany/findUnique/queryRaw/…)
// to the io_direct seed set, so computeTSPerformsIO propagates performs_io through a
// REPOSITORY WRAPPER. A direct in-loop `prisma.post.findMany()` was already caught by the
// analyzer's name list; a wrapper around it invoked no network primitive, so it was never
// io_direct and a per-iteration call to it was invisible. The generic verbs
// (find/save/update) stay OUT of the seed set: frontend TS reuses them for in-memory
// helpers and everything is exported, which is what flooded the high bucket with false
// N+1s and is why the TS detector was narrowed in the first place. Detection is gated on
// the package.json dependency, so a class coincidentally decorated @Entity in a non-ORM
// repo models nothing. Cached TypeScript snapshots must re-extract (GAP-XL-04, new/26).
// v113: Java rescues framework-loaded classes that carry no in-code caller and were
// reported as dead-code orphans. (1) SPI service-file fold — the extractor reads
// META-INF/services/* (JDK ServiceLoader) and META-INF/dubbo/** (Dubbo SPI) files,
// resolves each registered impl FQN to its in-repo canonical type, and emits a
// KindFileRef fact whose RelCalls edges reference those impls (external entries
// dropped) — so a Dubbo/JDK SPI extension registered only in a service file, with no
// @Activate annotation, is no longer a false orphan. (2) @RuleNode — a class annotated
// with a runtime classpath-scanned plugin annotation (ThingsBoard @RuleNode) now
// carries scanned_plugin=true (consumed by the enterprise dead-code detector as an
// entry point). Both are new/changed facts, so cached Java snapshots must re-extract
// (GAP-JV-08, new/60).
// v114: adds the Rust extractor — fn/struct/enum/trait/type/const/static symbols;
// impl/trait "implements" edges attached via a post-pass; use-based dependency facts
// classified internal/external/stdlib; cyclomatic complexity; Axum route facts; and
// RelCalls/RelInstantiates edges covering calls inside a macro invocation's token_tree
// (bail!/format!/matches! arguments, and an ordinary call embedded in any attribute
// macro, e.g. thiserror's #[error("{}", helper(x))]), a function passed by name as a
// value (call argument, struct field, &f, nested inside a macro argument like
// vec![Box::new(f)], or a local fn declared earlier in the same body), serde/clap/merge
// attribute strings and scoped paths (default, skip_serializing_if, value_parser,
// strategy), an unprefixed `use foo::bar;` where foo is a body-less `mod foo;` in the
// same file/mod scope (classified internal instead of external), calls/references made
// in macro content with no enclosing symbol (a macro_rules! template body, or an
// item-level macro invocation standing in for a whole function — recorded on a file_ref
// fact instead of dropped), a scoped associated-function call (Type::new(),
// some_mod::Type::from(x)), Type::Variant (bare value or match pattern), and a bare
// capitalized identifier used as a plain value (unit struct argument/let-binding) — the
// last three all recorded as RelInstantiates for Type, the dominant Rust construction
// idioms beyond a struct literal. Drop::drop and Future::poll are tagged override
// (compiler/runtime-invoked, never called by name), mirroring Kotlin/Swift's `override`
// handling. Rust is a new FileOwner, so its arrival also reshuffles which files count as
// "shared" for every other cached extractor's key in a mixed-language repo. Cached
// snapshots of any repo containing Rust files must re-extract.
// v115: Rust recognizes a #[test]/#[tokio::test]/#[wasm_bindgen_test] fn wherever it
// lives — a plain tests.rs file, an un-gated mod tests {} — not just inside a
// #[cfg(test)] module; it gets no symbol fact, and its calls into production code are
// credited via a file_ref/test_ref fact instead of counted as dead production code.
// Also records a function referenced bare inside an array literal (a `&[f, g]`
// dispatch table) as used, and resolves the schemars crate's
// #[schemars(schema_with = "fn")] attribute string (bare or crate::-qualified)
// like serde's default/skip_serializing_if. Fixes a latent bug where
// self.method() was silently dropped (no edge at all) whenever method wasn't
// a sibling of the immediately enclosing impl block — e.g. a type with
// several impl blocks, or a trait's own default method.
// v116: the C/C++ extractor now credits calls inside a detached top-level
// compound_statement — the body of a function defined by a name-carrying macro
// (SYSCALL_DEFINE0-6, COMPAT_SYSCALL_DEFINE*, and kin) that tree-sitter parses as a
// separate errored call_expression plus a loose `{ … }` block. Previously the body's
// calls had no owning function_definition and were dropped, so a static helper
// reached only from a syscall handler was mis-reported as dead code (find_orphans
// high-confidence false positive). The body's function-position identifiers are now
// hung off the module owner (same mechanism as a #define body); no symbol is emitted
// for the macro-defined handler itself (a syscall is dispatched by table, never
// called by name, so a handler symbol would be a fresh orphan FP). Cached C/C++
// snapshots must re-extract.
// v117: the Python extractor now walks function/class definitions nested inside
// function bodies, crediting their references (calls, decorators on nested defs,
// lazy imports, value/string refs) to the enclosing symbol — as lambdas always
// were. Previously walkForCalls hard-stopped at nested defs, which own no symbol,
// so every helper reached only from a closure was mis-reported dead (find_orphans
// high-confidence FP; the FastAPI router-factory pattern `def get_x_router():
// @router.post async def handler(): helper()` was the dominant bucket — ~80 of 326
// high-confidence orphans across the Python corpus). Metrics stay suppressed in
// nested scopes (a closure's loops are not the enclosing function's complexity and
// must not seed its N+1 candidates), and nested-scope bindings — including the
// nested def's own name, now also bound in the enclosing scope — shadow same-named
// module defs so bare calls cannot fabricate edges. Cached Python snapshots must
// re-extract.
// v118: the Python extractor's registration-decorator set now covers MCP servers —
// FastMCP @mcp.tool / @mcp.resource / @mcp.prompt / @mcp.custom_route, and bare
// re-exported wrappers (@tool, @prompt) that app cores build around FastMCP. These
// decorators register the function as a protocol handler the server dispatches per
// client request, so it has no in-code caller by construction; previously every
// MCP tool/resource/prompt/health-route handler was mis-reported as dead code
// (find_orphans high-confidence FP — the largest Python bucket, 18 of 234
// high-confidence orphans across the Python corpus). Matching functions get the
// existing registration self file-ref edge; functions carrying only wrapper
// decorators (e.g. @log_usage) are untouched, so genuinely unregistered handlers
// still flag. Cached Python snapshots must re-extract.
// v119: the Python extractor now registers imports inside module-level try/if
// compound statements — previously walkStatement had no case for them, so the
// try/except ImportError dual-import idiom, `if __name__ == "__main__":` imports,
// and `if TYPE_CHECKING:` imports registered no binding and emitted no dependency
// fact. Calls through the guarded names were then unresolvable (or fabricated a
// same-module target), so the callees read as dead (find_orphans high-confidence
// FPs — a Python MCP server's entire server-utils surface, ~13 of 103 across the
// Python corpus). Imports inside an except_clause register as fallbacks that never
// clobber the try-branch binding (the relative form resolves to a real path; the
// bare fallback would be dropped as external, deleting the edge). Separately, a
// module-level assignment whose RHS is a bare def name (the
// `click.echo = echo_to_stderr` monkeypatch / dispatch-table / alias-export
// idiom) now folds a value-ref to that def, so a function installed by assignment
// is not mis-flagged dead. Def/class definitions *guarded by a conditional* are
// deliberately NOT emitted as symbols: they are almost always intentional shims
// (a macOS-only fallback, a TYPE_CHECKING typing stub, an ImportError
// alternative) whose name is bound by a sibling branch, so a symbol for one is a
// dead-code false positive. Cached Python snapshots must re-extract.
// v120: the Svelte extractor now scans a SFC's template/markup for identifiers
// referenced only from there — event-handler attributes (on:click={fn},
// onclick={fn}), mustache expressions ({fn(x)}), and bind:/use: directives —
// folding them into a KindFileRef fact, mirroring the TS extractor's JSX file-ref
// pass. Previously extractSvelteSFC fed only the <script> block to the parser and
// discarded the template outright, so any handler/action/binding wired solely from
// markup had zero incoming edges and read as dead (find_orphans medium-confidence
// FP; ~136 of 229 medium orphans across the Svelte corpus). Cached Svelte snapshots
// must re-extract.
//
// v121: the Rust extractor now emits the loop/IO complexity metadata every other
// extractor already emits — loop_depth, scaling_loop_depth, loop_count,
// calls_in_loop, calls_in_scaling_loop (syntactic for/while/loop with a
// constant-trip-vs-scaling distinction), io_direct (direct filesystem/DB/HTTP
// primitives on the callee), performs_io (transitive fixpoint over the call
// graph), and recursive_self. Previously Rust symbols carried only cyclomatic, so
// the performance analyzer produced nothing for Rust regardless of nesting depth
// or I/O. Cached Rust snapshots must re-extract to gain the new props.
//
// v122: the PHP extractor now emits io_direct (direct filesystem/DB/HTTP primitives
// on the callee — file_get_contents/fopen/curl_exec/mysqli_*/wp_remote_*, and
// distinctive DB methods $wpdb->get_results/get_row/get_var/get_col, PDO/mysqli
// fetch_all/query/execute) and performs_io (transitive fixpoint over the call
// graph). Previously PHP emitted loop metadata but no I/O signal, so an in-loop
// call to a DB/HTTP wrapper was not recognized as an N+1. Cached PHP snapshots must
// re-extract to gain the new props.
//
// v123: the C++ extractor now emits io_direct (a narrow, unambiguous set of direct
// file/socket data-transfer primitives on a free/namespaced call — fopen/freopen/
// fread/fwrite/socket/recvfrom/sendto; console/logging fprintf and the ambiguous
// socket verbs bind/connect/send are deliberately excluded to avoid mass FPs) and
// performs_io (transitive fixpoint over the call graph). C++ <fstream> stream I/O
// via member calls is not detectable (dropped upstream). Previously C++ emitted
// loop metadata but no I/O signal, so an in-loop file/socket wrapper call was not
// recognized as an N+1. Cached C/C++ snapshots must re-extract to gain the new props.
//
// v124: the TS extractor now classifies SvelteKit's file/export-name-convention
// entry points as route_handler — `load` in +page.ts/+layout.ts/+page.server.ts/
// +layout.server.ts (under routes/), GET/POST/... in +server.ts (under routes/),
// and handle/handleError/handleFetch in hooks.server.ts — reusing the existing
// web_component=="route_handler" exclusion classifySymbol already applies to
// Next.js App Router handlers. detectSvelteKitRoute only ever ran for .svelte SFCs,
// so these plain-.ts framework entry points got no route fact and no symbol
// classification at all; their exports read as find_orphans false positives
// (11 of 80 remaining medium orphans across the Svelte corpus after v120). No
// enterprise-side change: the route_handler consumer already existed. Cached
// TypeScript/Svelte snapshots must re-extract.
//
// v125: the Go route extractor now composes gorilla/mux (and chi) subrouter
// PathPrefix mounts INTERPROCEDURALLY. Previously it composed prefixes only within
// a single function, so a real backend that creates `apiRouter :=
// router.PathPrefix("/api").Subrouter()` and passes it into a per-file/per-package
// registration function (`func RegisterX(r *mux.Router){ r.HandleFunc("/courses",…) }`)
// stored the bare leaf "/courses" instead of the true runtime "/api/courses". A
// module-wide fixpoint (buildRoutePrefixIndex) now propagates the prefix a router
// argument carries at each call site — including receiver-method registrations
// (`h.RegisterRoutes(sub)`, `app.Handler.RegisterRoutes(sub)`), resolved via the
// shared resolveChain type resolver — to the callee's router parameter, seeding
// extractRoutes so routes are stored at their full mounted path. This corrects
// cross-repo client↔route matching (unused-routes false positives) and route
// facts consumed by impact_analysis/traverse. Cached Go snapshots must re-extract.
//
// v126: three Go-extractor accuracy fixes. (a) Collection-root routes registered
// as `subrouter.HandleFunc("", h)` are no longer dropped by the empty-path guard
// that fired before subrouter-prefix composition — an empty STRING LITERAL is now
// composed to the subrouter prefix (e.g. "/api/settings/courses"), while a dynamic
// (non-literal) path arg still drops; same relaxation in chi/net-http. (b) A struct
// used as a composite literal (`T{}`/`&T{}`) or as another struct's named field
// type now emits a RelInstantiates edge (internal types only), so a struct used
// only as a value/field is no longer a dead-code false positive — matching the
// Swift/Rust convention. (c) scaling_loop_depth now discounts HIERARCHICAL nested
// loops: a loop whose ranged collection is reached through an enclosing loop
// variable (`range pkg.Files`, `range pkgs[i]…`) visits each element once and adds
// no factor of n, so a tree/AST walk no longer reads as O(n²+); all-pairs over an
// independent/same collection still counts. Cached Go snapshots must re-extract.
//
// v127: two Rails route-extractor accuracy fixes. (a) `resources :x, shallow: true`
// nested under a parent resource now emits its MEMBER routes (show/edit/update/
// destroy) at the shallow path — the parent segment and its :parent_id are dropped
// (e.g. /api/v3/replies/:id, not /api/v3/posts/:post_id/replies/:id) — while
// collection routes (index/create/new) stay nested, mirroring Rails. (b) An optional
// route segment `foo(/:bar)` now expands to both concrete paths it serves
// (/foo and /foo/:bar) instead of one literal that matched nothing. (c) The
// hash-rocket route form `get 'path' => 'ctrl#action'` (path as the string hash
// key, not a `to:` keyword) is now extracted — previously the path was skipped
// entirely and the route was never emitted. Cached Ruby snapshots must re-extract.
// v128: four TS HTTP-client extractor precision fixes that cut false cross-repo
// "unresolved edges" from a frontend. (a) The fetch()/makeRequest() matcher gained
// a left word-boundary, so a call whose name merely ENDS in "fetch"
// (router.prefetch(...), query.refetch(...) — navigation/cache primitives) is no
// longer captured as an outbound call. (b) An options-object `url:` is a request
// only when the object carries a real HTTP verb or a request-payload key; a Next.js
// SEO block (openGraph { url, type:'website', siteName }) / JSON-LD, whose only
// signal is a non-verb type:, is no longer mis-read as a call. (c) cleanTSPath now
// requires a leading "/", dropping non-path literals (a lone ",", a fragment of an
// analysis script scanning for "fetch(") that became phantom routes. (d) cleanTSPath
// strips a query-string placeholder fused to the final segment (`${queryParams}` →
// ".../role-distribution{}" → ".../role-distribution"), which a real `?` inside the
// interpolated variable hid from the query strip; own-segment "/{}" path params are
// untouched. Cached TypeScript snapshots must re-extract.
// v129: the TS http-client extractor now resolves a file-local base-URL literal
// interpolated at the head of a call path. A client call written as
// `${this.basePath}/calculate`, where `basePath = '/api/settings/pricing'` is a
// const/class-field/ctor-default "/"-rooted string literal in the same file, is
// reconstructed to its full path ("/api/settings/pricing/calculate") instead of
// collapsing to the single-segment suffix "/calculate" that the cross-repo matcher
// skips — so these real calls resolve to their server route. An identifier bound to
// two different literals in the file is ambiguous and left unstripped; an
// injected/env/absolute base (not a "/"-rooted literal) still falls back to the
// suffix, as before. Cached TypeScript snapshots must re-extract.
// v130: the Rust/Axum route extractor now composes `.nest(prefix, module::router())`
// mount prefixes INTERPROCEDURALLY. A router built by `pub fn router() -> Router` in
// one file (registering bare in-router paths like "/status", "/{id}/data") mounted
// by a parent via `.nest("/api/v1/datasets", routers::datasets::router())` in another
// file is now stored at its true runtime path ("/api/v1/datasets/status"). A crate-
// wide fixpoint resolves each nest to its callee builder (by fn name + module/file
// stem, same-crate preferred) and propagates prefixes from root builders; a router
// mounted at several prefixes emits each route once per prefix, and a root or
// unresolvable mount keeps the bare path so composition never drops a route — the
// Axum analog of the Go gorilla/mux+chi subrouter composition (v125). This fixes
// cross-repo client↔route matching (unused-routes / coverage FPs) and the route
// facts consumed by impact_analysis/traverse. Cached Rust snapshots must re-extract.
// v131: the Swift extractor now sub-divides an XcodeGen application/app-extension
// target into per-directory packages (Go/Ruby-style leaf-directory modules) instead
// of collapsing the whole target to a single module, and runs the type-reference pass
// INTRA-target to synthesize the directory→directory coupling edges that files within
// one Swift module never express via `import`. Framework and SPM targets are kept
// whole (they are import units addressed by name); test bundles still collapse per
// bundle. A monolithic iOS app target now surfaces its internal structure in
// package_metrics (per-directory Ca/Ce/abstractness) instead of appearing as one
// 400+-type package. Cached Swift snapshots must re-extract.
// v132: the Go extractor emits a topic-reference fact (KindStorage,
// storage_kind=topic, messaging=kafka) for the two ways a Kafka topic string reaches
// Go code without a literal at the call site — an envconfig `default:` tag on a
// *Topic-suffixed config field, and env.Get("<KEY>_TOPIC", "<default>"). Both anchor
// on an explicit topic marker, so an in-process event bus (whose Subscribe takes a Go
// event symbol, not a topic string) emits nothing by construction. The cross-repo
// linker gained a matching signal that binds consumer -> producer by the topic name's
// owning-service prefix (the same leading-segment-to-repo resolution the import linker
// uses), making asynchronous coupling visible where no import, call, or route exists;
// a repo's own topic and a topic owned by no loaded repo draw no edge. Go does not
// participate in the extractor cache, so this bump documents the behavior change
// rather than invalidating anything.
// v133: Python FastAPI routers are no longer invisible. Route decorators on a def
// nested in a function body are extracted (the router-factory idiom `def
// get_x_router(): router = APIRouter(); @router.post("/") ...`, which module-level
// statement walking never reached — v117 fixed only its dead-code attribution), and
// a repo-wide fixpoint folds include_router mount prefixes onto the bare decorator
// path, so a route is stored at the path it actually serves ("/api/v1/cognify", not
// "/"). Mirrors the Go (v125) and Axum (v130) prefix composition, keyed by the
// decorator's receiver rather than by line span; an unresolved or ambiguous mount
// keeps the bare path, and Flask Blueprint url_prefix stays unfolded (GAP-PY-06).
// TypeScript module facts gained package_name (the nearest package.json name), which
// the cross-repo import linker reads to recognize a repo's own npm @scope.
// v134: the TypeScript HTTP-client extractor reads a call's verb from that call's
// OWN options-object literal (brace-matched from the second argument) instead of a
// flat 200-byte window scanned forward from the URL. The window let a later call's
// `method:` bleed backwards, so a plain fetch("/a/b") sitting above a POST was
// emitted as POST — a wrong verb on a real path, which the cross-repo linker then
// matches against the wrong server route or fails to match at all. Options passed
// as a variable carry no readable verb and now fall back to GET rather than
// adopting an unrelated one. Mirrors how Pass 3 already scopes its scan with
// enclosingObject.
// v135: "**/testdata/**" joins the default ignore globs, and the two extractors
// that walk the repo themselves rather than consuming the engine's filtered file
// list — OpenAPI (Extract) and gRPC (Detect) — repeat the exclusion in their own
// skipDir, which the globs cannot reach. Go reserves testdata/ for fixtures, and
// a fixture repo is a whole miniature codebase: enola's own testdata/repos/**
// supplied every one of its detected outbound HTTP call sites, manufacturing a
// cross-repo coverage gap for a service that makes no outbound calls at all.
// Fixture-driven tests are unaffected — they root each scan INSIDE the fixture,
// so the scanned-relative paths contain no testdata/ segment to match.
// v136: the Python extractor implements plugin.TestRefExtractor, so a production
// symbol exercised only by a pytest file is no longer mis-reported as dead — on a
// real corpus ~58% of Python symbols with no incoming call edge were imported or
// called from tests. plugin.TestRefExtractor now also receives the production file
// list: Python spells an absolute-import target as a dotted path ("pkg.mod.func")
// and can only rewrite it to a canonical symbol name by checking that path against
// the set of files that exist, which the engine alone knows post-ignore-globs.
// The pass emits ONLY KindTestRef facts — never symbols, modules or routes — so
// re-reading files the ignore globs exclude cannot put a pytest fixture's
// include_router prefix back into the production route graph (the v135 regression).
// The global symbol index is deliberately not rebuilt (Extract's Pass 1 is the
// expensive half of Python extraction), so receiver-typed method calls go
// unresolved; an unresolved target is dropped, never guessed, leaving its symbol
// the dead-code candidate it already was.
// v137: Python call targets imported through a package __init__.py re-export now
// resolve to the module that DEFINES the symbol instead of dangling as a dotted
// string. A package is a directory, so "from pkg.sub import thing" left a target
// "pkg.sub.thing" whose prefix matched no module file (the set holds
// pkg/sub/__init__ and pkg/sub/thing, never pkg/sub) — 674 such targets carrying
// 4,660 call edges in one corpus, including every router factory its API
// composition root mounts, so find_path from that file reached none of them. The
// walker already recorded the data (Props["reexports"] plus the import target);
// resolveCallTargets now indexes it, keyed by full package dir so a lookup is
// exact. Exact module resolution still runs first, making this purely additive; a
// name re-exported from two modules in one package stays dotted rather than bind
// arbitrarily. This is a GRAPH fix, not a dead-code one — the orphans explainer's
// short-name matching already treated these symbols as used.
// v138: two more Python call-target resolution fixes, both about targets that were
// wrong or retained rather than merely unresolved.
//
// (a) Suffix matching and the internal-root gate accepted ANY directory name at
// any depth, so an internal dir sharing a name with a third-party package captured
// its imports — a repo with ".../databases/relational/sqlalchemy" and
// "cognee/alembic" resolved plain `import sqlalchemy` internally, marking those
// dependencies source:internal and keeping ~500 third-party call edges as
// first-party. Both now apply Python's actual rule: a directory is a top-level
// package only if its parent is not itself one (no __init__.py). With no package
// information the rule cannot fire, so callers that do not track __init__.py keep
// the historical permissive behaviour.
//
// (b) resolveAbsolute drops trailing segments on failure, which is right for an
// import but wrong for a call target: "pkg.mod.Cls.method" resolved to pkg/mod and
// then kept only the last segment, yielding "pkg/mod.method" — not a dangling
// target but a WRONG one, pointing at whatever else bore that name. Resolution now
// walks the module/symbol split point leftwards with an EXACT module lookup, so the
// class segment moves into the symbol part. A multi-segment symbol part is only
// accepted if it names a symbol the snapshot actually has; unconfirmed candidates
// stay dotted rather than minting a plausible-but-wrong edge.
// v139: two new signals that let the dead-code detector drop findings it can never
// act on. Facts from a file carrying a codegen banner ("DO NOT EDIT", "generated
// by", "@generated" — matched against the file head, so it works for any generator
// and any language) gain generated=true; a generator emits a whole API surface
// regardless of how much the project calls, so its unreferenced half is guaranteed
// noise. Python functions registered with a framework by decorator (FastAPI
// @app.exception_handler/@app.middleware/@app.on_event/@router.websocket, Modal
// @app.local_entrypoint and — gated on the file importing modal, since the names
// alone are far too generic — @app.function/@app.cls) gain
// framework_registered=true, the same treatment click/Typer commands already got.
// Facts are flagged, never dropped: callers of generated code must still resolve,
// so only the dead-code judgement changes.
// v140: two Python reference gaps, each making live code read as dead.
//
// importableRoots stopped scanning a path at the first package parent, but a
// directory with no __init__.py BREAKS the package chain and starts a new source
// root, so a segment below a package can itself be importable. A non-package
// directory nested in a package puts its own siblings on sys.path, and
// "from corpus import read_source" between two files there is a real internal
// import; classifying those external made a whole analysis tree read as dead. Now
// judged per position, matching buildSuffixIndex — which already did — so a
// like-named third-party directory whose parent IS a package stays excluded (v138).
//
// A function handed to a decorator as a VALUE (@override_run_tasks(run_tasks),
// @register(handler)) is a real use: the decorator stores it and the framework
// invokes it later. The decorator-argument walk looked only for nested CALLS, so a
// bare identifier slipped past and the referenced function had no incoming edge.
// v141: two TypeScript HTTP-client detection gaps, both of which made outbound
// calls vanish from the graph entirely — not counted detected, external OR
// unresolved, so the cross-repo residual under-reported with no sign it had.
//
// The optional type-argument group in every client-call pattern was "<[^>]*>",
// which cannot span a NESTED type argument: on fetch<ApiResponse<Foo>>(…) the inner
// class stops at the first ">", the following "\s*\(" meets a ">" and fails, and
// (RE2 having no recursion) backtracking to the empty alternative then meets "<".
// One level of generics matched, two silently did not — and this hit the paths the
// extractor advertises, openapi-fetch's API.GET<ApiResponse<T>>(…) among them. The
// group is now bounded on "(", which a type argument never contains.
//
// Lowercase verb calls — axios.get('/path'), http.post('/path'), the dominant
// hand-written idiom — matched nothing at all. They were excluded to avoid
// colliding with map.get()/cache.delete(), which is a real hazard; the new
// lowerVerbCall pays for admitting them by requiring a "/"-rooted literal argument,
// a condition cleanTSPath already enforces downstream, so no collection lookup can
// reach it. A lowercase call on an interpolated template (`${base}/x`) is still
// deliberately not matched.
//
// Admitting lowercase verbs immediately required a guard it did not need before:
// a supertest call in an e2e suite — request(app).get('/v2/me') — is byte-identical
// in shape to production axios traffic. Client-route extraction is therefore now
// gated on !facts.IsTestPath, because a test's HTTP traffic is not an architectural
// dependency, and facts.IsTestPath learned the two e2e conventions its .spec/.test
// suffixes could never match (".e2e-spec.ts", Nest's generated form, and ".e2e.ts",
// Playwright's — the hyphen means neither carries the leading dot those entries
// require). Ungated, a NestJS API's own test suite became 500+ client routes,
// promoted the service from isolated to connected, and fabricated a cross-repo
// dependency edge out of test traffic — the paths matched a real server because
// they are the routes under test. Same principle as v-era GAP-XL-15, which keeps
// test_ref facts out of the coupling graph.
// v142: TypeScript gains its first SERVER-side route DSL. Until now every `role` the
// extractor wrote was "client" — server routes existed only for file-based routers
// (Next.js, Nuxt, SvelteKit) — so a decorator-routed backend contributed zero routes,
// every client call against it fell into the unresolved residual, and the backend was
// classified `isolated`, i.e. a leaf.
//
// A class carrying @Controller (NestJS) or @controller (InversifyJS) now emits one
// server route per verb-decorated method, composing the class base path with the
// method sub-path through facts.JoinRoutePath. Both argument forms are read —
// @Controller("/users") and @Controller({path: "/users"}), the latter being the form
// real NestJS code overwhelmingly uses. Emission is gated on the controller
// decorator, so a generic @Get on an ordinary class mints nothing, and the two
// frameworks' verb vocabularies are kept separate so a class cannot mix them.
//
// Two things are deliberately NOT composed into the path, because the decorator does
// not determine them: a `version:` property (NestJS versioning may be header- or
// media-type-based) and the application's global prefix (routinely read from the
// environment). The linker's >=2-segment suffix match resolves the difference.
//
// Gated on facts.IsTestPath like v141's client side: an e2e fixture's controller
// would otherwise mint server routes no production client calls, which is a false
// unused-route finding rather than a discovery.
// v143: the other half of TypeScript's server side — routes registered by CALL
// rather than by decorator. `<recv>.<verb>('/path', handler)` is the shape Express,
// Fastify, Hono and Koa/Oak all share, so one pass covers the family, and both the
// ESM and CommonJS binding forms are read (`const app = require('express')()` is as
// common as the import form, and matching only the latter found zero routes on the
// one real Express server available to measure against).
//
// The shape is also v141's CLIENT shape — axios.get('/x') and router.get('/x') are
// the same text — so the two passes are separated by RECEIVER BINDING, resolved per
// file. A receiver bound to an app or router registers routes; anything else stays a
// client call, unchanged. The client pass skips known server receivers so a single
// call site cannot be emitted twice, once in each direction; measured on the corpus,
// that also corrected two registrations v141 had been reporting as outbound calls.
//
// A sub-router with no visible mount emits NOTHING. Its paths are fragments —
// router.post('/login') in a module mounted at '/webhooks' elsewhere serves
// '/webhooks/login' — so emitting '/login' would be a wrong fact, and a wrong path can
// false-match another repo's route, which is worse than silence. Mounts declared in
// the same file are composed; cross-file mount resolution needs a repo-wide pass and
// is deliberately not attempted. Bare catch-alls (app.get('*')) are skipped for the
// same reason: a SPA fallback is not an endpoint and would match any client path.
// v144: two annotation/chain forms that real code uses and the extractors did not
// read, each found by adding a production repository to the benchmark corpus rather
// than by inspection — which is the point of having one.
//
// Kotlin/Retrofit: `@GET(value = "topics")`. Kotlin permits any single-argument
// annotation to be written with its argument named, and Google's reference Android
// app writes EVERY endpoint that way. Matching only the positional form yielded zero
// client routes there, and a Retrofit interface with no routes contributes no
// mobile-to-backend edges at all — so "which screens break if I change this
// endpoint" answered nothing, silently, on an entire class of Android codebase.
//
// Rust/Axum: `.route("/x", get(handler).layer(mw))`. A non-verb method in the
// MethodRouter chain was treated as a terminator, so per-route middleware — which is
// idiomatic Axum — discarded the verbs beneath it and dropped the route entirely,
// with `get` sitting in plain sight. Non-verb methods are now transparent: the walk
// recurses past them and keeps the chain below. Only ever applied to the second
// argument of `.route(path, …)`, which is a MethodRouter by construction, so any
// method on it is a wrapper around one.
//
// Unchanged, and still deliberate: `.route(path, handler_var)` emits nothing. There
// is no verb to infer, and inventing one would produce a route that could false-match
// another repository's endpoint — worse than the visible gap.
// v145: TypeScript alias resolution picked among OVERLAPPING aliases by Go map
// iteration order, taking the first match rather than the most specific one.
//
// Wrong twice over. tsconfig `paths` resolution is most-specific-first, so a project
// mapping both "@acme/schema" and "@acme/" means the former for "@acme/schema/x" —
// the old code could resolve it to either. And because map iteration is randomized,
// "either" meant a DIFFERENT answer on different runs of the same unchanged tree.
//
// Measured on a 15k-file monorepo that maps one package both to its source and to its
// built output: 2 facts of 163,582 flipped between runs — enough that three
// consecutive `enola check` runs on an untouched tree reported `edges +1/-1`, then
// `+6/-6`, then clean. It was the only repository of 38 that failed byte-level
// reproducibility, and the failure is the expensive kind: a delta tool that invents
// churn is worse than one that is merely incomplete, because invented churn is
// indistinguishable from a real change.
//
// Longest matching prefix now wins, ties broken on the prefix string so the result is
// a total order rather than a less-arbitrary one.
// v146: package.json is now read DIRECTLY FROM DISK by the TypeScript extractor rather
// than from the engine's ignore-glob-filtered file list, so a config that drops JSON as
// data noise can no longer disable the module `package_name` prop.
//
// The bundled mcp-arch.yaml ignores "**/*.json" — a reasonable thing to write, and the
// only config most snapshots actually run under. Under it, collectPackageNames saw no
// package.json at all, so NO module carried package_name, so the cross-repo linker's
// own-@scope guard could not fire. A repo importing a sibling package it publishes
// itself ("@acme/native-darwin-arm64" from the repo that publishes "@acme/sdk") was
// reported as depending on whatever other repo happened to be labelled "acme".
//
// Observed on a real pair: a Rust repo publishing @scope-prefixed platform packages drew
// a fabricated import edge to the Python repo of the same name — an edge pointing the
// wrong way down a dependency that does not exist.
//
// Nothing caught it in either direction. No error was raised, and the golden fixtures
// kept passing because TestGolden builds its engine from config.Default(), which has no
// such glob — so the fixture and the shipped config had been disagreeing for as long as
// the guard existed. This is the same principle the OpenAPI and Symfony-config
// extractors already apply: the globs exist to suppress config/data noise, not to hide
// architecturally meaningful files.
//
// Because the globs no longer apply to this read, the directories that must not be
// descended into are named in the extractor instead: tsSkipDirs (shared with the
// alias-root walk), dot-directories, and testdata — node_modules being the critical one,
// since a dependency's package.json would otherwise read as one the repo publishes.
// v147: the Go extractor no longer reads ENGLISH PROSE as SQL. `reSelectFrom` matched a
// bare `FROM <word>` anywhere in any string literal, and "from the", "from what", "from
// one" and "from in" are ordinary English — so a help string or an error message produced a
// storage fact for a table named `the`, `what`, `one` or `in`. It now requires the literal
// to contain a SELECT before a bare FROM is trusted.
//
// Found four separate times while building an unrelated feature, each time as an
// unexplained `storage: +N` in a diff of a change that touched no storage — which is how it
// became clear this was a defect rather than a curiosity. Every instance came from this
// repository's own text; the phrases are quoted in selectGate.
//
// It is worth a version bump for what it is rather than for how many facts it moves. A
// false FINDING is an opinion a reader weighs and can discard. A false FACT is part of the
// layer every finding, every edge and every diff is computed from, and the graph's central
// claim is that its contents are derived rather than guessed. A regex reading prose as SQL
// is guessing; it is simply a regex doing it rather than a model.
//
// Four rules, each measured against Grafana's 6,184 Go files rather than argued for:
//
//  1. A bare FROM is trusted only when the literal also contains SELECT. Not a clause-word
//     list — WHERE, ORDER, GROUP and LIMIT are ordinary English too, and that variant was
//     measured to admit 844 prose literals, which is worse than the bug.
//  2. JOINed tables are now read, but only inside the FROM CLAUSE. Reading them literal-wide
//     reported a table called `time` from a JSON schema whose SELECT was 50 KB away.
//  3. Literals over 16 KB are not searched. 403 real SELECT+FROM literals in Grafana: median
//     65 B, p99 2.9 KB, largest 6.4 KB, none over 8 KB. A document contains every keyword
//     eventually, so only a bound helps.
//  4. `-- …` comments are stripped first: a comment inside a query is prose surrounded by
//     SQL, and removing it is reading the language correctly rather than guessing.
//
// Net on Grafana: 419 storage facts over 108 distinct names that read as a real schema,
// where the previous code produced `IF`, `as`, `by`, `time` and `was` AND missed five real
// tables in one Postgres catalog query. Residual, measured: ~1% still come from English
// genuinely shaped like SQL ("unable to create table response"), which no rule separates
// without also losing lowercase SQL.
// v148: the TypeScript extractor gains Ember/Glimmer support. Template-tag files
// (.gts/.gjs) are parsed by blanking their <template> blocks in place — newlines
// preserved, so every fact's Line is true to the original file — and their
// template references resolve through the file's own import bindings (strict
// mode makes that exact: an identifier a template renders is either imported or
// local). Classic .hbs templates emit a file_ref carrier with their invocation
// names; the new ember-resolver binder joins those, and @service injections, to
// the declared symbols after extraction, skipping anything ambiguous. Router.map
// declarations become page routes with parent paths composed, and ember-data
// model classes gain a storage companion — the same modelling Nuxt/SvelteKit
// routes and ActiveRecord models already get. Before this, a .gts/.gjs/.hbs file
// produced no facts at all: an Ember app's component architecture was invisible
// while its plain-.ts half made the graph look populated.
// v149: Ember routes become first-class graph citizens, and Ember's test tree
// stops reading as production code. Router.map composition honors resetNamespace
// (the route NAME restarts at the segment while the URL path keeps nesting — on
// one production router this was the difference between 12 and 406 of 510
// routes binding); each router-map route gains a handled_by edge to the route
// class its dot-name resolves to; `<LinkTo @route=…>` names and literal
// `transitionTo`/`replaceWith` arguments become navigation edges to route
// facts, with the implicit `.index` child resolving to its parent. Page-type UI
// routes (Ember, Nuxt, SvelteKit, Next pages, Vue router configs) are excluded
// from cross-repo HTTP server indexing — a browser navigation URL is not a
// served endpoint, and indexing one manufactured false unused-route findings.
// tests/**/*-test.{js,ts,gjs,gts} joins the default ignore + test globs: the
// hyphenated suffix is ember-cli's reserved convention INSIDE tests/, and
// without the entry an app's acceptance suite indexed as production symbols
// (the directory is demanded because a bare *-test.ts also swallows an
// experimentation util named ab-test.ts — the Ruby _test.rb precedent).
// v150: the ember-complete-coverage epic lands in one pass. Container-resolved
// role classes (adapters, serializers, transforms, initializers, routes,
// controllers) gain framework_registered so live singletons stop reading as
// dead code — the Python v139 precedent applied to Ember's container.
// @attr('type') binds models to their app-defined transforms; literal
// {{component "x"}}/(helper …)/(modifier …) forms resolve as typed
// invocations; loading/error substate and index templates find their parent
// routes. V1 addon publishes resolve by chasing the recorded re-export stubs
// (which also resolves barrels everywhere); engines compose this.mount with
// their buildRoutes maps when the mount is unique, and engine templates
// resolve in their own isolated tree. Contextual components join two recorded
// literals — a yield-hash entry and a block-param consumption. Pods and the
// classic templates/components split join the candidate fragments (layouts
// are fragments, never a mode). File-local single-assignment string constants
// fold into name arguments (derivation, not inference), and irreducibly
// dynamic sites are counted with capped samples — visible, never guessed.
// v151: the deterministic-coverage epic, part 1 — GraphQL contracts, React
// Navigation, Sequel. graphql-ruby root-type `field` declarations and client
// gql-tagged/.graphql operations emit route facts named by root field
// (`Query.pageViews`, type=graphql), joined cross-repo by a new directional
// signal on the exact name — the HTTP linker's shape for GraphQL — while
// staying out of HTTP path matching the way gRPC does; schema COPIES on the
// client side (type-definition blocks, codegen inputs) deliberately emit
// nothing. React Navigation screen registrations become page routes handled_by
// their imported components, and literal navigate()/push() calls become
// navigation edges from the enclosing symbol (the Ember router mechanism,
// text-scanned because React Native writes JSX in .js). Sequel::Model classes
// emit the ActiveRecord companion storage shape, the literal dataset argument
// winning as the physical table. Part 2, same version (unreleased): two new
// extractors. hcl reads Terraform with an exact block scanner — blocks become
// symbols addressed as Terraform addresses them, references (prefixed,
// declared-set bare addresses, depends_on lists) become depends_on edges, and
// a module block's literal local source draws the directory dependency, remote
// sources marked external. ansible walks the repository itself (YAML is
// ignore-globbed — the OpenAPI self-walk precedent): plays depend on the roles
// they list, import_role/include_role literal names draw role-to-role edges,
// and .j2 templates are counted without ever being rendered.
// v152: the deterministic-coverage epic, part 3 — the seams the estate probe
// found dark. GraphQL operation documents activate the TypeScript extractor on
// their own (a Swift/Kotlin Apollo repo carries .graphql documents and no
// package.json; the machinery no-ops without TS files and schema copies stay
// inert). Ruby operation-string literals — a quoted literal or heredoc body
// opening with an operation head — emit client-role graphql routes through the
// shared gqlscan grammar, so a Rails service calling a sibling's GraphQL API
// joins the same cross-repo signal as a JS client; Ruby's own block syntax
// (`query { |x| … }`) can never match, and graphql/ trees plus root-type files
// are excluded as server side. Append mode discards a prior state whose
// extractor_version differs from this constant instead of carrying it: the
// retroactive-tagging migration would bulk-claim a stale cross-version union
// under one repo's label, manufacturing facts no repo's source states.
// v153: literal derivation folding. One shared helper (litfold) owns the
// bounded derivation set — a file-local single-assignment constant (a name
// assigned twice folds nothing), a wrapper call's single "/"-rooted string
// argument, and an interpolation-headed template whose tail is a "/"-rooted
// literal. Applied at the HTTP-client scans: fetch/makeRequest with a bare
// identifier argument resolves through the single-assignment store; Ruby
// client calls admit connection.post(build_url("/pageview")); lowercase verb
// calls admit `${base}/path` templates (the base-URL half formerly recorded
// as GAP-TS-06), with cleanTSPath resolving or stripping the base as before.
// Folded routes carry a descriptive `derived` prop naming the form. One step
// only, never evaluation; derived and inline literals join identically.
// v154: the Sequel dataset form actually extracts. `class X <
// Sequel::Model(:customers)` parses as a CALL-form superclass, which the
// superclass reader dropped entirely — so the paren form emitted no storage
// fact, no superclass prop, and no implements edge, and the ruby_sample
// golden pinned the miss while the helper's unit test (fed the string
// directly) passed. The reader now returns call-form superclasses whole;
// consumers strip the arguments wherever the base name alone is meant, so
// implements targets stay clean while sequelModelBase finally receives the
// literal table.
// v155: intent compilation. Declared architectural intent (enola-intent.yaml
// per repo, or a cluster config's intent: block with wholesale reported
// override) compiles into KindIntent facts inside the extraction window, so
// snapshots carry declarations, diffs track them, and receipts fingerprint
// them. A standard explainer named `intent` verdicts declared consumes
// against measured cross-repo edges — unexpected-seam and mis-via at
// confidence 1.0 (set difference between stated and measured), missing-seam
// capped at 0.8 (absence may be an extraction miss), and an override notice
// so a cluster-over-file override is never only in a log; repos without
// declarations are unasked, and a declared seam without its counterparty in
// the graph is skipped, never failed. The layers explainer builds declared
// patterns per declaring repo at confidence 1.0 (outermost-first order,
// exact-or-`prefix/**` globs) and runs its existing violation machinery over
// them; heuristics keep every undeclared repo. Via kinds are contract
// constants the signals and the intent parser share — shared_symbols
// included, which the first vocabulary pass missed and the estate corpus
// found by failing to declare a measured seam. Two matching refinements the
// same shakedown earned: a stripped interpolated base carries a target hint
// (its trailing identifier — `${config.BACKEND_HOST}/mcp` hints "backend"),
// and a single-segment path accepts a hint whose normalized form EQUALS a
// provider label as disambiguation — the source names the host, and two
// loaded repos serving the same short path is exactly what the hint is for.
// Substring hints stay rejected there.
// v156: the unresolved residue triaged into named classes. Bare verbs inside a
// plural resources block nest under the parent member id (Rails serves
// `resources :steps do get :status end` at /steps/:step_id/status); explicit
// on: :collection stays flat. A GraphQL self-match — a frontend querying its
// own repo's schema — counts resolved coverage without drawing an edge, and
// the unmatched-route pass skips GraphQL operations entirely (they are the
// graphql signal's domain). A failed HTTP match whose host-derived target
// hint resolves to no loaded repo classifies external (the source names where
// the call goes, and it is not here); and a repo whose intent declaration
// names exactly one http-client seam gets its remaining unmatched calls
// attributed there — a new `declared` coverage bucket and an
// attributed_by_intent reason, labeled, never resolved into an edge.
// v157: the wiki is a source tree. A markdown page opting in with an
// enola_intent: frontmatter key (namespaced so a wiki's own toolchain ignores
// it) compiles directly into intent facts — seams and layers with an explicit
// intent_owner (the page lives where the decision lives, not inside the repo
// it governs), and CLAIMS: measurable statements (fact-count, seam) the
// intent explainer verdicts every snapshot, failures proof-class. Fact
// provenance is the page itself, so a verdict's evidence cites the decision
// that declared the intent. The body is prose and is never parsed; an
// invalid block fails the snapshot.
// v158: the whole wiki compiles. An enola_intent block gains a `page:`
// declaration — type, status, scope, affects, and typed relations to other
// pages (depends-on, supersedes, superseded-by, part-of, relates-to) — so
// every decision, spec and reference becomes a knowledge node with edges,
// not just the pages that declare seams. The intent explainer verdicts
// dangling relations at capped confidence (a missing target may be deleted
// or merely not opted in), and a store carrying only page intent no longer
// early-returns before claim and relation verdicts run.
// v159: Typhoeus joins the Ruby client matchers — direct verb calls, and a
// request-wrapper derivation for the sink-behind-a-private-method shape
// (`Typhoeus::Request.new("#{base}#{path}", method: :get)` inside
// `def make_request(path:, …)`, rooted path literals threaded from same-file
// call sites; single-sink rule, literal verb required, env-var base hints the
// provider). And `object-storage` joins the via vocabulary: a bucket-mediated
// export/import handoff is declarable intent even though no linker measures
// it yet.
// v160: page declarations gain origin — a closed channel vocabulary (slack,
// langfuse, notion, github, web, repo, other) naming WHERE the declared
// knowledge came from, compiled onto the page node's props so receipts
// fingerprint provenance and any explainer can key on it. An unknown channel
// fails the snapshot with the vocabulary named.
// v161: page declarations gain anchors — repo + repo-relative path pinning a
// page to the code it is about, compiled as anchor intent facts and joined
// against the measured graph (exact file or directory prefix, in both the
// label-prefixed and repo-relative file forms). A miss is a dangling-anchor
// finding at capped confidence only when the repo measures files of that
// kind; an absent repo, or a file kind no measured fact carries (READMEs,
// manifests, docs), is unasked — a 60-repo regression run showed the
// conflation flooding wikis with false dangling findings. Scope/affects
// stay unverdicted props by design: they speak the wiki's vocabulary, and
// the wiki-to-cluster label mapping is the deriving toolchain's side of the
// boundary.
// v162: a hint must name a provider. tsBaseHint now derives nothing from a base
// identifier carrying no URL/host suffix, and nothing at all from a token that
// is not a bare identifier — `${base}`, `${url}`, `${getRootUrl()}` and
// `${Cypress.env('baseUrl')}` named no provider, resolved to no loaded repo,
// and so filed real internal blind spots as expected third-party calls: on a
// three-repo estate 7 of 15 unresolved call sites vanished into `external` and
// a coverage-gap finding stopped being reported. Same rule the Ruby side's
// stripURLVarSuffix already applied, for the same reason. The single-segment
// carve-out now reads target_hint alone rather than serviceHint, whose `api`
// fallback is the client FILE's name: with two repos serving one short path, a
// file named api.ts elected the repo named api, and renaming the file moved the
// dependency.
// v163: exported package-level Go consts and vars emit symbols. A const-only
// file — a shared vocabulary, a sentinel-error set — was parsed yet invisible:
// no fact carried its path, so an anchor to it verdicted dangling as "eluded
// extraction" when the honest answer was that the extractor skipped every
// ValueSpec by construction. Exported-only, package-level only: private
// bindings and function-local declarations are implementation detail, and
// emitting them would drown the symbol set.
// v164: C# is extracted. Types (class/interface/struct/record/enum/delegate),
// their members, `using` directives, base lists, constructor and primary-
// constructor injection, same-type call resolution and the standard complexity /
// io_direct metrics. Three decisions are C#-specific and load-bearing: a
// `partial` type declared across several files merges into ONE symbol rather
// than one per half (7,740 files in the benchmark corpus declare one, so left
// alone it inflates every symbol count and scatters a type's edges); only public
// and protected fields and properties become symbols, since a BCL-scale
// repository's private state would otherwise dominate the fact set; and a bare
// type reference resolves against a project-wide index rather than the file's
// imports, because C# `using` opens a NAMESPACE and so names no type in
// particular — an ambiguous simple name resolves to nothing rather than to a
// guess.
// v165: ASP.NET Core attribute routing. A class-level [Route] composes with a
// method-level [HttpGet("…")] into one route per verb, bound to its action by a
// handled_by edge. Two rules carry it. The template is frequently INHERITED — 40
// of jellyfin's 64 controllers declare no [Route] and take [Route("[controller]")]
// from a shared base in another file — so composition runs after the whole fact
// set exists and walks the resolved inheritance edges, resolving [controller] to
// each subclass's own name. And a controller with no [Route] anywhere in its
// hierarchy emits NOTHING: that is conventional routing, whose template lives in
// Program.cs, and composing from what is visible gave every action the path "/" —
// wrong, and (facts being name-keyed) collapsing a controller's actions onto one
// root node. Measured on jellyfin: 422 routes, exactly one per verb attribute in
// the source, all 388 distinct handlers resolving to real symbols.
// v166: ASP.NET Core minimal APIs. `var api = app.MapGroup("api/orders")` binds a
// prefix to a local variable and `api.MapPut("/cancel", H)` composes against it,
// including nested groups and a fluent call after MapGroup; the handler binds when
// it is a method group, and a lambda carries none rather than a fabricated one.
// Scoped to one body, like the Go extractor's intra-function subrouter
// composition. Two rules keep it honest: a string-literal first argument is the
// discriminator, so MapControllers/MapRazorPages/MapHub — which take no path — are
// excluded structurally rather than by a name list; and a group whose prefix is
// NOT a literal (the MCP C# SDK mounts its whole surface at a caller-supplied
// `pattern`) marks its routes unresolvable and emits nothing, since publishing the
// registration path alone would claim endpoints the library does not serve and
// collapse the `MapPost("")` ones onto "/". Measured: eShop 0 -> 30 routes with
// composed prefixes; the SDK's caller-mounted file contributes 0.
// v167: CSharpExtractor implements plugin.TestRefExtractor. Excluding test
// projects (v166's globs) left a production symbol whose only caller is a test
// with no inbound edge at all, reading as dead; this restores that one signal
// without putting test code back in the graph — one KindTestRef fact per test
// file, carrying RelCalls to the production names it touches and no symbols, so a
// test class still never becomes a dead-code candidate. Targets are emitted AS
// WRITTEN (`OrderService.Find`, `Find`) rather than resolved, because the
// production symbol index lives inside Extract and the orphan detector matches
// both the full target and its last segment — the same shape Ruby emits. A
// framework receiver (Assert, Mock, It, …) disqualifies the bare method name as
// well as the qualified one: filtering only `Assert.Equal` let `Equal` through,
// and production code really does declare Equal, so the harness would have vouched
// for a symbol no test exercises. Measured on jellyfin: 210 test-ref facts, 2,826
// distinct targets, 70% matching a production symbol.
// v168: a C# call on an untracked receiver emits a bare method-name edge. The
// call graph was same-type-and-static only, and a DI-wired .NET application calls
// almost everything through an interface — so a method reached that way had no
// inbound edge at all and read as dead. On jellyfin that was 2,478 of 6,975
// methods; it is now 988, and both halves of every implicit interface
// implementation (the interface member AND the class method serving it) are
// rescued. The name is kept BARE rather than bound even when exactly one type
// declares it: jellyfin has one `Match` method, FileStackRule.Match, while four of
// its five variable-receiver `.Match(` call sites are Regex — binding on
// uniqueness would have pointed them into the video-stack parser, and a wrong edge
// feeds impact_analysis and find_path. Nothing is lost, because the dead-code
// detector matches by short name: measured identical rescue with and without
// binding. A name no type in the repo declares is dropped, which is the majority
// (.ToString(), .Add(), .GetAwaiter()).
// v169: a qualified `Type.Member` reference emits edges to both the member and
// the declaring type, and a member access that is not a call (an enum member read,
// a static field, a constant) emits one at all. Previously only invocations did,
// so `VideoRange.HDR` produced nothing and 84 of jellyfin's 137 enums read as
// isolated while it appeared at 25 call sites. The member edge alone is not
// enough either — the dead-code detector matches by last segment, so it vouches
// for HDR and says nothing about VideoRange, which also left every class reached
// only through static calls unreferenced. The TYPE edge is added in
// resolveCSharpTargets once the receiver has provably resolved, not at the call
// site: a bare type name emitted there is indistinguishable from the bare method
// name a member call produces, and `foo.Order()` would bind to a class named
// Order. Receivers are gated on PascalCase, C#'s type-naming convention. On
// jellyfin: enums 105 -> 8 unreferenced, constants 802 -> 179, classes 848 -> 729.
// v170: a loop's iterable is walked in the ENCLOSING scope, not inside the loop.
// `foreach (x in items.Where(p))` enumerates once — the lambda runs per element of
// `items`, the same n the loop runs, not n per iteration — so walking it inside
// reported O(n²) for O(n) work on the most common C# iteration idiom. A `for`
// initializer runs once for the same reason; its condition and update genuinely
// repeat and stay inside. On jellyfin this moved 26 methods from scaling depth 2
// to 1 and 3 from 3 to 2, and dropped 21 spurious N+1 candidates.
// v171: a C# class that declares state and no behaviour carries data_holder. The
// package-metrics explainer spares "data holder" packages its rigid — extract
// interfaces advice, but recognised only a dedicated construct (Kotlin data class,
// Java/C# record). C# almost never uses one: jellyfin declares 1,552 classes and
// 13 records, while 278 of those classes are property-only carriers — so the
// exemption saw nothing and 12 of that repo's 37 package-metrics findings were
// DTO, constant and attribute packages told to extract interfaces. Constructors
// are not behaviour (a record has one too) and nested types are not counted, so a
// class holding a nested handler stays a data holder.
// v172: MSBuild project files are PARSED rather than read by path. A
// ProjectReference becomes a module depends_on edge, so .NET's dependency unit —
// the assembly — is finally in the graph; before this, cycles and package_metrics
// judged .NET at directory granularity while MSBuild judged it at assembly
// granularity. PackageReference becomes a nuget dependency fact, and
// AssemblyName/TargetFramework/OutputType/IsTestProject/solution become module
// props. Project files of EVERY .NET language are read (.fsproj, .vbproj), which
// is what stops a claimed repository from being an empty one: Giraffe ships a
// .slnx and no .cs, so the extractor matched, claimed it and emitted zero facts.
// v173: Razor is read. A .razor component becomes a partial symbol that merges
// with its .razor.cs code-behind, carrying the markup's references — @onclick
// handlers, @bind targets, @if conditions, component tags, @inject types — so a
// member whose only caller is markup stops reading as dead. MudBlazor reported
// 5,749 orphans of 9,287 symbols before this. A .cshtml view emits a KindFileRef
// instead of a symbol, and ASP.NET tag helpers (asp-for="Prop") are read as
// references, which is how MVC views bind view-model members with no @ transition
// at all. @page becomes a UI route (type=page), never a server route.
// v174: XAML is read. An x:Class document becomes a partial symbol that merges
// with its .xaml.cs code-behind, carrying event handlers (Click="OnSave"), bound
// members ({Binding Path=Title}, {x:Bind}), converters and clr-namespace control
// tags — so a dependency property or view-model member whose only use is a
// binding stops reading as dead. Files reported 4,819 orphans, 15.9% of them
// XAML-only. A document with no x:Class emits a file_ref instead of inventing a
// class. Covers WPF, WinUI/UWP, MAUI and Avalonia (.axaml).
// v175: VB.NET is read, into the SAME fact set as C# so a VB class referencing a
// C# type resolves through one shared type index. Line-oriented: VB terminates
// every construct explicitly and has no maintained tree-sitter grammar. Types,
// members, Imports, Inherits/Implements, Handles clauses and complexity metrics.
// roslyn's VB compiler is 3,652 files and 6,644 of its C# orphans had callers
// only there. Also fixes a CASE-SENSITIVITY hole in the .NET test globs: .NET
// names those directories Test/ and Tests/, which the lowercase-only patterns
// never matched, so roslyn's 4,734 test files were indexed as production code.
// v176: F# is read — modules, types, members and module-level FREE FUNCTIONS,
// which no other .NET language has. dotnet/fsharp parsed 111 files of 10,519
// before this. Indentation-scoped: F# closes a scope by dedenting.
//
// Two fixes it forced. Free functions now enter the bare-call index alongside
// methods, without which every F#-to-F# call was dropped. And a module's
// `language` prop is now the dominant language of the files in it rather than a
// hardcoded "csharp" — the layers explainer gates on that prop, and a directory
// of .vb or .fs sources was claiming to be C#.
// v177: persistence. `storage` was ZERO in all fourteen .NET repos of the corpus,
// bitwarden-server and eShop included, both EF Core products. A DbContext becomes
// a storage fact; the types its DbSet<T> and IEntityTypeConfiguration<T> name
// become entities, with the physical table from ToTable("…"); Dapper's generic
// query methods and IMongoCollection<T> name their row types; a Migration
// subclass is recorded as one.
//
// EF Core entities carry NO ANNOTATION — Java can look for @Entity, a C# entity
// is a plain class — so an entity is named for the SYMBOL that declares it, after
// resolution, rather than for the directory that mentioned it.
// v178: outbound HTTP. role=client routes are emitted for HttpClient verb calls
// and Refit attributes, so a C# service is finally BOTH sides of a cross-repo
// edge rather than a route provider only.
//
// The path is rarely a literal at the call site — eShop holds a base URL in a
// field, builds the path by interpolation into a local, and passes the local — so
// a literal environment is resolved per member body, with type-level fields as
// the fallback. An interpolation hole becomes a path parameter rather than being
// dropped, which is what makes a client's items/{id} match a server template of
// the same shape. An absolute URL keeps only its path: under Aspire the host is a
// service NAME, not a hostname.
// v179: conventional MVC routing. A MapControllerRoute / MapAreaControllerRoute
// registration is READ, and its template — routinely a const field — resolved
// through the same literal environment the client scan builds, with areaName and
// the controller/action defaults substituted in. OrchardCore declares 288 verb
// attributes across 114 controllers and only 7 carry a [Route].
//
// A template still containing {controller}/{action}/{area} after substitution is
// NOT emitted: expanding it needs each controller's area, and a route at a literal
// /{area}/… would be a URL the application never serves. The count left generic is
// logged rather than silently absorbed.
// v180: DI registrations are references. A .NET app calls almost everything
// through an interface, and the only place the implementation is named is
// `services.AddScoped<IFoo, Foo>()` in a startup file — so without reading those,
// Foo has no inbound edge and reads as dead. 441 of bitwarden-server's 1,661
// orphan classes (27%) and 59 of eShop's 202 were named in a registration and
// nowhere else. A fix to the graph rather than to a confidence heuristic.
//
// v181: Scala. A fourth JVM language, and the first whose extractor must assume it
// does NOT own the repository: apache/spark holds 1,355 .java beside 6,275 .scala
// and apache/pekko 582, in the same packages, so jvmsrc's package index now reads
// .scala too and the Java/Kotlin extractors invalidate on it. Symbols, extends/with
// as implements, `new` as instantiates, and imports; call edges and complexity
// metrics are not in this version. Two decisions are load-bearing and measured
// rather than assumed. The grammar is pinned to tree-sitter-scala v0.24.1 — the
// newest ABI-14 release, since v0.25.0+ are ABI 15 and the vendored runtime rejects
// them SILENTLY, the C# failure mode. And the test globs are scoped to the sbt
// source set (`src/test`, two segments) rather than to a directory named `test`,
// because a one-segment glob deletes 183 production files across the benchmark
// corpus, 175 of them zio's own test library whose package is `zio.test`; the
// shared path matcher gained multi-segment directory prefixes for it.
//
// v182: Scala call graph, complexity metrics and the I/O closure. The load-bearing
// decision is what counts as a LOOP, because Scala spells iteration and effect
// sequencing the same way: `for (u <- users) yield load(u)` runs load once per user,
// `for (a <- fetchA; b <- fetchB(a)) yield b` runs fetchB exactly once, and the two
// are the same construct. Counting the second as a loop puts a per-iteration-I/O
// finding on every effectful method in the language. Measured over the corpus (8,119
// production files) rather than assumed: `for … yield` is 60.4% effect-typed and
// `for` without yield only 9.7%, so the `yield` keyword is the discriminator; the
// same split puts flatMap/fold (~49% effect) on the discounted side and
// foreach/map/filter/foldLeft on the scaling side. Ambiguous constructs raise
// loop_depth but not scaling_loop_depth, the discount Go and C# already use for
// constant-trip loops, so a finding is downgraded rather than fabricated or lost.
// Call resolution binds a receiver whose type the SOURCE declares (constructor and
// method parameters), which is what lets performs_io cross the constructor-injection
// boundary every Scala service is built on; an inferred or chained receiver stays a
// bare short name rather than a guessed one. Also classifies sbt's `project/` and
// Gradle's `buildSrc/` as tooling: both are build DEFINITIONS compiled as ordinary
// source, so every JVM extractor read them as production packages.
//
// v183: Scala routes, storage and outbound clients. Play's conf/routes (and its
// included *.routes) is read directly from disk like the OpenAPI and Symfony route
// configs — it has no extension, so no glob would admit it — and a sub-router's
// mount prefix is composed onto its paths UNLESS they already carry it segment-wise,
// which every included routes file in the corpus does and which composing blindly
// turned into /team/team. Pekko/Akka HTTP and http4s route trees are read from the
// AST, one route per verb a path block names.
//
// The recurring lesson is that Scala's DSL names are ordinary method names, so three
// passes are gated on the file importing the framework: `path(...)` produced routes
// from a metrics timer whose API is literally path(result).record(nanos); `get`/`post`
// would make every map lookup an HTTP call; and `topic` is a domain noun — a forum's
// closeTopic/hideTopic became seven phantom Kafka topics, which is not inert, because
// the linker turns a topic into cross-repo coupling by name ownership. SQL string
// literals are deliberately NOT read: the corpus contains a SQL engine whose 198
// literal-bearing files are grammar and planner fixtures, not storage it owns.
//
// Also fixes a non-determinism: Pekko verb selection scanned enclosing source text
// and iterated a Go map, so a route's method varied between runs on identical input.
//
// v184: Scala test references. Excluding test source sets left a production symbol
// whose only caller is a spec with no inbound edge at all, so it read as dead — a
// large class in Scala, where a library's public API is frequently exercised only
// from its own suite. One test_ref fact per file carries the outbound references and
// no symbols, so specs still never become dead-code candidates themselves. Assertion,
// matcher, mocking and spec-structure names are dropped, and a harness receiver
// disqualifies the BARE method name too: filtering only `Assert.equals` lets `equals`
// through, and production code declares `equals`, so the harness would vouch for a
// symbol no test exercises and suppress a real finding. 50-85% of a spec's references
// match a production symbol; the rest are library calls that match nothing.
//
// v185: walk anonymous-class bodies. handleInstanceExpression walked only the
// constructor arguments, so the body of `new: …` (Scala 3, braceless) and
// `new T { … }` was dropped whole — 1,817 such bodies across the corpus, carrying
// 5,673 declarations and 9,637 calls. An anonymous class is where Scala puts
// implementations, so this was the largest single cause of dead-code false
// positives: an extension method whose only call site sat inside such a body had no
// inbound edge at all and was reported at HIGH confidence.
//
// v186: a parenless member reference is an edge. Scala's uniform access principle
// means a parameterless method is invoked WITHOUT parentheses, so `xa.transaction`
// and `stream.union2` reach the grammar as field_expression — the same node as a
// field read — and treating only call_expression as a reference left every such
// method with no inbound edge. The same node also covers a value passed by name
// (`WebHook.Create`) and a method used as a value (`Form.apply`), which are
// references by any reading. The edge is emitted but NOT recorded as an in-loop
// call: a field read inside a loop is not per-iteration work in the sense the N+1
// heuristic means, and admitting every one would bury the real callees in the
// analyzer's evidence. Costs 24-34% more edges, which is what a whole category of
// reference is worth.
//
// v187: a combinator applied to an Option repeats at most once. The combinator NAME
// cannot distinguish iteration from an Option chain — `xs.foreach` and
// `xs.find(p).foreach` differ only in what they are applied to — so the receiver's
// trailing method is the evidence. Demoted to the discounted tier rather than
// dropped: the construct is still repetition-shaped, it just cannot scale with the
// input. This was the only confirmed analyze_performance false positive on the
// corpus; a servlet's `find{…}.foreach{…}` was reported O(n²) at high severity
// though neither combinator can run twice.
//
// v188: a trait is an abstraction only when it declares something abstract, and a
// case class is a data holder. Scala traits carry implementations and the idiom
// leans on it — a mixin with a self-type and a concrete body is the ordinary way to
// compose a service — so counting every trait as abstract read one corpus package of
// sixteen controller traits, whose bodies ARE the REST API and which declare nothing
// abstract between them, as A=1.00 and reported it "useless". The `abstract` prop is
// authoritative for package metrics and can demote as well as promote (the hook Ruby
// uses for namespace modules), so it is now declared explicitly either way. Separately
// a case class carries the data_holder marker, the same signal a Kotlin data class or
// a record gives, which stops "extract interfaces" being advised on a package that is
// mostly value carriers — one corpus package of 92 header types got exactly that.
//
// v189: Scala module facts carry the build module they compile into (jvm_module),
// derived from the path prefix before the first `src/` segment — the layout sbt,
// Mill, Maven and Gradle share, so no build file is parsed. The cycles explainer
// reads it: Scala imposes no package-level acyclicity WITHIN a module, so a cycle
// there is legal and compiles, while sbt and Maven both reject a circular
// dependency BETWEEN modules. Without the prop every Scala cycle was reported as
// something that "can cause initialization issues", which for the common case is
// untrue — the same over-claim the prop already prevents for C# and Rust. A
// single-module repository returns "." rather than "", because callers read "" as
// unattributed and that is the case where attribution matters most.
//
// v190: Dart and Flutter. Symbols, imports, call edges, complexity metrics and the
// io_direct/performs_io closure, plus four framework surfaces — Flutter widget roles,
// navigation routes, outbound HTTP call sites, and local/remote stores. Two decisions
// carry most of the weight. Every framework pass is gated on the FILE'S OWN IMPORTS,
// which Dart makes a language guarantee rather than a heuristic: imports are mandatory
// and there is no ambient namespace, so a file that has not imported go_router cannot
// be calling it — this is what makes it safe to match on names as short as `go`, `get`
// and `collection`, the trap that produced phantom Scala routes and topics. And
// navigation routes carry type "page", so routeindex.IsUIRoute keeps a Flutter screen
// out of the cross-repo server-route index and out of unused-routes: an app's
// `/users/:id` screen is not an endpoint anything can call, and indexing it beside its
// own backend's real `/users/:id` would manufacture an edge in the wrong direction.
// Module facts carry pub_package (registered in facts.CompilationUnitProps) because
// Dart permits circular imports between libraries outright — legal, compiling, and
// common — so a Dart cycle is a coupling signal and never a build-order defect.
// Generated Dart (.g.dart, .freezed.dart, .mocks.dart, .pb*.dart) produces nothing:
// it is the majority of files in a build_runner project and none of it is navigated.
// v191: gin routes in the Go extractor. Registrations (`r.GET`, the generic
// `r.Handle("GET", …)`, `Any`), `Group("/prefix")` mounts composed onto them, and
// `func(*gin.Context)` tagged http_handler so a route binds to the method serving it.
// Two decisions are measured rather than assumed. The group prefix is JOINED, not
// concatenated: gin spells a no-prefix group `Group("/")` and real code leans on it —
// ente's server opens seven — so concatenating turns every route beneath one into
// "//ping", a path nothing serves and no client route matches. And `Group` is
// recognised by its argument being a STRING LITERAL rather than by naming the
// framework, because chi declares a `Group` too with an entirely different meaning
// (`r.Group(func(r chi.Router){…})` takes a function and mounts nothing) — the shape
// discriminates them structurally. Verified on ente's server: 359 registrations
// outside test files, 359 routes extracted, no doubled separators, and its Flutter
// client goes from 167 unresolved call sites to 167 resolved.
// v192: the Dart package index is read from disk instead of from the engine's file
// list. `**/*.yaml` is in the default ignore globs, so a pubspec.yaml never reaches an
// extractor — 0 of appflowy's 4,114 walked files — and the index was therefore always
// EMPTY, silently and in three places at once: modules carried no pub_package (so every
// legal Dart cycle was reported as something that "can cause initialization issues"),
// the repo's own `package:` imports classified as external rather than internal (10,125
// internal edges missing on appflowy alone), and Flutter was never detected from the
// manifest. Same deliberate bypass the OpenAPI extractor and PHP's Symfony route config
// already make, for the reason the glob rule states: the globs suppress config and data
// noise, and a pubspec is the definition of the compilation unit.
//
// v192 also carries three corrections the corpus exposed and the fixtures could not,
// all of them guessed node kinds that silently matched nothing:
//   - cyclomatic complexity counted NO logical operators, because Dart models `&&` as
//     its own node kind rather than as a generic binary expression. Counted on the
//     OPERATOR node, which is exact — counting occurrences in the enclosing
//     expression's text would recount them at every nested level.
//   - the constant-trip loop discount never applied, so a literal-bounded
//     `for (var i = 0; i < 10; i++)` inflated scaling depth and turned an honest O(n)
//     into a fabricated O(n2). A C-style for and a for-in are the same node kind here
//     and are told apart by whether for_loop_parts holds a relational_expression.
//   - a bare call resolved to ANY unique short name, including a constant. immich
//     declares the enum constant LogLevel.severe and separately calls log.severe(...),
//     so 117 call sites bound to the constant and god-class reported it as a
//     high-fan-in symbol with 117 dependents. Calls now resolve only to callables.
//
// v193: four corrections the enterprise tools exposed on the Dart corpus, none of
// which the OSS explainers could see.
//   - recursion required only a matching short NAME, so `dispose()` calling
//     `controller.dispose()` counted as recursing. 64 false findings on one app, 63 of
//     the analyzer's 75. Now the receiver must be absent, `this`, or the bare name.
//   - calls inside a closure BODY were dropped entirely: the invocation is a direct
//     child sequence of the closure node, which the walk descended past without
//     scanning. Arrow closures are pervasive in Flutter, so functions plainly in use
//     were reported dead.
//   - dependency facts are named `<importer> -> <imported>`, the shared convention the
//     package-metrics explainer splits on. Naming only the target made every Dart edge
//     unrecoverable there: Ce was 0 for every package and average instability 0.00.
//   - symbols now carry a leading `declares` edge to their module, which is how that
//     explainer attributes a symbol to a package. A Dart class also declares its
//     members, so the first member name was being read as a package — 1,746 phantom
//     packages on drift against 199 real modules, the .NET failure in Dart's clothing.
//
// v194: TypeScript tsconfig `paths` entries with no `*` are honoured. The parser
// required a wildcard on BOTH sides and silently dropped the exact form — which is how
// a monorepo names a sibling package:
//
//	"@acme/common":   ["./packages/common/src/index.ts"]   <- dropped
//	"@acme/common/*": ["./packages/common/src/*"]          <- kept
//
// So a bare-specifier import matched nothing, was classified external, and its call edge
// fell back to the CALLER's directory — one phantom node per calling package, none of
// them the real symbol. `impact_analysis` and `traverse` therefore returned nothing for
// any symbol imported across packages, the single most useful query on a TS monorepo.
// The subpath form resolved correctly throughout, which is why a 72-repo corpus never
// caught it: the bug is invisible on a single-package repo.
//
// Measured before/after on excalidraw, supabase and bitwarden-clients; the exact match
// mode is carried on the alias rather than inferred, because a bare `@acme/common` used
// as a prefix would also swallow `@acme/common-utils`.
// v195: the Java and Ruby grammars move to their newest releases — tree-sitter-java
// v0.21.1-20240824 -> v0.23.5 and tree-sitter-ruby v0.21.1-20240818 -> v0.23.1. Both are
// still tree-sitter ABI 14, which is the ceiling the vendored go-tree-sitter runtime
// accepts; the C#, Python, Scala and Dart grammars are all held back or regenerated for
// exactly that reason, and probe_test.go in each of these two packages now guards the
// same trap here.
//
// One version covers both grammars deliberately. Each bump alone would invalidate every
// cached fact in the tree, so landing them separately would make users pay for a full
// re-extraction twice to arrive at the same graph.
//
// The bump is NOT visible in the goldens — all 37 fixture graphs are byte-identical
// before and after, and TestDeterminism passes on both. It is versioned anyway because
// the goldens only speak for the fixture corpus, while the grammar is what turns bytes
// into facts for every repo: two minor releases of grammar fixes can parse constructs the
// old parser shredded, and the extractor cache is keyed on cacheVersion plus the file
// hash alone. Without the bump an upgraded binary would keep serving facts its own parser
// never produced, and nothing downstream could tell.
// v196: the C, C++ and PHP grammars leave the 2024 pre-release pseudo-versions they were
// stuck on — tree-sitter-c v0.21.5-20240818 -> v0.23.6, tree-sitter-cpp v0.22.4-20240818
// -> v0.23.4, tree-sitter-php v0.22.9-20240819 -> v0.23.12. Roughly two years of upstream
// grammar fixes each.
//
// They were not stuck for a good reason. Every one of these grammars has since been
// regenerated at tree-sitter ABI 15, which the vendored runtime refuses, so the only
// version ever offered was the unusable one and the pins simply never moved. The bounds
// in .github/dependabot.yml now cap each grammar at its last ABI-14 release, which is what
// made these three upgrades visible at all.
//
// Grouped into one version for the same reason as v195: any grammar change invalidates
// every cached fact, so landing three separately would charge users three full
// re-extractions to reach one graph.
//
// As with v195 the goldens do not move — all 37 fixture graphs are byte-identical and
// TestDeterminism passes. The bump is not a formality: the cache is keyed on cacheVersion
// plus the file hash alone, so without it an upgraded binary would keep serving facts its
// own parser never produced. What the goldens cannot check is the rest of the world, so
// probe_test.go in cppextractor and phpextractor now pins every node kind the walkers
// dispatch on (35 shared C/C++, 17 C++-only, 1 C-only, 38 PHP) — a renamed kind is the
// failure a two-year grammar jump actually causes, and it degrades extraction without
// erroring.
// v197: Rails route extraction stops being a single-file affair.
//
// Three defects, one root cause — the extractor read `config/routes.rb` and treated it
// as the route table, when in Rails it is only the entry point to one:
//
//   - Route-file discovery matched the repository root plus a packwerk `packages/*`
//     pattern and nothing else. solidus is six mountable engines with NO root config/
//     at all, so it reported ZERO Rails routes while declaring 195; discourse's 25
//     plugin route files (386 declarations) and GitLab's 38 ee/config/routes files
//     (451) were never opened either. The rule is now shape-based — any
//     `<dir>/config/routes.rb` or `.rb` below a `config/routes/` directory, at any
//     depth — minus generator templates and dummy apps, which look identical and are
//     served by nobody.
//   - `mount` was not implemented at all, in a corpus containing 23 mount sites. An
//     engine's whole route table is served below its mount path, so the mounted
//     constant is now resolved to the directory that owns it (by reading the
//     `lib/**/engine.rb` beside each engine route file) and that file is parsed under
//     the mount prefix. Same interprocedural prefix-composition shape as Go v125,
//     Axum v130 and FastAPI v133.
//   - Routes carried a handler only when written with an explicit `to:`, so every
//     `resources` declaration — the majority of Rails routes — produced an isolated
//     graph node. The controller is now derived from the enclosing module namespace
//     and the resource name, and each route carries a `handled_by` edge to the real
//     controller-action symbol. Without that edge, impact analysis from a controller
//     could not reach the endpoints it serves, and a controller reached only through
//     the route table read as dead code.
//
// Also: `concern`/`concerns` (a concern serves nothing where it is DEFINED and
// everything where it is referenced — the previous default-case descent got this
// exactly backwards), the `controller do` block form, and Rails detection for
// engine-only repositories, which have neither of the two root markers.
//
// A fourth defect found while measuring the first three: the route walker iterated only
// direct `call` children, so any route inside plain Ruby control flow was skipped. A
// route file is Ruby and real ones are full of conditionals — GitLab guards whole files
// with `unless @organization_scoped_routes`, solidus wraps its admin routes in `if
// SolidusSupport.admin_available?`, and Rails' own activestorage route file is a `draw`
// block closed by an `if` MODIFIER. Five route files across the corpus parsed cleanly
// and produced nothing, which is indistinguishable from a file with no routes. Both
// branches of a conditional are now walked; which one Rails takes depends on runtime
// configuration the extractor cannot see.
//
// A fifth: the hash-rocket route form `get 'path' => 'ctrl#action'` puts the handler in
// the pair's VALUE rather than in a `to:` keyword. Discourse and lobsters write nearly
// every route that way, so reading only `to:` left thousands of routes handler-less even
// after the derivation above.
//
// A sixth, found the same way: `namespace`, `resources` and `resource` accept a symbol
// OR a string, and only the symbol form was read. `namespace "recaptcha"` made its whole
// block invisible, taking every route inside it along — four openproject module route
// files declared 15 routes and produced none.
//
// Unrelated to the extractor but found by the same measurement: the ember-octane LAYER
// pattern claimed the bare path segment `lib` for its level-0 util layer. discourse is a
// Rails backend beside an Ember frontend, the Ember pattern wins the repo on confidence,
// and layer matching is by path segment with no notion of language — so every Ruby
// `lib/` and `plugins/*/lib/*` directory became the innermost layer and each model or
// service it legitimately called became a violation. 397 of discourse's 426 reported
// violations were that; removing `lib` takes it to 27. It is wrong on Ember's own terms
// too: Octane puts utilities in `app/utils/`, while `lib/` holds in-repo addons.
//
// Classes also now carry a `rails_component` prop — job, mailer, channel, policy,
// controller, model, component, concern — derived from the superclass or an included
// module first and the directory only as a fallback, because `< ApplicationJob` is what
// Rails dispatches on while `app/services` is a convention with no framework meaning.
// And `db/migrate` and `lib/tasks` are classified as TOOLING rather than production: a
// migration is a one-shot script nothing references by design, so calling it production
// code made every migration in a large Rails app a dead-code candidate.
//
// And a second framework: GRAPE, which had no extractor at all. GitLab's entire v4 REST
// API — 1,033 files, ~1,530 verb sites under 382 `resource` and 318 `namespace` blocks —
// was invisible, reached from Rails through one `mount ::API::API => '/'`. Grape is
// identified by transitive inheritance rather than by a route file (GitLab has exactly
// ONE class inheriting Grape directly and a thousand inheriting that), so the class set
// is computed as a closure over the `superclass` props the AST pass already emits — no
// extra I/O on a repository containing no Grape — and only the surviving files are
// re-parsed for their route bodies. Composition is class-to-class via `mount`, so a
// route's URL is assembled from a prefix chain that lives in other files.
//
// The goldens move: ruby_sample's 13 route facts each gain a handler prop and a
// handled_by relation. No route is added or lost in the fixture, which is the point —
// the fixture is a single-file application, the shape that already worked.
// v198: the TS extractor composes Express sub-router mounts ACROSS FILES, the last
// of the major frameworks still resolving mounts only within one file.
//
// serverroutes.go emits a route only when the mount is written in the same file as
// the router, and deliberately emits NOTHING otherwise: `router.post('/login')` in a
// module mounted at '/webhooks' elsewhere serves '/webhooks/login', and the fragment
// would be a wrong fact that can false-match another repo's route. Correct, and also
// silent on the layout every Express service uses — routes in `src/api/*.ts`, the
// `app.use('/api', router)` in `src/server.ts`. A four-route service split that way
// contributed zero route facts, which reads as a backend that serves nothing.
//
// tsextractor/routermount.go adds the repo-wide half, the same shape as Go v125,
// Axum v130, FastAPI v133 and Rails v197: each file reports its routers, the routes
// held back on them, its mounts, and its imports/exports resolved to files; a
// fixpoint then propagates prefixes outward from the application roots. It resolves
// ESM and CommonJS, renamed named exports, a router returned by a factory
// (`app.use('/api', routes())`), and mounts nested several files deep; a router
// mounted at N prefixes emits its routes once per prefix. Composed routes carry
// `mount_composed=true`. Everything unresolvable — a non-literal prefix, an external
// module, a router nothing mounts — still emits nothing, so the pass can add a route
// or correct its path but never invent one.
//
// Two fixes fall out of the same work. serverroutes.go now requires a mount's PARENT
// to be mounted before it composes: `apiRouter.use('/orders', orders)` in a file that
// does not itself mount apiRouter used to emit the fragment '/orders/:id' for a route
// really serving '/api/orders/:id' — the exact wrong-fact case the pass exists to
// avoid, reached through the same-file path. And an import written WITH an extension
// (`./orders.js`, which TypeScript's nodenext resolution makes mandatory) now
// resolves to the `.ts` file it names, where before it resolved to nothing.
//
// The ts_express_multirepo golden gains the two '/webhooks/login' routes it had been
// suppressing, and the consumer's call to that path stops being an unresolved edge:
// cross-repo endpoint count 2 → 3, http_client coverage resolved 3 → 4. Cached
// TypeScript/JavaScript snapshots must re-extract.
// v199: Ruby reads db/structure.sql when present — the database's own account of the
// schema, which model-derived storage facts can only infer. Each pg_dump CREATE TABLE
// yields a storage fact (or, for a table an ActiveRecord/Sequel model already claims,
// a census folded onto the model's existing fact — one table, one storage identity)
// carrying sorted `columns` and single-column `fk_constraints` ("column->reftable")
// props, which is what lets a declared require-rule verdict schema discipline (every
// company_id column carries its companies FK) from measured facts. Line/regex-based on
// the pg_dump shapes only; composite FKs and unrecognized lines are skipped, never
// guessed.
// v200: Stimulus markup bindings become named facts. A `data-controller="x"` or
// `data-action="click->x#y"` attribute in an .html.erb view emits one dependency-style
// fact per declared controller identifier ("stimulus-binding: <file> -> <x>", with a
// `binding` prop naming the declaring attributes) at resolution_level
// "markup-declared" — the honest level: the binding is stated in markup, not resolved
// through code. The fact links to app/javascript/controllers/<x>_controller.(js|ts)
// only when that conventional file exists; otherwise it stays name-only. Identifiers
// that are not plain Stimulus tokens (ERB interpolations) declare nothing — fail
// closed, never a guessed edge.
// v201: finding 0007's next markup slice, fail-closed at every shape. Literal Turbo
// frame ids (`turbo_frame_tag :post_1`, `data-turbo-frame="results"`) in view
// templates become dependency facts named "turbo-frame: <file> -> <id>" at
// markup-declared — the frame id is an identity two markup sites share, so it is
// recorded without resolution; dom_id calls, interpolation and the reserved `_top`
// target emit nothing. Model-side `broadcasts_to` with a literal symbol/string
// stream becomes "broadcast: <Model> -> <stream>" at literal-declared; the common
// lambda form computes its stream per record at runtime and emits nothing. And the
// TS extractor tags the static targets/values fields it already parses on
// conventionally-placed Stimulus controllers with classification props
// (framework=stimulus, stimulus_static=targets|values) — props only, on symbols
// that already exist, so a consumer can finally ask which controllers declare
// which magic accessors.
// v202: importmap-rails apps are detected as JavaScript projects. The TS extractor
// claimed every .js file (its FileOwner glob) but Detect knew only package.json and
// tsconfig shapes, so a Rails app whose pins live in config/importmap.rb — which
// ships no package.json at all — never ran the extractor: on the census that was
// 74 of the 8-repo sample's 100 skipped-with-cause files (once-campfire), every one
// of them a claimed, parseable, unparsed source file. config/importmap.rb presence
// now switches the extractor on; vendored minified bundles under vendor/javascript
// are still skipped by the existing minified gate, which is the honest account.
// v203: the rest of the view-composition surface, fail-closed at every shape. A
// hand-written `<turbo-frame id="composer">` element declares its frame id exactly
// as turbo_frame_tag does — it is the helper's rendered output, and the shape a
// helper-free view writes — so it now emits the same "turbo-frame:" fact; an id
// carrying ERB still fails the id gate. And a literal render target (`render
// "accounts/help_contact"`, quoted, with or without partial:) becomes a dependency
// fact "render: <view> -> <target>" at literal-declared, linked to the partial file
// only when Rails' underscore lookup finds it on disk — `render @post`,
// interpolation and variables emit nothing, so view-to-view composition enters the
// graph without a single guessed edge.
// v204: CommonJS export assignments declare symbols. `exports.name = function` and
// `module.exports.name = function` are the whole public surface of a classic Node
// module, and no declaration-shaped case ever fired on them — an Express
// controller written that way emitted nothing, which the census surfaced as
// "claimed by typescript, no facts emitted". The member-assignment-of-a-function
// shape now yields an exported function symbol; plain values, re-exported
// identifiers and whole-object `module.exports = {…}` still emit nothing, because
// there is no member name to carry or no declaration to classify without guessing.
// v205: Go interface methods declare symbols. An interface declaration's named
// methods each emit a symbol fact (pkgDir.Iface.Method, symbol_kind method,
// exported per the method name's own Go case, receiver carrying the interface
// name) beside the interface fact that was already emitted. The constraints
// evaluator resolves edge targets by exact fact name, fail closed, and a call
// through an interface value targets exactly that name — so a declared forbid
// rule over a dependency visibly in the source yielded zero verdicts (finding
// 0009, gin's c.engine.HTMLRender.Instance). The declaration is measured, not
// guessed: embedded interfaces expand nothing, and no edge to an implementation
// is fabricated. TS interfaces share the missing-member shape but not the
// defect: without type inference the TS extractor never resolves a call target
// to dir.Iface.method, so emitting the members would add facts no edge can
// ground on. Ruby has no interface construct — a module's methods are real
// definitions and already emit symbols.
// v206: three census-named vocabulary gaps closed. The TS extractor claims and
// parses .mjs — the file is the same ESM the extractor already reads in .js,
// only the extension differed, so a Node project's native-ESM half was
// excluded-by-kind — and .mjs joins the module-resolution extension order so
// an extensionless import can land on it. Jbuilder views (.jbuilder) go
// through the Ruby template reference pass with the whole file as the Ruby
// region: a Jbuilder template IS plain Ruby (the json builder DSL), so helpers
// and decorators called only from a JSON view stop reading as dead, while the
// reference-only shape keeps views out of the symbol set. And the Ruby
// extractor's FileOwner now claims what its Extract already reads — ERB/Slim/
// HAML templates and Jbuilder views — which both moves those files out of the
// census's excluded-by-kind bucket (they were parsed while reading as a
// vocabulary gap) and fixes a real cache defect: a template edit did not
// invalidate the extractor's cache key even though its facts carry the
// template's references.
//
// v207: TypeScript class members carry their decorators, and get accessors become
// their own symbol kind. Every decorated class member (method, getter, field) and
// every decorated class gains a `decorators` prop — the sorted, deduped decorator
// names with arguments stripped (`cached`, `tracked`, `action`, `service`,
// `Controller`, …), space-joined in the set-valued string form the constraint
// evaluator's prop containment and the prop-implication miner both read (the
// columns/fk_constraints precedent) — read from the same nodes the route/service
// passes already walk, so a convention like "expensive getters carry @cached"
// becomes a mechanically checkable prop instead of prose. A `get` accessor emits
// symbol_kind getter (a new vocabulary value beside function/method; consumers
// that treated methods as callable members treat getters the same) with a
// getter_calls prop counting its distinct outgoing call edges — emitted even at
// 0, so measured-cheap and unmeasured never look the same. Set accessors stay
// methods: only the read path is a getter. Template read fan-in is deliberately
// NOT emitted — no template->member edge exists to derive it from (the .hbs
// scanner refuses bare {{name}} as ambiguous, and strict-mode .gts tokens
// resolve against imports only), and a guessed fan-in is worse than an absent
// one.
//
// v208: a Rails namespace's declared table_name_prefix corrects the models nested
// under it. `def self.table_name_prefix` on a module records its literal on that
// module's symbol fact (a plain string only — an interpolated or computed prefix
// states nothing), and a whole-repo pass prepends it to the table of every model
// storage fact whose root namespace declares one and whose table_source is
// derived. A declared table is left exactly as the source states it: Rails does
// not prefix a `self.table_name`, so prefixing one would replace a stated fact
// with a derived guess. The correction runs before the structure.sql fold, so the
// dump's column census lands on the model that reads the prefixed relation rather
// than on whichever model the unprefixed name collided with.
//
// The same version carries finding 0007's method-level residual. A Stimulus
// data-action no longer loses the method after the `#`: the binding fact carries
// the sorted `stimulus_handlers` set the view invokes on that controller (action
// options like `:prevent` are not part of a method name), and the new
// stimulus-resolver binder grounds each one on the member the controller file
// declares, reporting the rest as `stimulus_unresolved` beside a
// stimulus:actions coverage fact. Nothing is derived from a class name — an
// identifier that grounded no file grounds no handler either. The controller
// file itself now also resolves outside app/javascript/controllers: the
// conventional root wins outright, and failing it the single file in the tree
// whose path ends with the identifier's relative path grounds it, so an app
// registering controllers from app/components stops being name-only. Two
// candidates are an ambiguity and ground nothing.
//
// And the TypeScript gRPC stub index grows the ambiguity guard its Go sibling
// has carried since finding 0003. Both of its keys are short names, so a service
// declared in two proto packages collides; the name is now dropped the moment a
// service with a DIFFERING fully-qualified name claims it, stickily, and the
// conventional "<Service>Client" / "<Service>" names go through the same gate so
// a derived name cannot put back what a collision dropped. Re-registration under
// the same fq is not a collision — a split _pb/_connect pair, a barrel
// re-export and a checked-in dist/ copy all do it — so no edge that resolves
// today stops resolving. Emitting nothing is the whole point: an edge to one of
// two API versions is wrong half the time, and the ambiguity is not published as
// a fact property, which is the settled answer on the Go side.
// v209: the Rails default schema dump joins the SQL one. db/schema.rb is read
// into exactly the census db/structure.sql already produces — the sorted
// `columns` set and the sorted `from_column->to_table` `fk_constraints` set,
// through the same fold onto whichever model claims the table — so a constraint
// written against either prop verdicts identically whichever format a project
// keeps, and the half of the Rails world that never opted into structure.sql
// stops producing no schema facts at all. Where both files exist structure.sql
// wins outright and schema.rb is not read: opting into the SQL format is what
// makes it the authoritative dump, and one database read twice would fold two
// censuses onto one storage identity. The reader is a bounded line parser
// rather than a Ruby grammar for the reason the pg_dump one is not a SQL
// grammar — SchemaDumper writes one statement per line in a handful of stable
// shapes, and a line outside them contributes nothing. The implicit primary key
// is synthesized (`id`, the declared `primary_key:`, or none under `id: false`)
// because it is a column the SQL dump would have written out. An
// add_foreign_key without an explicit `column:` does not invent the name
// ActiveSupport's inflector would derive: it CHOOSES the single `<stem>_id`
// column the table declares that the referenced table is a plural of, and
// states nothing where none or several match — the silence a composite key
// already gets on the SQL side.
//
// v210: a JavaScript class says which base class it extends, and which module
// that name came from. The class fact carries `superclass` — the identifier as
// written, one level, the same meaning rubyextractor gives the prop — and
// `superclass_module`, read from the file's own import table. The second prop is
// what JavaScript needs and Ruby does not: a Ruby superclass token is a globally
// resolvable constant, while a JavaScript one is bound by an import, so the bare
// `Controller` is @hotwired/stimulus' base class on 150 of one production Ember
// frontend's classes and @ember/controller's on 259 others, and a prop carrying
// only the identifier fuses two unrelated hierarchies. The module is the same
// string the file's own dependency fact already records as its imports target —
// the specifier for a package, the repo-relative path for a file, resolved through
// tsconfig aliases where the project declares them — and it is never derived
// from the identifier's spelling or the file's location: a base class the file
// declares itself or a global like Error or HTMLElement carries the name and no
// module at all.
//
// Only an identifier names a base class. `extends Base<T>` is one (the type
// arguments are applied to the base, not a second reading of it), while
// `extends Service.extend(Mixin)`, `extends Turbo.navigator.view.snapshot.
// constructor`, a ternary, a subscript and `extends new Factory()` reach their
// base through a value the source never states, so they emit nothing rather than
// name the mixin factory or the namespace object — the seven such classes in
// that frontend are exactly the forms where a nearest-identifier answer
// would have been wrong. No inheritance relation accompanies the props: the
// identifier alone is not a symbol identity when a repository writes the same
// `Controller` 409 times against two different base classes, and the local name a
// default or aliased import binds is not the name the exporting file declares, so
// an edge built from either would be a resolution nothing measured. The Ember
// component/service/model classifier now reads its heritage through the same
// single reader, and .vue and .svelte script blocks resolve theirs through the
// same import table.
// v211: NOT an extractor change — the first entry here that is not. Owner resolution
// wires a Ruby class to its instance methods ("Owner#method"), which no split on the
// last "." ever reached: 23,127 has_method edges appear on the monolith out of the
// same facts, and the two outlier explainers stop counting a type's own methods as
// calls out of it. facts.jsonl is byte-identical across the change (cmp, monolith and
// a third repository in this estate), so nothing cached is stale — but a baseline
// pinned by a v210 build and graded by this one reports 30 moved findings over an
// unedited tree, and without a bump prints "PASS — no architectural change" while
// doing it. The constant is the provenance marker as well as the cache key; this line
// is what widening it costs.
// v212: a TypeScript constructor is a fact. The member walk skipped `#`-private
// members and `constructor` in one condition, and the two are not alike: a private
// member has no callers to measure, while a constructor runs on every instantiation
// and what it calls is the whole of "this class fetches when it is built". Measured
// on a large Ember application, 323 constructors, 306 of which call something, and
// the finding count did not move at all — 503 before and after, with no finding
// naming a constructor, so the dead-symbol reasoning does not mistake a member
// invoked by `new` for an uncalled one. It is bumped on the provenance argument the
// header states rather than on cache staleness: a baseline pinned by a v211 build
// must not grade a tree that now carries constructors as unchanged.
// v213: a TypeScript method records the fields it assigns on itself, as the Ruby
// extractor already did. `this.args.user.name = x` records `args` — the outermost
// property after `this`, because that is what a convention speaks about and the
// path beyond it varies per call site without changing the answer. Only `this` is
// followed: an assignment to a local or to another object is not a claim about the
// member's own state. It is what makes "data flows down and actions flow up"
// enforceable — 212 methods on a large Ember application write through their own
// arguments — and the finding count did not move, 503 before and after.
// v214: a TypeScript member records whether it declares a parameter at all. A
// modifier is handed the element it is attached to, so a modifier declaring no
// parameter is not modifying anything — it is a side effect fired by render,
// which is the convention the prop exists to make selectable. The answer is
// "yes"/"no" on every member rather than a prop present only when true, because
// a rule matches a VALUE and a prop that is absent on the compliant half would
// select nobody to verdict. A rest parameter counts as one: the member still
// receives what it is handed. Measured on a large Ember application, 21,689
// members carry it, 6,341 of them declaring parameters, and the finding count
// did not move — 503 before and after. It is bumped on the provenance argument
// the header states rather than on cache staleness: a baseline pinned by a v213
// build must not grade a tree whose members now carry this prop as unchanged.
// v215: takes_parameters reaches the module-level function symbols it always
// meant to cover. v214 emitted it only from the class-member walk, so the
// dominant Ember modifier form — `export default modifier((element, ...) => ...)`
// at module scope — carried no answer at all, and a rule demanding "yes" read
// the silence as a breach rather than as an unmeasured member. Measured on a
// large Ember application, all eight members such a rule named were
// module-level modifiers that do take their element: 8 false verdicts, 0 true
// ones. The prop is now emitted wherever a callable symbol is, function
// declarations and arrow-bound consts included, which takes the estate from
// 21,689 members carrying it to 22,963 and drops those eight verdicts to zero.
// Absence stops being ambiguous for this prop, which is what the rule form
// needs: it cannot tell "measured, declares none" from "never looked".
// v216: the hash-rocket mount form whose key builds a Rack app inline names its
// app again. `mount Flipper::UI.app(Flipper) => "/admin/flipper"` reaches its
// constant through a call, which parseMount unwraps on the `at:` side and required
// to be a bare constant on the key side — so the declaration produced no constant,
// and a mount with no constant is dropped entirely, path and all. One route on the
// monolith (/admin/flipper) vanished this way, which is how the shape was found:
// the previous reader here took the pair's VALUE without inspecting its key, so
// the upgrade to upstream's constant-aware reader lost a form it had covered.
// Reading the receiver is the same rule the `at:` branch already applies, so no
// new guess enters: a key that names nothing resolvable still mounts nothing.
// v217: a Rails route names the controller Rails names, on the rules Rails
// actually uses rather than one of them everywhere. `Resource#controller` is
// `options[:controller] || @name`, so a plural `resources` takes its name VERBATIM;
// `SingletonResource#controller` is `options[:controller] || plural`, so only the
// singular pluralizes. Applying the singular rule to both turned every plural name
// that is not the pluralization of its singular into a controller no application
// has: the monolith declares `resources :meeting_self_schedule` and was reported as
// served from `meeting_self_schedules`, while the file on disk is
// `meeting_self_schedule_controller.rb`.
//
// The pluralization the singular rule needs is ActiveSupport's, which knows the
// irregulars — `resource :person` is served by people — and this extractor's
// inflector answers persons. So a singular resource that does not name its
// controller now gets NO handler, which is the refusal this file has always made
// here and the reason it never grew a pluralize-for-Rails rule. A verb inside such
// a block declines with it rather than inheriting the enclosing resource's
// controller, which serves different routes.
//
// A verb may also name its own controller, and that name wins over the enclosing
// one: map_match reads `controller:` off the call and only then falls back with
// `controller ||= @scope[:controller]`. Reading `action:` while leaving that option
// unread is worse than reading neither, because the route then resolves to the
// controller enclosing it — one that exists and does not serve it. The monolith
// writes that shape 36 times in one route table.
//
// The namespace is composed where the ROUTE is created, not where the resource is
// declared — `Mapping.build` captures `scope[:module]` at the route site and
// `add_controller_module` joins it there — so a `scope module:` entered between a
// `resources` declaration and a verb inside its block belongs to that verb. The
// scope carries the bare controller and every route site composes for itself, which
// puts the `controller ... do` block form on the same rule. add_controller_module
// has one exception and it is now honoured: a controller written with a leading
// slash is stripped of the slash and NOT composed.
//
// Measured on the monolith at f97ae49, against the binary this branch forked from:
// routes with no handler 250 -> 210, routes whose handler names a controller file
// that EXISTS 3,482 -> 3,531, routes whose handler names one that does NOT 6 -> 14.
// No route moved from having no handler to having a wrong one, and none moved from
// a controller that exists to one that does not; the 14 are the 5 that were already
// there, plus 9 the upstream 0.3.18 reader newly reads inside `Avo::Engine.routes.draw`
// and one of the original 6 now fixed. Upstream 0.3.18 alone puts that count at 57,
// so what this changelog entry describes removes 43 of the 51 it added. Route
// handlers naming an action that is not a known symbol: 1,762 before, 1,781 on the
// align, 1,662 here — fewer than either.
//
// The bump is the PROVENANCE argument in the header, not the cache one. The cache
// argument does not hold: buildIdentity mixes the executable's size and mtime into
// every entry, so a cache written by a different binary is discarded whether or not
// this constant moves, and an earlier draft of this entry claimed otherwise. What
// does not happen without a bump is everything keyed on ExtractorVersion — `enola
// check` compares it to decide whether a baseline is comparable, and every locally
// built binary reports the same "dev" EnolaVersion, so this constant is the only
// signal that 2,533 route->action edges appeared and 156 were withdrawn; and append
// mode discards prior state on it, without which a multi-repo union carries repos
// extracted under the old derivation and labels them current.
//
// benchmarks/rails-controller-derivation scores all of it, expanded through
// ActionDispatch::Routing::RouteSet on actionpack 8.1.3 and 8.1.1, which agreed,
// rather than written from memory. The route cases that existed before scored
// filters and nesting only, so every one of these derivations could be wrong while
// the suite read 149/149 — which is what happened.
// v218: four more constructs Rails reads to answer the same question. `scope
// controller:` is the one construct other than the `controller ... do` block that
// writes the @scope[:controller] a verb falls back to (merge_controller_scope keeps
// the child; map_match's `controller ||= @scope[:controller]` reads it), and leaving
// it unread did not leave the routes inside without a controller — the search walked
// outward to the enclosing resource and named one that exists and serves entirely
// different routes. The leading-slash escape now applies to the controller Rails
// splits out of a `to:` string as well as to a `controller:` option, because
// add_controller_module is the same function on both paths; honouring it on one
// spelling and not the other also joined the module onto a name still carrying its
// slash. Options are matched in BOTH of Ruby's hash spellings: a hash-rocket key's
// text carries a LEADING colon, so trimming a trailing one saw `controller: "x"` and
// missed `:controller => "x"`, `:on => :collection`, `:via => [...]` and every other
// option written that way. And get_to_from_path's shorthand is implemented: a
// multi-segment String path that names no endpoint of its own IS the endpoint, and
// the name it derives is handed on as the `to:`, so it outranks the enclosing
// controller rather than deferring to it.
//
// Measured on the monolith at f97ae49, challenger against current: routes with no
// handler 1,306 -> 1,306, routes whose handler names a controller file that EXISTS
// 3,531 -> 3,536, routes whose handler names one that does NOT 30 -> 31. No route
// moved from having no handler to having a wrong one. The one route that moved into
// the third column is /companies/:company_id/integrations/widgets, declared
// `get "/integrations/widgets", as: :integration_widgets` inside `namespace :app`:
// RouteSet expands it to app/integrations#widgets, this repository contains no
// app/controllers/app/integrations_controller.rb, and the answer it replaced named
// an action with a slash in it that no controller defines. 27 routes over the four
// `scope controller:` sites now name the controller Rails serves them from — 21 of
// them previously named app/companies or app/api/companies, which exist and serve
// other routes — and route handled_by edges resolving to a symbol the graph holds
// go 2,289 -> 2,315.
//
// The bump is the PROVENANCE argument in the header, not the cache one, for the same
// reason v217's was: buildIdentity already mixes the executable into every entry, so
// a cache written by a different binary is discarded either way, while
// WarnVersionMismatch and append mode's discard both key on ExtractorVersion — and
// without a bump a baseline pinned by a v217 build grades this one's 47 moved route
// facts as no architectural change at all.
//
// benchmarks/rails-controller-derivation scores each of the four, expanded through
// ActionDispatch::Routing::RouteSet on actionpack 8.1.3 and again on 8.1.1, which
// agreed line for line.
// v219: two Ruby method facts for the query-loops reader, both measured after
// a reviewer rejected two of the first sixteen findings on the monolith.
// `preloads` names every association handed to includes / preload / eager_load
// in the body (symbols, hash keys and values), so an association read on the
// elements of a preloaded relation stops reading as a query per element
// (CannedResponsesQuery#resolve). `unpersisted_locals` names the locals in
// local_types whose typing call was `new`, so association reads on a record
// that was never saved stop reading as queries while writes on it still do
// (BlockLayoutsController#mock_company). Recorded, not resolved: the extractor
// states what the method preloaded and how it typed a local, and the
// explainer joins.
// v220: the query-loops reader follows the relation to where it was built.
// Block bindings carry the receiver chain with arguments dropped and locals
// spliced (`user=Current.company.users.allowed_to_login.preload`), scope facts
// carry `model` and the associations their lambda preloads, method facts carry
// `params` and a `batch_loader` marker. The explainer resolves the chain back
// to its association or constant, joins preloads stated by scopes on that model
// and by same-class methods, reports name-only typing at half confidence, and
// stays quiet inside BatchLoader bodies. Measured on the monolith and the
// sibling branch that first rejected the reader's blind spots.
// v221: a block binding is recorded for a constant or namespaced receiver too
// (`Company.find_each do |company|`, `Billing::Invoice.in_batches`), so the
// query-loops reader, which already types a chain from the model at its base,
// hears the most Rails way to walk a table. A constant that is not a model
// resolves to nothing and stays silent.
// v222: two more references the Ruby extractor states. A symbol-to-proc block
// argument (`each(&:destroy_with_publication!)`) records a call to the symbol's
// method; the class-body DSL that names methods by symbol folds in beside the
// callbacks: `field`, `helper_method`, `alias_method`'s old name,
// `rescue_from ... with:`, and the `if:`/`unless:` symbol options of
// callbacks and validations. Both closed false "dead" readings in the
// dead-methods explainer's prototype on the monolith.
// v223: repo-relative fact paths are forward-slash on every host. They used to
// carry the host separator, because the walker handed extractors what
// filepath.Rel returned and the extractors built on it with path/filepath, whose
// output is host-flavoured — so on Windows a module was named `src\lib` while the
// import targets that had to match it, read out of source text, were
// forward-slash. Nothing errored: module resolution simply stopped matching, and
// a declared layer order reported itself in force at confidence 1.00 while
// classifying zero modules (issue #242). Paths are now normalised at the walker,
// built with internal/factpath, and backstopped in Store.Add.
//
// The bump matters on Windows and only there, which is exactly why it is easy to
// forget: a Windows user upgrading into this build has a cache keyed by the old
// version whose entries hold backslash paths, and reusing one would serve the bug
// this release fixes from a binary that no longer contains it. Upstream shipped
// this change as its v216 in 0.4.2; this channel had already spent v216 through
// v222, so the same behaviour change takes the next free number here.
// v224: a class owns the members it mixed in. The mixin-owner binder follows
// each literal include, extend or prepend to the module fact of the same name
// and writes has_method relations from the includer to the module's members,
// recording each projected member and its mixin kind on the includer. Ownership
// moves findings (dead-methods surfaces, god-class fan-in through has_method,
// constraint member sets), so the version moves with it.
// v225: where a framework enters the code is a fact. The framework-roots
// binder sets root on Rails routes and the actions they resolve to, and on the
// methods a framework invokes on a class the store ties to it (job perform,
// mailer actions, channel hooks, migration steps, methods a class body names
// as callbacks), then walks calls from every root and sets reached_from on
// what it reaches. Entry points and dead-methods read the props.
// v226: every markdown file in scope is a source. mdintent detects any
// markdown tree and, for a file declaring no intent, emits a document symbol,
// a section symbol per heading and a names relation per link that resolves on
// disk, counting the links that do not on its extraction fact.
// v227: a client path that reaches the call through a method parameter is
// derived from the literals the method's callers pass (one hop, same file),
// marked derived=parameter, with the non-literal and ambiguous cases counted
// on the ruby:http-client extraction fact.
// v228: forbid_name, the negative of require_name: a component's members must
// not match a bounded pattern, optionally judged on exported members only.
// A new rule form compiles into a new intent fact shape.
// v229: Ruby records what it constructs. `new` on a literal constant emits an
// instantiates relation from the calling member to the class, and a
// construction immediately sent a message names the ceremony under
// one_shot_call, from the tree-sitter extractor and the Prism provider alike.
// v230: a fact carries the span its extractor measured (end line, start and
// end column beside the start line), evidence carries the span of the fact it
// names, and check prints the offending line with the span underlined.
// v231: a provider's facts pass the repository's ignore globs. A provider
// walks the tree itself and cannot know the configuration, so a vendored tree
// the extractors never read was entering the graph through the seam; the drop
// is counted on the provider's census.
// v232: the module layer has the edges its symbols imply. A post-link binder
// rolls every resolved call, dependency and instantiation up to the modules
// declaring the two symbols and emits a weighted dependency fact for the
// pairs no extractor connected, so the readings that walk modules answer on
// languages without import statements.
// v233: a repository may write its laws in Ruby. The constraints directory
// reads .rb files through a surface that parses (never executes) them and
// compiles to the same declaration YAML produces, so both spellings merge,
// stamp and evaluate identically.
// v234: a part declared identically in two files is the same part, so a
// repository may keep one file per convention without renaming the pieces of
// the application each one speaks about. A name reused for a different
// selector is still the error.
// v235: the Ruby surface says everything the declaration vocabulary says.
// Explicit ids, literal far ends, the require form's antecedents, direction,
// guidance exemplars and recipe instantiation all have sentences, and a test
// walks the schema so a key added later without one fails the build.
// v236: convention sets ship with the binary. A repository instantiates
// rails-conventions without authoring it, and a local recipe of the same name
// replaces the shipped one with the replacement reported.
// v237: Rust server routes declared by `#[utoipa::path(get, path = "/x")]`,
// upstream's v224 in 0.4.3, taking the next free number here because this
// channel had already spent v224 through v236. The utoipa_axum
// `routes!(handler)` macro registers a handler without repeating its path, so
// an API declared that way has no `.route("/path", ...)` call to read and its
// endpoints were absent from the graph entirely: one corpus application stored
// 8 routes where it serves 74, and every call its own frontend made to them
// looked like a call to nothing. The attribute is now the second Rust route
// source.
// v238: a component may select by ancestry. `ancestor:` names a class every
// member descends from, read transitively over the resolved implements edges a
// provider emits, and refused with a named advisory when the store holds no
// resolved ancestry at all. The selector changes which facts are members, so
// every constraint verdict can move with it, and the version moves too.
// v239: three forms join the constraint vocabulary. forbid_cycles/among
// contracts the module graph to one node per declared part, with the rollup
// edges admitted, and reports every circle; independent states that a module
// never reaches a class whose resolved ancestry includes it; require_defines
// takes any_of beside method. Verdicts move with the forms.
// v240: five small spellings. require_name takes requires, a template that
// pairs a name with a sibling through the captured base; a component takes
// public, the files that are its visible surface, which private reads beside
// the measured exported prop; a forbid with to_name takes receiver: none to
// match only receiver-less calls; and constraints explain reads membership
// per file. Verdicts move with the first three.
// v241: laws only a graph can state. Component keys handles (the code behind
// routes by method) and governed_by (the files a compiled page anchors); forms
// storage_stays_home, cap_runtime, require_consumer, unique_across and
// require_governed; since and growth on rules; recipe roles carry selector
// defaults, so a repository's own recipe binds in one line; every edge and
// cycle verdict names its smallest cut.
// v242: Angular's decorator-declared classes and its dependency injection. A
// class carrying @Component/@Directive/@Pipe/@Injectable/@NgModule now records the
// role the container gives it, its selector or pipe name, where its template lives,
// and framework_registered — without which a container-instantiated class reads as
// code nothing names. Constructor parameters and inject() initializers become
// injects edges, resolved through the file's own import table or a class the file
// declares and COUNTED as unresolved otherwise; across a ten-repository corpus that
// is 21,418 injection sites which previously formed no edge at all. Everything is
// gated on an @angular/core dependency, so a decorator of the same name in another
// repository still models nothing.
// v243: Angular's routes. A route array declares a path fragment; the prefix it
// hangs under is decided by a parent's children:, by the entry whose loadChildren
// lazily loads the module the array belongs to, or by nothing at all — so the paths
// are composed by a repo-wide walk outward from the application roots (forRoot and
// provideRouter), the shape the Express, gorilla/mux and Axum passes already share.
// A lazy module names no array, so one is found by an exact export name, by the
// target file's single forChild array, or by the single one among that file's own
// imports; anything ambiguous is counted rather than guessed, and an array no root
// reaches emits nothing rather than a fragment. Every fact carries type=page, so an
// application's navigation can never surface as an unserved HTTP endpoint.
// v244: three resolution fixes in the TypeScript path resolver and the Angular
// router, each found by running the router against real workspaces.
// resolveModuleFile now accepts a path that already names a file, because a
// tsconfig EXACT alias maps a bare specifier onto its entry point with the
// extension included and appending another matched nothing; a wildcard alias keeps
// whatever follows the `*` in its target, instead of resolving one directory short;
// and a route path written as a constant member is folded to the literal it names,
// through an enum or an `as const` map in this file or the one it was imported
// from. The first two are TypeScript-wide and affect every repository with a
// workspace-style tsconfig, not only Angular ones.
// v245: Angular templates. A component member is very often referenced ONLY from
// its template — `(click)="save()"`, `{{ total }}` — and so is a child component,
// which appears as a tag and nowhere else in the class; 4,251 external templates and
// 10,844 inline ones were previously walked past, so every such symbol read as code
// nothing calls. Templates are now scanned (both the older `*ngIf` dialect and
// Angular 17 `@if`/`@for`/`@defer` blocks) and joined to the component that owns
// them. A binding is an edge only when it names a member that component declares; a
// tag resolves against a DECLARED selector, matched whole so a compound selector
// needs both of its halves; anything else is counted by cause, never guessed. The
// extractor now also owns .html for cache-invalidation purposes, since a template
// edit changes what it emits.
// v246: the Angular composition graph and the workspace shape. An application's
// dependency structure is in its @NgModule declarations/imports/exports/providers
// arrays and a standalone component's own imports — not in its import statements,
// which say which files were loaded rather than which declarations were assembled.
// Those arrays are now edges, resolved through the same import table as the
// injection edges and reconciled the same way, so none of them names a node that
// does not exist. Module facts additionally carry the workspace project that owns
// their directory, read from an Nx project.json or an angular.json projects map:
// in a monorepo the unit of ownership is the project, and every reading that groups
// by unit was inferring that boundary from the path.
// v247: Angular requests made through an injected HttpClient. The general client
// pass requires a "/"-rooted literal, which is right when the receiver is anonymous
// — it is what keeps map.get("key") out of the graph — and wrong here: a class that
// injects HttpClient has a member whose declared type says so, and this.<that
// member>.get(…) is a request whatever its argument looks like. Two shapes that rule
// was rejecting are now read: a path with no leading slash (one client's whole
// module contributed nothing) and a class-static base concatenated with a literal
// tail, folded repo-wide because the base belongs to the service that owns the
// resource and is named by every service that touches it. An unresolved LEADING
// operand means the prefix is unknown and the call contributes nothing.
// v248: three corrections found by auditing what the explainers now report on
// Angular repositories. A tsconfig `paths` target is resolved against `baseUrl`,
// which TypeScript does and this did not — in one workspace that meant every
// aliased import resolved to nothing, and with it every module composition edge
// those imports carry. `loadComponent: () => import('./page')` binds to the class
// that file declares, so a page reachable only through a lazy route is no longer a
// component nothing renders. And framework_registered is now set ONLY on NgModules:
// after the template, composition and injection passes a component, directive, pipe
// or service is named by edges the graph holds, and flagging them as
// framework-invoked would suppress the dead code those edges make findable.
// v249: dependency injection reaches the module layer. The module-edges binder
// rolled up calls, dependencies and instantiations but not injections — and a
// constructor parameter IS how a dependency is declared under a DI container, with
// frequently no call, instantiation or import edge beside it to carry the pair.
// Adding the relation takes an Angular storefront library from 3,895 derived module
// edges to 6,128, a Java monolith from 1,407 to 1,700 and an ASP.NET Core media
// server from 68 to 97. Every reading that walks the module graph moves with it,
// by value rather than by count: no explainer reports a different NUMBER of
// findings on the corpus, while one storefront's deepest chain becomes 78 not 77.
// v250: a markdown link resolves against the walked files, not the filesystem.
// mdintent stat'd each link target on disk, so a repository whose documentation
// names paths under its own output directory produced a different fact stream on
// every run: this one's docs cite `.enola/extractor_cache.json`, absent on a cold
// run and present on the next, and `.enola/previous`, which the run after that
// creates. Three passes, three hashes, on the one corpus row whose docs describe
// enola — the property the whole reproducibility claim rests on, broken by reading
// the disk instead of the file list the walker had already filtered.
// v251: a markdown document is not a public surface. Sections became exported
// symbols when mdintent started reading every page, and exported-surface read a
// document as a module exporting its whole API — a changelog "exports 1,405 of
// 1,405 symbols (100%)", 22 such findings across the corpus. Markdown joins Ruby as
// a language whose symbols carry no visibility signal, so the ratio measures the
// module rather than the format.
// v252: the output directory is ignored at any depth, not only at the repository
// root. A cluster config that snapshots subdirectories leaves an `.enola` in each,
// and only the rooted glob covered them — so enola indexed its own llm_context.md
// as a source document, and a repository's fact count depended on which of its
// subdirectories somebody had snapshotted before. Harmless while a stray markdown
// file was merely unread; a document with a section per heading once every page
// became a source.
// v253: detection stopped re-walking the tree. Every extractor answered Detect with
// its own bounded walk, and every bound was a cliff a real repository falls off:
// dotnet/runtime keeps all 3,270 of its C/C++ sources below the three levels the C++
// detector scanned, so the extractor never ran and 5,574 files it owns were missing
// from the graph. Raising a bound only moves the cliff — flutterfire's Java sits at
// depth 10, past the generous 8 the JVM extractors allowed — and root-anchored rules
// failed the same way without looking like depth at all: ente's Go backend is at
// server/go.mod, so 493 Go files went unindexed in a repository being read as a
// cross-repo cluster. Detection is now membership over the names the engine already
// walked (plugin.FileListDetector), which has no bound to beat and costs no walk;
// across a 20-repository polyglot corpus this recovered 13,496 of 13,828 files that
// an extractor claimed and no extractor read. The remaining 332 are .html and loose
// .js that OwnsFile over-claims and detection correctly declines.
// v254: the Rubydex provider emits one dependency per qualified read, for the
// leaf, carrying the file that defines it as target_file; the segments before
// the leaf are its path, not dependencies. A read that resolves to nothing, or
// to a constant alias, is a dependency fact with no relation and a named
// resolution_cause. A consumer resolving a target by name prefers the carried
// file when the name is defined in several, so a read of a reopened module's
// member no longer lands on a reopening. Verdicts move with the edges.
// v255: provider facts enter this cache. A per-file provider (files: per-file in
// its config entry) keeps one entry per file keyed by its name, reported version
// and the file's content digest, and runs only over the files with no entry; the
// built-in Rubydex provider keeps one whole-index entry keyed by the engine
// library version, the Ruby file set with content digests and Gemfile.lock, with
// its census beside it. The receipt's provider block says what was reused.
// v256: the provider seam spells receivers once and pairs what two producers
// read identically. A singleton notation is unified by a table the seam owns;
// a call relation two producers emitted at the same file, line and callee is
// kept once under the first producer in name order, in the scope-bearing
// spelling, stamped resolution_agreement; differing receivers stay as emitted
// and are counted by shape in the receipt. The merged fact set changes for
// every Ruby repository with both providers on.
// v257: a repository's DECLARED DIRECT dependencies enter the graph. The new
// manifests extractor reads go.mod, package.json, Gemfile, Cargo.toml,
// pubspec.yaml, requirements.txt and pyproject.toml — off-glob, because the
// ignore globs hide most of them — and emits one KindDependency fact per
// package, typed `package` to tell it apart from the import-edge dependency
// facts every language extractor already emits. Each carries the constraint as
// written, the version a lockfile beside the manifest resolved it to, and the
// `pinned` boolean those two decide. Transitive entries are skipped: the
// closure would add tens of thousands of nodes, and the top-level set is the
// boundary the CRA's bill-of-materials requirement draws. Every repository with
// a manifest gains facts.
//
// Three things the corpus corrected before this shipped. A lockfile is searched
// for AT OR ABOVE the manifest, because a monorepo keeps one at the workspace
// root; yarn.lock is read in both its formats; and `pinned` is left ABSENT,
// with `unresolved_lock` naming the file, when a lockfile enola cannot read
// sits beside the manifest — answering `false` there reported twelve of
// excalidraw's resolved dependencies as unpinned. Cargo's `[dependencies.name]`
// table sections are read too: tokio declares windows-sys only that way, so the
// list form alone lost the dependency rather than its version.
// v258: a Vue Single File Component's TEMPLATE becomes edges. Interpolations and
// directive values are resolved against the SFC's own declarations, and component
// tags through default/named imports, local aliases and unambiguous Nuxt
// `components/` auto-import conventions; the references that resolve become
// `calls` edges on the component, so a handler or child used only from the
// template stops reading as an orphan. `<script setup>` macros (defineProps,
// defineEmits, defineSlots, defineModel, defineExpose, defineOptions) are
// recorded on the component as `vue_macros` plus a boolean per macro, with the
// statically declared names in `vue_*_names` and generic declaration text in
// `vue_contract_types`. Nuxt page routes cover the other supported page
// extensions, omit route-group directories, and drop named-view/client/server
// suffixes from the URL; Vue Router `createRouter({ routes })` records with
// literal paths emit composed page routes whose statically or lazily imported
// components become `handled_by` edges. A Nuxt auto-imported `useXxx()` call is
// rebound to its unique exported declaration under `composables/`. Every Vue and
// Nuxt repository gains facts, and existing ones change shape.
//
// Resolution is deliberately narrow where it cannot be sure: macro-looking text
// inside comments and strings is ignored, HTML text and CSS tokens are not read
// as code, and an ambiguous auto-imported composable — two layers exporting the
// same name — stays unresolved rather than binding to whichever was seen first.
//
// v259: schema-first GraphQL servers emit their Query/Mutation/Subscription
// surface from typed and suffixed TypeScript SDL bindings (`schema: string`,
// `gqlSchema`, `userTypeDefs`) and provenance-backed standalone .graphql/.gql
// documents (a server-file import or Hasura metadata). Server activation comes
// from the TypeScript AST, not comments; integrationTests is test-only.
// v260: C++ calls on explicitly typed parameter and local-variable receivers
// resolve to a uniquely declared method on that type. Auto-deduced, wrapped,
// unknown and ambiguous receiver types remain unresolved rather than being
// guessed, and a receiver call binds only when the method actually exists.
// v261: a Python import that names a module in the importer's OWN package is
// classified internal and bound to that sibling file module. Previously the
// directory index could only match the shared parent — the importer's own dir —
// and a self-match was abandoned, so `from app.db import x` written inside app/
// was recorded as a THIRD-PARTY dependency with an unresolved dotted target. Every
// such edge was missing from the module graph, including a package __init__.py's
// re-exports of its own submodules, which truncated any import-closure walk at the
// barrel. Inheritance bound through such an import (and through every relative
// import, latent until now) also resolves: the composed "<module>.<symbol>" is
// already canonical when the module is a slash path, so it no longer goes to the
// dotted resolver that cannot read one.
// v262: a Python absolute import binds to the MODULE it names, not to the package
// directory that also matches one segment shorter — `from pkg.shared.logging import
// x` resolves to pkg/shared/logging, where it previously resolved to pkg/shared and
// became indistinguishable from an import of the package itself. This is the
// granularity the extractor's own relative-import handling has always produced, and
// the one TypeScript and Ruby produce for their file-addressed imports; the package
// directory remains the answer when the dotted path names a package. Module-level
// metrics are unchanged, since explainers roll a file target up to its directory.
// v263: Python import facts carry Props["deferred"]=true when the import does not
// run at module-import time — a function/class-body (lazy) import, or an
// `if TYPE_CHECKING:` block, which never executes at all. Absence means the import
// IS on the import path, following `from`. This is the distinction an import-closure
// walk needs and the one source indentation cannot draw: a module-level
// `try: import x` is indented yet runs, a TYPE_CHECKING import is indented and does
// not. Also fixes a method-local import being emitted twice with disagreeing props,
// because walkNestedScope registers body imports a second time.
// v264: the Python stdlib set is completed against Python's own
// sys.stdlib_module_names. Forty-two modules were missing — atexit, binascii,
// colorsys, optparse, curses among them — and a stdlib name absent from that set is
// classified as a third-party dependency, so it appeared in dependency breakdowns and
// on import paths as a package the project had taken on.
// v265: a yarn.lock descriptor whose range carries an `@` of its own resolves.
// The name/range separator was read as the LAST `@` in the spec, so an npm alias
// (`"@typescript/native": "npm:typescript@7.0.2"`, whose descriptor is
// `@typescript/native@npm:typescript@7.0.2`) was named
// `@typescript/native@npm:typescript`, matched no manifest entry, and the
// dependency the committed lockfile pins to one version was reported unpinned —
// two of mastodon's 298 direct packages, and every git+ssh range, on the `@`
// inside the URL. The separator is now the last `@` before the range's protocol
// colon, and a spec is unquoted per entry, since a multi-spec header quotes the
// whole list and the comma split leaves each end with a lone quote.
// v266: TypeScript reads requests made through in-house clients the config declares
// (clients:, internal/clientspec). `this.<member>.<method>(…)` on a member whose
// declared type a spec names becomes a client route: its path folded through the
// enclosing class's own fields and single-assigned locals, its verb read from an
// options object, its service name kept as a target hint. The declared clients enter
// the extractor's cache key, so editing them re-extracts.
// v267: TypeScript accounts for each declared in-house client per repository: one
// extraction fact per client (typescript:client:<name>) with its receivers, the calls
// made through it, the routes they became and the calls skipped by cause. Emitted even
// when a client found nothing, so a client that matches nothing anywhere is reported.
// v268: a Go package's own top-level function shadows the predeclared identifier of
// the same name, so `min(a, b)` in a package declaring min resolves to that function
// instead of being dropped as a builtin. Repositories predating Go 1.21 carry their
// own min/max helpers, and with no incoming edge the dead-code analyzer reported them
// at high confidence while they were called. Also adds `benches` to the shared
// test-path segments (Cargo builds it as bench targets), which the TypeScript
// extractor consults.
// v269: TypeScript path aliases follow relative tsconfig extends chains, preserving
// child-over-parent replacement and resolving each paths target relative to the file
// that declared it. JSONC comments and trailing commas are accepted as TypeScript does.
// v270: SvelteKit reads literal kit.alias fallbacks before generated config exists,
// keeps tsconfig paths authoritative, and classifies $app/$env/$service-worker imports
// as framework-provided rather than unresolved third-party dependencies.
// v319: Python callable fallback/configuration references, package test imports;
// documentation symbols no longer enter the dead-code candidate population.
// Fallback, metadata and literal reflection uses carry names edges, not calls;
// orphan detection sees them while call coupling excludes them.
// v320: the Swift, Scala (Play routes), Dart (pubspec), Kotlin and JVM line readers have no
// line-length limit. A line over the old limit (1 MB, or bufio's 64 KB default) ended the
// scan silently and dropped everything after it in that file.
// v321: a repository whose leading language is plain JavaScript is detected by the
// TypeScript extractor without a tsconfig, a framework dependency or a package.json.
// v322: JavaScript declarations inside a function the file calls at once (the wrapper a
// script for a <script> tag is written in, and a universal-module factory) are the
// file's symbols; they were read as that function's locals and emitted nothing.
// v323: a wrapper function's plain variables are not symbols, and a function passed to a
// wrapper (a universal-module factory) is no longer read; a variable whose value is a
// function expression is a function, in a wrapper or a module.
// v324: a declaration a JavaScript wrapper hands out (the object or value it returns, a
// property of the global object or of the CommonJS module) is exported; a plain variable
// handed out that way is kept.
// v325: a Laravel route's handler names its controller by fully-qualified class, through
// the routes file's imports, Route::namespace and Route::controller groups, and the
// controller namespace; invokable controllers are handlers; the route carries
// handled_by to the method's declaration, on a parent class or trait when inherited.
// v326: PHP emits a model storage fact for each concrete Eloquent model (a class that
// reaches an Eloquent base class through its parents), with the table it declares or the
// one Eloquent derives, and an association fact per relation method.
// v327: a PHP instance call whose receiver type the source declares ($this, a typed or
// constructor-assigned property of $this, a typed parameter) gains a calls edge to the
// declared method, beside its bare name; an interface receiver also reaches its only
// implementer.
// v328: every PHP file under a routes directory is read for Laravel routes, not only the
// skeleton's four names; the action array ['uses' => 'Ctrl@method', 'as' => 'name'] names
// the handler and the route; a call on an object created in place ((new A)->run()) gains
// its resolved calls edge, and so does a framework method called on an Eloquent model.
// v329: a PHP class name no import covers resolves relative to its namespace, for a
// parent, an interface, a trait, a static call and a `new`; a class gains an injects
// edge to each class its constructor takes.
// v330: a PHP class named without being called (Foo::class, a class constant or enum
// case, a static property) is a names reference: from the method, from the class for
// what its body states outside a method, and from a file-reference fact for file scope.
// v331: a Laravel resource registers only the actions ->only / ->except leave it, names
// each parameter after the singular of its segment, nests on a dot and takes a path
// prefix on a slash; update answers to PUT and PATCH; Route::resources and apiResources
// are read.
// v332: a Laravel routes file is registered under the scopes of whatever loads it: a
// group handed the file, withRouting (the api file under apiPrefix), or a require inside
// a group's closure. Its routes carry that prefix, once per place that loads it.
// v333: a Go function, method or type and a Python function, method or class carry a
// doc prop, the first paragraph of the comment or docstring written on it.
// v334: a Go route registered through a verb that takes middleware before its handler
// (`m.Post("/login", bind(form), SignInPost)`) names the last argument as the handler,
// not the first.
// v335: a Go route registered inside a mount's function literal carries the mount's
// path: chi's Route("/api", func(r chi.Router) {...}), and a Group("/user", func() {...})
// whose literal registers on the receiver. A local closure that registers routes
// registers them where it is called, under each mount it is called in.
// v336: a Go file that registers routes through the module's own router package (one
// that imports a router framework and declares its verbs) is read in that framework;
// Combo("/p").Get(h).Post(mw, h) is one route per verb; a router one function builds
// and another attaches with Mount("/api/v1", pkg.Routes()) is served under that path;
// a chi verb with a path and no handler is not a route.
// v337: a Rails route's handled_by names a declared symbol or is not emitted. The
// handler is looked for inside the namespace its engine isolates, on the ancestors
// of its controller when the action is inherited, and under the one class whose name
// differs only in casing (an acronym inflection). A singular resource is bound to the
// pluralized controller when that controller is declared.
// v338: a call-registered server route (Express, Fastify, Hono, Koa) names its
// handler, the last argument or the function a wrapper around it is given, and is
// bound to it when it is a function the file declares or imports. A router that
// reaches its mount through a barrel (`export * from`, `export { r } from`) composes,
// and so does a mount whose prefix appends a string constant.
// v339: an axum or utoipa route is bound to its handler: a bare name to the function
// of the route's file, or the only one of that name in the crate, and a path to the
// function in the module the path ends in. A router built inside a #[cfg(test)]
// module is not a route.
// v340: Go routes on a path group, g.MatchPath("GET,HEAD", "/<name:*>", mw, h) under
// m.PathGroup("/p/*", func ...), are read, one per method. A group or mount path
// held in a string constant or a local string variable is read as written there. A
// verb's pattern with no leading slash gets one when it is written on the router
// itself. A path written as a raw string no longer keeps its backticks.
// v341: a module's own router package that imports no framework is recognized by its
// verbs (three of Get/Post/Put/Delete/Patch taking a pattern and handlers), and the
// files that import it are read chi-style, on known routers only: a parameter or a
// struct field of one of its router types, a group literal's parameter, a variable
// assigned from one. A handler written `wrap(h.M)` names h.M, and a method value on
// the enclosing method's receiver resolves to that method.
// v342: a Nuxt or SvelteKit page route is bound to the component its file declares,
// and a SvelteKit page also to the load in the +page.server or +page file beside it.
// v343: a Ruby call is resolved to the method it reaches where one declared method
// fits: a call on self to the caller's class or the ancestor declaring it, a constant
// from the caller's namespace outward, and `Const.new.call` / `new(...).call` /
// `new.call` to the instance method of the class built.
// v344: a static call on one of a Laravel application's own facades is resolved to the
// method of the class its key is bound to in a service provider, by bind/singleton or
// a $bindings/$singletons array entry.
// v345: a TypeScript call on a namespace import of this repository's module,
// `import * as api from '$lib/api'; api.get()`, is a call of the enclosing function
// to "<moduleDir>.get"; it was only a file-level reference.
// v346: a TypeScript method call on a local built with `new C(...)`, or on a local or
// parameter annotated with a class, names C's method when C is imported or declared
// in the file.
// v347: a function a command-line command runs carries a `command` prop, "<program>
// <name>": Go string-keyed dispatch on an argument (nested dispatch as subcommands),
// cobra and urfave/cli command literals, and Python click and typer `.command()`.
// v348: an MCP tool's handler carries a `tool` prop and framework_registered. In Go a
// handler passed to AddTool as a literal is given a symbol "<pkg>.tool:<name>" with the
// literal's calls; in Python a function under @x.tool(...) or an imported @tool(...).
// v349: TypeScript and Ruby symbols carry a `doc` prop: a JSDoc block or a run of `//`
// lines above a TypeScript declaration or its export, and a run of `#` lines above a
// Ruby def, class or module, each up to its first tag and without tool directives.
// v350: Java, C# and PHP symbols carry a `doc` prop: a Javadoc or PHP docblock up
// to its first tag, the <summary> of a C# `///` XML comment, or a run of line comments
// above the declaration and its annotations or attributes.
// v351: a doc is made valid UTF-8 before it is stored, so a comment in another
// encoding is written the same on a cold run and from the cache.
// v352: Drizzle queries, TS interface I/O closure (io_members), NestJS literal global prefix, Dart retrofit methods are I/O.
// v353: a TypeScript call that is I/O by its method name alone (findOne, findMany) and
// resolves into a package that is not an ORM is not I/O.
// v354: a TypeScript setter carries accessor "set". Beside a getter of the same name
// its I/O is its own: reading the property no longer performs the setter's I/O.
// v355: a Ruby singleton call resolved to the ancestor that declares it still couples
// the caller's module to the module of the class the code names.
// v356: a Python parameter, local or attribute annotation names one type or none: a
// forward reference without its quotes, Optional/Union/type/Annotated unwrapped, and
// any other generic as its base, so List[X] no longer credits X with list methods.
// v357: a click command is named by the path of groups it is reached through: a
// group by its declared name, nested groups and add_command attachments followed
// across files, and add_command's name= over the command's own.
// v358: a go_router route's handler is the screen its builder builds, read through
// wrappers that pass it on as `child:` and through a block body with one return.
// v359: a concatenated Go route path is known when every part is (literals, string
// constants, local strings): "/v1"+"/items" is /v1/items, not /items, and a route
// whose path has a part computed at run time is not emitted under the readable part.
// v360: a .svelte or .vue component script resolves a call on a namespace import of
// the repository, or on a module-level object, as an ordinary file does.
// v361: a SvelteKit form action is a POST route of type "action" at its page's path
// (`?/<name>` for a named one), handled by the action.
// v362: a Next.js page route is handled by its component, and an App Router route.ts
// is one route per HTTP verb it exports, each handled by that function.
// v363: a TypeScript MCP tool's handler carries a `tool` prop and framework_registered:
// an inline handler of .tool, .registerTool or a register…Tool wrapper is given a
// symbol "<dir>.tool:<name>" with its calls, in a file that imports an MCP library.
// v364: Python commands declared with argparse (add_parser + set_defaults(func=)) or
// in a command table (name= and func=, grouped by name= and subcommands=) carry a
// `command` prop on their handler, in a file that imports argparse.
// v365: a Go route handler that is a method value on a local whose type a struct
// literal states (`r := artifactRoutes{...}`; `m.Put(p, r.upload)`) names that
// type's method as its handler_target.
// v366: a root click group is named by the pyproject console script that runs it,
// pointing at the group or at a function that calls it.
// v367: a capitalized bare Kotlin call is also a calls edge where the repository
// declares a function under the name it would have (a Compose function call).
// v368: a TypeScript file in a workspace package that is a Next.js app (its own
// package.json or next.config declares it) is read as Next.js, though the
// repository's root package is not one. A page that re-exports its screen
// (`export { default } from "..."`) is handled by that module's default export, and a
// test path is no Pages Router route.
// v369: an inline ASP.NET Core minimal-API handler (a lambda or anonymous method) is
// given a symbol "<dir>.<Type>.handler:<VERB>:<line>" with its calls, and handles its route.
// v370: a console script whose target its module only imports is followed through
// that import, so the root click group it runs is named by the script.
// v371: an http4s route's case clause body is given a symbol
// "<dir>.<Type>.handler:<VERB>:<line>" that owns its calls, and handles the route.
// v372: a pekko-http route's handler block (the block its path directive wraps, or
// the one a conjoined (path & verb) is applied to) is given a symbol
// "<dir>.<Type>.handler:<line>" that owns its calls, and handles the route.
// v373: Scalatra routes, verb("/path")(action) statements of a class, trait or
// object body in a repository that depends on Scalatra, each handled by a symbol
// "<dir>.<Type>.handler:<VERB>:<line>" that owns the action's calls.
// v374: a WordPress hook registration is handled by the function or Class::method
// its string callback names.
// v375: a WordPress array callback (array( $this, 'm' ), [ Foo::class, 'm' ], ...)
// and a REST route's 'callback' option name their method, and bind to it.
// v376: a WordPress hook fact is of route type "hook", and a hook point (do_action,
// apply_filters) is role client, the firing side; hooks are kept out of HTTP matching.
// v377: a minimal-API handler named by a local function of the registering method
// is given one symbol "<dir>.<Type>.<Method>.<Function>" with its calls, for every
// route it serves.
// v378: a Go router held in a local variable and mounted, r.Mount("/api", api),
// serves its routes under the mount path wherever the Mount sits in the function.
// v379: a Next.js package under a directory of examples, samples or demos
// (examples/with-nextjs, example-apps/) is no Next.js app of the repository.
// v380: a Go module fact carries doc, its package comment (doc.go first).
// v381: a Python module fact carries doc, its __init__.py module docstring.
// v382: a Java module fact carries doc, the Javadoc of its package-info.java.
// v383: a TypeScript module fact carries doc, the file-level JSDoc block of its index file.
// v384: Rust symbols carry doc from `///` and `/** */`, and Rust modules from `//!`.
// v385: Kotlin symbols carry doc, their KDoc or `//` run.
// v386: Scala symbols carry doc, their Scaladoc or `//` run.
// v387: Swift symbols carry doc, their `///` lines or `/** */` block.
// v388: Dart symbols carry doc, their `///` lines or `/** */` block.
// v389: C and C++ symbols carry doc, their Doxygen block or line-comment run; a
// definition's own doc wins over its prototype's.
// v390: a symbol or module whose comment says more than its doc carries the whole
// text in doc_text, which the engine moves to the store's side table.
// v391: a TypeORM entity or Drizzle table under a test or fixture path emits no storage fact.
// v392: a .ts file that is binary data (a NUL byte and invalid UTF-8 in its first 8 KB, as an MPEG-TS video segment is) is skipped.
// v393: type-tests and integration-tests directories count as test paths.
// v394: an Express router mounted under a router that is itself mounted in its own
// file serves under both prefixes, in either statement order.
// v395: a Rust call through a module path inside the crate (`db::load_users()`,
// `crate::`, `self::`, `super::`, a sibling crate) names its canonical target.
// v396: a TypeScript request helper declared in a file (its first parameter ends the
// URL it hands fetch or axios, after a literal prefix) makes each call to it in that
// file a client route.
// v397: a packwerk package's module fact carries the packages its code references,
// and the declared ones it never does or the referenced ones it never declared.
// v398: a Go call passing a topic to a same-package constructor that sets a consumer
// group's or producer's Topic from that parameter emits the topic fact.
// v399: a qualified Ruby constant reference (`A::B`) resolves only to a declaration
// whose name ends in the whole reference, never to another namespace's constant
// that shares its last segment.
// v400: a module fact carries published when its code ships as a package: a Ruby
// repository with a gemspec at its root, an npm package that is not private and
// states exports, types, files, peerDependencies or publishConfig, and an SDK-style
// C# class library that sets PackageId, IsPackable or GeneratePackageOnBuild.
// v401: a Rust module carries published when its crate has a library target and a
// manifest crates.io would take: a description and a license, and no publish = false.
// v402: a Rust file declared as `#[cfg(test)] mod name;` is test code and emits a test
// reference instead of symbols, as do the files it declares; e2e, cypress and playwright
// directories, and -e2e/-cypress/-playwright projects, are test paths.
// v403: a C# parameter with an ASP.NET binding attribute ([AsParameters], [FromBody],
// [FromServices], …) injects its type into the method; a Scala type application
// standing alone (`f[T].apply(x)`) calls f; a capitalized Scala identifier used as a
// value names the object its file declares or imports. A Scala call through a type-applied
// callee no longer walks that callee twice, which had emitted duplicate symbols.
// v404: a Rust cfg gate counts as test-only when its predicate requires a test build:
// `not(all(test, loom))` and `any(feature = "x", test)` are production, inline or out of line.
// v405: a Rust cfg(fuzzing) gate, set by cargo-fuzz, counts as a test build too.
// v406: an HCL block is recorded on its keyword's line, not on a blank line above it.
// v407: the C# grammar is tree-sitter-c-sharp v0.23.5 (vendored, regenerated at ABI 14)
// instead of v0.23.1, so C# 12 body-less types and collection expressions parse; a
// named attribute argument is never a route template.
// v408: a C# file is parsed under one build configuration: every #if/#elif/#else chain
// keeps its first branch and the conditional directives are blanked before parsing.
// v409: a C# attribute, typeof(T), default(T) or nameof(T) emits a names edge to the type,
// kept only when the repository declares it and the file can see it (its namespace, an
// enclosing one, or a using); a class with [DiagnosticAnalyzer],
// [Generator] or a MEF [Export*] attribute is framework_registered.
// v410: a Java method or class no longer loses relations recorded after a nested declaration.
// v411: a Kotlin function, class or object no longer loses relations recorded after a nested declaration.
// v412: a Ruby call to a hardcoded absolute host is an external client route carrying the host as written; an interpolated host is refused and counted.
// v413: the Ruby extractor emits a ruby:parse extraction fact per repository, counting the files it read whole and naming the files tree-sitter read only in part.
// v414: prism is a built-in provider name. An entry named prism with no
// command reads the Rubydex index of the run and writes the calls whose
// receiver is the lexical enclosing class and new on a written constant under
// the Prism reference script's names, each carrying engine: rubydex, with the
// receiver Rubydex resolved. The seam pairs no two names of one engine. The
// script runs only where a config names it with a command; the rubydex name's
// facts are unchanged.
// v415: The Rubydex provider no longer names a fact with the engine's id for a
// Class.new or Module.new block, which hashes the absolute path: a call inside
// such a block belongs to the method around it, and a fact about the anonymous
// declaration itself is not written. Rubydex and Prism facts move on the Ruby
// repositories that have the block.
// v416: A Go import inside the module is internal when the module path has no
// dot ("module golf"). It was labelled stdlib, because the stdlib test ran
// before the module-path test. Dependency facts of such modules move.
// v417: Go imports resolve through every go.mod in the repository, not the
// root's alone. A monorepo with one module per service, or a module nested in
// another, gets its imports between those modules as internal edges to package
// directories, where they were external and unresolved; calls into them resolve
// the same way. A required module whose path extends the repository's
// ("gitea.dev/actions-proto-go" under "gitea.dev") now owns its imports, as Go
// decides it, where they were internal and resolved to a directory the
// repository does not have. Other repositories with one root go.mod are unchanged.
// v418: A Ruby constant the repository only reopens is not indexed as its own:
// a module, or a class with no superclass, whose body holds nothing but nested
// modules and classes (`module Rails; module EngineExtensions`), and a core or
// framework constant in a repository that is not a gem. A reference to such a
// constant made a coupling edge to the reopening's folder; those edges are gone,
// and the nested constants resolve as before. Symbols of such bodies carry
// namespace_only.
// v419: A TypeScript import's bundler query is cut before the path resolves:
// `@/icons/bell.svg?react` imports src/icons/bell.svg, and its dependency fact
// names that file, where it carried the query.
// v420: Rust runs the axum route, axum nest and utoipa passes only on files whose source contains route, nest or utoipa.
// v421: a TypeScript call to a hardcoded absolute host is an external client route carrying the host as written; an interpolated host is refused and counted on a new typescript:http-client fact.
// v422: a Cargo dependency declared with a path (inline or under its own table) carries that path as a path prop on its dependency fact, so a crate the repository may hold is told from a package fetched from elsewhere.
// v423: A per-file provider's cached facts are keyed by path as well as content
// digest. Two files with the same bytes shared one entry, so a warm run gave both
// files the second one's facts and lost the first's. Provider facts on repositories
// with identical files (generated schemas, seeds, empty files) move.
// v424: The Rubydex provider reads a trailing `..` or `...` before a call as a
// range operator and not a call operator, so a bare call written after one
// (`(a..b)`, `where(at: ..limit)`) is lexical-self instead of
// constant-receiver. Prism facts' levels move on the Ruby repositories that
// write a range with a call at an end.
// v425: A Kotlin or Java import of generated code (R, BuildConfig, or an undeclared
// lowercase sub-package such as View Binding's) is no edge to the longest declared
// package prefix; it stays external. Android feature modules lose the imports that
// joined them to the application package.
// v426: A Go function of another package in the repository handed over as a value
// (`mustInit(svg.Init)`, a handler passed to a router) is a calls edge to it, and so
// is a call in a package-level initializer. Registration-style codebases gain the
// edges that kept their registered functions out of the orphan list.
// v427: Go interface implementers come from constructors that return the interface
// and from method sets matched by parameter and result types, not only from
// assertions, and are recorded on the interface (implementers,
// implementers_inferred). I/O crosses an interface to the repository behind it, a
// database round trip is marked db_direct with its db_calls, and a cursor's Next and
// Scan are pure_calls. performs_io grows on every Go service written against
// interfaces.
// v428: A TypeScript import whose stem is both a file and a folder holding code
// (Footer.tsx beside Footer/) targets the file, as TypeScript resolves it, instead of
// the folder whose module name the bare stem matched.
// v429: Go: a call through an embedded field named outright (`r.Base.Query()`)
// resolves through the field's type, as the promoted `r.Query()` did; and a
// `for { select { … } }` event loop no longer makes its calls per-iteration
// candidates, since it runs per tick or message rather than per element.
// v430: Go: database/sql handles are typed by the call that returns them, so a
// prepared statement's Exec in a loop is a database call and a cursor's Next and
// Scan are pure_calls; a call after a loop body's last continue, in a run that
// leaves the loop, runs once; and a ping is I/O but not a database call.
// v431: TypeScript: a call to a request helper another file exports (a function, or a
// method of a class whose instance it exports) is a client route, as a call to one
// the file declares already was; a class method that hands its URL to such a helper
// is one too, so `this.makeRequest(url)` resolves; a URL built by a conditional whose
// branches differ only in the query string is that path; and `await f<T>(…)` calls f.
// v432: TypeScript: in a Next.js or React application, each hand-written client route
// carries client_reachable, whether its caller is reached by name from the pages and
// entry files. A request written in client code nothing runs is no longer
// indistinguishable from one the application sends.
// v433: TypeScript: an exported function that makes its request through a helper
// method of an instance its own file declares is a request helper too, as is a class
// method handing its URL to another of its class's helpers through this; a call to a
// helper that puts an unresolved base before the path is a request to the path; and a
// function whose parameter fills a segment or a query value is no helper, so its own
// request is no longer dropped as one.
// v434: TypeScript: a request helper carries the method its own request sets, so a
// call through fetchPost is a POST; client_reachable is given per application
// package, Next.js or a React app with an entry file, never in a library package;
// and it follows default imports under another name, default re-exports, import()
// and files nothing imports, which run on their own.
// v435: TypeScript: a function a symbol declares by name, a handler or a closure a
// hook builds, is reached only when its name is used, and a call inside it is judged
// by it; a destructured name and a shorthand in the object a hook returns are not
// uses, so a hook closure a page destructures and never calls never runs.
// v436: Swift: a directory-to-directory edge synthesized from a type reference names
// the file that makes the reference, not another file of the source directory, so a
// layer finding on it points at code that uses the type.
// v437: Go: a composite literal or field type of another module's type, named through
// an import ("goauth.LibraryConfig{}"), gets an instantiates edge under its import
// path, so a library loaded beside its consumer sees its types used.
// v438: Go: whether a type is the module's own is read from its package list, so a
// standard library type with a slash in its path ("net/http.Server") gets no usage
// edge, and a type in a single-directory package at the repository root gets one.
// v439: TypeScript: a reachable client call carries how it is triggered: client_trigger
// poll, mount or action, client_every_page, and client_poll_ms when the code states the
// interval; read from timers, refetch intervals, event handlers and the root layout.
// v440: TypeScript: a function defined as a property of an object that is returned or
// assigned (a store's methods, also through a wrapper call) runs when its name is
// called, not when the object is built; a module's top level runs on load, so it
// passes on mount, never the poll or action that reached something in it.
// v441: Go: a retry loop (a counter bounded by a literal, a constant or a configured
// field, never picking out an item, leaving once the call succeeds) is no scaling
// loop: a call in it repeats one request, not one per element.
// v442: Go: a local is typed by a type assertion (also `v, ok := x.(*T)`), by the
// field it is assigned from, and by indexing a collection whose element type is
// declared (a named slice, array or map type, or a struct field declared as one),
// so a method called on it resolves; `x.items[i].M()` resolves the same way, and a
// range over such a collection types its value. A field of a predeclared type
// (`Err error`) no longer gives a call through it a package-qualified "error.Error".
// v443: Kotlin: a package declared in several directories (a module and its testing
// support, multiplatform source sets) no longer sends every import of it to the
// directory the package index prefers: a call, receiver type, constructor or import
// edge naming something only a sibling directory declares is re-homed there. A
// multiplatform test source set (src/jvmTest, src/commonTest) is kept out of the
// JVM package index like src/test; a test file's import still resolves into a
// package only test sources declare, and a test's bare call to a function of its
// package reaches the one its main source set declares. A constructor call of a
// class the repository declares is an instantiates edge to the class's name, not
// its simple name.
// v444: Python: an ALL_CAPS name in a value position (a default, an argument, a
// collection element) is a constant the function names, not a class it constructs.
// An unannotated method returning an instance of its own class (`self.__class__(…)`,
// `type(self)(…)`, self, or such a method's result) types what it returns, and an
// attribute assigned `param or Ctor()` (also `mod.Ctor()`) has the constructor's type.
// v445: Rust: a method called on a receiver whose type the source states resolves
// to that type's method (or a default of a trait it implements) instead of the bare
// name: self, a parameter's or let's written type seen through &, Arc, Rc and Box,
// a struct literal, a struct field's declared type, and what a function of the
// crate is declared to return, evaluated across files. `Type::f()` resolves the
// same way. `Default::default()` and the other conversion traits called through
// their own name no longer instantiate the trait.
// v446: Swift: a member call on a receiver whose type the source states (self, a
// typed parameter, a let or var with a type annotation or constructed from a type)
// binds to the method that type, one of its extensions or its nearest supertype
// declares, where the name alone was ambiguous and left the call bare.
// v447: TypeScript: a class field that holds a value (no initializer, or one that
// is not a function) is a variable, not a method, and reading `this.<field>` is a
// names edge, not a call; a field holding an arrow function stays a method. `new
// T(…)` of a class the file imports or declares is an instantiates edge. A local
// assigned `this.method()` takes the method's annotated return type, as does a
// call on `this.method()`.
// v448: TypeScript: a class declared inside a wrapper function keeps its fields; the
// wrapper's plain-variable filter dropped them once they were variables (v447).
// v449: Kotlin: a call under a prefix operator (`!canRetry(e)`, `-size()`,
// `!queue.isEmpty()`) is a call. The grammar binds the operator tighter than the
// call, so the callee or the receiver was a unary expression and nothing was recorded.
// v450: Kotlin: a class, object or enum of the repository used as a value (a when
// condition, an argument, an initializer, an assignment, a return, an enum entry
// through its enum) or in a type test is a names edge to it, also when imported by
// its nested name. Before, only a call or a constructor recorded a use.
// v451: Swift: `Type.self`, a type handed on as a value, is a names edge to the type
// where the project declares it.
// v452: a Gradle test source set (`src/<target>Test`: androidHostTest,
// androidDeviceTest, jsTest, linuxX64Test) is test code for every analysis and
// carries the test module role, not only the five per-target sets listed before.
// v453: a module named for test support, by a test word and a support word in its
// '-'/'_' tokens (okhttp-testing-support, core-test-utils, dubbo-test-common), is
// test code and carries the test module role.
// v454: Kotlin: a body-less annotation class under annotations (`@Qualifier
// annotation class AppScope`), which the grammar reads as an expression, is declared;
// and the types an annotation's arguments name (`@ExtendWith(Ext::class)`,
// `@RunWith(Runner::class)`) are names edges of the class or function it annotates.
// v455: TypeScript: an interface's members are declared (`<dir>.<Interface>.<member>`,
// abstract): a method signature or function-typed property is a method, another
// property a variable. A call through a value of the interface's type lands on one,
// and the member carries performs_io when an implementer's method does.
// v456: TypeScript: a name destructured from a typed parameter (its own annotation,
// or the first parameter of the function-type alias its variable is annotated with)
// and a member read through a typed local (`app.scene.m()`) take the type their
// declaration states, also in another file, so a call on them resolves.
// v457: Kotlin: a bare call inside an extension function is a call on the receiver
// unless the package declares that function: it goes to the receiver type's method,
// and on a type the repository does not declare it no longer names a package
// function that does not exist.
// v458: Kotlin: a Hilt @Module with @InstallIn is framework_registered: Hilt installs
// it and nothing names it. A plain Dagger @Module is referenced by its component.
// v459: Kotlin: a top-level declaration the grammar misreads as an expression
// (two or more stacked annotations with another top-level declaration after it) is
// recovered: a class or interface read as an infix expression is declared with its
// members, and annotations split off a declaration the grammar kept are its again.
// Body-less classes under stacked annotations, chained into one expression, are each
// declared with their own annotations.
// v460: Kotlin: a class literal (`Foo::class`) and what is read off one (`.java`,
// `.simpleName`) no longer record calls to members named `class`, `java` or
// `simpleName`; the literal still names its type.
// v461: Go: a range over a registry of handlers is bounded: an unexported field of
// the method's receiver holding an interface or function slice or map, written in
// its package only by constructors, providers, registration hooks, init or a
// composite literal. Its trip count is the wiring, so a call in it is no call per
// element of anything that grows.
// v462: Swift: a URLSession request's method is the one set on the request built from
// its path, followed within the function past a multipart body, and no longer one
// borrowed from a neighbouring function's request.
// v463: TypeScript: a reached client call names the pages whose code reaches it
// (client_pages), and a store selector's `{ save: state.save }` hands save on without
// using it, so an action no component takes is never sent.
// v464: Swift: a call on a stored property of the enclosing type binds to the type it
// states, bare or through self; a property typed as a protocol binds to the one type
// outside the tests that conforms and declares the method.
// v465: Kotlin: invoking a value of declared type calls its operator invoke (a use
// case held by a property or a parameter, or reached through another property), and
// an extension function's calls on the receiver's properties use the types the
// receiver's own file declares.
// v466: Vue: what <script setup> references the component references, a Pinia
// defineStore is a store whose setup or actions are walked, Nuxt auto-imports stores/
// like composables/, an app.component() registration resolves template tags, and a
// template is read to its balancing </template>, past nested slot templates.
// v467: TypeScript: Vite resolve.alias, Nuxt built-in and configured aliases and
// tsconfig.app.json resolve imports, recorded as resolved_via (or unresolved_reason
// for a customResolver or a computed replacement); a Vite HTML entry's module
// scripts are read; an import of a folder module binds to the folder, and a call
// through a barrel index reaches the symbol it re-exports.
// v468: TypeScript GraphQL: a schema loaded by path is read as server SDL, a field is
// handled_by its resolver (the decorated method, or the one resolver-map member named
// Root.field), and the code an operation is written in, or the code importing its
// .graphql document, calls it.
// v469: TypeScript: an Express router's "/" is its mount point and app.use(router)
// mounts at the parent's root; Cypress *.cy.* files are tests; a test file records
// the requests, page visits and GraphQL operations it hits; a client operation
// records its operation name.
// v470: TypeScript: in-process events and job queues (Medusa subscribers and
// emits, Directus emitter and hooks, a file's EventEmitter, BullMQ) are topics the
// code on each side publishes or subscribes to, a Node event under its emitter;
// event names written as exported constants are resolved. __fixtures__ is a test
// segment.
// v471: TypeScript: the code an event or GraphQL operation sits in is the nearest
// declaration that is a symbol; a variable local to a function no longer stands for it.
// v472: TypeScript: Tailwind design tokens (tailwind.config.*, presets and plugins
// with spreads and imports followed, v4 @theme) are constant symbols, and the
// components of a Tailwind project name the tokens their class strings, and an
// Angular component its template, use.
// v473: TypeScript: a Tailwind class belongs to the declaration it is written in (a
// component, a variants constant), found by line, not to the whole file.
// v474: TypeScript: a bundler alias built from a module-scope const of the config
// (const root = path.resolve(__dirname, 'src'); '@/': `${root}/`) resolves.
// v475: TypeScript and Python: symbols carry their span (end_line), and a symbol that
// stands for its whole file (a synthesized Vue, Svelte or Ember component) spans it.
// v476: Go: symbols carry their span (end_line): a function or method its body, a type
// its declaration, an exported var or const its spec, an interface method its signature.
// v477: Java, Kotlin and Scala: symbols carry their span (end_line), a recovered Kotlin
// declaration to the end of its body.
// v478: C#: symbols carry their span (end_line), a minimal-API lambda handler its lambda,
// a Razor component and a XAML view their whole file. F# and VB.NET carry none yet.
// v479: PHP and Rust: symbols carry their span (end_line).
// v480: Swift and Dart: symbols carry their span (end_line), a Dart method or function
// to the end of its body, which the grammar parses as a sibling of the signature.
// v481: C and C++: symbols carry their span (end_line); a prototype merged with its
// definition takes the definition's span with its file and line.
// v482: TypeScript: a tsconfig `paths` entry with several targets resolves to the
// first that names an indexed module; an aliased import naming no module of the
// repository carries unresolved_reason missing-target, and its names bind to nothing.
// v483: TypeScript: a Vite HTML entry's inline module scripts give the page a file_ref
// naming what they use, so impact on an imported module lists the page.
// v484: TypeScript: React Router pages (JSX <Route> of v5 and v6, nested, and route
// objects given to createBrowserRouter and its siblings) are page routes, handled_by
// the imported component they render.
// v485: TypeScript: a Vite or Nuxt alias object given by name resolves: a const of the
// config (the `{ alias }` shorthand included), or one a relative module exports.
// v486: JavaScript *.test.js / *.spec.js (and .jsx, .mjs, .cjs) are tests, as their
// TypeScript twins are: ignored as production code, read for their test_ref.
// v487: TypeScript: a function that uses a module-scope value without calling it
// (hands it on, lists it in an object, passes it) names it; an object literal's
// declaration has_method the functions it holds.
// v488: TypeScript: a Node event written as a constant or a conditional resolves under
// its emitter (a variable marks dynamic-event-name), and an emitter another file
// exports is the same emitter where it is imported or built from its class.
// v489: TypeScript: a stylesheet's @apply lists use Tailwind tokens; Tailwind's own
// package declares no tokens; a Pothos builder imported from another file is read,
// and its plural queryFields/mutationFields declare a field per key.
// v490: Ruby graphql-ruby: a root type may be a module (an edition's prepended root);
// mount_mutation and mount_aliased_mutation declare a field named after the class's
// graphql_name, handled_by its resolve; a class records its graphql_name.
// v491: TypeScript: every script under __tests__/ is test code, whatever its name.
// v492: React Router: *Route wrappers with a literal path, optional segments as both
// pages, and route-object arrays in a file that imports RouteObject.
// v493: TypeScript: the paths an alias's missing-target check looks for on disk key
// the cached facts, so a target created or deleted later re-extracts.
// v494: Tailwind: a token name several themes declare is a token per declaring
// directory, and a class names the declaration its project reaches nearest.
// v495: Tailwind v4: a @theme variable belongs to the longest namespace it starts
// with (--text-color-*, --font-weight-*), not to --text or --font.
// v496: Tailwind: of two themes a stylesheet @imports that both declare a name, the
// later import's declaration is the one a class names.
// v497: Tailwind reads a repository's package.json files from disk, so an index that
// ignores JSON still knows which projects use it.
// v498: Ruby async messaging and Rails draw/module routes; Swift Tuist convention targets
// and route-base requests; Kotlin scope-function receivers; TypeScript: Next.js routes
// only in an app's own app/ and pages/, asset imports marked; extractors walk a symlink's
// checkout.
// v499: Swift: a call bound to an extension of a type declared elsewhere also keeps
// the declaration, since the two are overloads.
// v500: Python, TypeScript, Rust and Dart record the decorators and attributes above a
// declaration as span_start, so its body_hash covers them.
// v501: Rust parameterized test macros (test_case, test_matrix, rstest) emit test
// references instead of production symbols, including crate-qualified attributes.
// v502: Rust: a method of an `impl Trait for Type` whose trait the repository does not
// declare is dispatched by that trait's callers (poll_send, visit_str, deref_mut), not
// by name: it is an override, not an unreferenced method.
// v503: Rust: an associated type or const of an `impl Trait for Type` whose trait the
// repository does not declare is the trait's, like its methods: an override.
// v504: Rust: a type written in a type position (a signature, a field, an alias, a
// turbofish argument, an annotation, a bound, a const or static's declared type) is a
// names edge of the declaration it is in, and so are the headers of traits and impls and
// the signatures of trait methods. Not named: Self, _, the generic parameters in scope,
// an associated type (T::Item) or its declaration, a prelude type the repository does not
// declare, a name the same module or block imports from outside the repository (wherever
// the `use` sits in it), and a type written with a std path. A module-qualified name is
// always named.
// v505: Rust: #[unsafe(export_name = "...")], the Rust 2024 spelling, marks a function the
// linker exports as a runtime entry point, as #[unsafe(no_mangle)] does, also when
// written inside #[cfg_attr(cond, ...)]. A function under #[op2], #[bench], #[lang],
// #[panic_handler] or #[rustc_std_internal_symbol] is one the runtime calls.
// v506: Rust: a call through a renamed import (`use a::f as g; g()`) reaches the function
// the import names.
// v507: Rust: a `use x::{self as y}` binds no alias; an alias leaves what the original name
// meant before; a call through an import of another file is not recursion; a type imported
// through a file module that also has a directory resolves, and so do its methods declared
// in that directory, and so does a type re-exported by `pub use` or reached through a
// `type` alias; `cfg_attr` matches a whole path.
// v508: TypeScript: a function in an object literal a top-level function returns is a symbol, "<dir>.<fn>.<key path>" with member_of, carrying a span and no edges.
// v509: A fact in a multi-repo snapshot says its path was prefixed (repo_prefixed), and an id hashes the repository-relative path, so a declaration has one id alone and at any place in a cluster. A prior union without the mark cannot be carried.
// v510: Python: a function nested in a function or method is a symbol, "<owner>.<path>" with member_of, carrying a span and no edges.
// v511: A symbol lists the named functions nested in it that have no symbol of their own (nested: "<name>:<line>-<end_line>"): TypeScript and JavaScript local functions, function-valued variables, keys and methods; Go function literals bound to a name; Rust fn items and let-bound closures.
// v512: Rust: a const generic is a generic parameter, not a type; a union is a declaration
// like a struct; a generic associated type's own parameters are not types; and a generic
// parameter of a type alias is not the local type of the same name.
// v513: Rust: a generic parameter in scope (of a function, impl, struct or alias) is never
// the local type of the same name, in receiver, path-call and return typing.
// v514: Rust: a union carries union: true, as a C++ union does.
// v515: Ruby: a package.yml whose enforce_dependencies or enforce_privacy is "strict"
// is a packwerk package (enforced, strict recorded), not a parse failure that drops it.
// v516: OpenAPI: a spec under a bundle directory (bundled/, bundle/, dist/) declaring
// exactly the operations of a spec outside one is its bundled copy, and is read once.
// v517: Rails: `namespace :x, module: 'y'` puts its controllers under module y (the URL
// keeps x), as `path:` overrides the URL and keeps the module.
// v518: Rails: a bare verb inside a namespace with no controller in scope is offered the
// module path as its controller (`namespace :bins do post :x end` -> bins#x), bound
// only where declared; an explicit empty path (`delete ”`) is served at the scope's path.
// v519: Rails: `use_doorkeeper` draws Doorkeeper's OAuth routes (/oauth/token, revoke,
// introspect, authorize, …), honouring skip_controllers, controllers(...) and scope:.
// Ruby messaging: an ENV lookup in a topic is named after its variable ({shop_env}).
// v520: TypeScript client pages: a name resolves in its own module first (declared, imported,
// imported under a new name, or re-exported through barrels: `export { X as Y } from`,
// `export { X as default } from`, `export *`), and falls back to other modules' symbols only
// for a member, only to ones visible through the file's imports, never to a local scope, a
// private declaration, a type, a class's data field or test code. Parameters, enum members,
// JSX attribute names and type annotations are not uses. Pages are the framework's routes,
// symbols are keyed by file, a function's returned members are reached with it, and a call
// reached from every page of an app over 20 pages is client_every_page. e2e-tests/ is test code.
// v521: Go: a call to the module's own route registration helper (a router, a method and a
// path parameter) is a route, with its operationId argument; string constants built from
// others are read; `x := pkg.NewT(...)` and `pkg.NewT(...).M` name T's method. Next.js: a
// page, layout or other segment re-exporting a named component as its default, and a route
// file re-exporting its verb handlers, are handled by them through barrels. OpenAPI: the path
// the spec's servers share is recorded as server_base.
// v522: Scala: Kafka topics named in a module's HOCON configuration (src/main/resources/*.conf
// of a module that talks to Kafka), with their direction from the block they sit in. Go: a
// fmt.Sprintf URL is read from its first slash, and a base variable named for a service
// (ordersURL, cfg.LedgerBaseURL) is its target hint. TypeScript: a file taking its client
// from one service-named factory (getLedgerClient()) hints that service.
// v523: TypeScript: a verb-named client call (`client.get('/x')`) is labelled axios only in a
// file that uses axios; any other client is http-client.
// v524: a client call's target_hint records where it came from (target_hint_from) when
// that names a service: an environment variable (Go, Ruby, PHP, TypeScript), a
// SCREAMING_CASE constant (TypeScript) or a declared client's service name (Feign,
// configured TypeScript clients). A hint read off a variable or field name carries none.
// v525: Python: a local bound to what an imported function or a method returns
// (`e = await get_engine()`, `Registry.default()`, `f().session()`) is typed by that
// function's return annotation, so calls on it resolve, with the implementor calls a
// typed receiver gets.
// v526: TypeScript: a local bound to what a function or method returns, in this file or
// another (`const e = await getEngine()`, `Registry.default()`, `make().session()`), is
// typed by its return annotation, `Promise<T>` read as T once awaited, or by the class
// every return constructs, so calls on it resolve.
// v527: Kotlin: a local or property bound to what a function or method returns
// (`val e = makeEngine()`, `Registry.default()`, `Pool.create()`, `make().session()`) is
// typed by its declared return type, the class an expression body constructs, or for a
// builder's `= apply { … }` and `= this` the class it is declared in, so calls on it
// resolve. A class reached by name (`Outer.Builder(…)`) is constructed, and a simple
// return type names a nested class of the function's own class first.
// v528: Java and C#: a `var` bound to what a method returns, and a call on a call's
// result (`var e = EngineFactory.make(); e.run()`, `make().session().commit()`), are
// typed by the method's declared return type; in C# `await` on a `Task<T>` or
// `ValueTask<T>` gives T.
// v529: C++: `auto x = f()` is typed by the return type of the function it calls, a free
// function, a scoped one or a method of a typed receiver, when that type is a project
// class through a pointer or reference and no template, so calls on it resolve.
// v530: Rust: a let bound to what a free function returns (`make_engine()`,
// `factory::make_engine()`), and `?` on a call returning Result<T, _> or Option<T>, are
// typed, `.await` passing through. PHP: a local takes the type of the object it is
// assigned or of what a method it is assigned from declares it returns, and a call on
// a call's result is typed the same way.
// v531: Scala: a val or var in a def body is a local of the def, not a member of the
// enclosing type, so the calls in its initializer are the def's. A local is typed by
// its ascribed type, the class it constructs, or what the def it is assigned from
// declares it returns, and a call on a call's result is typed the same way.
// v532: Ruby: a local or instance variable assigned `X.new` is typed as X (an instance
// variable class-wide, through ancestors, when every assignment agrees), and a call on it
// reaches the method X or an ancestor declares; an unresolved spelling is kept.
// v533: Ruby: a variable assigned from a model finder (`User.find`, `find_by!`, `first`,
// `create`, ...) is typed as the model, an STI subclass included.
// v534: Ruby: a method's return type is inferred from its body (every return and the
// last expression agreeing: X.new, new in a class method, self, a typed variable,
// @x ||= X.new, another method's result), so a variable assigned from a factory, a bare
// call of a memoized reader or attr_reader, and a chain of calls are typed.
// v535: Ruby: a YARD `@return [T]` tag (nil aside, `self` in an instance method) naming a
// class of the repository declares the method's return type, ahead of what its body is
// inferred to return; a core or library type leaves the inferred one.
// v536: Rust: a call written in an item-level #[error("...", f(x))] (thiserror) on a struct
// or enum is a reference of that type, as it already was on a variant or a field.
// v537: Grammars: go-tree-sitter at upstream commit adc13ff (ABI 13..15) with
// tree-sitter-c v0.24.0, tree-sitter-rust v0.24.2 and tree-sitter-python v0.25.0, so C,
// Rust and Python files parse with the newer grammars' trees.
// v538: C#: the grammar is the upstream tree-sitter-c-sharp v0.23.5 module at ABI 15,
// not a vendored copy regenerated at ABI 14.
// v539: Dart: the parser is the one upstream generated at ABI 15, vendored verbatim,
// not a local regeneration at ABI 14 from the same grammar.json.
// v540: Swift and Scala: the vendored parsers are regenerated with tree-sitter-cli
// v0.27.1, Swift at ABI 15 and Scala still at ABI 14.
// v541: the tree-sitter runtime is vendored (internal/treesitter) with adc13ff's two
// error-recovery changes reverted, so files with syntax errors recover as under v0.24.
// v542: C#: tree-sitter-c-sharp at master 8c0abe0, for C# 14 syntax and the
// `(IDENT) && EXPR` cast fix.
// v543: Dart: the vendored grammar is upstream 0038280, which parses primary and
// concise constructors; a primary constructor and its final/var fields are symbols.
// v544: C#: the grammar is vendored again, 8c0abe0 with `*` accepting a cast, `++p`
// and `p++`, which upstream rejects and which cost whole unsafe files their symbols.
// v545: C#: a type declared both in a reference assembly (a `ref` project directory)
// and in its implementation resolves to the implementation, and the pair no longer
// makes its simple name ambiguous.
// v546: C#: grammar patches 02-04, `ref partial struct`, `allows ref struct` and the
// `safe` modifier, each a declaration upstream's grammar rejects.
// v547: C#: grammar patch 05, `*(T*)&x`.
// v548: a linked git worktree nested in the repository is pruned by the walk and by every
// extractor that walks the tree itself, so its files no longer feed package and alias
// resolution of the checkout that contains it.
// v549: TypeScript: the client and server route passes skip comments, and a client
// URL template that nests another template is read whole, so `/x${q ? `?${q}` : ""}`
// is the route /x, not the source fragment /x${q.
// v550: TypeScript: an import of a workspace member by its package name (npm, Yarn,
// pnpm and Bun workspaces) resolves to the member's source through its exports or
// entry fields, mapping a build output back to src; a tsconfig path that names no
// file falls back to the same. package.json now feeds the TypeScript cache key.
// v551: Go: a method used as a value (`srv.Use(s.auth)`) is a calls edge to it, resolved
// as the call would be and only when the module declares that method.
// v552: Go: packages and their symbols are named by import path, the module path their
// go.mod declares joined with the package's place in the module, and an internal import
// targets that path as written; the module fact keeps the directory as its File.
// v553: Go: a ServeMux pattern naming a method ("POST /items"; chi's Handle and
// HandleFunc too) is a route of that method on the path, the host and "{$}" dropped.
// v554: Go: an embedded type's implements edge names the type as every other type
// reference does (its package's import path), not as the source spells it.
// v555: Calls through inheritance: Java, Kotlin, C#, PHP, Ruby, Swift, Rust and C++
// record the subtype an inherited call went through (inherited_calls); Rust names the
// trait an impl is for as declared and resolves its default methods; C++ looks a
// receiver call up through the class's bases; Kotlin and C# resolve an inherited bare
// or this-call; Python, Scala, Dart and C++ leave the self-calls their file cannot
// place to the inherited-calls binder (member_calls).
// v556: Calls through attributes: Python, TypeScript, Java, Kotlin, C#, PHP, Scala and
// C++ record a class's attribute types (field_types) and the calls through an
// attribute their file cannot type (member_calls), which the inherited-calls binder
// resolves through the base classes; Scala types class-body vals, C# reads `this.x`
// receivers, Go promotes an embedded struct's fields, and a TypeScript field read
// for a call (`this.helper.work()`) is no longer a call to `helper`.
// v557: Dart: a call on a local whose declaration names its type (`final c =
// Concrete()`, `Concrete c = ...`) binds through that type and its supertypes, and a
// call through a subtype keeps the subtype (inherited_calls).
// v558: Kotlin: a file the grammar cannot parse because a body closes on its
// member's line (`class A { fun f() {} }` with more code after it) is parsed again
// with a `;` before that `}`, so its declarations are no longer lost.
// v559: Swift: the top-level statements of main.swift are a `<dir>.main` function,
// the program's entry point, instead of calls owned by the file.
// v560: Go: a type named in a function's signature, a var it declares, make or new,
// or a type assertion is an instantiates edge from that function, so a type used
// only that way is no longer dead code.
// v561: Go: a package-level var whose initializer holds a function literal is a
// symbol, exported or not, owning that code's calls and type uses.
// v562: Go: a /* */ comment inside a SQL string is skipped like a -- comment, so a
// hint between DELETE and FROM no longer hides the table.
// v563: Go: a query naming its table through a package string constant, assembled
// with fmt.Sprintf or +, is read as the text it builds.
// v564: Go: a function depends_on the tables the queries in its body, or in a
// package-level value it refers to, name.
// v565: Go: a method of a generic type with several type parameters (`*Pair[K, V]`)
// is named by its type instead of "pkg..Method", and a call through a field of that
// type resolves.
// v566: Go: a function records where the function values it handles go
// (func_flows), and a closure that goes somewhere is a symbol of its own.
// v567: OpenAPI: a root spec named *.partial.yml (it has an openapi header) is read;
// a partial fragment is still read only through the $ref that pulls it in.
// v568: Go: method-set matches the implementer rules reject (a one-method
// interface with several, or beside a stated implementer) are implementers_candidates.
// v569: Go: a file with a declaration that fails to parse keeps the declarations
// that parsed whole, instead of being dropped.
// v570: C#: the type arguments of a generic method call and a foreach variable's
// declared type are names edges to the declared types they mention.
// v571: Swift: a request path interpolating a string property its file sets to
// one literal reads that literal ("\(endpoint)/details" -> shelves/{}/details).
// v572: Go: a call to an HTTP helper names its verb as an argument of its own
// (http.MethodPost, "POST") and may build its path where it passes it.
// v573: TypeScript: a Next.js layout seeds the pages beneath it, so a call only a
// layout reaches names those pages in client_pages.
// v574: Kotlin: a supertype of the same package in another module is re-homed, so
// its implements edge reaches the declaration instead of the bare name.
// v575: Go: an HTTP helper's path built with fmt.Sprintf is read at its call site.
// v576: TypeScript: a verb call on a client the file builds reads a path relative
// to its base URL (gateway.post(`orders/v1/carts/${id}`)), rooted at "/".
// v577: Kubernetes manifests are read: each object is a symbol named
// <dir>.<Kind>.<name> in its directory's module, and the names it uses (a Service's
// selector, an Ingress or HTTPRoute backend, a pod's ConfigMaps, Secrets, claims and
// service account, a binding's role, a scaler's target) are depends_on edges,
// resolved in the same directory first and then only when unique. Ansible detects
// a role only by a roles/<name>/ directory holding tasks, handlers, meta, defaults
// or vars, so a directory merely named roles is no longer Ansible.
// v578: kustomize. A kustomization is a symbol depending on the objects in the files
// it lists, the kustomizations and components it includes, and the objects its
// patches target; a patch file is no longer an object; configMapGenerator and
// secretGenerator entries are objects. A reference resolves in the referrer's
// directory, else in each kustomize build holding it (one edge per build that emits
// exactly one candidate), else uniquely in the repository.
// v579: Helm. A chart is a module and a symbol <dir>.Chart.<name> depending on the
// charts it loads (its charts/ subcharts, file:// dependencies, and a registry
// dependency the repository holds as the one chart of that name whose version
// satisfies the constraint) and on the resources its templates emit. Named
// templates are symbols; include and template actions are calls edges, resolved in
// the chart and then across what it loads, unique or not at all. Resources are named
// by a literal metadata.name or by their path under templates/. Chart.yaml (and a
// Helm 2 requirements.yaml) dependencies are declared packages of a new helm
// ecosystem, resolved against the chart's own Chart.lock. A kustomization's
// helmCharts entry depends on the chart when the repository holds it.
// v580: Helm values. Keys of a chart's values.yaml two levels deep are variable
// symbols (global and keys passed to a loaded chart excluded); every .Values read,
// through $, a root-holding variable, a dict key, index with literal or variable
// keys, a dotted path string the chart declares, or a template written inside
// values.yaml, is a names edge. A read made by another chart's named template is
// credited to this chart's carrier that reaches it. NOTES.txt and files with no
// literal kind carry their calls and reads on a file_ref; template actions spanning
// lines are read whole. A library chart's module is published, and an unread helm
// value is a high-confidence orphan.
// v581: wiring between workloads. A literal env value, or a ConfigMap entry, that is
// an address (a URL, host:port, dns:///host:port, or a .svc name) of a Service the
// repository declares is a depends_on edge to it, port checked against the Service's
// ports; a bare word never is. A workload whose image skaffold.yaml builds carries
// build_contexts, and the workload-source binder draws a module dependency from the
// manifest's directory to each code module in that build directory.
// v582: a kustomize generator's object says which field generates it in `generator`,
// no longer in `generated`, which the engine sets on facts from files with a
// code-generator banner (release manifests carry one). Every literal kind at column 0
// outside a define is a Helm resource, so the alternatives of an if/else in one
// document are each a symbol sharing the document's references. A YAML file named
// *pod.yaml marks a repository as holding manifests.
// v583: an Argo CD Application carries its release as props (destination cluster
// and namespace, project, source repository, path and revision, chart and chart
// version, from a Helm source or a plugin's CHART_NAME/CHART_VERSION, plugin,
// release name) and depends on its AppProject and, when its source is a plain path
// of this repository (no plugin, no chart), on that path's kustomization or objects.
// v584: the values files of an Application whose chart is remote (its source path
// is local and holds no chart or kustomization) are read: helm.valueFiles, or the
// path's *values* files with a file named for a cluster belonging to that cluster's
// Application, merged in order. image, replicaCount, autoscaling min/max, resources,
// UPPER_SNAKE env and namespaced in-cluster addresses become props.
// v585: an address in a release's values is a depends_on edge to the Application
// serving it: deploying to the address's namespace (the caller's, when none) and
// serving the name by release name, own name, app label or name-<cluster>, in the
// caller's cluster, else the one such Application in the repository.
// v586: an object declared again in another file of the same directory (one copy per
// cluster) stays one symbol and lists every declaring file in declared_in.
// v587: layered values. A values directory beside the nearest ancestor of a plugin
// Application's path contributes the files whose names (number prefix dropped) split
// wholly into what the Application answers to (cluster, region, workload, labels,
// project, namespace, names), or say global/common/default/all/base/shared; merged
// in name order before its own values.
// v588: release addresses are joined to Applications by the release-addresses binder
// over every repository, not in the extractor: an Application states serves and
// environment, and an address resolves in the caller's cluster, else in its region
// and environment, else to the single candidate.
// v589: Dart tear-offs in function bodies and module initializers emit names
// edges, preserving callback usage without inventing calls or propagating I/O.
// v590: Dart qualified calls bind only to declared members, including the
// declaring type repeated in named-constructor identities.
// v591: Dart calls retain receiver scope; typed and lexical targets drive I/O
// propagation and loop metrics, without global method-name inference. Constructor
// initializers preserve lexical calls that global guesses previously masked.
// v592: Dart retains source receiver evidence for I/O, resolves inherited and
// import-prefixed members, preserves initializing-formal types, reads accessor
// pairs consistently, and deduplicates calls after target rewriting.
// v593: Dart lexical binding scopes, library visibility/parts, cascade writes,
// parenthesized I/O provenance, and untyped Retrofit methods.
// v594: Dart null assertions, typed loop bindings, verified constructor-local
// inference, visible extensions/functions/import alternatives and stable getters.
// v595: Dart declaration-backed getter/field/global/return types and scoped
// initializer aliases; SDK manifest URIs, implicit core and prefixed constructors.
// v596: Dart receiver types keep their type arguments, so a field, getter or
// method result declared as a class type parameter resolves to the argument.
// v597: Dart: widget in a class extending State<X> is an X.
// v598: Dart: a read of a state-management provider is typed by the provider's declared
// type arguments, and an enum constant's members resolve on the enum.
// v599: Rust: a name a module imports from outside the repository is still a reference to
// the module's own declaration of that name, as with feature-gated twins.
// v600: Rust: a crate is found by its [lib] name and by a dependency's `package` rename
// (inline or as its own table, ahead of any workspace package of that name unless the
// renamed crate is a facade over it, or inherited from [workspace.dependencies], written
// dotted or as a table), and a `use` that starts from a module imported in the same module
// scope resolves into it.
// v601: Dart: calls on dart:core, async, collection, convert, math, io and typed_data
// types resolve against bundled SDK signatures when the repository has no SDK sources.
// v602: Dart: calls on Flutter framework and dart:ui types resolve against bundled signatures.
// v603: C/C++: a loop macro over a call inside a body, `FOR_NODES(next()) { ... }`, no
// longer defines the callee at the call site.
// v604: Dart: a closure passed to an iterator method is walked once, at the loop's
// depth, so its branches count once in cyclomatic.
// v605: Go: a Kafka topic in a Topic or TopicName field at any depth of a literal, held
// in a variable, built by a package helper, or written out in a subscription registration.
// v606: Go: a package main under tools/, scripts/, hack/ or dev/ publishes and consumes no topic.
// v607: OpenAPI: an operation carries its spec's title and server host.
// v608: OpenAPI: an operation a gateway facade spec exposes by reference carries the
// facade's gateway path.
// v609: TypeScript: a Fastify plugin's routes serve where the app takes the plugin, and a
// server file's registrations on its app or a chained app are not outbound calls.
// v610: TypeScript: a request helper may call an axios.create() instance, and an awaited
// generic call is read through the await.
// v611: Python: a function names the types its parameter and return annotations name,
// and a class the types its annotated fields name, string forward references included.
// v612: Python: a call through a module beside the importing script, or beside a directory
// above it, resolves into the repository rather than to a library.
// v613: Scala: a declaration names the types its signature, fields and type arguments
// name, where the file, its imports or its package declare them.
// v614: Kotlin: a declaration names the types its signature, properties, constructor
// parameters and type arguments name.
// v615: Go: a package-level var uses the types its declared type and initializer name,
// and a generic call the types of its type arguments.
// v616: gRPC: a message names the messages its fields hold, and an RPC its request and
// response messages.
// v617: a Gradle src/testFixtures source set is test code.
// v618: TypeScript: an import the compiler erases (import type, all-type clauses)
// is marked as type-only coupling.
// v619: Kotlin and Java modules name the build module they compile into.
// v620: a CamelCase directory ending in Mocks (CustomMocks, GeneratedMocks) is test code.
// v621: Swift: a root Package.swift's default target path is Sources/<name>, not ./Sources/<name>.
// v622: Kotlin Retrofit paths substitute the file's string constants (${ROUTE_PREFIX}/x).
// v623: Swift: a client route with an unresolved interpolation takes the path and verb
// of the "// @endpoint" comment above its builder.
// v624: Go net/http and Kotlin Retrofit/servlet routes are not read from test sources.
// v625: Rails: a draw(:key) placeholder route goes once the drawn file is parsed.
// v626: Ruby: constants named at file scope (initializer blocks) are module coupling.
// v627: Ruby: a block on a blockless each_slice enumerator runs once per batch.
// v628: packwerk usage ignores constants defined under a package's config/ tree.
// v629: Go: a pager that stops on an empty page, and a range over slices.Chunk, are batch loops.
// v630: Go: a limited write loop that stops on a short RowsAffected() is a batch loop.
// v631: Ruby: a Rails view helper module (app/helpers) is concrete for abstractness.
// v632: Go: symbols list the calls edges that hand a function over as a value (value_refs).
// v633: performs_io does not propagate over value_refs edges.
// v634: Ruby: scheduler configs (sidekiq-cron class:, Temporal workflow:) name the classes they run.
// v635: Kotlin: a repository is Android when any module (up to three levels deep) has a manifest.
// v636: Next.js: aliased route handlers (export { fn as GET }) and generate* convention exports.
// v637: Python: behave / pytest-bdd step definitions are framework-registered.
// v638: Kotlin: a top-level declaration the grammar reads as an assignment is reparsed alone.
// v639: k6 scripts: default export, lifecycle exports and scenario exec targets are roots.
// v640: Kotlin: a function the grammar reads as an annotated expression is reparsed alone.
// v641: Python: Jupyter notebooks are read for the production symbols their cells call.
// v642: dbt is a new FileOwner (.sql, .yml/.yaml, dbt_project.yml), which reshuffles shared files.
// v643: dbt emits the table each model builds; LookML is a new FileOwner (.lkml/.lookml).
// v644: HCL: Terragrunt units become modules with include, source and dependency edges.
// v645: Avro is a new FileOwner (.avdl, .avsc).
// v646: Rego is a new FileOwner (.rego).
// v647: Kubernetes: Istio VirtualService and DestinationRule reference Services and Gateways.
// v648: Go: only a call that sets a subscription up (Register, New, Add, Create,
// Subscribe) takes its topic as a plain string; verifying or cancelling one does not.
// v649: a C/C++ preprocessor line (#include, #if) ends a file's leading comment
// block, so a comment below the includes is not read as a codegen banner.
// v650: Kotlin: an Android manifest under an examples, samples or demo directory does
// not make the repository an Android one.
// v651: Ruby: db/structure.sql written by mysqldump is read too (backquoted names,
// keys inside CREATE TABLE, a table closed by ") ENGINE=…;").
// v652: dbt: exposures become symbols exposure.<project>.<name>, depending on
// the models and sources they read.
// v653: Python: a notebook's queries name the tables they read (FROM/JOIN of a
// qualified table in a cell holding a SELECT).
// v654: Kubernetes: a release lists the chart parts its values switch on
// (top-level blocks with enabled: true) as enabled.
// v655: Python: a notebook table quoted segment by segment
// (`project.dataset`.`table`) is read whole, not as its dataset.
// v656: dbt: an exposure's line is its own entry's, not the file's first.
// v657: the warehouse-lineage binder links dbt sources, change-feed records and
// topics to what loads them, a Go service's queried tables included.
// v658: Go: a test's call through a function's result (`testRunner().Doctor()`,
// `r := build(); r.Run()`) is a reference to the method on the returned type.
// v659: Go: a server route names the mux it is registered on (mux_scope), where the
// registering function built it or it is net/http's DefaultServeMux.
// v660: manifests: one extraction fact lists every manifest read (manifests:files),
// a manifest declaring nothing included.
// v661: TypeScript: a NestJS route lists the API versions it serves (api_versions),
// from @Controller's version or the handler's @Version.
// v662: TypeScript: a verb decorator naming an array of paths serves each of them.
// v663: Python: Flask-AppBuilder @expose routes are served under their class's
// route_base, or /api/<version>/<resource_name> for a REST API.
// v664: Ruby: an engine the application mounts from a file no route table reaches
// (a plugin's routes.rb or plugin.rb) serves its routes under that mount.
// v665: TypeScript: an unprefixed import path is a baseUrl path only within the
// importing file's npm package, so a sibling package's shim of `next/navigation`
// no longer takes the calls of every other package importing it.
// v666: Go: a route registered on a router parameter names the mux every caller
// hands it, when each passes the same router it built itself.
// v667: TypeScript: a NestJS controller base written as an enum or constant member
// (@Controller(RouteKey.Asset)) is the string the repository declares for it.
// v668: .NET: a minimal-API route registered on a method's RouteGroupBuilder
// parameter is served under the groups the method is called on.
// v669: .NET: a .NET Aspire AppHost project carries launches_projects.
// v670: Ruby: a Grape route whose path is built at runtime in part carries
// path_partial.
// v671: Ruby: an application's own helper naming an existing route file by symbol
// (`draw_all :project`) draws it in the scope it is called from, and a method the
// route file defines is declared where it is called; a file drawn from several
// scopes is served under each.
// v672: OpenAPI, AsyncAPI and Tailwind read a file a reference or import points to
// only when it is this checkout's: not out of the repository, and not inside a linked
// worktree nested in it.
// v673: Tailwind: a theme file the reader follows an import into is keyed by its
// content, so editing or deleting a theme outside the walk re-extracts.
// v674: Rust: write_all, read_to_end and read_to_string called on a local the
// source shows is an in-memory buffer or a generic parameter are not io_direct.
// v675: Kotlin, Swift and PHP tests are ignored and listed as test globs by default
// (Gradle src/test and src/<target>Test, SPM and Xcode *Tests/, PHP tests/ and test/),
// and a CamelCase directory ending in Tests (MyAppTests, MyAppUITests) is test code.
// An SPM test target with no indexed source file emits no dependency facts.
// v676: Kotlin implements plugin.TestRefExtractor: each ignored Kotlin test file
// emits one test_ref fact carrying the calls, member reads, callable references and
// types it names, without the test harness's vocabulary or the file's own helpers.
// v677: Swift: a reference from a production file binds only to declarations
// outside test targets (a directory ending in Tests): a type, a member call's
// unique method, a typed receiver's method or an inherited one. A member call rooted
// at a type the repository does not declare (Bundle.module.path()) binds only to a
// method no class or struct of the repository owns, else to a top-level function.
// v678: Android per-variant test source sets (src/test<Variant>, src/androidTest<Variant>)
// are test code, and their Kotlin files are ignored and listed as test globs; so are
// JavaScript files under a test/ directory (Mocha's default), which the TypeScript
// extractor reads for test refs.
// v679: Java tests are ignored and listed as test globs by default (Maven and Gradle
// src/test, src/<name>Test, src/testFixtures and Android flavor sets), and Java
// implements plugin.TestRefExtractor: each ignored Java test file emits one test_ref
// fact carrying the calls, member reads, method references and types it names.
// v680: Rust tests are ignored and listed as test globs by default (tests/ and
// benches/ trees), and Rust implements plugin.TestRefExtractor: each such file emits
// one test_ref fact, walked as a #[cfg(test)] module file is, and no symbols. Test
// code's impl blocks and constants contribute their references too: the trait a
// fixture implements, and the calls its methods and constant values make.
// v681: Swift: an SPM testTarget with no path: is the directory Tests/<name>,
// SwiftPM's default, not Sources/<name>, in its module fact, its dependency facts
// and the module a file under it declares into.
// v682: Kotlin test refs: only a class or object the test file declares drops a
// receiver's members; a local named like a test function is still a receiver.
// Kotlin: an object used as a value in a binary, `in`, range, index or spread
// expression, a `to` pair, or as the receiver of a call to a member it does not
// declare (`Key.takeIf {}`) is named; the value parents listed another grammar's
// node kinds. Test refs record a capitalized identifier in those places. A value's
// type is tried first as a type nested in each enclosing class (`Level.NONE` inside
// the class declaring `enum class Level`), and an expression body is a value.
// v683: Java: an annotation is a use of its type. What it annotates (a type, a
// method, a field's or a local's enclosing declaration) gets a names edge to the
// annotation type when the name resolves, as javac resolves it, to a type the
// repository declares; JDK and framework annotations record nothing. The Java
// test-ref walk records an annotation a test applies when it names a production type.
// v684: Scala: an import reaching through an object (`import Parsers._`,
// `import a.Registry.{next}`) names that object, from the enclosing declaration or
// from a file-scope file_ref fact; the type arguments of a type application
// (`Props[Logger]()`, `classOf[T]`) name their types; and a qualified type
// (`util.Logger`) resolves by its whole path, relative to the file's package, before
// falling back to its last segment.
// v685: Svelte: a component tag in markup is a reference, from the rendering
// component to the declaration its script imported under that name.
// v686: Java: a class literal (`X.class`), a static member read through a type
// (`X.NAME`) and a declared parameter or field type, type arguments included, name
// the repository type javac resolves the name to; a variable or type parameter of
// that name names nothing.
// v687: Kotlin: an annotation on a function, class, object or property is a use of
// its type. What it annotates gets a names edge to the annotation type where the
// repository declares it; an annotation imported from outside the repository, or one
// Kotlin imports by default (@Deprecated, @JvmStatic, @Volatile) and the file does
// not import itself, records nothing.
// v688: SvelteKit: an app in a workspace package (its own svelte.config.* or
// @sveltejs/kit dependency) under a root that is not one is SvelteKit for its own
// files: $lib and its config aliases resolve there, its +page/+layout/+error/+server
// files are routes, and its components and load functions carry framework sveltekit.
// v689: a derived module edge sits at a file of its source module, so readers place
// it there and not at the parent directory, and an import of a file now connects
// the module holding that file, so a pair an import connects is not derived again.
// v690: layers: dotnet-clean classifies a module by the layer its MSBuild project's name
// names, falling back to the folder name. Explainer-only, no facts change; the bump
// only keeps the version range contiguous for this batch.
// v691: Java: a static import (`import static T.member;`, `import static T.*;`) is
// a use of the type T: the importing file's file_ref fact gets a names edge to T
// where the repository declares it, and a test's static import records T as a
// test_ref by its declaration's name. A JDK or library type, or a type the file
// declares itself, records nothing.
// v692: JVM: an import of a package declared in several directories binds to the
// directory that declares the imported name (Kotlin and Java, across languages);
// a package's own directory prefers a production module over a test-support one,
// and a main or shared source set over a platform set.
// v693: package metrics count a derived module edge (named "module-edge: A -> B")
// as coupling, so afferent, efferent, instability and distance on module facts move
// wherever calls, not imports, connect two modules.
// v694: Swift implements plugin.TestRefExtractor: each ignored Swift test file
// emits one test_ref fact carrying the calls, implicit member calls, reads through
// a type and the types it names, without the XCTest, Swift Testing and Point-Free
// harness vocabulary or the file's own declarations. A property read through a
// local names nothing: its bare name would credit every type declaring it.
// v695: PHP: the extractor implements plugin.TestRefExtractor. Each ignored PHP test
// file (tests/, test/) yields one test_ref fact: classes resolved through the file's
// namespace and `use` imports, static calls as `Class::method`, instance calls by
// bare method name; `$this->` calls, harness names, attributes and the file's own
// declarations dropped. Production code only tests call reads test-only, not dead.
// v696: Rust: diesel's query methods (load, first, get_result, get_results,
// load_iter, load_stream) seed io_direct when the file's use declarations bring
// diesel into scope (diesel, diesel_async, an in-repo crate depending on either, or
// RunQueryDsl) and the call's one argument can be a connection.
// v697: Swift: a Package.swift's targets include those added to the Package binding
// after its literal (`<binding>.targets.append(contentsOf: [...])`, `.append(.target(...))`,
// `+= [...]`, also inside an `if`), with the literal's per-kind directory defaults: they
// get SPM module facts, seed the module resolver, and their dependencies resolve to
// target directories.
// v698: a Python file named *_test.py is test code only inside a test tree, as the
// default ignore globs already had it. Outside one it is production: its HTTP calls
// are client routes, and the analyzers rate its symbols like any other module's.
// v699: C++: a bare capitalized callee, Foo(x) or Foo<T>(x), is an instantiation
// only when a type the caller can see is named Foo. A method of the enclosing class
// named Foo is a call to it; otherwise a function named Foo is a call (resolved like
// any bare call, and only to a function or method that is not a constructor), and a
// method owner notes Foo as a member call. Neither: no edge, as before.
// v700: Java: a simple type name imported on demand (`import com.acme.mapper.*;`) is
// looked up as javac does, the file's own package first and then each on-demand
// package, wherever the walker types a receiver, a `new`, a supertype, an injected
// type, a field or a return type (javaextractor/typechoice.go). Before, it was read
// as the own package's, so calls through a field typed by a wildcard import made no
// edge and `new` of such a type pointed at a type that does not exist.
// v700: Java: a method's return type and the declared type of a local, an
// enhanced-for variable and a try-with-resources resource, their type arguments
// included, are uses of the type, as parameter and field types are since v686
// (javaextractor/typerefs.go). A result type a service returns and a controller
// holds in a local no longer reads as dead or test-only.
// v701: Kotlin: a file that does not parse is parsed again with a `;` before a get(
// or set( call that cannot be an accessor (a route after a local property) and with
// the `field` keyword of a Kotlin 2 explicit backing field blanked, so the enclosing
// function or class is no longer lost to an ERROR node.
// v702: Swift: a function or method handed over by name rather than called (an
// argument, a dictionary or array value, the right side of a let or an assignment, a
// custom operator's operand, a returned value; `self.m`, `Type.m` and a typed
// receiver's `v.m`) is a calls edge, listed in value_refs and not followed by the
// performs_io closure. A name bound in the enclosing declaration, a reachable
// property's name, a supertype's method and a Cocoa delegate callback stay unbound.
// v703: a PHP anonymous class declared outside a function (a Laravel migration's
// `return new class extends Migration`) is a class named after its file, and its
// members are named after it rather than an empty owner; a class's own attributes
// name the classes they pass (`#[ObservedBy(X::class)]`); a class records the
// entries of its Fractal include lists (fractal_includes).
// v704: a PHP Blade view (`.blade.php`) is read as the PHP it runs: its echoes,
// directive arguments, `@php` blocks, `@inject` and `@use` are walked like a function
// body onto the view's file_ref fact, so a class or method used only from a view is
// no longer dead. The `<?php ?>` string a `Blade::directive` callback returns is
// walked onto the method registering it.
// v704: PHP: a plain function call inside a method (`url(...)` in `Profile::url`) no
// longer sets recursive_self; a function call never runs a method. It still counts
// as a call in a loop.
// v704: PHP: an Eloquent relation method (one returning `$this->hasMany(...)`,
// morphTo included) read as a property of a receiver of declared type
// (`$status->mentions` with `Status $status`) or named in an eager load or relation
// query on a model class or typed receiver (`Media::with('status.mentions')`,
// `whereHas`, `withCount('c as n')`) is a calls edge to that relation, a path's later
// segments looked up on the model the previous relation names. A read on a receiver
// of unknown type records nothing: the extractor does not know the columns.
// v704: PHP: a nullsafe method call (`$obj?->m()`) is a call, as `$obj->m()` is: a
// bare-name edge, the receiver-typed edge, loop and recursion metrics, I/O names.
// v705: TS/JS: a require() or dynamic import() of a .vue or .svelte file is a use of
// the component it declares, as a static default import is (`Vue.component('x',
// require('./X.vue').default)`, `component: () => import('./X.vue')`).
// v705: TS/JS: Laravel Mix aliases are read from webpack.mix.js (mix.alias({...}) and
// a resolve.alias handed to mix.webpackConfig), so an import through one resolves to
// the repository file (resolved_via laravel-mix-alias).
// v705: TS/JS: a function handed on by value in code that runs at file scope (an
// expression statement at the top level or in a wrapper's body, a wrapper's plain
// variable) is named by the file, and a wrapper's functions, classes and kept
// variables are module values its functions can name. A property assigned on a
// declaration (`Card.propTypes = ...`) is no use of it.
// v706: Swift: a call the grammar wraps in an arithmetic or prefix operator
// (`a + f(x)`, `!f(x)`, `-self.g()`) is the call of its right operand or target. An
// implicit member call (`.inMemory(...)`) binds to the static or class method of the
// type its context states (a declared result or Self, an annotation, self, a
// property's or a labelled parameter's type) whose labels fit the call; never by
// name alone, and never to the factory it is written in.
// v706: Swift: an init declared in an extension is a method of its own, Base.init
// (an entry point by name, and no candidate for any call), that owns the calls and
// types its body names; before, they were dropped for want of an owner. A subscript's
// and a deinit's body call in the name of the type declaring them. In those bodies a
// member call binds only through a receiver type the source states, and a type
// written qualified names nothing. A bare type name means the type the file sees:
// its own module's, else the one top-level type of the name in a module it imports
// (directly first, then through re-exports), never one in a target it does not reach.
// v706: Swift: a function or property named with a keyword escaped in backticks
// (`default`, `for`) is named without them, as a call after a dot writes it, so
// `ErrorMiddleware.default(...)` binds and a test's call to it is a reference.
// v707: Swift: a #selector names a method the Objective-C runtime will send a
// message to, recorded as a method value is (a calls edge in value_refs); an
// @IBAction, @IBSegueAction or @objc(name:) method is framework_registered.
// v708: a call in a C++ constructor's member initializer list (`S() : m(f(x)) {}`)
// is a call of the constructor; a constructor parameter passed there is not a
// function value.
// v708: a C++ type name resolves only to a copy the referencing file may include,
// also when the repository declares it once; an include the header index cannot
// place (a bare <name.h>, an installed <pkg/name.h>) may reach every directory
// with a header of that name; a member narrows among those copies.
// v708: a C++ function named in value position is a use also as a qualified name
// (`ns::fn`, `&ns::fn`) or a template id (`fn<T>`), in a call argument, an
// assignment, a local declaration's initializer (`Holder h("a", Fn)`), an in-body
// braced table, or a returned qualified or template value; in a local declaration
// a name the function declares as a parameter or local is a variable; a local
// direct-initialization tree-sitter reads as a prototype (`T r(Kind::A, Fn<X>)`)
// passes its arguments as values. A bare name there counts only when it resolves
// to a function and is not a data member of the caller's class.
// v709: Swift: a type carrying @main is framework_registered on every platform (an
// executable target, a command line tool, a compiler plugin), not only a SwiftUI
// App in an iOS target.
// v710: Java: a MyBatis mapper interface (MyBatis's own @Mapper, or an interface
// in a package a @MapperScan names, recursively) is an io_type and its abstract
// methods are io_direct, so a mapper call in a loop is a query in a loop.
// MapStruct's @Mapper, told apart by its import, stays a plain interface.
// v710: Java: @SpringBootApplication and @AutoConfiguration classes are Spring
// configuration and @ControllerAdvice/@RestControllerAdvice classes a Spring
// component; a @Bean method of a class Spring scans is a di_provider, and an
// @ExceptionHandler of a controller or advice and the advice and pointcut methods
// of an @Aspect are framework_registered.
// v710: Java: an XML resource under src/main/resources that names a repository
// type by its fully-qualified name in a type, resultType, parameterType or ofType
// attribute (MyBatis mappers, MyBatis Generator plugins) is a KindFileRef naming
// that type. Short names (type aliases) bind nothing.
// v711: Kotlin: a Ktor module named in ktor.application.modules of a production
// source set's application.conf or application.yaml is referenced by that file (a
// file_ref with calls edges), through its file facade class or declaring class.
// v711: Kotlin Multiplatform: a top-level function of an Apple source set in a
// Gradle module building a framework carries kmp_framework and kotlin_facade; a
// Swift static call on a receiver named like a facade (`Main_iosKt.f()`) is listed
// in kotlin_facade_calls, and the kmp-swift binder binds it through the framework
// the Swift file imports.
// v711: Kotlin: an operator (`a - b`, `a[i]`, `x in a`, `a += b`, `-a`, `a < b`,
// `a..b`) on an operand of declared type calls the `operator fun` its convention
// names, declared by the type, a supertype, or an extension on it the file sees; a
// library type is matched by its qualified import.
// v711: Kotlin: a Metro @BindingContainer is a di_module, and a Metro or Anvil
// @ContributesTo container is framework_registered, on every platform; the
// annotations count only when imported from the framework.
// v712: an unqualified C++ call binds as C++ unqualified lookup does: to the
// function an enclosing namespace of the caller declares, innermost first, among
// the declarations the caller's file may include; a member function's own class or
// a base declaring the name keeps the call. A same-named function in a directory
// the file cannot include no longer leaves the call unbound.
// v712: a name passed as a C++ call argument is no function value when the
// enclosing function declares it as a parameter or local, and a bare name bound by
// its unique short name binds only to a free function or a member of the caller's
// own class, never to another class's method; a qualified name in a file-scope
// initializer (`= Type::Make(4)`) is resolved as that qualified name.
// v712: a C++ member defined out of line in another directory than its class
// takes `override`, `final` and `virtual` from the in-class declaration its
// directory's includes reach (a class declared under include/ and defined under
// src/).
// v713: Swift: a file that does not parse is parsed again with the `sending` type
// specifier, the `consume` and `copy` operators and the freestanding macros of a type
// body blanked out (bytes and lines kept), so a class using them keeps its symbol and
// the declarations in a macro's trailing closure read as members of the type.
// v713: Swift: a type written anywhere is a use of it (a names edge): parameter,
// return, property and local types, enum associated values, generic and associatedtype
// constraints, closure parameters, cast targets, protocol compositions, a typealias's
// closure type, and the type path of a static read or of a nested type built through
// its owner. The name binds as Swift looks it up: nested in an enclosing type first,
// else top-level in the module the file sees; a generic parameter binds to nothing.
// A CodingKeys enum of a Codable type is framework_registered. A constructor's type
// binds the same way (a nested type first); a @Reducer type implements Reducer.
// v713: Swift: exported follows access control. Only a public or open declaration,
// in types that are public or open themselves, is exported; internal (the default),
// package, fileprivate and private are not. A member stating no access in a public
// extension is public.
// v714: PHP: a Laravel route path or group prefix computed at runtime
// (`config('horizon.path')`, an interpolated string) marks the route path_partial
// instead of reading as the root path.
// v715: PHP: the code of a file outside any declaration records on the file's
// reference fact what it constructs (`new X`), calls statically or as a function,
// and names; a method called on an object of unknown type there is not recorded,
// and a function call only when the repository declares the function.
// v716: C++: a local or value member of a class type, `new T`, std::make_unique and
// make_shared, and a project factory template (one whose return statement news its
// type parameter or passes it to another factory) record that they instantiate the
// class, bound only through the type written and the caller's include visibility.
// v717: C++: a definition with no return type whose name is a macro the repository
// defines (`EXT_ENTRY(name, loader) { … }`) is an entry point (root=macro): the
// function it makes is named by token pasting and found by symbol lookup.
// v718: Swift: a static path through a lower-case nested namespace
// (`Config.lens.features`) names it where that type is declared; a conformance
// written through its owner (`: Dashboard.Model`) names the nested protocol; a name
// led by an underscore (`_CodingKey`) is a type name; a conformance to a protocol
// the repository declares names the nested types witnessing its associated types,
// which a protocol now lists in associated_types.
// v719: PHP: a function or method names each class its parameters are declared
// as, when the repository declares the class; a .neon file names the classes it
// registers as services, and `artisan db:seed --class=` in a composer or shell
// script names the seeder it runs.
// v720: PHP: a Nextcloud app's appinfo/routes.php entries and #[ApiRoute] and
// #[FrontpageRoute] action attributes are routes served by their controller action,
// and appinfo/info.xml names the classes it registers.
// v721: not used: assigned to a change that did not land; extraction is as at v720.
// v722: Kotlin: an annotation a test applies is a test reference to its type when
// the name resolves, through the test file's imports, package or star imports, to a
// type production code declares; the harness's and libraries' annotations still
// record nothing.
// v723: C and C++ files under test/, tests/ and testing/ are ignored and recovered
// as test refs in the production extraction (CppExtractor.ExtractWithTests): the
// test files resolve against the production files' pass-one facts, as when they
// were indexed with them, and the production facts resolve without the tests.
// v724: C and C++: a bare name found by its unique short name binds to a member
// (`Type::member`) only from inside a C++ member function. From C, where a bare
// name is a parameter or local, and from a C++ free function, it binds nothing.
// v725: Dart: a parameter default and either side of `??` record the callables
// they name, and a read of a file's top-level getter is a call to it.
// v726: Dart: a class-body field initializer records the callables it names as
// tear-offs on the file's reference fact, as file-scope initializers do; and
// `.steps.dart` (drift_dev's migration steps, banner after the imports) and
// `.gform.dart` are generated, from one suffix list the default ignore globs share.
// v727: Dart: a same-file function invoked in a module initializer, directly or
// inside a closure there, is a calls edge on the file reference (file scope has no
// call scan), and a typed top-level final or const tear-off is a names edge.
// v728: Dart: the modules under lib/ of a package pub would publish (a version, a
// license file beside the pubspec, no `publish_to: none`) carry `published`.
// v729: C++: a member function template that news its type parameter, or passes it
// to another factory through the object, a member (a smart pointer's pointee
// included) or a typed receiver, constructs the type argument a call writes, and a
// template body counts wherever the construction sits, not only in its return
// statement. emplace_back, emplace_front and emplace on a standard container
// declared by a parameter, local or member construct its element type.
// v730: a bare base or field type name with several candidates resolves to the
// one sharing the most whole path segments with the type that writes it, not the
// most characters, and among those to the one with the fewest segments after
// them; candidates equal on both, or several sharing none, bind nothing. The C and C++
// test refs bind inherited members through it inside the extractor.
// v731: Swift: a generic metatype or static call through a specialized type
// (`Box<T>.self`, `Box<T>.make(for:)`, which the grammar parses as two comparisons)
// names the type and its type argument and calls its method; a path headed by a
// type the project only extends (`Date.Style`) binds to the type nested in that
// extension; an implicit member call takes its context type through the right
// operand of `??` and through the matching target of a tuple assignment.
// v732: Swift: a class an Info.plist ($(PRODUCT_MODULE_NAME).X, or a *ClassName or
// *PrincipalClass key) or a storyboard or nib (customClass=) names is
// framework_registered; a #selector binds to a method an extension of a framework
// type declares; and a metatype parameter (T.Type) has T's members.
// v733: TypeScript and JSX files under a test/ directory are ignored and listed as
// test globs by default, whatever their name, and the TypeScript extractor reads
// them for test refs, as it already did the JavaScript there.
// v734: Dart: a bare name the file does not bind is resolved through the library's
// parts and imports: a top-level getter it reads is a call, and a function it
// names as a value is a tear-off, in function bodies and initializers alike, and
// one a module initializer invokes is a call; a library's own top-level variable
// hides the import. A read of a file getter and
// `f.call(...)` on a file function in a module initializer are calls, and a
// file-scope invocation keeps its target through resolution. `.mapper.dart`
// (dart_mappable) is generated.
// v735: Dart: a construction in a parameter default (`= const Opt()`) or a class-body
// field initializer records `instantiates`, and an abstract method's defaults are
// read. An annotation's arguments record what they name: a type that binds in the
// library (`@DriftDatabase(tables: [Users])`) as a names edge, a tear-off, and a
// construction, on the annotated type, or on the file's reference fact otherwise.
// v736: C++: a member function template reached through a chain of members
// (a.b.c.Make<T>(), this->a.b), through an auto local bound to such a chain, or
// through a member the caller's class inherits constructs its type argument; a
// member template a receiver's class inherits is found on its nearest base.
// v737: TypeScript: a module-scope enum read as `Enum.Member` in the file that
// declares it is a names edge to the enum. Python: a method read through self or
// cls without a call (`return self.test_func`) is a names edge to the class's own
// method, and one the class inherits is left to the inherited-calls binder
// (member_names), which binds it only through the class's bases.
// v738: Dart: a file-scope initializer records the classes it builds; a named
// constructor (`Foo.named()`, `p.Foo.named()`) is a construction of Foo wherever it
// is written, once it binds to a constructor Foo declares; a redirecting factory
// (`factory A() = _A;`) is a constructor symbol that builds its target.
// v739: Dart: `p.name` through an import prefix, read or written rather than
// invoked, binds through that prefix's imports as a prefixed call does (a part
// uses its library's prefixes): a top-level getter read or setter write is a
// call, a function in a value position is a names edge; SDK targets are skipped.
// v740: TypeScript and JavaScript files under a tests/ directory are ignored and
// listed as test globs by default, whatever their name, and read for test refs, as
// under test/. A test ref resolves its imports against the indexed files, so an
// import of a folder names the folder's index module, and a name a folder's index
// re-exports names the module that declares it.
// v741: Swift: a declaration in an extension of a qualified type is named through
// the path the extension writes (`extension A.B { struct C }` declares A.B.C, its
// members A.B.m, its conformance A.B+P), less a leading module (imported or the
// file's own) no top-level type of the repository shadows; the types an extension's
// where-clause states are names of the members it declares and of its
// conformances; each side of a `..` operator, which the grammar reads as one
// navigation chain, is a type path of its own.
// v742: C++: an emplace on a container reached through a chain of members
// (in.items.emplace_back(), this->a.b->items, param.state.items, an inherited
// member or an auto alias of a chain) constructs the container's element type.
// v743: PHP: a model an Eloquent query fetches (`M::whereX($v)->findOrFail($id)`,
// `$m->relation()->first()`), directly or through a local, is read as that model,
// and a query built on a model class or a relation method as that model's query, so a
// relation read on the one or eager loaded on the other is a calls edge. A chain of
// property reads (`$media->status->poll`) follows each relation's model. An element
// of a collection of models (a query's `get()`, a to-many relation read), bound by
// foreach or a collection callback, is that model; a closure parameter of declared
// type and a local assigned a typed property are typed. A binding never displaces
// what an assignment gives the local.
// v744: Dart: an unnamed extension (`extension on T { ... }`) is a symbol named
// `_on_<T>@<file>` (`@2`, `@3` for further ones on T in the file, a dot in the file
// name read as `_`), marked anonymous, with members and walked bodies like a named one.
// v745: Dart: a static member of a class behind an import prefix (`p.K.sm`) read or
// torn off is a use of it, as `p.name` is (v739); a construction through a prefix
// (`new p.Foo()`, `const p.Foo()`, `p.Foo()` in a body or outside one) binds through
// that prefix's imports, and one that binds nothing keeps the bare class name.
// v746: .vue and .svelte files under a test/ or tests/ directory are ignored and
// listed as test globs by default, and read for test refs through their script blocks.
// A folder index's `export * from` is followed to the module that declares the name,
// in the production and the test-ref pass, unless a file of the folder declares the
// name or two star sources export it. A computed lookup on a namespace import
// (`ns[key]`) is a use of the export its key names when the key is a string literal,
// a const bound to one, a union of string literal types or `keyof typeof ns`; with
// any other key it draws no edge and marks each export of the module
// reached_dynamically, with the files of the lookups.
// v747: PHP: a method call on a model an Eloquent query fetches (`M::find($id)`,
// `M::whereX($v)->firstOrFail()`), directly, through a local, through a relation read
// or as an element of a query's collection, binds to the method the model, a parent
// or a trait declares, read as v743 reads relation reads; a framework method on it
// binds nothing.
// v748: Swift: a member call on a parameter, local or stored property whose stated
// type the repository declares nowhere (an imported type, not a generic parameter,
// an associated type, Any or AnyObject) gets no edge when only classes and structs
// of the repository declare a method of its name; an init's parameters are typed
// receivers as a method's are; a name an if or guard condition binds has, in the
// if's body or after the guard, the type of the cast (`if let cell = cell as? T`)
// or of the name it unwraps (`if let api = api`), any other binding none. A type
// any Swift source declares by its text is never foreign. A file with `try await`
// (or `try?`/`try!`) in an if condition, which the grammar read as one error, is
// parsed again with that `await` blanked, so its types are symbols again.
// v749: C/C++: a declaration with internal linkage (a `static` free function or
// file-scope variable, or one in an anonymous namespace) is named for its file,
// `<dir>.<name>@<file>` with the file's dots as `_`, so two of one name in one
// directory stay two facts; a file's references bind to its own. A static in a
// header is named for the header and found from the files that can see it (one
// several headers of a directory define stays the directory's, unqualified); a
// source's static only from a source sharing its translation unit by a quoted
// include. Several files of one directory defining `main` name each main the same
// way.
// v750: Swift: a member of a constrained extension (`extension X where ...`,
// `extension X<A>`) is named with its file's base name, `X.m@File_swift`, and `@2`,
// `@3` for a further constrained extension of X in the file declaring m again, so
// same-named members under different constraints are one fact each. An edge to the
// shared name binds to the declaration in the referring declaration's extension,
// else its file, else the only one; none when the name leaves it ambiguous. Beside
// a member of the same name the type or a plain extension declares, the constrained
// ones are overloads and the edge stays on the plain one.
// v751: Dart: `K.x` through a bare class name, read, torn off or assigned, binds to
// a static member K itself declares, as `p.K.x` does through a prefix, and a plain
// write of either form calls a static setter K declares; a part file walked with its
// library's imports also has the library's `as` prefixes, so `p.Foo()` there builds
// the class behind p; a parameter type spelled `p.Foo` injects the class behind p
// (an unresolved one keeps the bare name); a top-level name read, called, torn off or
// assigned through one conditional import (or a plain import of a library that
// conditionally re-exports it), which each of its files declares once, gets an edge
// to each of them rather than none.
// v752: TS/JS: any module that re-exports is a barrel, not only a folder index: a
// name it passes on from another directory binds to its declaration unless a file
// of its folder declares the name, an index's entry wins, and two such modules of a
// folder disagreeing leave the name as written. A re-export written with a `.js`
// specifier for a `.ts` file is followed. A names edge to a barrel name is
// rewritten like a call. A namespace module looked up by a dynamic key marks the
// declarations it re-exports reached_dynamically, and `keyof typeof` uses them.
// The test-ref pass resolves imports with the SvelteKit alias fallbacks too.
// v753: PHP: an untyped method parameter is the class every call site of its method
// passes, when each site of the name has a receiver of known type and each one
// naming the method passes the same class there (no default, no assignment, no
// callable array, parent:: call, spread or named argument, not a route or hook
// handler); a relation read and a call on it bind as on a query result. A call on a
// relation read in place (`$story->author->foo()`) binds as through a local. A
// declared-return chain is read 12 marks deep by both walks, not 8 by one.
// v754: C/C++: a declaration named for its file for internal linkage is not
// exported, in C++ as in C. A bare call to a name the calling function declares as
// a parameter or local (a function pointer) is no call to a function of that
// name. A static prototype fuses with its definition through an include of an
// include. A test ref resolves against header statics folded and prototypes fused
// as production names them. calls_in_loop and calls_in_scaling_loop name a static
// as its call edge does. emplace, try_emplace and emplace_hint on a map
// construct its mapped type.
// v755: Swift: the loop calls and function values a member lists name a
// constrained-extension member by the file-qualified name its edge binds to. A call
// on a value of a framework type binds no member of its own name when the calling
// member is the only extension declaring it. A call on a type the repository does
// not declare (`JSONSerialization.data(...)`, not a generic parameter or associated
// type) binds no member of a protocol the repository declares unless the repository
// makes that type conform to it.
// v756: Dart: a supertype written through an import prefix (`implements
// common.Verifier`) keeps it and binds through that prefix's imports; an unresolved
// one keeps the bare type name, never the prefix. A top-level function in a file
// that is one alternative of a conditional import or export, whose name another file
// of its directory also declares, is named for its file, so each alternative is its
// own node and the library dispatching to them under that name is a third.
// v757: TS/JS: a name a module imports and exports again in another statement
// (`import { X } from './x'; export { X }`) is followed to its declaration from any
// module, and every re-export is followed through the modules that pass the name on
// again. Every edge to a symbol through a barrel binds to the declaration, not only
// calls and names: instantiates, injects, depends_on, handled_by. A test ref moves
// through a barrel only to a name a file of the new folder declares (test support
// folders included); declarations with Unicode names (`ɵɵdefineComponent`) count.
// v758: PHP: an untyped parameter is the one class its docblock `@param` names, and
// an untyped property the one class its `@var` names or, private to a class, the
// one class every write in the class assigns (an object created or a typed
// parameter); a call or relation read on it binds. A callable written as a value,
// `[Foo::class, 'bar']` anywhere or a string as the callable argument of a PHP
// function (`usort`, `array_map`, `set_error_handler`, ...), calls the declared
// method or function it names, unless that is a route or hook handler.
// v759: C/C++: a name passed as an argument is no function value when the calling
// function declares it as a parameter or local, in C as in C++, unless a C
// block-scope prototype declares it. A function-like macro initializing a
// variable (`= __ATTR_RO(role)`) is expanded, and the names it assigns as whole
// values are its callbacks (`.show = role_show`). A
// file in the repository root, whose names start with "..", resolves its types
// (an emplace's element type) and qualified names as a directory's do.
// v760: Swift: a call on a value of a type the repository does not declare binds
// no member of a protocol the repository declares unless the repository makes that
// type conform to it, as a call on the type itself does since v755.
// v761: SwiftPM: a C target is one module, its include/ directory folded in, so a
// function its header declares and its .c file defines is one symbol, and the
// module carries spm_target; the Swift extractor emits no second module for it. A
// plugin target lives in Plugins/<name>. An import a manifest also declares is one
// dependency, and a declared dependency no file imports is marked declared_only.
// v762: Swift: a bare call to a free function another target declares binds to it
// when the file's module sees that target through its imports (re-exports
// included), and only when one visible target declares the name; calls_in_loop
// follows.
// v763: Swift: a protocol's function requirement is a method symbol
// (requirement=true, receiver the protocol) unless a protocol extension implements
// it by default; a call on a value typed by the protocol (plain, some, any,
// optional) binds to the one production conformer's method as before, and to the
// requirement when none or several qualify. Requirements are no candidates for a
// bare call by name, and dead-code analysis judges them as overrides.
// v764: Swift: an implements edge to a protocol or class the repository declares
// names its declaration (the one the file sees), so the graph crosses from a
// protocol to its conforming types; a framework supertype stays as written.
// v765: Swift: every init is a method symbol named by its argument labels,
// Type.init(value:) (an extension's included, which was Type.init), owning its
// body's calls; a construction calls the init its labels name, or the type's only
// init. Dead-code analysis matches such an init by its full name only.
// v766: Swift: @inlinable, @usableFromInline (with abi_public), @inline(__always|
// never), @_alwaysEmitIntoClient, @frozen and @_specialize's where clauses are
// props of the declaration they are written on.
// v767: Swift: without a project.yml, the targets of the repository's Xcode
// projects (project.pbxproj, and those a workspace names) are read: product type,
// source files and synchronized folders, target and package dependencies, module
// name. A target on a SwiftPM target's folder, and a test bundle with no indexed
// source, are left to what they were.
// v768: Swift: a value typed by a generic parameter is a value of its constraint
// (`<T: Store>`, a composition's first protocol, `where T: Store`, the function's
// or the enclosing type's), so a call on it binds as one on the protocol.
// v769: Swift: self.init, super.init, Type.init (instantiating the type) and an
// implicit .init whose type the context states call the init they delegate to.
// v770: C/C++: a directory a SwiftPM target's sources: or exclude: leaves out is not
// folded into the target's module. Swift: an Objective-C SwiftPM target the C/C++
// extractor reads nothing of keeps its module.
// v771: C/C++: Metal (.metal) functions, types, includes and the calls between them,
// with their stage and host names, in a pass of their own.
// v772: C/C++: a header only Metal compiles or only shaders reach is Metal; one the
// host includes too stays C, and a shader's call into it resolves.
// v773: C/C++: a name several .metal files of one module declare is qualified with its
// file, and a reference binds to the one its file declares or includes.
// v774: C/C++: a Metal function with a stage is a framework root; a function given to a
// kernel's instantiation is called by it, and functions and types name the types used.
// v775: Swift: the Metal function names a symbol gives to makeFunction(name:),
// ShaderFunction or ShaderLibrary are recorded, in a repository with shaders.
// v776: Swift: a Metal function name given to a parameter that is passed on to Metal's
// API is recorded where it is written.
// v777: Python imports with a unique exact module or package origin land on a
// source-file endpoint, including empty __init__.py files. File references relay
// imports so reverse impact crosses import chains; missing and ambiguous origins
// retain their unresolved physical targets.
// v778: a Python import keeps the module it names as its target and records the
// source file it lands on in target_file, which the exporter resolves to the
// file_ref endpoint's target_id, so module coupling matches by name as before.
// v779: a TypeScript import spelled with a script extension (`./settings.js`) whose
// indexed file is the TypeScript source (`settings.ts`) targets the extensionless
// stem a plain import of that module does. An internal import of a module stem or
// folder records the source file it resolves to on the relation (target_file), and a
// file_ref stands for that file, so the exported relation carries a target_id naming
// it. Target stays the stem.
// v780: Rust: calls through conventional file modules and literal #[path] aliases
// retain their declaration file, including imports and aliases; free functions
// sharing a directory-based name gain a file qualifier so exported target IDs
// identify one declaration, and a name re-exported from a child module keeps its
// directory target. A redirected module file owns its directory, so a call through
// it reaches the child module files beside it, for each child the file declares with
// `mod child;` (an inline child, or an unrelated child.rs, is not one). cfg_attr disables module-path binding
// only for an actual path assignment, and a module redirected only by cfg_attr also
// keeps its conventional file. Invalid free-call owners are discarded before
// rebasing indices.
// C/C++: retain physical header endpoints beside directory imports. Overloads share
// one name and so one id, as in the other extractors (the store's decl_hash tells
// them apart), and no signature or occurrence enters a name. A prototype joins a
// definition only when their parameter types can agree (an alias, a struct tag, a
// macro the project defines and no type shares its name), not merely their number. Bare inherited calls resolve through simple
// template wrappers, and conflicting bases select no target for an overloaded member
// either. Includes in initializer errors and conditional class members are
// recovered; fluent return types, smart-pointer arrows and outer static fields are
// followed. A function named like a class no longer hides the class from
// instantiation edges; a nested class resolves by its simple name inside its owner
// and the owner's namespaces, including from inline methods of a further nested class.
// v781: A C/C++ include records the header it lands on in the import's TargetFile,
// with a file_ref standing for that header, on the one relation that names the
// directory module, in place of a second imports relation.
// v782: A C/C++ file that includes a header relays the include to the header's
// file_ref from its own file_ref, so a header's includers are found and impact
// crosses a chain of includes. The include dependency keeps its one relation.
// v783: Rust: a call through a module follows the names and globs that module re-exports
// (pub use), chained and through re-exported modules, and reaches every cfg alternative a
// file declares. Bare calls resolve through glob imports, calls written inside macros and
// in test files are placed like the others, and super in a test module or a #[path] file
// is the module that holds it. A reference nothing places keeps reaching every function
// its name was split into. Test references come with the extraction (TestAwareExtractor).
// v784: C/C++: what error recovery reads into a class body past the class's own end is
// walked as declarations of the scope around it, where it was dropped. A local declared
// with a qualified nested type (Bits::Iterator it) reaches that type's methods, and a
// factory building a nested class by its simple name reaches the caller's own. The
// severity methods of loggers and lazy accessors (if(!x) { x = ...; } return x;) do not
// pass their I/O on to their callers.
// v785: Rust: a function stored in a constructor (Some(handler)) is recorded as a value
// reference (value_refs), which the I/O closure does not follow.
// v786: the file an import lands on is the dependency fact's import_file prop, written to
// the exported relation as target_file; a Python file_ref's imports name theirs by target.
// v787: Python: where several source roots have one module file, an import or call
// means the one under the innermost root holding the importer (a script's own directory),
// not the root that sorts first.
// v788: Python: a bare module of another project (a directory with a pyproject.toml,
// setup.py or setup.cfg that does not hold the importer) is importable only from that
// project's root, src, lib or python; elsewhere the name is a library's.
// v789: C#: a type written in a declaration or a body (a field, property, parameter or
// return type, a constraint, a base type's arguments, a local, a cast, a pattern, a
// creation's type arguments) is a names edge from what declares it. Names bind as C#
// looks them up: nested and inherited types, global usings, aliases, arity, and between
// copies of one full name the referencing project's own.
// v790: Dart: a type whose name another file of its directory declares too is named for
// its file, members included, and a navigation route's handler binds in its file's scope.
// A mixin's on types are supertypes, and the mixin's calls and fields bind through them.
// v791: TS/JS: a name a function binds (a parameter, a local, a destructured or caught
// binding, a nested declaration) is no longer the directory's function of that name, nor
// is one the directory only passes on; a name taken off a module the function loads is
// that module's. Re-exports are followed through lists of a module's own declarations
// (export {A as B}) and through packages of the repository.
// v792: PHP: a closure or arrow function is a scope for receiver typing (its parameters
// hide outer variables, a closure sees only what it captures); property types and return
// types name the classes they declare, as parameter types do.
// v793: Swift: a local or stored property constructed with explicit type arguments
// (Box<Int>(value:)) is a value of the constructed type.
// v794: C/C++: a fact name is split at the end of its directory, dots in the directory's
// name included. A function whose preprocessor conditionals break the parse is read from
// its own text, and the rest of its file without it. A file-scope macro's expansion does
// not reference what its string literals say or the data members it names.
// v795: TS/JS: a default import binds to what its module default-exports, whatever the
// import calls it, through re-exports, and the members of an instance one to its class; a
// type implemented under an imported alias is the declaration. A dynamic import a function
// hands on whole is a use of the module's default.
// v796: Go: the importable packages of a library module (a path with a host name, in a
// repository that builds no program) are published.
// v797: C#: attributes are read on every target (type parameters, enums, delegates,
// indexer and primary-constructor parameters, the assembly), with their type arguments;
// constructor initializers, a primary constructor's base arguments and parameter defaults
// are walked. A type these name is bound where it is written, not by simple name.
// v798: Dart: class App = Base with M; is a class with its supertypes, and an enum calls
// through its mixins. A bare name in a class body is an own member, then what the library
// declares or imports, then an inherited member; a function behind a conditional import is
// called from methods too. A type behind a conditional import is each alternative.
// v799: C/C++: a type declared beside a function read from its own text stays. A base
// class written with a scope binds to the type that scope names, or to none. A macro
// before a return type does not make a function a method of that type, and a call with
// an argument that constructs a dependent type is a call.
// v800: TS/JS: what the top level of a Svelte script calls, constructs and hands on is the
// component's, and the script has its file reference. A tool's config file marks what it
// exports for the tool (tool_config), which is an entry point for dead code. Laravel's
// Vite plugin aliases @ to resources/js.
// v801: Ruby: a constant is looked up through the scopes it is written in, then the
// ancestors of the innermost one, then the top level, and every relation carries the name
// it is declared under.
// v802: C#: a static receiver and a created type in a body, a field initializer, a container
// registration or top-level statements are looked up where they are written, as type
// positions are, and one the site does not see is left as written; a property or local
// hides the type of its name; enum values are read. Relative and implicit usings, global
// aliases and extern aliases are read, and a conditional namespace part and a directive
// after a byte order mark.
// v803: Kotlin: a supertype, a declared type and a return type are the type written, not
// its type argument; a nested supertype is found in the type its path starts with, a
// typealias is followed, a function type is no supertype. Java and Kotlin: a class named
// in spring.factories, a Spring .imports file or a whole string literal is used; Kotlin
// classes in META-INF/services are.
// v804: Dart: a member, static or named constructor of a type behind a conditional import,
// and what is inherited through one, is each alternative's. A variable hides an SDK
// function of its name.
// v805: Python: an import inside a function binds its name there; elsewhere the name falls
// back to it only when nothing else binds it and the functions agree. A from-import does
// not bind its module's name, `import a.b` binds `a.b` as it is written in use, and a
// relative import of a re-exported name is the definition.
// v806: Python: a class constructed or passed as a value is the class its import or its
// file declares, not the name as written. One that is not in the repository, or that
// nothing binds, keeps its bare name. An absolute import of the importer's own package
// follows what the package re-exports.
// v807: Python: a name a package re-exports wins over a submodule of the same name
// (`from .models import Entry` beside models/Entry.py is the class, not the module).
// v808: Python: a name an ordinary module imports at module level is that module's
// attribute, so importing it from there is the definition, through a chain of modules.
// v809: Python: a base class imported through a re-export is the class it re-exports.
// v810: Python, Rust and TypeScript: a file's own doc (a module docstring, a `//!` doc, an
// @fileoverview block) that is not its directory's is kept on the module as file_docs.
// v811: Python: beside a same-named submodule, `pkg.Name.member` is a member of what the
// package re-exports as Name, not of the submodule. An attribute a class body assigns,
// read through the class (`User.id`), links to the class.
// v812: Python is test-aware: test references, and a notebook's, resolve against the
// production symbols, so a call through a chain of re-exports reaches the function and a
// member read through a re-exported class is the class's.
// v813: Python: a class or function declared under a module-level if/else or try/except
// is a symbol, from its first declaration, unless an import in the statement also binds
// its name.
// v814: TypeScript/JavaScript: a bare call to a language, browser, Node or test-runner
// global the file does not declare (String, setTimeout, expect) gets no relation, where it
// was named as the caller's directory's.
// v815: facts.jsonl: a relation whose target names no fact carries target_origin
// (stdlib, external, framework) when the repository imports the name from outside. A
// writer change, bumped so every golden re-records under one version.
// v816: Python: a read of an attribute a class body assigns (`Model.column`) links to the
// class by a names edge, not calls, so the class's I/O does not reach every reader.
// v817: TypeScript/JavaScript: a global called in a loop (`files.map(f => fetch(u))`) is
// recorded in the in-loop call lists under its bare name; v814 had dropped it with the edge.
// v818: pyproject.toml: a `]` inside a requirement (`"pkg[extra]>=1"`) no longer ends the
// dependencies array; [project.optional-dependencies] and [dependency-groups] are read;
// extras are stripped from a direct reference's name; escaped quotes in markers, `name@url`
// and `name (==1.0)` are read; a line that is no PEP 508 name is no package.
// v819: facts.jsonl: an external import of a package the repository's manifests declare
// carries that package fact's target_id; an external import does not take the id of a
// same-named fact of its own repository. A writer change.
// v820: facts.jsonl: an internal import, and a target under one of the repository's own
// top-level directories, carry no target_origin even where a package shares the name.
// v821: Kotlin: a class carrying a container stereotype imported from the container's
// packages (controller, service, component, ...) is tagged framework/component as in Java.
// v822: Kotlin: a simple type name no import names is looked for in each package the
// file imports with a wildcard, after its own: signature types and constructor calls
// of a star-imported type resolve.
// v823: Kotlin: a container controller's request mappings are routes handled by their
// method; exception handlers, event listeners, scheduled methods and bean factories of a
// container-managed class are marked as the container's to call.
// v824: Java: event listeners and scheduled methods of a class Spring scans are marked
// as the container's to call, as in Kotlin.
// v825: Kotlin: a member imported by its own name and used bare names the type that
// declares it when the member is no symbol (an object's constants).
// v826: Kotlin: a controller the grammar misreads (recovered from an annotated
// expression, or with its annotations split off) is tagged and routes under its base path.
// v827: Kotlin: a file with a multi-dollar string ($$"...") is parsed again with the
// string written as one the grammar reads, so its declarations are no longer lost.
// v828: Kotlin: an empty collection literal ([]) is read as an expression on reparse.
// v829: Kotlin: a trailing comma in type arguments (Map<K, V,>) is blanked on reparse.
// v830: Kotlin: a guarded when entry (is A if cond ->) reads as two conditions on reparse.
// v831: Vue: a closing </template> broken over two lines still closes, so the root
// template balances and its references are read.
// v832: TypeScript: a function written inline at file scope (an exported object's
// method, a callback) names the module values it hands on, against the file.
// v833: Java, Kotlin: JMH @Benchmark/@Setup/@TearDown methods are the harness's to
// call, and the class holding them a scanned plugin.
// v834: TypeScript: tsconfig paths are read at any directory depth, not only the top
// two levels, so a package config three directories down declares its aliases. A
// webpack config's resolve.alias is read too (the default config and any a package
// script passes with --config), resolved_via webpack-alias; a name the builds map
// differently (an alias reassigned under a condition) resolves to none of them.
// v835: Ruby: the operand of a block argument other than a symbol (&Foo.new,
// &CONST, &method(:x)) is walked like a plain argument, so its uses are recorded.
// v836: Java, Scala, Dart: a supertype's type arguments (extends Base<Dto>) are uses of those types.
// v837: Scala: a class named in META-INF/services (or another resource file that
// registers classes by name) is used, by the rule Java and Kotlin follow.
// v838: TypeScript: a default webpack.config.* is read only beside a package.json,
// so a config a script names is read once, with its package's dependencies; a
// tsconfig paths target inside node_modules is that installed package, external.
// v839: Swift: a call through a protocol-typed value binds to the requirement even
// when one type outside the tests conforms; it no longer binds to that conformer.
// v840: Swift: a SwiftPM, XcodeGen or convention target's module fact carries
// imports_complete, so the module-edges binder infers no module edge from it.
// v841: Swift: an import or a call inside #if carries conditional and the
// condition as written; declarations carry the condition too.
// v842: Swift: a variable named like a declaration modifier (`open.x += 1`) and a
// bodiless @_silgen_name declaration no longer cost the parse of what follows.
// v843: Swift: @_cdecl and @_silgen_name exports, operators and @resultBuilder build
// methods are framework_registered; a call through a bodiless @_silgen_name binds
// to the exporting function; Self.f in value position is a use of f.
// v844: Swift: a capitalized call to a function calls it, a bare call naming a
// stored property of the enclosing type calls the property, and a module name
// qualifying a call is no callee.
// v845: Swift: a self-named call to a local binding or from an escaping closure is
// no recursion; a for collection, an Optional's map, an array literal and a
// negative literal stride add no loop depth.
// v846: Swift: an iterator method given a function (String.init, a key path, an
// operator, a where:/by: predicate) is a loop, as its closure form is.
// v847: Dart: an untyped closure parameter is typed from the function type the
// parameter it is passed to declares (inline, a typedef, or an initializing
// formal's field), when the callee is one declaration and the arity matches.
// v848: Swift: a call in an extension on a property the type declares elsewhere
// takes the property's type, a generic parameter's from the extension's where
// clause; a `where T == X` clause bounds T to X.
// v849: C/C++: a bodiless declaration joins its one definition in another
// directory whose includes reach it (include/ beside src/): calls bind to the
// definition, and the declaration is no separate symbol.
// v850: C/C++: a .h its directory leaves as C is read as C++ when its content is
// (a template, a namespace, a class body or an access specifier); in such a header
// a class named behind an export macro (`class DLL_API Name {`) is read as a class.
// v851: C/C++: in a header read as C++ by its content, a line that is only a
// macro opening or closing a namespace (RAPIDJSON_NAMESPACE_BEGIN) is blanked,
// so the namespace after it and its declarations are read.
// v852: C/C++: a type declared only in an #else/#elif branch yields to a same-
// named type in another directory the caller also sees (a stub beside the
// library its header otherwise includes).
// v853: C/C++: a bare call whose short name several functions declare binds to
// the one the caller's includes reach when no include of its may lead to any
// other.
// v854: C/C++: a pointer receiver written by a simple name inside a member is
// scoped to the nearest enclosing class declaring a nested type of that name,
// as a value receiver already was.
// v855: C/C++: a bare call whose short name several functions declare binds to
// the one its own file declares.
// v856: C/C++: a construction of a class the caller's own directory declares is
// not vetoed by a same-named typedef in a directory its includes only may
// reach.
// v857: C/C++: a type a member of a class template defined out of line names by
// its simple name is looked up in the class's scope without its template
// arguments, so a nested type wins over a namespace-level namesake.
// v858: C/C++: a pointer receiver's type scoped to a class of the caller's
// namespace that the caller cannot see keeps its written name, so a call
// through it binds to the class the caller includes.
// v859: C/C++: a namespace-opening macro line in a header read as C++ by
// content is replaced by its expansion when it fits, so its declarations keep
// their namespace; a typedef in another namespace no longer hides a class of
// the caller's own directory.
// v860: C/C++: a member declaration whose stub body an #if/#endif cuts out of
// it, followed by its ;, is read as the declaration, so the grammar no longer
// reads the rest of the class as free functions.
// v861: C/C++: a file #included only inside one named namespace block is read
// as part of that namespace, as the compiler reads it, so the includer's out-
// of-line member definitions name its classes.
// v862: C/C++: a preprocessor group inside a block whose branches open or close
// braces differently is read with one branch (the first, or the #else of an #if
// 0), kept only when that leaves less than half as much of the file unparsed and
// no block unclosed, so a function body's locals no longer become symbols. The
// calls of the branches left out are still credited to the function.
// v863: C/C++: a namespace named by an object-like macro of a qualified name is
// the namespace it expands to, so callers that write the expansion bind to its
// members.
// v864: C/C++: include visibility follows includes file by file, so a directory no
// longer sees what another directory's other files include; a path several trees
// end with (<linux/kernel.h>), or a quoted bare name several files have
// ("catch.hpp"), names the copy under the includer's nearest include root (most
// directories shared, then fewest below them, never another tree's), also in the
// module graph; what every candidate of an include the build
// configures (<asm/byteorder.h>) includes is in sight; a function defined in a
// source file is in sight through a shared header that declares it.
// v865: C/C++: an include is also found through the include directories the build
// declares (CMake include_directories, then target_include_directories and the
// INTERFACE/PUBLIC directories of a target it links, with set() directory
// variables and a .cmake-configured one as one per configuration, directories
// under if() as alternatives; Kbuild ccflags/subdir-ccflags/CFLAGS_<obj> -I, an
// architecture's directory as one per architecture) and through the roots the
// includer's other includes were found under; an included source file is
// followed; a configured include's candidate is the one the translation unit's
// directory or path names; what every candidate reaches counts by directory; a
// header sees what all its includers reach and calls what they define; a
// header's own directory's declarations, functions declared through a typedef
// of a function type or a declaration macro, the one file a bare include
// names, and the caller's own extern declaration put a definition in sight,
// in namespace lookup too; an alias does not shadow a type a qualified name
// found.
// v866: C/C++: a file named foo_unittest(s)/foo_test(s) (.cc, .cpp, .cxx, .mm)
// is a test, so the test pass reads it with the testing headers it includes.
// v867: C/C++: a call in a file that includes a header no file in the tree has
// and the toolchain does not provide (a generated vmlinux.h) binds to the one
// definition of its name; several stay unresolved.
// v868: C/C++: a function's prototype joins its one definition also when the
// declaring directory's includes reach the definition's (an extern prototype
// beside its callers, in a source file or an architecture header) and a source
// file defines it.
// v869: C/C++: the generated-header binding (v867) skips a file that includes,
// itself or through its own headers, the C library's, the platform's or the C++
// library's headers (its calls may be
// theirs), a class member, and a name the tree defines as a macro.
// v870: C/C++: an include whose only candidates lie in other trees (a BPF
// program's vmlinux.h, of which another tool and an architecture have copies)
// counts as the build's generated header for the v867 binding.
// v871: C/C++: a name a file passes to a macro of its own that only makes a
// string of it or pastes it (SYM_LOOKUP(name) for a dlsym) is looked up by
// name, and binds the one definition as the file's own extern declaration does.
// v872: C/C++: a prototype joins its one definition also when the definition's
// directory reaches it through an include the build configures per alternative
// (generic code's <asm/preempt.h> reads each architecture's of the largest
// family, arch/*/include/asm, not the tools tree's copies; arch/sh code reads
// only arch/sh's), and when the header defining it is one a configured include
// names and a directory including it reaches the prototype (an architecture's
// aes.h, read by lib/crypto with include/crypto/aes.h).
// v873: C/C++: the generated-header binding (v867, v870) takes calls only, not a
// name passed as a value, and an include whose candidates are one per
// architecture is a configured one, not another tree's; a name looked up by
// name (v871) is a string of its own, not one glued into an instruction.
// v874: C/C++: an #if group whose branches each end in an if/for/while head
// written over several lines, with the body after the group, is rewritten like a
// one-line head (a function holding one was dropped from the parse).
// v875: Swift: a type or Self at the root of a member chain that ends in a call
// (`Config.make()`, `DispatchQueue.main.async {}`) is named, not called; the call
// is to the member.
// v876: Swift: a member call bound after the walk (through its type or a typed
// receiver) and made only inside an #if block is listed in conditional_calls.
// v877: Swift: a call to a static factory, a static or class method stating it
// returns its own type or Self, instantiates the type; a lone `class func` is a
// type member for implicit `.member()` calls too.
// v878: Swift: in a loose project or a subdivided app target, the repository
// types a file names couple its directory to theirs, as its annotations do.
// v879: Java/Kotlin: an annotation type annotated with a Spring entry annotation
// (@EventListener, @TransactionalEventListener, @Scheduled), directly or through
// another such type, marks the methods it annotates on a scanned bean
// framework_registered, as the entry annotation itself does. A bean's scope takes
// in its supertypes at any depth (an entry method on an abstract base a component
// extends), and @SpringBootConfiguration is a configuration stereotype.
// v880: Java/Kotlin: Spring message listeners are entry annotations like
// @EventListener: @KafkaListener, @RabbitListener, @JmsListener and @SqsListener on
// a method, and @KafkaHandler/@RabbitHandler under a class-level @KafkaListener or
// @RabbitListener, on a bean or a supertype of one.
// v881: Java/Kotlin: a Spring @ExceptionHandler and an @Aspect's advice carry
// framework_callback beside framework_registered: a step of the flow they run in,
// not an entry. Kotlin reads @Aspect advice as Java does.
// v882: Java: a method reference (`this::m`, `field::m`, `Type::m`, `super::m`) is a
// calls edge from the declaration it is written in, resolved as the invocation on
// the same receiver; `Type::new` instantiates the type. A reference to a library's
// member is not read for I/O.
// v883: Java: `super.m()` is a calls edge to the method the supertypes declare,
// looked up above the enclosing type's own override; it was no edge.
// v884: Kotlin: `super.m()` is a calls edge the same way.
// v885: TypeScript/JS: a page (.html, .htm or a server-side template such as
// .html.tmpl, .erb, .jinja) that loads a classic <script src> calls the globals that
// script declares from its inline event handler attributes (onclick="f()"): a
// file_ref of the page names each. The TypeScript extractor now owns those templates.
// v886: TypeScript/JS: a script src written as template code names the one quoted .js
// path in it (an asset helper), a src under a server mount prefix (/static/) matches
// the one file its trailing directories name, and a handler name a page's own scripts
// do not declare is the one script, among those any page loads, that declares it.
// v887: Go: a test_ref lists the packages of the repository's own modules its test
// file imports (test_imports), so test selection can bound a test by its binary.
// v888: Go: a package records its //go:embed patterns (embeds), and so does a test
// file's test_ref for its own.
// v889: Go: a test_ref lists its file's declarations for test selection (test_cases:
// test functions, helpers, methods, package-wide code, each with the calls it makes
// and the helpers it names) and the package it declares (test_package). A test file
// whose calls all go through helpers now has a test_ref.
// v890: TS: io_direct bodies record what their I/O is (io_kind: db, net, file), every
// seed in a body rather than the first, and the closure writes the union as io_kinds;
// a call-in-loop whose callees reach only the network is reported at medium.
// v891: Python: a YAML node contract (top-level name and node_type) whose workflow
// steps name other contracts (execution_graph nodes, step_config.node) depends_on
// each contract it runs; a contract run that way has a file_ref even if it names no code.
// v892: TypeScript: an Angular lazy loader is read for what it returns, so a block
// body that preloads another module or logs through `x.y(...)` keeps its routes; the
// export comes only from `.then(m => m.X)`.
// v893: Java: a member type inherited from a declared supertype resolves by its simple
// name (`NoopListener` in a class implementing `Decoder`), before imports and the
// package, so a static read or a declared type of it names it.
// v894: Java: a call on a type a package of the repository holds but no Java file
// declares (a Scala object, a Kotlin class) lists its candidates in jvm_foreign_calls,
// and the jvm-foreign binder binds the one the store declares.
// v895: C#: a LINQ query over what belongs to an enclosing loop's element repeats
// without scaling, and its lambda parameter is an element in turn (hierarchy.go).
// v896: Rust: a #[uniffi::export] function carries its UniFFI binding name; Kotlin: a
// call to a function imported from a `uniffi.` package is listed in uniffi_calls, and
// the uniffi binder binds it to the Rust function.
// v897: TypeScript: a package whose stylesheet imports tailwindcss (v4's entry) is a
// Tailwind project, though the tailwindcss dependency is hoisted to the workspace root.
// v898: Go: a pager that fetches each page into a response it declares in the round
// and passes by address (`var resp T; if err := call(&resp)`) is a batch loop.
// v899: Rust: a local popped off a work list in a loop (`let child =
// children.pop().unwrap()`) is the loop's element, so a loop over what belongs to it
// is hierarchical (hierarchy.go).
// v900: test-support code in the source tree is test code (facts.IsTestPath): a
// `-tests` project, a Swift package's Sources/<X>Testing and <X>TestHelpers targets,
// PHP's src/Testing, Go's test_helpers.go and its kin, and a Go package named for its
// parent plus "test" (spiffe/spiffetest).
// v901: Go: a function that reads or writes a package-level variable of the module
// names it (varrefs.go), so a walk back from the code a variable holds reaches its
// readers: a goldmark extension passed as `common.FootnoteExtension`.
// v902: Go: a function value stored in a package-level variable (`providers[k] = p`,
// `hooks = append(hooks, h)`) is a func_flows "global" entry, and the stored-funcs
// binder hangs what a registry holds on the variable, so a function registered from
// an init reaches the registry's readers.
// v903: orphans: a file whose path reads as production code is test support when
// only tests use it and it says it serves them (a mock/fake/stub/fixture name, a test
// framework import, or a workspace package every consumer lists in devDependencies
// alone), or another such file uses it, so its symbols are not test-only findings.
// v904: PHP: a Composer package others install (`"type": "library"`, or a package a
// root manifest lists under `replace`) marks the modules under its autoload
// directories published, so its exported API is no test-only finding.
// v905: JVM: a build module that ships as an artifact (an sbt build that sets up
// publishing, a Maven repository that deploys, a Gradle module applying a publish
// plugin) marks its packages published, except internal and impl ones. Java: a
// member declared private carries `private`, and a test's own type parameters and
// variables are not references to production names.
// v906: Go: an inner loop whose init clause only steps the enclosing loop's cursor
// (`for i++; …`) shares it, and a range over an iterator that moves the same reader
// an enclosing range moves (`range r.array()` inside `range r.object()`) adds no
// scaling depth.
// v907: Swift: `Type.allCases` is a fixed-bound collection, and a flatMap whose
// closure declares a non-sequence return type (`-> EitherIO<…>`) is a bind, not a loop.
// v908: Python: a for loop over a name declared as a list of T (or a filter or
// copy of one) binds its variable to a T, and a module-level `Alias = Class`
// names the class in annotations.
// v909: Python: the function `functools.partial(f, …)` wraps is a call of f made
// where the partial is built.
// v910: Python: a call on an attribute holding an SDK client (boto3, a hook's
// conn) is I/O, and a Protocol's methods reach the I/O of the classes that
// implement it by structure.
// v911: Python: a call through a class to a member it inherits is written as the
// class's member, for the inherited-calls binder, and a SQLAlchemy query run at the
// end of a chain built from a session is I/O.
// v912: Python: a local literal list stays a fixed bound when a longer name that
// ends in its name is mutated (`misc_slices.add` is not `slices.add`).
// v913: Python: a SQLAlchemy query run in a loop is named in the in-loop lists as
// the Query member (`sqlalchemy.orm.Query.first`).
// v914: Go: a call handed the reader an enclosing loop ranges over is on the loop
// element, so a callee reading on from it continues the walk.
// v915: Swift: callAsFunction, and a StringInterpolation type's
// appendInterpolation, are entered by the compiler (framework_registered).
// v916: Swift: a Package.swift dependency's manifest line is manifest_line, not
// the line of the source file the fact is filed in.
// v917: Swift and C: a SwiftPM library target named as test support
// (…TestSupport, …Testing) is module_role=test wherever its directory is.
// v918: Python: the body of `if __name__ == "__main__":` is the function
// <module>.__main__, which owns its calls; the flows enter a script there.
// v919: Python: a package's __main__.py is the function <pkg>/__main__.__main__,
// which owns the file's module-level calls.
// v920: PHP: a Laravel route's name joins the name prefixes of its enclosing
// groups (array 'as', fluent ->name()/->as() before ->group()), outermost first.
// v921: Python: a method called through a module attribute (`mod.Cls.method()`
// after `from pkg import mod`) is recorded as the class's member, as through
// the class imported by name.
// v922: Swift: a #selector operand is not shadowed by a local of the same name;
// it can only be an @objc member.
// v923: Swift: a conformance names the witnesses of associated types declared
// on the protocols its protocol refines, transitively.
// v924: Swift: a static call on a generic parameter (T.build() with T: Store)
// binds to the constraint's requirement, as a call on a value of it does.
// v925: Swift: a deinit's and a subscript's member calls bind through the
// receiver's type (stored property, parameter), as a method's do.
// v926: Swift: a function referenced as a tuple element is a use of it, as an
// array element is.
// v927: Swift: an implicit member in an unlabeled argument (paint(.pulsing(4)),
// paint(.init(raw:))) binds through the parameter in the same place among the
// unlabeled ones.
// v928: Swift: a static call on a specialized generic type binds to its method
// when the grammar reads the receiver as a type (Storage<Int>.f() as an
// operand), and when it reads two comparisons for _Box<T>.f() or
// Outer.Box<T>.f().
// v929: Swift: in a test file, a call through a typealias the file declares
// (Filter.f() with typealias Filter = Bloom<Int>) is a test reference to the
// aliased type's member.
// v930: Swift: a bare call of a closure parameter or local (completion()) calls
// the value and records no call, so no declaration of that name is credited.
// v931: Swift: a member call on a let read from a chain rooted at a type (let
// center = NotificationCenter.default) is noted as the rooted call written out,
// so a framework value binds no repository class's method of the name.
// v932: Swift: a binding of the same-named value (guard let x, let x = self.x)
// does not shadow it; a local read through a specialized root (Unmanaged<T>) is
// not a framework receiver
// v933: Python: a workflow contract records each step in workflow_steps (index,
// line, step_id, target, resolution resolved/unresolved/ambiguous/self, sorted
// candidates); a workflow none of whose steps resolves is still a file_ref.
// v934: Kotlin: a soft keyword used as a name that the grammar reads as a stray
// modifier (open[c] = x, private.size, suspend += 1) is reparsed as a name, so the
// class around it is no longer lost.
// v935: Kotlin: a kotlin:parse extraction fact counts the files read whole and
// names in parsed_with_errors the ones whose tree kept an error node, so the census
// lists them as partial.
// v936: Kotlin: a line after a property that uses get or set as a name (set = set
// or bit, get[i] = 1, set += j) is a statement, not the property's accessor.
// v937: Java/Kotlin: Axon @Aggregate/@Saga are Spring stereotypes, Axon message
// handlers and @Autowired/@Inject methods are framework_registered (imported from
// their package), and Spring application/bootstrap config values name classes
// (file_ref, Java/Kotlin/Scala).
// v938: Swift: an implicit member passed to an initializer, Window(pane: .x()),
// binds through the parameter of the init its labels pick, or of the memberwise
// init (a stored property's stated type) when the type declares none.
// v939: Swift: an implicit member written as an enum case's payload,
// .orphan(referencedBy: .x()) or .lone(.x()), binds through the case's associated
// value type, the case written implicitly or with its type.
// v940: Swift: an implicit member typed by an array's element type binds: an
// element of a literal a [T] annotation, local or stored property types, and the
// value passed to append/insert or added with += on one.
// v941: Swift: a struct of stored state and no method, subscript or operator, in
// its body or any extension, is a data_holder.
// v942: Swift: a construction falls back to the type's only init only when the
// labels it writes can call it (String(x) no longer calls an extension's
// init(urlQueryFragmentValue:)), and instantiates the type when none does; a
// reference by labels, Resp.init(entries:), reads its labels.
// v943: SwiftPM: a library target no declared product exports, that only test
// code depends on, is test code (module_role test) whatever its name says.
// v944: Swift: a struct with a computed `body` (a SwiftUI View, Scene, App or
// Commands) is not a data_holder: body is how it renders.
// v945: Python: every node contract (top-level name and node_type) is a file_ref
// carrying the name it declares in contract_name, even one that names no code and
// that nothing in its repository runs.
// v946: Python: a node contract's handler declared by separate keys of one mapping
// (handler.{module,class|name}, handler_routing.handlers[].handler.{module,name})
// calls module.class when that is a snapshot symbol; every such mapping is recorded
// in handler_refs (path, line, module, class, name when it disagrees, resolution,
// target).
// v947: Python: a workflow step's record lists in directory_hints each node contract
// in a directory named exactly what the step runs that declares another name (path,
// declares); a hint changes no resolution, candidate or relation.
// v948: Python: a file named contract.yaml or contract.yml detects the Python extractor,
// so a repository holding only node contracts records them.
// v949: Python: a contract handler naming a module-level `Alias = Class` of the same
// module links the class; the alias stays no symbol.
// v950: Python: a module-level alias another statement may rebind (del, import, tuple,
// loop, with or conditional target, global write, later star import), or whose class
// name is bound more than once before it, is no alias: no handler link, no loop type.
// v951: C/C++: a loop that also stops when a local counter, starting at a number and
// stepped once per iteration, reaches a fixed cap (`while (err > tol && iter < maxiter)`)
// runs a constant number of times, and so does a loop whose counter indexes a fixed-size
// local array on every iteration (`double sf[1256]; for (j = 0; j < count(); j++) … sf[j]`).
// v952: C/C++: each scaling-loop call records its argument count
// (calls_in_scaling_loop_args), and a callable with defaults or variadic parameters its
// fewest (parameter_min, parameter_variadic), so analyze_performance reads the overload
// a call reaches.
// v953: Python: a loop over a call of a module function whose every return is a
// non-empty list, tuple or set literal, or over a local bound once to one, is fixed; an
// element read no longer disqualifies a literal local, an element or slice write does.
// A loop over a local whose binding reaching it in its block is such a literal or call,
// with nothing writing it up to the loop's end, is fixed however often it is rebound.
// v954: Go: a loop walking back from an enclosing loop's forward-only cursor over a run of
// literal-class bytes, at a position its branch requires to be outside that class, adds
// no scaling level.
// v955: TypeScript: an App Router route.ts verb exported as a variable (`export const
// POST = withAuth(handler)`) or under an alias of a variable is that verb's route,
// handled by the exported symbol; a SvelteKit +server verb variable is a route handler
// too. A Pages Router API file is a route serving any method (*), handled by its
// default export, no longer a page.
// v956: Python: a call on `mod.NAME` that the walker bound through the module because NAME
// is capitalized is dropped when NAME is CONSTANT_CASE and neither a class of that module
// nor a module-level name with a declared type: a method called on a module constant
// (`settings.MAX_SIZE.lower()`) no longer records a call to a member of a class by that name.
// v957: Python: a class picked from a dict literal of classes and called constructs each
// class, and a method called on the instance reaches each class's method; a package's
// `from .mod import *` hands on mod's public names to imports through the package, and a
// dotted name whose prefix is a class, variable or subpackage of a package no longer binds
// to the package's like-named re-export.
// v958: Go: a chi router built as a local and mounted (`r.Mount("/api/v1", v1)`) carries the
// mount path into the functions it is handed to and the Groups it opens. TypeScript: an
// axios instance's literal `baseURL` is joined to its calls' paths, in importing files too.
// Kotlin: a Retrofit builder's literal base path is joined to the relative paths of the
// interface it creates. Swift: endpoint switches written on one line are read, endpoint
// properties are paired per declaring type, and the protocol's default prefix applies
// without an iOS marker on disk.
// v959: cross-repo: a client route the HTTP linker matched to another repository's
// server route carries a requests relation to it, its target_id that route's id.
// v960: Python: a self attribute assigned from a conditional fallback is typed like
// the `or` form, a constructor imported inside the method resolves through that
// import, and a call through a dict literal of functions calls each function, recorded
// in dispatch_sites.
// v961: Python: a bare call in a method never binds to the class's own member, super().m() binds
// through the MRO, and a receiver is typed when it is a module-level instance, an attribute or
// property chain, a construction, a classmethod returning Self, a with-as target or a loop over
// a literal of instances.
// v962: Python: a main guard whose calls all resolve to nothing in the repository gets no
// symbol, as one that calls nothing does.
// v963: Python: a value in parentheses is read as the bare value, so `x = (Ctor())`,
// `self.x = (p or Ctor())` and `TABLE = ({...})` type the name and bind its calls.
// v964: Python: a dict of functions `__init__` assigns once to `self.X`, which nothing in the
// class changes, is a dispatch table in the class's methods (registry `self.X`).
// v965: Python: a call through a class the module itself declares (`K.make()`) binds as it does
// from a module that imports K, and types the local it is assigned to.
// v966: Python: calling a class from an HTTP-client module (`requests.Response()`,
// `httpx.Timeout(...)`) builds an object and no longer makes the function io_direct. Opening a
// client (`requests.Session()`, `aiohttp.ClientSession()`) still does.
// v967: Go: SELECT right after `<` or `</` is an HTML tag name, so a page held in a string
// literal with a `<select>` no longer lets its prose ("from someone") through as FROM clauses.
// v968: TypeScript: a SvelteKit +server endpoint is one route per verb it exports, handled by
// the verb's symbol, and its fallback export the every-method route (*); a call-registered
// `.all('/literal/path', h)` endpoint has method * instead of ALL.
// v969: TypeScript: an axios instance whose baseURL is an absolute URL tags its calls with that
// host (`external`, `host`), as a call writing the URL out is; an instance passed on through
// `export { x } from`, `export *` or an import exported again keeps its base; and a baseURL
// imported by name from a module that declares it as a literal is read.
// v970: Swift: an endpoint's verb written as a string (`"POST"`, `"post"`) or a raw-value
// initializer (`HTTPMethod(rawValue: "POST")`) is read wherever an enum case (`.post`) was: the
// endpoint enum's method property, a request wrapper's call site and defaults, and a request
// base's `method:` parameter. A project that declares an application target (project.yml or
// .xcodeproj) is an app with no Info.plist or asset catalog on disk, so its request-wrapper
// call-site routes and ios_component roles are recorded.
// v971: Java: a Retrofit interface declares client routes by the Kotlin rules, and a base
// URL set by a Java builder (`new Retrofit.Builder()`, `create(Api.class)`) is joined onto
// the relative paths of an interface in either language. A base URL read with certainty
// tags the routes that do not name their own host `external` with its host, as a full URL does.
// v972: Python: a node contract's event_bus subscribe_topics and publish_topics are topic
// facts the contract subscribes to or publishes, and the handler an entry's own topic names,
// or the only handler the contract routes to, subscribes to them.
// v973: Python: a node contract's db_io.db_tables are table_reference facts the contract
// depends on, and the only handler it routes to depends on them too. Both list them in
// reads_tables and writes_tables by the declared access. A notebook's reads_tables is a list.
// v974: Go: a table a query qualifies is named after the table, with the schema as a prop,
// not after the schema. A CTE, a function, the second operand of IS DISTINCT FROM, the FROM
// of EXTRACT and a name that runs on into a format verb are no tables, and a DELETE is not
// also a read. INSERT OR IGNORE INTO, REPLACE INTO, an UPDATE of a quoted or aliased table,
// MERGE INTO and TRUNCATE TABLE name theirs.
// v975: Go: a function lists the tables its queries read and write in reads_tables and
// writes_tables, beside the depends_on it already had.
// v976: Python: the tables a query written in a string names are storage facts, and the
// function that holds or refers to the query lists them in reads_tables and writes_tables.
// In Go too, the database's own catalog and words after an English "from" are no tables.
// v977: Python: a method called on a module-level name imported relatively
// (`from .base import repo`) binds through that name's type, as with an absolute import.
// A parameter, local, comprehension variable or lambda parameter hides such a name.
// v978: Python: a method a module-level name's type inherits is named on that type.
// v979: PHP: parent::m() calls the method an ancestor declares, not the class's own m.
// v980: Ruby: super calls the method the ancestors declare, mixins included, not the class's own.
// v981: Swift: super.m() calls the method the superclass has, not whichever m the project declares.
// v982: TypeScript: super.m() calls the method the parent class has.
// v983: TypeScript: a lowercase verb call with an absolute URL (axios.get("https://host/x"))
// is a client route marked external with its host, as fetch with the same URL is.
// v984: Python: super(type(self), self) and super(self.__class__, self) bind through the
// MRO as super(Cls, self) naming the method's own class does.
// v985: Ruby: Const.m finds m in the modules the class extends.
// v986: Ruby: a concern's class_methods, and what its included block defines or extends,
// are class methods of the class that includes it.
// v987: Ruby: f(styles:) calls styles.
// v988: TypeScript: C.m() on a class of the same file and new C().m() call the method.
// v989: TypeScript: a class has an implements relation to the class it extends.
// v990: Ruby: a call on self or on a new object finds the instance methods of included and
// prepended modules, and self.class.m is a class method.
// v991: Ruby: an accessor in class << self is the class's own (C.x, not C#x).
// v992: TypeScript: a request helper over an axios instance gets the base a direct call
// does: the host of an absolute base, and a base read from an imported constant.
// v993: TypeScript: a handler declared on the http or rest object of msw is a test double in
// any directory, and so is a client call under a directory such as crates-io-msw.
// v994: Java: a call on a construction, a cast, a field of another type (Holder.SVC, h.inner)
// or an enum constant is an edge to the method.
// v995: Kotlin: a call on a construction, a member chain, a top-level property, an elvis or
// if/else of one class, a loop variable or a let/also/use parameter is an edge to the
// method; loop, lambda and catch variables shadow members of the same name.
// v996: C#: a call on a construction, a cast, a member of a type or of a typed value, a
// conditional or ?? of one type, or a foreach variable over a typed collection is an edge
// to the method; the members of every half of a partial type are read.
// v997: Python: a node contract's state_io.table is a table it reads and writes, and its
// identity_io.db_tables are read as db_io.db_tables are. An access may name insert, update
// and delete, and a name written ${env.VAR:default} is the default.
// v998: Java: a simple type name inside a type is first a member type of the enclosing types,
// their inherited ones included, so new Parser() in Outer instantiates Outer.Parser and binds
// the calls on it. Outer.Parser written out resolves Outer the same way.
// v999: Java: a static call on a type whose name is all capitals (URL.valueOf(s)) binds, where the
// name was taken for a constant.
// v1000: Java: the variable of a try-with-resources has a type, as has a var set from any typed
// expression, from a conditional or in a for-each over an array or a JDK collection. A local is
// known only in its block, where it hides a field of its name; a caught exception is typed.
// v1001: Java: a call on a typed receiver in a field initializer, an initializer block or an enum
// constant body is an edge from the type that declares it. The parameters of an anonymous class
// method have their written types.
// v1002: Java: the fields, constructors and methods an enum declares after its constants are symbols,
// and values() and valueOf() give the enum. A method Jackson calls through an annotation is
// framework_registered.
// v1003: C#: a query is I/O where its chain ends, through LINQ operators, a var, a query expression, the
// repository's own query extensions and an IDbContextFactory's context, and a query member in the
// lambda of another query or in an expression tree is not.
// v1004: Java: a Retrofit interface method (a file that imports retrofit2.http) is io_direct,
// as it is in Kotlin, so the methods that call it perform I/O.
// v1005: Java: map, flatMap, filter and reduce with a lambda on a reactive chain known to carry
// one value (a Single, Maybe, Mono, or an Observable with no per-element source) are not a
// loop. A Stream, a Flux, a Flowable, a chain from a collection and an unknown chain stay one.
// v1006: Java: a reactive chain on a local assigned from a per-element source (Observable.fromIterable), and
// a flatMap whose lambda returns a Flowable, stay a loop.
// v1007: C#: a member that another file's half of a partial class declares, or a base class, has its type
// in every half, and a chain of any length keeps its type.
// v1008: Java: what a map gives (get, values(), an entry's getValue) has the type of its values, and a call chain
// of any length keeps its type.
// v1009: TypeScript calls through several members (this.h.inner.run(), h.inner.run())
// follow each member's type across files and base classes.
// v1010: TypeScript values built in parentheses, a conditional, a fallback, an array literal's loop or through a
// constant that renames a class have its type, and so has a field the constructor sets.
// v1011: TypeScript: the passes that index request helpers, axios instances and GraphQL servers skip bundled
// files, as extraction does.
// v1012: TypeScript: a copy of a typed field or local, a nullable type, an assertion, a getter and a constant of
// another file that renames a class give their type.
// v1013: TypeScript: the elements of a typed array or Set have their type in a for…of loop and in a callback.
// v1014: TypeScript: a method called on a type imported from a folder's index names the method where the type is
// declared, and two classes of one name in a directory know the fields of both.
// v1015: Java: a type in a cast, a type test, a pattern, a throws or catch clause, an array creation or explicit
// type arguments is a use of the type.
// v1016: Java: a read of a field names the field.
// v1017: TypeScript: a base class an unresolved import names by its file, or the file takes
// off an object, is bound; a regex alias keeps its replacement's trailing slash.
// v1018: TypeScript: a Vite alias from the project's root (`/src`) resolves when the config
// is at the root of the repository.
// v1019: C#: a foreach over a query runs it and is I/O.
// v1020: Java: a method lists the tables its SQL reads and writes, also through a constant
// or a native @Query; UPDATE IGNORE and MySQL's own schemas name no table (every language).
// v1021: PHP: a function lists the tables its SQL reads and writes.
// v1022: SQL, every language: a name a WITH clause gives a query in another file of the
// directory is no table, nor is a copy SQLite's rebuild of a table makes, a role after
// REVOKE, a trigger's changed rows, or a view of Oracle's dictionary.
// v1023: TypeScript: a function lists the tables its SQL reads and writes.
// v1024: TypeScript: an axios helper that sends nothing (isAxiosError, interceptors) is no
// I/O, outside a catch; a call on a field typed AxiosInstance is.
// v1025: Swift: building a URLRequest is no I/O; a web view that loads one is.
// v1026: Python: code lists what it imports from outside its repository (outside_refs), a
// top-level package the name it is imported by (import_package), and a test calling only
// another repository keeps its test_ref.
// v1027: Python: a test or fixture injects the pytest fixtures it takes; what a patch
// replaces is named, not called; a contract handler is followed through a module that
// only imports the class.
// v1028: Python: a module lists the class aliases it defines (class_aliases), and a call to
// a member inherited from an imported class is listed for linking (outside_members).
// v1029: Python: an __init__.py directly in src/ no longer hides the packages and modules under it from
// absolute imports, contract handlers and other repositories.
// v1030: Python: a class alias of a module (`OldError = MoneyError`) is followed to the class wherever the
// repository constructs, calls, extends or names it.
// v1031: Python: a parameter or local that hides an absolute import is not that import, unless it is handed
// the same value; the defaults of a nested function are read outside it.
// v1032: TypeScript: the rows a trigger changed, named by a referencingNewTableAs option in another file, are
// no table.
// v1033: a Python class alias that a match capture, a := in a header or a global
// write of the class may rebind no longer resolves.
// v1034: TypeScript: SvelteKit QUERY exports serve routes and explicit QUERY HTTP
// client methods stay QUERY instead of being mistaken for GET action descriptors.
// v1035: Kafka topics named by Java, Kotlin, C# and Python client calls (kafkatopics).
// v1037: Swift computed property finders stop at `=` or newline so a stored `var method = ...`
// no longer matches the next type's brace, and wrapperDefaultVerb reads the computed `method`
// from the wrapper type's own body or extensions rather than the first match in the file.
// v1036: Kafka topics given to a kafka-go client, held by another Go package, named by a Spring
// property or used in a Kafka Streams topology; a Python class alias survives a bare annotation
// and a global that is only read. A topic constant that is assigned again names no topic.
const cacheVersion = "v1037"

// ExtractorVersion is cacheVersion, named for callers outside this package.
//
// It is the same value facts.SnapshotMeta.ExtractorVersion records: what this build
// EXTRACTS LIKE, as opposed to what it is called. Two places need it from outside —
// the release manifest (`enola --version --json`, so a later build can tell whether
// the extractors moved) and the update notice that reads that manifest back.
//
// A function rather than an exported constant, so the changelog above stays the single
// place the value is written and nothing can come to reference a second copy of it.
func ExtractorVersion() string { return cacheVersion }

// extractorCache holds per-extractor facts keyed by a content hash of the files
// the extractor depends on. It is loaded from disk at the start of a snapshot and
// written back at the end, carrying forward only the keys used this run so stale
// entries are garbage-collected.
//
// Reuse is correct because an extractor is a deterministic function of its inputs
// (verified: parallel and serial runs produce byte-identical facts), and a key
// captures every input that can change its output — see computeExtractorKeys.
// # Write-through
//
// Entries are written to disk AS THEY ARE PRODUCED, into a temp file opened when the
// cache is created and renamed into place by save. Nothing accumulates in memory
// waiting to be written.
//
// Holding them was the single largest allocation in a snapshot. On a kernel-sized
// repository one extractor produces one 800 MB entry, and both routes retained it
// for the rest of the run: put marshalled the facts into a buffer (reaching 1.5 GB
// through bytes.Buffer's doubling — half the live heap at the measured peak), and on
// a warm run get moved the decoded bytes from prev to next, keeping them alive
// alongside the facts they had just been decoded into.
//
// Writing costs no more than it did — the same bytes reach the same file — it just
// happens earlier, and each entry becomes collectable the moment it is written.
type extractorCache struct {
	prev map[string]json.RawMessage // loaded from disk, drained by get
	hits int

	// noPersist records that save will never be called. Such a cache still SERVES
	// entries — a read-only mode should reuse a warm cache, that is most of what
	// makes it fast — but opens no temp file and writes nothing, because there is
	// nowhere for it to go. `enola --explain` sets it, via SetPersistCache(false).
	//
	// Negative form so the ZERO VALUE writes nothing rather than writing to a nil
	// file. Stated positively, a struct literal that forgot the field would try to
	// stream into a closed spool.
	noPersist bool

	// Spool state. dest is the final path; tmp lives beside it so the rename cannot
	// cross a filesystem boundary (os.Rename returns EXDEV and loses atomicity).
	dest    string
	tmp     *os.File
	w       *bufio.Writer
	entries int   // entries emitted this run
	werr    error // first write/encode failure; surfaced by save
	closed  bool  // save or discard has run; further writes are refused

	// mu serialises every entry point. Extractors reach the cache one at a time,
	// but the provider seam runs its providers concurrently and each writes
	// through this one spool: a per-file provider's entries and the built-in
	// Rubydex provider's index interleaved their bytes in the buffered writer,
	// which panicked a generate and could otherwise save a file that does not
	// parse.
	mu sync.Mutex
}

// buildIdentity identifies the binary that produced a cache entry: the release
// version, plus the executable's size and modification time.
//
// cacheVersion alone is not enough, because it is a constant a human has to remember
// to bump. When an extractor's behaviour changes and the bump is missed — routine
// while developing, and possible in a release — every cache written by the old binary
// keeps being served by the new one, silently, for files whose contents never changed.
// That is not a theoretical risk: it produced a snapshot 568 facts larger than a
// cold run of the same binary on the same tree, which then surfaced as hundreds of
// phantom "removed" facts in a diff against a snapshot taken after the cache caught up.
// For a tool whose value rests on "a clean diff means something", facts that depend on
// which binary happened to write the cache are the most damaging kind of wrong.
//
// Size and mtime rather than a content hash: the binary is tens of megabytes and this
// runs on every snapshot, whereas a stat is free. The failure mode of the cheap check
// is a needless re-parse (a rebuilt-but-identical binary), never a stale reuse.
func buildIdentity() string {
	id := version.Version
	if exe, err := os.Executable(); err == nil {
		if fi, err := os.Stat(exe); err == nil {
			id = fmt.Sprintf("%s|%d|%d", id, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return id
}

// cacheFile is the on-disk shape of the extractor cache. Neither load nor save goes
// through it — both stream (see decode/encode) so a large cache is never materialized
// as one buffer — but it remains the authoritative declaration of the encoding, and
// the field order here is the order encode writes: version and build BEFORE entries,
// which is what lets decode reject a stale cache without parsing a single entry.
type cacheFile struct {
	Version string                     `json:"version"`
	Build   string                     `json:"build,omitempty"`
	Entries map[string]json.RawMessage `json:"entries"`
}

// errColdCache is the single internal signal for "this file cannot be reused" —
// unreadable, malformed, a foreign schema, or a foreign build. Every one degrades to
// a full run, so decode does not distinguish them to its caller.
var errColdCache = errors.New("cold cache")

// loadExtractorCache reads the cache file at path. A missing, unreadable, or
// foreign-build file yields an empty (but usable) cache, so caching degrades to a
// full run rather than to wrong facts.
//
// It STREAMS rather than reading the file whole. An extractor cache reaches 800 MB on
// a kernel-sized repository, and os.ReadFile + json.Unmarshal held the file bytes and
// the decoded entry map — each about that size — alive simultaneously, at the exact
// point in a run where the fact store is also being built. Decoding entry by entry
// retains only the entries.
func loadExtractorCache(path string, persist bool) *extractorCache {
	c := &extractorCache{
		prev:      map[string]json.RawMessage{},
		noPersist: !persist,
		dest:      path,
	}
	if persist {
		// A spool that cannot be opened degrades this run to no caching rather than
		// failing it: the snapshot is still correct, just cold next time. Reported,
		// because a repository that silently never caches looks like a slow enola.
		if err := c.openSpool(); err != nil {
			log.Printf("[engine] extractor cache not writable (%v); continuing without saving it", err)
			c.noPersist = true
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return c
	}
	defer func() { _ = f.Close() }() // read-only; a close error cannot affect what was read

	if err := c.decode(bufio.NewReaderSize(f, cacheBufSize)); err != nil {
		// A mismatch or a truncated file may have left entries behind. Drop them:
		// a partially populated cache would serve some extractors stale facts and
		// re-parse the rest, which is the one outcome worse than a cold run.
		c.prev = map[string]json.RawMessage{}
	}
	return c
}

// cacheBufSize buffers the streamed read and write. Large enough that an 800 MB cache
// is not a syscall per entry, small enough to be irrelevant next to the entries.
const cacheBufSize = 1 << 20

// decode streams a cacheFile from r into c.prev.
//
// The version and build checks fire as their fields arrive, before `entries` is
// reached, so the common invalidation cases (a cacheVersion bump, a rebuilt binary)
// abort after a few dozen bytes instead of after decoding the whole file only to throw
// it away.
func (c *extractorCache) decode(r io.Reader) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errColdCache
	}
	var sawVersion, sawBuild bool
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		switch key {
		case "version":
			var v string
			if err := dec.Decode(&v); err != nil {
				return err
			}
			if v != cacheVersion {
				return errColdCache // schema mismatch
			}
			sawVersion = true
		case "build":
			// A cache written by a different binary is discarded wholesale. Entries
			// carry no record of which extractor logic produced them, so there is no
			// safe way to reuse part of it — and a cache written before this field
			// existed has no "build" key at all, so sawBuild stays false and the
			// entries case below rejects it, exactly as the empty-string comparison
			// used to.
			var b string
			if err := dec.Decode(&b); err != nil {
				return err
			}
			if b != buildIdentity() {
				return errColdCache
			}
			sawBuild = true
		case "entries":
			if !sawVersion || !sawBuild {
				// Both must have been seen AND matched by now. encode always writes
				// them first; a file that does not is not one of ours.
				return errColdCache
			}
			if err := c.decodeEntries(dec); err != nil {
				return err
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return err
			}
		}
	}
	return nil
}

// decodeEntries reads the entries object one value at a time, so the largest single
// allocation is the largest extractor's facts rather than the whole file.
func (c *extractorCache) decodeEntries(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil // "entries": null — a cache with nothing in it
	}
	if tok != json.Delim('{') {
		return errColdCache
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok {
			return errColdCache
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		c.prev[name] = raw
	}
	_, err = dec.Token() // closing '}' of entries
	return err
}

// get returns the cached facts for key (deep-copied from JSON, so the caller may
// mutate them freely) and carries the original bytes forward to the next save.
func (c *extractorCache) get(key string) ([]facts.Fact, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.prev[key]
	if !ok {
		return nil, false
	}
	var ff []facts.Fact
	if err := json.Unmarshal(raw, &ff); err != nil {
		return nil, false
	}
	// Write the clean, pre-mutation bytes straight through to the spool. They are
	// already in memory, so this costs a copy to a buffered file and buys their
	// release: before write-through they stayed live until save, next to the facts
	// they had just been decoded into.
	c.writeEntry(key, raw)
	// Drop the last reference. Each key is fetched at most once per run (one lookup
	// per extractor in runExtractors), so keeping it in prev only pinned every
	// reused entry for the rest of the run — on a fully-warm kernel run, 800 MB of
	// bytes whose only remaining purpose was to be copied to disk unchanged.
	delete(c.prev, key)
	c.hits++
	return ff, true
}

// put stores ff for key. It marshals immediately (before the engine tags or
// otherwise mutates the facts) so the persisted bytes stay clean.
//
// A no-op when this cache will never be saved: encoding is the single largest
// allocation in a snapshot, and doing it for bytes nobody will write is the most
// expensive way to do nothing. See the noPersist field.
//
// The facts are encoded ONE AT A TIME into the spool's buffer rather than through
// json.Marshal (or json.Encoder, which is no better — it marshals the whole value
// into an internal buffer before writing a byte). A whole extractor's output is
// 800 MB on a kernel-sized repository; a single fact is a few hundred bytes, and
// becomes garbage as soon as it is written.
// peek decodes an entry without carrying it forward or dropping it, for a caller
// that is about to replace the entry under the same key: carrying it forward and
// then writing the replacement would put the key in the spool twice.
func (c *extractorCache) peek(key string) ([]facts.Fact, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.prev[key]
	if !ok {
		return nil, false
	}
	var ff []facts.Fact
	if err := json.Unmarshal(raw, &ff); err != nil {
		return nil, false
	}
	return ff, true
}

// An extractor that looked for paths on disk outside its files (plugin.DiskProbes)
// is cached in two entries. The probe list sits under probesKey(key); the facts sit
// under probedKey, the key extended with whether each probed path exists and with
// the content of each path it read. A path that appears or disappears, or a read
// file that changes, changes the facts' key, so they are extracted again; an
// extractor that probed nothing is cached under its plain key, as before.

func probesKey(key string) string { return key + "\x00probes" }

// probeRead marks an entry of the probe list as a file whose content was read,
// not only looked for.
const probeRead = "read"

// probe is one entry of the probe list: a path, and whether its content was read.
type probe struct {
	path string
	read bool
}

func probeList(paths, reads []string) []probe {
	out := make([]probe, 0, len(paths)+len(reads))
	for _, p := range paths {
		out = append(out, probe{path: p})
	}
	for _, p := range reads {
		out = append(out, probe{path: p, read: true})
	}
	return out
}

// probedKey folds the existence of each probed path, and the content of each read
// one, into key.
func probedKey(key, repoPath string, probes []probe) string {
	if len(probes) == 0 {
		return key
	}
	h := sha256.New()
	h.Write([]byte(key + "\x00probed\x00"))
	for _, p := range probes {
		abs := filepath.Join(repoPath, filepath.FromSlash(p.path)) //factpath:host
		if !p.read {
			_, err := os.Stat(abs)
			_, _ = fmt.Fprintf(h, "%s\x00%t\x00", p.path, err == nil)
			continue
		}
		src, err := os.ReadFile(abs)
		if err != nil {
			_, _ = fmt.Fprintf(h, "%s\x00read\x00absent\x00", p.path)
			continue
		}
		sum := sha256.Sum256(src)
		_, _ = fmt.Fprintf(h, "%s\x00read\x00%x\x00", p.path, sum)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// getProbed returns the cached facts for key, re-checking the paths the extractor
// probed and the files it read when it produced them.
func (c *extractorCache) getProbed(key, repoPath string) ([]facts.Fact, bool) {
	entries, ok := c.peek(probesKey(key))
	if !ok {
		return c.get(key)
	}
	probes := make([]probe, len(entries))
	for i, p := range entries {
		probes[i] = probe{path: p.Name, read: p.Kind == probeRead}
	}
	ff, hit := c.get(probedKey(key, repoPath, probes))
	if hit {
		c.get(probesKey(key)) // carry the probe list forward with the facts
	}
	return ff, hit
}

// putProbed stores ff for key, with the paths the extractor probed on disk and the
// files outside its own it read.
func (c *extractorCache) putProbed(key, repoPath string, paths, reads []string, ff []facts.Fact) {
	probes := probeList(paths, reads)
	if len(probes) == 0 {
		c.put(key, ff)
		return
	}
	entries := make([]facts.Fact, len(probes))
	for i, p := range probes {
		entries[i] = facts.Fact{Name: p.path}
		if p.read {
			entries[i].Kind = probeRead
		}
	}
	c.put(probesKey(key), entries)
	c.put(probedKey(key, repoPath, probes), ff)
}

// providerCache is the view of the extractor cache the provider seam receives:
// the same spool, the same version and build stamps, keys scoped under a
// provider namespace so a provider entry can never collide with an extractor's.
type providerCache struct{ c *extractorCache }

func (p providerCache) key(key string) string {
	return cacheVersion + "\x00provider\x00" + key
}

func (p providerCache) Get(key string) ([]facts.Fact, bool) { return p.c.get(p.key(key)) }
func (p providerCache) Peek(key string) ([]facts.Fact, bool) {
	return p.c.peek(p.key(key))
}
func (p providerCache) Put(key string, ff []facts.Fact) { p.c.put(p.key(key), ff) }

func (c *extractorCache) put(key string, ff []facts.Fact) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.noPersist || c.closed {
		return
	}
	if !c.beginEntry(key) {
		return
	}
	_, _ = c.w.WriteString("[")
	for i := range ff {
		if i > 0 {
			_, _ = c.w.WriteString(",")
		}
		b, err := json.Marshal(ff[i])
		if err != nil {
			c.fail(fmt.Errorf("encoding cached fact %q: %w", ff[i].Name, err))
			return
		}
		_, _ = c.w.Write(b)
	}
	_, _ = c.w.WriteString("]")
}

// openSpool creates the temp file this run streams into and writes the header.
//
// The header goes out FIRST and in this order because decode depends on it: version
// and build precede entries, which is what lets a stale cache be rejected after a few
// dozen bytes instead of after parsing 800 MB and throwing it away.
func (c *extractorCache) openSpool() error {
	if err := os.MkdirAll(filepath.Dir(c.dest), 0o755); err != nil {
		return err
	}
	// Staged in the destination directory so the rename stays on one filesystem.
	tmp, err := os.CreateTemp(filepath.Dir(c.dest), "."+filepath.Base(c.dest)+".tmp-")
	if err != nil {
		return err
	}
	c.tmp = tmp
	c.w = bufio.NewWriterSize(tmp, cacheBufSize)

	ver, err := json.Marshal(cacheVersion)
	if err != nil {
		return c.abandonSpool(err)
	}
	build, err := json.Marshal(buildIdentity())
	if err != nil {
		return c.abandonSpool(err)
	}
	_, _ = c.w.WriteString(`{"version":`)
	_, _ = c.w.Write(ver)
	_, _ = c.w.WriteString(`,"build":`)
	_, _ = c.w.Write(build)
	_, _ = c.w.WriteString(`,"entries":{`)
	return nil
}

// abandonSpool tears down a half-opened spool and returns err, so openSpool's
// failure paths cannot leak the temp file.
func (c *extractorCache) abandonSpool(err error) error {
	if c.tmp != nil {
		name := c.tmp.Name()
		_ = c.tmp.Close()
		_ = os.Remove(name)
		c.tmp, c.w = nil, nil
	}
	return err
}

// beginEntry writes the `"key":` prefix (and the separating comma after the first
// entry), reporting whether the caller should go on to write the value. It returns
// false once a write has failed, so a broken spool stops accumulating rather than
// producing a file that is half-valid.
func (c *extractorCache) beginEntry(key string) bool {
	if c.noPersist || c.closed || c.werr != nil {
		return false
	}
	kb, err := json.Marshal(key)
	if err != nil {
		c.fail(err)
		return false
	}
	if c.entries > 0 {
		_, _ = c.w.WriteString(",")
	}
	c.entries++
	_, _ = c.w.Write(kb)
	_, _ = c.w.WriteString(":")
	return true
}

// writeEntry emits a whole pre-encoded entry, used for bytes carried forward from a
// previous run's file (see get). Empty values are skipped: decode never produces one
// and put never writes one, but emitting `"key":` with no value would make the entire
// file unparseable, which is worth one branch to prevent.
func (c *extractorCache) writeEntry(key string, raw json.RawMessage) {
	if len(raw) == 0 || !c.beginEntry(key) {
		return
	}
	_, _ = c.w.Write(raw)
}

// fail records the first write or encode error. bufio latches its own errors the same
// way, so later writes are harmless no-ops and save reports the original cause.
func (c *extractorCache) fail(err error) {
	if c.werr == nil {
		c.werr = err
	}
}

// save closes the entries object and renames the spool into place, so a reader either
// sees the previous cache or this one and never a half-written file. A process that
// dies mid-run leaves only the temp file, which nothing reads.
//
// It writes to the path the cache was opened with. There is no path argument: the temp
// file has to be created next to its destination for the rename to stay on one
// filesystem, so the destination is fixed when the cache is created, and a save
// elsewhere could not honour it.
//
// Entries appear in the order they were produced — extractor order — rather than
// sorted, which is the one observable change from buffering them. That order is still
// a pure function of the repository and config, so a cache file does not churn between
// runs; it simply is not sorted. Sorting would mean holding every entry to the end,
// which is the thing this exists to stop.
func (c *extractorCache) save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.noPersist || c.closed {
		return nil
	}
	c.closed = true
	if c.werr != nil {
		return c.abandonSpool(c.werr)
	}

	tmpName := c.tmp.Name()
	_, _ = c.w.WriteString("}}")
	if err := c.w.Flush(); err != nil {
		return c.abandonSpool(err)
	}
	if err := c.tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		c.tmp, c.w = nil, nil
		return err
	}
	c.tmp, c.w = nil, nil
	// CreateTemp makes 0600; match the mode os.WriteFile used to produce.
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, c.dest); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// discard closes the spool without publishing it. It must be called on every path
// that does not reach save — a snapshot that fails during extraction, say — or the
// temp file survives the process. Safe to call after save, and safe to defer.
func (c *extractorCache) discard() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	_ = c.abandonSpool(nil)
}

// computeExtractorKeys returns a cache key for every extractor that implements
// plugin.FileOwner. A key covers exactly the inputs that can change that
// extractor's output:
//
//   - the content hashes of the files it owns, and
//   - a shared hash of every file no FileOwner owns (configs, manifests, and
//     sources of non-cacheable extractors) — these are where detection markers
//     (tsconfig.json, build.gradle, Gemfile, …) live.
//
// Because cross-language source files never affect another language's output, a
// file owned by a *different* FileOwner is correctly excluded from this
// extractor's key. The shared-config hash over-invalidates (any manifest change
// busts every cache) but never under-invalidates, so reuse is always sound.
func computeExtractorKeys(all []extractors.Extractor, files []string, hashes map[string]string) map[string]string {
	owners := map[string]plugin.FileOwner{}
	for _, ext := range all {
		if fo, ok := ext.(plugin.FileOwner); ok {
			owners[ext.Name()] = fo
		}
	}
	if len(owners) == 0 {
		return nil
	}

	// Partition files: per-owner owned lists + the shared (un-owned) remainder.
	// keyFiles is owned ∪ AffectsKey — the full set whose contents feed the key,
	// so a cross-language file that a KeyDependent extractor reads (but does not
	// own) still invalidates its cache. Ownership (and thus the shared remainder)
	// is decided purely by OwnsFile; AffectsKey only widens the key, never the
	// ownership partition.
	owned := map[string][]string{}
	keyFiles := map[string][]string{}
	var shared []string
	for _, f := range files {
		ownedByAny := false
		for name, fo := range owners {
			owns := fo.OwnsFile(f)
			if owns {
				owned[name] = append(owned[name], f)
				ownedByAny = true
			}
			if owns {
				keyFiles[name] = append(keyFiles[name], f)
			} else if kd, ok := fo.(plugin.KeyDependent); ok && kd.AffectsKey(f) {
				keyFiles[name] = append(keyFiles[name], f)
			}
		}
		if !ownedByAny {
			shared = append(shared, f)
		}
	}
	sharedHash := hashFileSet(shared, hashes)

	keys := make(map[string]string, len(owners))
	for name := range owners {
		h := sha256.New()
		h.Write([]byte(cacheVersion + "\x00" + name + "\x00" + sharedHash + "\x00"))
		h.Write([]byte(hashFileSet(keyFiles[name], hashes)))
		// Configuration the extractor reads decides its facts as surely as its files
		// do. Written only when non-empty, so an extractor with nothing configured keys
		// exactly as before and its existing cache stays valid.
		if ck, ok := owners[name].(plugin.ConfigKeyed); ok {
			if k := ck.ConfigKey(); k != "" {
				h.Write([]byte("\x00config\x00" + k))
			}
		}
		keys[name] = hex.EncodeToString(h.Sum(nil))
	}
	return keys
}

// hashFileSet returns a stable hash over (path, contentHash) pairs, sorted by
// path so the result is independent of the input order.
func hashFileSet(files []string, hashes map[string]string) string {
	sorted := append([]string(nil), files...)
	sort.Strings(sorted)
	h := sha256.New()
	for _, f := range sorted {
		h.Write([]byte(f))
		h.Write([]byte{0})
		h.Write([]byte(hashes[f])) // empty for unreadable files — still deterministic
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// extractorCachePath returns the on-disk location of the cache for a repo.
func extractorCachePath(outDir string) string {
	return strings.TrimRight(outDir, "/") + "/extractor_cache.json"
}
