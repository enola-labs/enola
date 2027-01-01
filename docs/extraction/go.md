# Go — what enola extracts

Parsed with `go/ast` (not tree-sitter), so the Go graph is built from the same syntax
tree the compiler uses. Detected by a `go.mod` at the repository root.

Fixtures: [`go_sample`](../../internal/engine/testdata/repos/go_sample/) ·
[`go_httpclient_multirepo`](../../internal/engine/testdata/repos/go_httpclient_multirepo/) ·
[`go_grpc_multirepo`](../../internal/engine/testdata/repos/go_grpc_multirepo/) ·
[`go_kafka_multirepo`](../../internal/engine/testdata/repos/go_kafka_multirepo/) ·
[`go_gin_sample`](../../internal/engine/testdata/repos/go_gin_sample/)

## At a glance

| You write | enola stores | Kind |
|---|---|---|
| a package directory | one module, keyed by its path | `module` |
| `func`, `type`, `method` | one symbol with `symbol_kind`, `exported`, `cyclomatic` | `symbol` |
| `import "..."` | a dependency tagged `internal` / `external` / `stdlib` | `dependency` |
| a call inside a function | a `calls` relation on the calling symbol | relation |
| `r.Base.Query()` through an embedded field | a `calls` relation to the field type's method, as `r.Query()` gets | relation |
| `stmt, err := tx.PrepareContext(…)` then `stmt.ExecContext(…)` | a call to `database/sql.Stmt.ExecContext`, a database call; `rows.Next` and `rows.Scan` resolve as cursor reads | relation |
| a query in a string, or in a constant the function refers to | each table it names, with `depends_on` from the function, which lists it in `reads_tables` or `writes_tables` | `storage` |
| a call inside a `for` | the callee also in `calls_in_loop` / `calls_in_scaling_loop` | props |
| `r.HandleFunc("/x", h)` | a server route, **at its composed runtime path** | `route` |
| `http.Get(base + "/x")` | a client route with `role: client` and a resolved `host` | `route` |
| a `.proto` service + generated client | both sides of a gRPC edge | `route` |
| a Kafka topic constant | a topic, attributed to the service that owns it | `storage` |
| `*_test.go` | a reference-only `test_ref`, so test-only callees are not dead | `test_ref` |
| a method named in an `interface` block | a symbol, so the contract is in the graph too | `symbol` |

## Modules, symbols and imports

```go
// pkg/a/a.go
package a

import "example.com/gosample/pkg/b"

func Alpha() {
	b.Beta()
}
```

```
module      pkg/a                          props: package=a, language=go
symbol      pkg/a.Alpha    pkg/a/a.go:7    props: symbol_kind=function, exported=true, cyclomatic=1
                                           --calls--> pkg/b.Beta
                                           --declares--> pkg/a
dependency  pkg/a -> example.com/gosample/pkg/b   pkg/a/a.go:3   props: source=internal
                                           --imports--> pkg/b
```

`source` separates `internal` (your own module path), `external` (a third-party module)
and `stdlib`. Only `internal` edges take part in cycle detection — a package that
imports `net/http` is not coupled to anything you own.

A function used as a value is a `calls` edge too, the same edge a call to it gets:
`register(repo.CreateBranch)` and `mustInit(svg.Init)` reach `<dir>.CreateBranch` and
`<dir>.Init` through the file's imports, and a call in a package-level `var`
initializer hangs on the package. Only top-level functions of a package in your own
module count; a method value, a variable, and anything from another module do not.
`find_orphans` matches a Go package-level function by its package path for that reason,
so a same-named function or method elsewhere does not keep it alive.

### Published libraries

A Go module says nothing about who requires it, so a library is recognised by its path
and by what the repository builds. The packages of a module are marked `published` when:

- the module path starts with a host name (`github.com/acme/lib`, `acme.dev`). The names
  reserved for documentation and local use (`example.com`, `.local`) do not count;
- no module of the repository has a `main` in a directory of the program. A `main` in an
  examples, tools, scripts or test directory does not count, nor does one in a directory
  the go command leaves out (`_examples/`, `testdata/`, `vendor/`) or in a file that needs
  the build tag `ignore`. A module without a `main` beside or below one that has one is
  part of that program, and its callers are in the repository;
- no other module of the repository requires it at `v0.0.0` or at the version
  `go mod tidy` writes for a module found only through `replace`.

Packages under `internal/` at any depth, and those in the directories above, are not
published. `find_orphans` and the dead-code findings do not report an exported symbol of a
published package as used only by tests. A library that keeps a command in the same
repository is not recognised, and a repository whose ignore globs hide its only `main`
reads as a library.

### Cycles

`go_sample` closes an `a` → `b` → `a` import loop on purpose. Tarjan's SCC over the
`internal` dependency edges reports it at confidence `1.0`, which is the one finding
[`enola check`](../CLI.md) fails a build on.

### Loops, for N+1 hunting

```go
func GetPath(id int) {
	for {
		getByID(id)
	}
}

func Seed() {
	for _, c := range []string{"a", "b"} {
		setup(c)
	}
}
```

```
symbol pkg/a.GetPath   props: loop_count=1, loop_depth=1, scaling_loop_depth=0,
                              calls_in_loop=[pkg/a.getByID],
                              calls_in_scaling_loop=[pkg/a.getByID],
                              calls_in_scaling_loop_depth=[0]
symbol pkg/a.Seed      props: loop_count=1, loop_depth=1, scaling_loop_depth=0,
                              calls_in_loop=[pkg/a.setup],
                              calls_in_scaling_loop=[],       ← empty, not absent
                              calls_in_scaling_loop_depth=[]
```

A bare `for {}` walking a parent chain repeats without adding a factor of *n*, so
`getByID` stays in the N+1 candidate set. `Seed`'s loop is bounded by a literal slice,
so its `calls_in_scaling_loop` is emitted **empty rather than omitted** — an omitted key
would make a consumer fall back to the unfiltered list and re-report the bounded call.

`calls_in_scaling_loop_depth` runs parallel to it: the deepest scaling loop each of those
calls sits in. `getByID` is at 0 because a bare `for {}` adds no depth.

A call in a run of the body that leaves the loop (a `return` or the loop's own `break`)
runs once, as long as it comes after the run's last statement that can `continue`: a
call before that `continue` still repeats. A `Ping` is I/O but not a database call, so a
connect-retry loop around one is no query per iteration.

A bare loop whose whole body is one `select` is an event loop, not a walk: `for {
select { case <-ticker.C: s.sync() } }` runs once per tick or message, so its calls stay
in `calls_in_loop` and leave `calls_in_scaling_loop`. A bare loop doing anything besides
the `select` still repeats.

A range's operand is evaluated once, so the call in `for _, x := range load()` is not in
`calls_in_loop`. A loop that pages or chunks and drains what each round fetched is a
batch loop: its per-round call leaves `calls_in_scaling_loop` and its drain loop adds no
scaling depth.

```go
for left > 0 {
	rows := query(ids[:size]) // one query per chunk: not an N+1 candidate
	for rows.Next() {         // drains the chunk: no extra depth
		save(1)               // once per row: still a candidate
	}
	left -= size
}
```

The rules every language shares are in [the index](README.md#loops-what-counts-as-nesting).

### Test references

`*_test.go` is ignored for indexing, so a function called only from a test would look
dead. Both Go test idioms are recovered as `test_ref` facts that carry the call edge
without being architecture:

```
test_ref  pkg/a/a_test.go       --calls--> pkg/a.helper     (in-package test)
test_ref  pkg/a/a_ext_test.go   --calls--> pkg/a.Gamma      (package a_test, via import alias)
```

## Routes — prefix composition across function boundaries

This is the part that decides whether a client call resolves at all.

```go
// api/server.go
func main() {
	r := mux.NewRouter()
	v1 := r.PathPrefix("/v1").Subrouter()   // line 16
	registerThings(v1)                      // line 17 — the subrouter crosses a call boundary
	http.ListenAndServe(":8080", r)
}

func registerThings(r *mux.Router) {
	r.HandleFunc("/things/{id}", getThing).Methods("GET")   // line 24 — bare leaf path
}
```

Neither function contains the served path. The fact does:

```
route  /v1/things/{id}   api/server.go:24
       props: framework=gorilla/mux, method=GET, handler=getThing
       --handled_by--> ..getThing
```

The route is **stored at `/v1/things/{id}`**, not at the `/things/{id}` that appears on
line 24. Composition runs as a module-wide fixpoint, so a mount can be declared in one
function, one file, or one package and consumed in another. The same machinery covers
chi's `r.Mount` / `r.Route`.

Why it matters: a client calling `/v1/things/{id}` matches the composed path and nothing
else. Store the bare path and the edge silently does not exist — and a missing cross-repo
edge looks exactly like a service with no dependents.

### gin

Fixture: [`go_gin_sample`](../../internal/engine/testdata/repos/go_gin_sample/).

gin binds its mounts to **variables** rather than passing routers into functions:

```go
server := gin.Default()

publicAPI := server.Group("/")          // gin's idiomatic no-prefix group
publicAPI.GET("/ping", ping)

adminAPI := server.Group("/admin")
adminAPI.POST("/user/disable", rateLimit, disableUser)
```
```
route  /ping                 props: framework=gin, method=GET,  handler=ping
route  /admin/user/disable   props: framework=gin, method=POST, handler=disableUser
```

Three decisions are worth stating.

**Prefixes are joined, not concatenated.** `Group("/")` is how gin spells a group that
adds no path but attaches its own middleware, and real code leans on it — ente's server
opens seven. Concatenating produces `//ping`: a path the server does not serve, that no
client route can match, and that therefore destroys the cross-repo edge the route exists
to create. Everywhere else the two forms agree, including every mux `PathPrefix` chain.

**`Group` is recognised by its argument, not by the framework.** chi declares a `Group`
too, and it means the opposite: `r.Group(func(r chi.Router){…})` takes a function and
mounts nothing. A string-literal argument discriminates the two structurally, so neither
router has to be named at the point the mount is read.

**The handler is the last argument.** gin's registration is variadic — middleware first,
handler last — so `adminAPI.POST("/user/disable", rateLimit, disableUser)` is served by
`disableUser`. Taking the second argument would name the middleware and bind
`handled_by` to it.

Handlers are `func(*gin.Context)`, which is tagged `http_handler` by **signature** at
parse time exactly as the `net/http` shape is. The binder keys only on that prop and
never on a framework name, so a router gains handler binding by having its signature
described where signatures are already parsed.

## Outbound HTTP calls

```go
const extBase = "https://api.example.com"       // third-party, no loaded server
const internalBase = "http://api:8080"          // an internal host that IS a loaded repo

func (c *Client) run(ctx context.Context) {
	http.Get(extBase + "/v1/widgets")
	http.NewRequestWithContext(ctx, "GET", internalBase+"/v1/things/{id}", nil)
	http.NewRequest("POST", c.zepto.baseURL+"/v3/messages", nil)   // region switch: several hosts
	http.Get(c.options.BaseURL + "/v1/internal")                   // host injected from config
}
```

Four call sites, four different outcomes — and enola distinguishes them:

| Call | Stored as | Why |
|---|---|---|
| `/v1/widgets` | `role=client, external=true, host=api.example.com` | literal host, no loaded server |
| `/v1/things/{id}` | `role=client, external=true, host=api:8080` **and resolved to `api`** | internal host that matches a loaded repo — the server match is attempted before the external bucket |
| `/v3/messages` | `role=client, external=true`, **no `host`** | the base URL is bound to several literals that disagree on host (a region switch) |
| `/v1/internal` | `unmatched_by_server=true, unmatched_reason=path_unknown` | the base URL comes from injected config with no string-literal binding |

The service fact carries the tally, which is what `enola coverage` reports:

```
service consumer  props: edge_coverage=[{edge_type: http_client,
                                         detected: 4, resolved: 1, external: 2, unresolved: 1}]
                  --depends_on--> api
```

One unresolved out of four, stated rather than hidden. A report that only showed the
resolved count would be advertising.

## gRPC

A `.proto` service and a generated Go client become the two ends of one edge:

```
route  /users.v1.UserService/GetUser   server/proto/users/v1/users.proto:11
       props: role=server, source=grpc-proto, rpc_service=users.v1.UserService,
              rpc_method=GetUser, streaming=none
route  /users.v1.UserService/GetUser   client/repo.go:16
       props: role=client, source=go-grpc-client

dependency client -> server
       props: type=cross_repo, via=[grpc], confidence=verified, endpoint_count=2
```

`confidence=verified` — not `probable`. A gRPC edge is matched against a declared
contract, so it is not a heuristic the way a URL-string match is.

## Kafka

```
storage  svc-orders.order_placed        svc-billing/consumer.go:10
         props: storage_kind=topic, messaging=kafka, source=config_default
storage  analytics-sink.rows_exported   svc-billing/consumer.go:22
         props: storage_kind=topic, messaging=kafka, source=env_default
storage  svc-orders.order_placed        svc-billing/consumer.go:30
         props: messaging_operation=subscribe, messaging_role=consumer,
                source=go-kafka-call, code_symbol=consumer.subscribe
```

Topics are namespaced by the service that **owns** them, not the one that mentions
them, so a consumer reading `svc-orders.order_placed` produces a `depends_on` edge to
`svc-orders` even though the two share no import. `source` records where the topic name
came from (a config default, an env default), because a topic assembled at runtime is a
weaker claim than a constant.

In files that import a Kafka client, literal or locally resolved publish/subscribe
calls become directional topic-operation facts, and the function around each one
`publishes` or `subscribes` to the topic. The shared messaging contract lets
an exact topic+operation pair bind to a unique AsyncAPI operation in the same repo;
the AsyncAPI fact then carries an `implemented_by` relation to the enclosing Go
symbol. Ambiguous contracts are left unbound. The import gate prevents an in-process
event bus with methods named `Publish` or `Subscribe` from being mistaken for Kafka.

The topic may be a constant or a once-assigned variable of the same package or of another
package of the repository. One that any package writes or takes the address of names nothing,
and a local of the same name hides it. Clients that are given
their topic when they are made are read too: `Reader`, `ConsumerGroup` and `Writer` of
segmentio/kafka-go, and the topic of a `sarama.ProducerMessage`. A reader subscribes in the
function that reads from it and a writer publishes in the one that writes, also through a
struct field that always holds the same topic. Where no use is seen, the function that
makes the client counts.

## What is deliberately not extracted

- **Dynamically built paths.** `r.HandleFunc(pathVar, h)` where `pathVar` is not a
  literal is skipped rather than guessed. Same for a client URL with no literal binding.
- **Mounts resolved across files by variable aliasing** beyond the fixpoint's reach —
  the leaf keeps its bare path rather than being dropped, so it is still visible and
  still shows up as an unresolved client edge.
- **Absolute URLs to hosts you have not loaded.** These are tagged `external` with the
  host recorded, never invented as an internal edge.
- **Reflection and `interface{}` dispatch.** A call through an interface resolves to the
  interface method, not to every implementation. The implementers are recorded on the
  interface itself (`implementers` where a constructor or an assertion states them,
  `implementers_inferred` where the method set matches by name and type), and I/O is
  carried through them, so a service calling a repository interface does the
  repository's I/O.

Every one of these shows up as an unresolved count in
[`enola coverage`](../CLI.md), never as a confident wrong edge.

---

Measured on real Go repositories: [BENCHMARKS.md](../BENCHMARKS.md).
The full detection rules: [ARCHITECTURE.md → Supported languages](../../ARCHITECTURE.md#supported-languages).
