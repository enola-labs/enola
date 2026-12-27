# Changelog

Every released version, newest first: the headline it shipped under and, where one was
written, its summary. Dates are the GitHub release dates.

The full per-release change lists — every Added, Changed and Fixed line — are on
[enola.tech/changelog](https://enola.tech/changelog). This file is the same history at
the resolution a reader of the repository needs.

## v0.5.11 — 2026-12-27

**Which functions read and write a table, calls to a parent's method bound to the method that runs, and impact answered at an older revision**

- Storage: functions carry `reads_tables` and `writes_tables`, so "what writes to this
  table?" has an answer. SQL written as a whole statement in a Python string is read,
  including through concatenation, f-strings and constants of the same module or class.
  In Go a table is recorded under its own name with its `schema` beside it, and CTEs,
  table functions, system catalogs and prose are no longer tables.
- Node contracts: the topics and tables a Python `contract.yaml` declares are in the graph,
  linked to the contract, and to its handler where the contract says which one. `find_path`
  and a forward `traverse` continue from a publisher through any topic or queue to its
  subscribers.
- Parent calls: PHP `parent::m()`, Ruby `super`, Swift `super.m()` and TypeScript
  `super.m()` go to the nearest ancestor that declares the method, no longer to the
  caller's own. When that ancestor is outside the repository there is no edge, and the
  name is kept in `unresolved_super`, so the override is not reported as dead. Python
  `super(type(self), self)` binds too.
- Calls on a value whose type the source states: `new Svc().run()`, a cast or a member of
  another type binds in Java, Kotlin and C#. Ruby finds methods through extended, included
  and prepended modules and concerns. TypeScript binds `C.m()` and `new C().m()` in the
  same file, and a class links to the class it extends. A Python call on a module-level
  instance binds through a relative import and through inheritance.
- Routes and clients: SvelteKit `+server` endpoints are routes, one per verb, and an
  Express `.all('/path')` matches any method. Java Retrofit interfaces give client routes
  as Kotlin ones do. An axios or Retrofit base URL on another host marks the call
  external, an axios instance keeps its base through re-exports and request helpers, and
  `axios.get("https://...")` is an external route. Swift verbs written as strings are
  read, and Mock Service Worker handlers are tagged as test doubles.
- Check: a new Python import cycle fails `--fail-on cycles`, where it used to be filed as
  incidental, and a cycle that only lost a member is altered, not a new regression.
- CLI and MCP: `enola impact --at` and `impact_analysis` with `at` answer for a recorded
  revision, `enola flows --offset` pages past the first 500 matches, and `touched` with
  `commits=true` gives each symbol its id and file. A `cluster.yaml` with no repositories
  is refused instead of indexing the working directory.
- Serve and history: `enola serve` clears the stale notice when it reuses a current graph
  and keeps notices out of JSON answers. Concurrent `history push`es to one shared store
  on Windows wait for each other.
- Engine: cache version is v996, so existing caches re-extract.

Thanks to four first-time contributors to enola:
[lidabin52-lgtm](https://github.com/lidabin52-lgtm) for the cluster, cycle, `touched` and
Windows history fixes, [Austin Owens](https://github.com/AustinOwens) for
`flows --offset`, [Y-Harsha-Vardhan](https://github.com/Y-Harsha-Vardhan) for the axios
fixes, and [tibikkk](https://github.com/tibikkk) for `impact --at` and the Python `super`
fix. Thanks also to [Vasilije](https://github.com/Vasilije1990) for the `enola serve`
notice fix.

## v0.5.10 — 2026-12-22

**Python calls bound through the shapes real code uses, API prefixes read from code, and a route that loses its last caller graded as a regression**

- Python: `super().m()` follows the class's method resolution order, a `-> Self` method
  returns the class it was called on, and a `with ... as` target takes its type from
  `__enter__`. Calls bind through module globals and attribute chains, a construction used
  as a receiver, a dict of functions or classes used as a dispatch table, a `self`
  attribute set from a conditional fallback, and a loop or comprehension over a literal of
  instances. A bare call in a method no longer binds to a member of the enclosing class, a
  call through `mod.NAME` on a module constant is dropped, and an alias something may
  rebind links no class.
- Routes and clients: the API prefix stated in code is applied: an axios instance's
  `baseURL`, a Retrofit base URL, a Go router's `Mount` path handed to other functions and
  Swift endpoint properties and switches. A Next.js verb exported as a variable is a route
  and a Pages API file is an any-method endpoint. A call to a hardcoded external host only
  matches server paths no longer than its own.
- Diff and check: a server route that lost its last client caller is a new unused-routes
  finding, and each matched client call writes a `requests` relation to its route, so a
  rule can forbid one client from part of another service's API. `check` and the Stop hook
  grade the snapshot on disk when the tree is clean and unchanged instead of taking it
  again, `check --base` labels a monorepo project's merge base by its directory, and
  `--repo` annotates every evidence row of one cluster member.
- Findings: the coverage finding names each unresolved call site, `coverage --unresolved`
  says when every call resolved, and `baseline show` and the check summary name a
  cluster's members. `impact` lists the client callers of the endpoints it reaches.
- Workflows: a step another repository declares resolves there, a contract handler named
  as module plus class or through a class alias links the class, and a link records the
  repository its contract is in.
- Perf: a C/C++ loop capped by a fixed counter or indexing a fixed local array is
  constant, an in-loop call reaches its overload by argument count, a Python loop over a
  helper's literal return is fixed, and a Go look-back over a guarded run counts as part of
  the scan. Building an HTTP client is not I/O, and a self-call is not I/O because of a
  token in its own path.
- Engine: every extractor is fuzzed, a plugin panic is a parse error instead of the end of
  the run, and on Windows a publish waits for a reader of the file it replaces. Cache
  version is v966, so existing caches re-extract.

Thanks to [michal-e2e](https://github.com/michal-e2e) for having `check` and the Stop hook
reuse the snapshot on disk, a first contribution to enola.

## v0.5.9 — 2026-12-16

**Swift calls bound through implicit members and witnesses, Kotlin read past its soft keywords, and a project open to contributors**

- Swift: an implicit member binds through the parameter it is passed to, labeled or
  not, through an enum case payload and through an array element type. Static calls on
  a generic parameter or a specialized generic type, `deinit` and subscript member calls,
  and a call on a `let` read from a type's chain bind too. A bare call of a closure
  parameter or local records no call, a `#selector` operand is not shadowed by a local,
  and a function referenced as a tuple element is used. Witnesses cover AppKit drag and
  validation, literal protocols and associated types inherited through refined protocols.
- Findings: a Swift struct of stored state and no behaviour is a data holder, and a
  SwiftUI view is not. A target only tests depend on is test code, the `roles:` config
  marks test and tooling code that never ships, and perf leaves out modules the build
  file tags as test. Orphans and the most depended-upon symbols ask about public API, and
  `explain` reports declared components and rules even with no layer order.
- Kotlin and JVM: a soft keyword the grammar left as a stray modifier is reparsed as a
  name, a `get` or `set` line after a property is a statement, and files the parser read
  only in part are named. Axon handlers and stereotypes, injection methods and Spring
  config values are entry points.
- Python and PHP: a method called through a module attribute (`mod.Cls.method()`) is
  recorded, and each workflow step records how it resolved. Laravel route names carry the
  name prefixes of every enclosing group.
- CLI and MCP: `check` no longer quotes the current file for findings that sit on the
  baseline side, `constraints_for` names the repository that declares a rule and is
  scoped by repository, and `enola install` keeps a bare `enola` hook command when PATH
  resolves it to the same binary.
- Contributing: an AI policy, AGENTS.md, a security policy, issue forms, a PR template and
  a `/take` claim workflow.
- Engine: cache version is v944, so existing caches re-extract.

Thanks to [kanalia7355](https://github.com/kanalia7355) for the `check`, `constraints_for`,
Laravel route name and Python module attribute fixes, a first contribution to enola.

## v0.5.8 — 2026-12-13

**The tests a change has to run, flows that start where Spring and Python start them, and a welcome screen at the terminal**

- Test selection: `enola tests` and the `select_tests` tool name the Go test functions a
  change has to run, keeping a package only if its test binary can link what changed.
  The default before is the merge base at a terminal or in CI and the pinned baseline in
  an agent session. Each changed function is graded by how many call steps its nearest
  test is away. `test_selection.reads` in the repository's own config declares which
  packages read a file that is not code, nested Go modules run from inside them, and a
  change no Go module holds gets no `go test` command.
- CLI and MCP: a bare `enola` at a terminal shows a welcome screen, MCP clients start it
  with pipes and still get the server, and `enola mcp` asks for the server by name. A
  tool that panics fails its call instead of ending the server, and `impact` of a file
  reference no longer panics. An exact case match wins target resolution, `impact --json`
  always prints JSON, and the dashboard is redesigned.
- Indexing: what the repository's own `.gitignore` files ignore is left out, and a
  config's `ignore:` adds to the built-in globs instead of replacing them. `vendored:`
  keeps copied-in code in the graph and out of the findings.
- Flows: Spring event, scheduled and message listeners are entry points, also through
  meta-annotations and inherited methods, and exception handlers and advice are flow
  steps (`framework_callback`). An entry point on an abstract type is walked from each
  concrete inheritor, and Java method references and Java and Kotlin `super` calls are
  calls. A Python main guard is the entry point `<module>.__main__`, and a package's
  `__main__.py` is `<pkg>/__main__.__main__`. Inline event handlers in HTML pages call
  the globals of the scripts the page loads.
- Python: a loop over a declared list types its variable, a module-level alias names its
  class, a `functools.partial` used where it is built calls the function it wraps, and a
  call through a class to an inherited member binds. Calls on an SDK client and SQLAlchemy
  query runs are I/O, and YAML workflow contracts depend on the contracts their steps run.
- Go: a function names the package-level variables it reads or writes, and a registry
  names the functions registered into it.
- Performance: a call in a loop that reaches only the network is medium and names a batch
  version declared beside it, and evidence names the call nest behind a depth. A loop that
  only moves an enclosing loop's cursor or reader, Swift `allCases` and a `flatMap`
  declared to return a functor add no scaling depth, and C# LINQ queries follow the
  hierarchical loop rule. `check` reads a finding that only moved into the window as
  incidental.
- Dead code: test support in the source tree is test code, and so is a file only tests
  use that says it serves them and a Swift test-support target wherever the manifest puts
  it. A Composer package others install and a JVM module that ships as an artifact
  publish their API. Swift `callAsFunction`, `appendInterpolation` and plugin entries are
  entered, AppKit delegates inherit their requirements, and `find_orphans` states the
  total when the limit cuts the list.
- Languages: Kotlin calls bind to the Rust exports UniFFI generates them from, Java calls
  on Scala and Kotlin types bind, inherited Java member types resolve by simple name,
  Angular lazy loaders keep their routes, and a stylesheet that imports `tailwindcss`
  makes a Tailwind project.
- Other: the explain summary says how large cycles are and whether files loop, `touched`
  reads the newest 500 commits by default and runs faster, `constraints mine` leaves out
  rules that restate the extractor's own classification, and an `endpoint` query may lead
  with any method a route carries.
- Agents: when enola's MCP server is off, the hooks, skills and rule name the CLI form of
  every step.
- Engine: cache version is v919, so existing caches re-extract.

## v0.5.7 — 2026-12-10

**A quiet CLI, C and C++ read through the includes a build declares, Swift calls bound as the compiler binds them, and cycles that name the imports behind them**

- CLI: one-shot commands are quiet by default and `--verbose` prints the full log. The
  log tail shows only when a step fails, snapshot progress is one redrawn status line,
  every command ends with the update notice, and a dev build always says it is a local
  build.
- C/C++: includes resolve through the directories the build declares and visibility
  follows them file by file. A header declaration joins its definition in another
  directory, a bare header is read as C++ when its content is, and preprocessor groups,
  namespace macros and files included inside a namespace are read as a configuration
  compiles them. An ambiguous bare call binds to the one namesake in sight.
  `foo_unittest` and `foo_test` files are tests, and operator overloads are low
  confidence dead code.
- Swift: a protocol-typed call binds to the requirement, also with one conformer. Swift
  targets get no inferred module edges, and a constraint breach on an inferred edge
  reports at 0.8. Imports and calls inside `#if` carry their condition. `@_cdecl` and
  `@_silgen_name` exports, operators and result builder methods are entry points. A type
  at the root of a call chain is named, not called, a static factory instantiates its
  type, and an iterator method given a function is a loop.
- Kotlin and Java: Kotlin files with multi-dollar strings, empty collection literals,
  trailing commas in type arguments and guarded `when` entries parse. Container
  stereotypes, request-mapping routes, wildcard imports and object members resolve; Java
  event listeners and scheduled methods of scanned beans, JMH benchmarks and Scala classes
  in `META-INF/services` are entry points. Java, Scala and Dart supertype type arguments
  are uses.
- Python: tests and notebooks resolve against production symbols, declarations under a
  module-level conditional are symbols, members of a re-exported class resolve, and a
  class attribute read is a name, not a call.
- TypeScript and Dart: tsconfig path aliases at any depth and webpack `resolve.alias`
  resolve, language and test-runner globals are not the directory's, and file-scope
  inline functions name what they hand on. A Dart closure's untyped parameters take their
  types from the callee.
- Cycles: a cycle names its level, whether its files loop, and the imports behind each
  direction. In `facts.jsonl` an external import carries its package's `target_id` and a
  relation to an imported name carries `target_origin`; pyproject dependency arrays are
  read to their end.
- Dead code: a member's full-name use counts for its type, providers accept `names`
  relations and mark entry points, Kubernetes and Helm manifests are left out of orphans
  and god-class, and the delta judges a dead-code entrant by its own orphan mark.
- Multi-repo: `explore`, `query_facts`, `show_symbol` and `locate` read the scoped
  `repo:<label> <name>` form, `explore` lists each repository's module for a shared name,
  and the endpoint walk stays in the repository it starts in.
- MCP: `architecture_history` takes `limit=0` as all, `endpoint` clamps max routes to
  200 and counts what it left out, `governing_intent` says how many files it left out,
  and `constraints_for` names where constraints live and when the tree has drifted.
- Install: the opencode plugin loads under opencode 2 and takes enola out of Code Mode,
  and a target whose enola block sits in a user file counts as installed.
- Security: a `plan` patch path a symlink resolves outside the scratch copy is refused,
  and a served cluster's `history.dir` is confined to the roots.
- Engine: cache version is v878, so existing caches re-extract.

## v0.5.6 — 2026-12-03

**Answers from a stored snapshot, fact ids and rewrites in the delta, the files a snapshot did not parse whole, and Python links through constructions and re-exports**

- Stored snapshots: `impact`, `flows`, `endpoint` and `plan` take `--facts <dir or
  facts.jsonl>`, as `locate` does, and answer with no working tree. `plan --facts` uses
  the declarations compiled into the snapshot and refuses `--patch`. `endpoint` reads a
  snapshot on disk that matches the tree instead of always taking a new one.
- Delta JSON: facts in the delta carry their id, and `facts_rewritten` lists code or
  comment changes that `facts_changed` leaves out. The history count splits the two the
  same way and ignores a `span_start` that only moved.
- `unparsed.jsonl` names the files behind the census counts of files not parsed whole,
  beside `facts.jsonl` and vouched in the receipt's `output_hashes`
  ([schema](docs/schema/unparsed.md)).
- Docs and signatures: `docs.jsonl` lists a file's own doc (Python module docstrings,
  Rust inner docs, TypeScript file-level blocks) as a `file_doc: true` line on its
  directory's module; `facts.jsonl` is unchanged. An opt-in `signatures` renderer writes
  `signatures.jsonl`, the declaration of each function and type as written, keyed by
  fact id; list it in `renderers:` to have it written.
- Python: a constructed class links to its definition, function-level imports stay in
  their function, and an annotation writes an imported module in full. A re-exported
  name wins over a submodule of that name, a name an ordinary module imports can be
  imported from it, and a base class imported through a re-export is the class. A path
  in a string is not followed through re-exports.
- `show` and `diff`: the last of two arguments is the repository; `show . <rev>` still
  works when `<rev>` names no path. `impact` says when several declarations share the
  target's name.
- MCP: go-sdk 1.9.0.
- Engine: cache version is v810, so existing caches re-extract.

## v0.5.5 — 2026-12-01

**Metal shaders linked to the Swift code that loads them, Swift targets read from Xcode projects, names bound as the language binds them in ten languages, and an install that says when it is behind**

- Install: a plain `enola install` keeps the hooks an earlier install wrote, and
  `--no-hooks` removes them. `enola install --check` exits 1 when what install wrote
  differs from what this binary writes; `enola upgrade` and `install.sh` run it at the
  end, `enola doctor` reports it per scope, and Claude Code's session-start note asks the
  agent to tell you.
- Hooks: a Claude Code session started in a folder of repositories is graded. A hook
  before the session's first edit in a repository pins that repository's baseline, and
  the stop hook grades each repository so pinned. `doctor` explains hooks that run in an
  enclosing folder. `enola check --base` works from a worktree under another name.
- Metal: `.metal` functions, types, stages, includes and calls, in a pass of their own.
  Stage functions are entry points, and a Swift symbol that loads a function by name is
  linked to it, also through the parameters that pass the name on.
- Swift: targets are read from `.xcodeproj` and `.xcworkspace` when there is no
  `project.yml`. A SwiftPM C target is one module and Swift calls into it bind. Protocol
  requirements and initializers are symbols, `implements` edges name the declaration, and
  calls bind through generic constraints, init delegation and the imports a file sees. A
  call on a framework value no longer lands on an unrelated project member.
- Files as import targets: TypeScript, Python and C/C++ imports record the source file
  they land on (`target_file`, `target_id`), so impact on a Python file or a C/C++
  header lists what imports or includes it, across chains. A TypeScript `.js` specifier
  resolves to its `.ts` source.
- Impact crosses interfaces as `traverse` does: callers of an interface method are
  dependents of each implementation it may run. A question gets the same answer every
  time, where a node cap used to admit different nodes.
- C and C++: overloads share one name, internal-linkage declarations are named for their
  file, and a qualified base class binds through its scope. Functions lost to a broken
  parse are recovered, member factory templates and `emplace` construct their types, and
  loggers and lazy accessors no longer pass their I/O to callers.
- Rust: calls follow modules, `#[path]` files, re-exports and glob imports to the function
  they name, inside macros and test files too.
- C#: types written in declarations, bodies and attributes are `names` edges, bound as C#
  looks them up through usings, aliases, project references, linked sources and MSBuild
  files. A name the site does not see is left as written.
- Dart: import prefixes, parts, conditional imports, mixins, unnamed extensions, named
  constructors, defaults and initializers are read. A published package's `lib/` modules
  carry `published`.
- TypeScript and JavaScript: default imports, re-export chains and repository packages are
  followed to the declaration, local names hide the directory's, and a lookup by a dynamic
  key marks the exports `reached_dynamically`. Svelte scripts credit their component, and a
  tool's config file is an entry point for dead code. Files under `test/` and `tests/`,
  Vue and Svelte included, are ignored by default and recovered as test references.
- PHP: Eloquent queries, relations and collections, docblocks, untyped parameters and
  callables written as values type the calls made on them, and a closure is a scope.
- Ruby constants resolve through lexical nesting and ancestors. Python imports bind to the
  importer's own copy, and another project's deep modules are not importable. Kotlin reads
  a generic supertype as the type, and Java and Kotlin classes named in Spring files count
  as used. Go marks the packages of a published library.
- GraphQL: the edge from code to the operation it sends, lost in 0.5.4, is back.
- Constraints: Go exemption witnesses written in directory form match in every rule form.
- Defaults: SwiftPM `.build/` beside a `Package.swift` is ignored, as are more Dart
  generated suffixes.
- Engine: cache version is v804, so existing caches re-extract.

## v0.5.4 — 2026-11-24

**Agent skills for review, test plans, architecture rules and code memory, warehouse lineage across repositories, and test references recovered in eight languages**

- Skills: `enola install` writes four task skills for every agent (`.claude/skills` and
  the shared `.agents/skills`): review a branch or pull request, plan what to test, draft
  and lint architecture rules, and anchor memories to the symbols they describe. The
  enola skill is slimmed to routing questions to tools. `enola doctor` reports whether
  each installed skill is current, and the Claude Code plugin version now follows the
  release, so an installed plugin updates. [docs/SKILLS.md](docs/SKILLS.md) covers each.
- `enola check --base <ref>` grades a branch against where it left a ref: the merge-base
  is exported, snapshotted and removed, writing nothing. `baseline show` gives the
  verdict check would reach and exits 3 when check would decline; doctor reports a
  missing baseline instead of calling it comparable.
- Constraints: `lint --declaration` lays a draft over the repository's declaration,
  reports what each rule and the layer order raise today, and `--fail-empty` fails on a
  component or layer that selects nothing. A declaration passed as a config is refused.
  Go stdlib and go.mod imports are outside a rule's reach.
- `locate` resolves names to stamps in one call, and a single cited line stays inside
  its symbol, so a rewrite no longer reads as `cited: changed`.
- Warehouse lineage: a binder links each dbt source to the dbt model, Avro record, Kafka
  topic or CDC'd service table it names, across repositories. dbt exposures are read,
  notebooks name the tables their SQL reads, MySQL `structure.sql` dumps are parsed, and
  Kubernetes Applications list the chart parts their values enable. A walk from a data
  definition passes through tables along `depends_on`; walks from code are unchanged.
- Impact summary counts the whole walk by depth, kind, type, repository and area (up to
  sixty areas), not the first `max_nodes` dependents, and names the first few of each
  type: dbt model, exposure, Looker view, table, notebook.
- Test references: Kotlin, Swift, PHP, Java, Rust, C and C++ test trees are ignored for
  the graph and their references recovered as `test_ref` facts, so test code no longer
  shapes the architecture but still credits what it reaches. Android per-variant source
  sets, JavaScript under `test/` and SPM test targets are test code.
- Dead code, by language: Swift binds types through scope and module visibility, reads
  protocol witnesses, selectors, Interface Builder attributes and `@main`, and exports
  only public or open declarations. C++ binds calls and constructions through
  namespaces, includes and typedefs, credits constructors when their class is
  instantiated, and reads function values. Java reads annotations, class literals,
  static imports, return and local types, Spring entry points and MyBatis mappers.
  Kotlin reads annotations, operator uses, Ktor modules, Metro and Anvil bindings, and
  recovers accessor misreads. PHP reads Blade views, parameter types, file-scope code,
  Eloquent relations and Laravel, Flarum and Nextcloud conventions. Scala, Svelte and
  Vue components resolve through their imports.
- Routes: duplicate routes are compared only within one application and one mux, across
  disjoint API versions as separate endpoints, and skip hooks, tests and screens. NestJS
  path arrays, Flask-AppBuilder `@expose`, Rails engines mounted from plugins, .NET route
  groups and Go muxes handed in as parameters are read. A route no caller is known to run
  is marked unjudged rather than unreached.
- Graph precision: a call no longer lands on a bare client path or on another
  repository's route or table of the same name; stored-function calls stay out of the
  module rollup. Coverage reasons appear in `coverage_report`, the receipt and
  `llm_context`; the receipt lists the binders that ran. `touched` works in a served
  instance, takes a repository label and lists commits.
- Reporting: the check summary reads a cycle's size from its members, counts each edge
  kind, and points at imports; `query_insights` says which input an explainer lacked; an
  emptied history is told apart from one never recorded. The dashboard shows worktrees
  by checkout directory and admits every shipped explainer.
- Generate: a graph written by another enola release is regenerated, and cached facts
  are keyed on the content of files read off the walk (Tailwind themes included).
- Engine: cache version is v724, so existing caches re-extract.

## v0.5.3 — 2026-11-18

**Hundred-repository clusters build three to four times faster, an unchanged tree skips its generate, and dbt, LookML, Avro, Rego and Terragrunt join the graph**

- Clusters: a cluster is extracted into one store and linked and published once, instead
  of re-copying the union per member. Its output has a directory of its own
  (`output.cluster_dir`, `--out`, else `~/.enola/graphs/<key>`), found from any config
  through a pointer `--out` leaves behind; members keep only their extractor cache, and
  `gc --prune-cluster-copies` removes the copies older builds wrote. Explainers run
  `analysis_jobs` at a time over the frozen store, and per-repository passes (package
  metrics, domain findings, framework roots) run once per repository. At 100
  repositories and 8.6M facts, against 0.5.2: cold 1,454 s to 467 s, warm 1,165 s to
  288 s, peak RSS 47 GiB to 37 to 40 GiB. `--no-parallel` runs one job of each.
- `--generate` first compares every repository with the graph on disk (commit, walked
  files, extractor version, config, ignore globs) and, when all match, prints
  `Snapshot unchanged` and exits 0 without writing: 6 s at 100 repositories. `--force`
  generates anyway. `--refresh` writes what a full generate writes, and a cluster's
  output no longer depends on member order.
- Publishing: a write builds the next graph beside the current one and renames it in,
  receipt last. A restore checks the files against the hashes in their meta and falls
  back to `previous/`; a dashboard or served instance keeps its graph and retries.
- Names across repositories: a module or symbol declared in several repositories gets a
  node per repository (`repo:<label> <name>`), so one app's impact no longer lists
  another's dependents. A scoped target stays in its repository, and an exact name
  declared in several returns the candidates. An edge to a name declared only in another
  language family is dropped. A finding names the pairs of repositories that depend on
  each other.
- `enola serve <dir>` serves a graph's output directory, with its repositories from
  `members.json`; they need not be checked out.
- New formats: dbt projects (models, seeds, sources, ref lineage and the tables models
  build), LookML views and explores, Avro schemas, Rego rules, Terragrunt units with
  their includes, module sources and dependencies, Jupyter notebooks' calls into the
  repository, and Istio VirtualService and DestinationRule edges to Services and
  Gateways.
- Kafka: a struct field named Topic or TopicName marks a topic, also through a helper
  that fills one; a CDC topic links to the service owning its database; a registry
  prefix before the service segment is skipped. Mains under `tools/`, `scripts/`,
  `hack/` and `dev/` are not producers.
- Client matching: copies of another service's OpenAPI spec are demoted to client calls
  (`spec_title`, `spec_server_host`), a gateway facade spec exposes the service's
  operations under its prefix, and a call's own hint is tried first among providers.
  Fastify plugins, `axios.create()` instances and awaited generic calls read as routes
  and requests. Retrofit paths substitute the file's constants, and an `// @endpoint`
  comment names a Swift builder's path. Routes in tests, mocks and catch-alls are not
  providers, and test sources declare no client routes.
- Dead code: a type named only in a signature, a field or a type argument is used, in
  Python, Scala, Kotlin, Go and protobuf. Python resolves imports of sibling
  directories. Roots for gem hooks (CanCanCan, PaperTrail, Temporal, Faraday,
  chained_job), sidekiq-cron and Temporal schedules, fastlane actions, behave and
  pytest-bdd steps, k6 scripts, and Next.js aliased route handlers and `generate*`
  exports. Android multi-module builds are detected up to three levels deep (samples
  excepted). Kotlin declarations the grammar misread after an expression-bodied function
  are parsed again. Hand-written code called only from generated code counts as called.
- Generated and vendored code: a library bundle with its own license under `public/` or
  `static/` is treated as vendored, the performance explainer skips functions in
  generated files, and a banner is looked for only above a C or C++ file's includes.
- Performance findings: batched loops are recognised (chained `each_slice`, keyset
  pagers, `slices.Chunk`, limited `UPDATE` rounds). Database rules match a package's own
  name, storage names match only callable storage, and a function handed over as a value
  is not followed as a call.
- Architecture findings: type-only TypeScript imports, deferred Python imports and
  in-module Kotlin and Java cycles leave the cycles explainer. A layer order guessed from
  directory names is dropped when the measured imports mostly run against it, and `api`
  is no longer a hexagonal handler. God-class leaves out generated-dominated codecs, test
  fixtures, Swift mocks, Kubernetes manifests and data definitions. A root `Package.swift`
  target owns its subdirectories, Go imports match a package exactly, Rails `draw`
  placeholders go once the drawn file is read, and package-metrics ties rank by afferent
  coupling.
- Dart: calls on SDK and Flutter types resolve from a bundled signature index, and calls
  resolve on declared evidence: scope, types, type arguments, `State<X>.widget` and
  Riverpod providers.
- Rust: crates are found by their lib name and by a dependency rename, and a local
  declaration also imported under a feature gate stays referenced.
- C++ and Java: `virtual`, `static`, `override` and `final` are read from the syntax tree,
  not the source text. Declarations returning a reference and function-pointer typedefs
  are no longer lost (1,397 symbols on a 3,274-file C++ tree). Java `@Override` marks an
  override, and `@SuppressWarnings("static")` no longer reads as `static`.
- Engine: cache version is v650, so existing caches re-extract.

Thanks to [Gert Lõhmus](https://github.com/GertL) for the Dart resolution work and the
Rust fixes, and to [445350](https://github.com/445350) for the C++ and Java specifier and
declarator fixes, a first contribution to enola.

## v0.5.2 — 2026-11-13

**Kubernetes, Helm and Argo CD manifests, interface hops in traverse and find_path, and endpoint_impact by repository**

- Kubernetes: manifests, kustomizations and Helm charts are read without rendering. Helm
  values are read as variables. Workloads link to the Services they address and the code
  they run; only a URL, host:port, `dns:///` target or `.svc` name counts as an address.
- Argo CD: an Application is read as a release with its cluster, namespace, project,
  source, revision, chart and chart version. Values files beside a remote chart become its
  props (image, replicas, autoscaling, resources, env, addresses), with shared values files
  layered by name. A binder resolves release addresses to the Applications serving them
  across repositories, and another links each release to the code repository it runs.
  A per-cluster object keeps every declaring file in `declared_in`. `show_symbol` lists a
  Kubernetes object's props above its source.
- endpoint_impact: a query can name a repository, `repo:<label>`, and follows every route
  it serves. A query naming a route exactly follows only that route; a trailing `*` follows
  every route containing the rest. Each caller lists its repository, the functions making
  the call (`calls_from`) and the calling service's own endpoints that reach it.
- Client matching: the thin-path rule applies to endpoint callers and route verdicts too.
  A call prefers the route that adds only versions, routing words and ids to its path. A
  path of generic names (`/healthz/live`) is generic at any length. Swift request paths
  read through a property the file sets, Go HTTP helpers read the verb argument and paths
  built with `+` or `fmt.Sprintf`, and a TypeScript client built in the file reads paths
  relative to its base URL. Next.js layouts name the pages beneath them. A root OpenAPI
  spec named `*.partial.*` is read when it has an openapi or swagger header.
- Interfaces: `traverse` and `find_path` cross from an interface method to its
  implementations and back, marked `through_interface`. A method-set match too weak to
  infer an implementer is recorded as `implementers_candidates` (up to four), which impact
  follows at interface precision. A Kotlin supertype in another module of the same package
  resolves.
- Go: function values passed to constructors, stored in fields and called later are linked
  to the call site, per holder field, so two caches of one generic type reach only their
  own fetch. Methods of a type with several type parameters are named correctly. A type
  named in a signature, a local, `make`, `new` or a type assertion counts as used. A
  package-level var initialized with code owns its calls. A file with one unreadable
  declaration keeps the rest.
- Storage: a Go function depends on the tables its queries name, including tables named
  through constants in `fmt.Sprintf` or `+`. SQL block comments are stripped. Calls on a
  go-redis client link to a per-repository `redis:<repo>` storage node. Vespa `.sd` schemas
  are read as document-type storage. Forward walks stop at storage, and `find_path` keeps
  to a name that resolves exactly.
- Dead code: a type's own members calling each other no longer keep it alive. C# generic
  call type arguments and `foreach` types count as references.
- Insights: generated code is left out of god-class, hotspot, complexity and
  public-surface findings. The shared-code insight names the shared types and cites the
  file pair each matched in. Compact evidence lists of up to fifteen entries are shown
  whole.
- `query_facts`: `prop_op` compares `prop_value` with lt, le, gt, ge (versions and
  numbers), ne, prefix or contains.
- Serve: `--memstats` reports memory per phase, SIGUSR1 writes a probe mark, and
  `--memprofile` writes a heap profile at each mark. A reload serves only the snapshot that
  was unloaded, and the budget counts every graph sessions hold. Cross-origin requests are
  refused by middleware instead of the deprecated SDK option.
- Memory: tree-sitter nodes come from pooled slabs, identity props live outside the Props
  map, and history streams revisions into gzip and shares the parent's lines. On a
  28-repository cluster the history step holds 940 MiB less.
- `diff_snapshot` pairs same-title findings by evidence before position. Flow entry and
  route ordering is deterministic.
- Go 1.27.4, golangci-lint v2.15.0. Engine: cache version is v588, so existing caches
  re-extract.

## v0.5.1 — 2026-11-11

**`enola serve` over HTTP, Go packages named by import path, and an impact lists the endpoints it reaches**

- Serve: `enola serve` exposes the MCP tools over Streamable HTTP. Every request needs a
  bearer token from an owner-only token file, and every path a call names or a snapshot
  reads must lie inside a `--root`. Tools are exposed through an allowlist. Each session
  gets its own engine; sessions asking for the same unchanged repositories share one
  graph, and `--memory-budget` unloads the least recently used graph no call is reading.
  Given a repository or cluster config, `serve` instead serves that one graph read-only to
  every session and reloads it once the snapshot on disk has held still. A served
  instance writes no `~/.enola/receipt.json` and sends no update notice.
- Output: with `output.root` (`--output-root` on `serve`), a repository's artifacts and
  pinned baseline are written under that root instead of inside the checkout. Every git
  read runs with `--no-optional-locks`, so a snapshot never takes `.git/index.lock`.
- Go: packages and their symbols are named by import path, so two repositories that both
  have `internal/config` no longer merge into one node, and a call into another loaded
  repository lands on its own symbol. Text answers write a Go package as its directory
  and say once which module names are relative to; JSON and `output_mode=full` keep full
  names. The directory form is still accepted as input, by constraints and exemptions too.
  Declared layer paths match Go packages again, and `explore` lists packages nested under
  a Go package.
- Go: a method passed as a value, such as `srv.Use(s.auth)`, counts as a call to it. An
  embedded type is resolved like any other type reference, and an interface call follows
  to a method the implementer promotes from what it embeds. `ServeMux` and chi patterns
  like `"POST /items"` store the method and path apart.
- Impact: `impact_analysis` and `enola impact` list the served routes whose handler
  reaches the target, labelled through calls, through an interface, or by package only.
  An interface with one implementation counts as a call, and routes without a handler are
  listed. A route a service both serves and calls is no longer reported under the method
  of the call.
- Flows: calls spelled through a subtype resolve to the declaring base, and the walk
  dispatches a self-call to the override of the type it came through. Calls through
  attributes a base class types resolve. Dart calls on typed locals dispatch through
  supertypes, a Kotlin file whose bodies close on the member's line parses, and
  `main.swift` top-level code is the program's entry.
- `query_facts` keeps exact names in JSON output that follows its filters line.
- Go 1.26.11. Engine: cache version is v559, so existing caches re-extract.

## v0.5.0 — 2026-11-09

**Tree-sitter runtime on ABI 15, TypeScript workspace packages resolve to their source, and nested worktrees stop doubling a repository**

The minor version moves with every tree-sitter update.

- Parsers: the tree-sitter runtime is on ABI 15, vendored with the v0.24 error recovery so
  files with syntax errors keep their symbols. C moves to v0.24.0, Python to v0.25.0, Rust
  to v0.24.2, and C# to upstream master for C# 14. PHP stays on v0.23.12. Scala keeps an
  ABI 14 parser so Scala 3 soft keywords still parse as identifiers. Dart and Swift
  parsers are regenerated from upstream. A test pins the ABI of every grammar.
- C#: grammar patches for `ref partial struct`, `allows ref struct`, `safe`, `*(T*)&x`,
  `*(T*)p`, `*++p` and `*p++`, rebuilt and checked by `regenerate.sh --check`. A type
  declared in both a reference-assembly stub and its implementation binds to the
  implementation. The gaps left unpatched are listed in the extraction limits.
- Dart: primary constructors are extracted, and `new named()` and `Type.named()` are one
  symbol.
- TypeScript: imports of npm, Yarn, pnpm and Bun workspace packages resolve to the
  package's source after every configured alias. An entry that points at build output maps
  back through the package tsconfig or the build layout, and a tsconfig path that names no
  file falls back to the workspace package. Only declared members count. Route calls are
  read with comments blanked, and a client URL with a nested template literal is read
  whole. Barrel export lookups are memoized, so workspace resolution does not slow a cold
  snapshot of a large monorepo.
- Worktrees: a linked git worktree inside the repository, such as
  `.claude/worktrees/<name>`, is no longer indexed as part of the main checkout.
  Snapshotting another checkout of a loaded repository replaces it instead of loading it
  twice under one label.
- Coverage: the CLI, MCP, insight and dashboard share one classifier. Calls to a service
  the snapshot does not hold count as a gap and are named as not loaded, not unresolved.
  The dashboard's Resolved column reads the edge coverage sum, and the `depends_on` count
  moves to an Outbound edges column.
- Clusters: the baseline is pinned in the member whose canonical path sorts first, so the
  CLI, MCP, a config, a folder and `repo_paths` gate against the same pin. Foreign-path
  waiver checks skip git-ignored paths.
- `locate` reports a move only within the repository a stamp was taken in. `backfill
  --since` accepts durations. `explore` reads every module fact of a directory in a fixed
  order, so a Go package next to its cgo sources gives the same header after generate and
  restore.
- Engine: cache version is v550, so existing caches re-extract.

Thanks to [Gert Lõhmus](https://github.com/GertL) for the `backfill --since` fix.

## v0.4.40 — 2026-11-06

**Calls through a factory's result resolve in every language, clusters keep one history, and cross-repo links get more honest**

- Return types: a local bound to what a function or method returns is typed by that
  callee's declared return type, in this file or another, so calls on it resolve and flows
  continue through it. `e = await get_engine()`, `Registry.default()` and chains like
  `make().session()` now resolve in Python, TypeScript, Kotlin, Java, C#, C++ (`auto`),
  Rust (with `?` and `.await`), PHP and Scala. Awaiting a `Promise<T>`, `Task<T>` or
  `ValueTask<T>` gives T. Ruby types a variable assigned `X.new` or a model finder, infers
  a method's return type from its body, and reads a YARD `@return` naming a class of the
  repository. A Scala `val` in a `def` body is a local, not a member of the enclosing type.
- Flows: a call to a method of an abstract class, or to an abstract method, continues into
  the subclasses under the same three-implementation cap as an interface.
- History: a cluster snapshot records once, into a history of its own keyed by the member
  set, so `cluster.yaml`, a folder of repositories and MCP `repo_paths` share it. `gc`
  collects every member (`--repo` for one), and `--prune-cluster-copies` removes the
  copies older builds appended to each member. `log`, `show`, `blame`, history push and
  pull, and the MCP history tools read a cluster. `blame` and `architecture_blame` list at
  most 100 matching facts by default (`-n`) and count the rest. Flags may follow the path.
- Cross-repo: `outside_snapshot` needs a target hint that names a service (an environment
  variable, a SCREAMING_CASE constant, a declared service name), recorded as
  `target_hint_from`; a hint read off a variable or field name leaves the call
  `path_unknown`. The thin-path rule applies to base-relative paths only, so
  `/{}/captions` matches again, and a declined call is stamped `thin_path`. Coverage
  counts consumed Kafka topics and gains an Outside snapshot column. Unmatched reasons are
  stamped per call site.
- Generated clients: a call in a generated client that only generated or test code reaches
  is marked `client_reachable=false`, in every language.
- Multi-repo: two repositories declaring a package of the same name no longer merge into
  one module graph node, so no cycle neither repository has. The receipt lists each
  member's provenance and extraction counts, and reports quality as their sum. Cluster
  output, `previous/` and pinned baselines hard-link `facts.jsonl` instead of copying it.
- Rails and Ruby: packwerk `strict` enforcement is read, `namespace module:` and
  `use_doorkeeper` routes resolve, routed actions in engines count as handlers, and
  dead-method callers are indexed per repository.
- OpenAPI: a bundled copy of a spec is read once, an operation without an `operationId`
  binds to its code route, and `server_base` is recorded.
- TypeScript: `client_pages` resolves names through the file's imports and barrels instead
  of by name across the repository, and a call every page of a large app reaches is
  `client_every_page`. Next.js pages and route files that re-export are bound.
- Go: route registration helpers, constants built from constants, `fmt.Sprintf` URLs and
  service-named base variables are read. Scala reads Kafka topics from HOCON.
- Rust: const generics, unions, generic associated types and alias parameters are not
  types, and a call in an item-level `#[error(..)]` references the type.
- Constraints resolve Python import targets. `locate` reports `ambiguous` for a stamp it
  cannot check from facts alone. The MCP freshness banner no longer warns about a graph
  `generate_snapshot` just replaced.
- Engine: cache version is v536, so existing caches re-extract.

Thanks to [Nicolas Girod](https://github.com/Xebeth) for the Python constraints fix, a
first contribution to enola, and to [Gert Lõhmus](https://github.com/GertL) for the Rust
work.

## v0.4.39 — 2026-11-03

**`enola touched` ranks the functions a run of commits changed, Rust dead code gets precise, and ids hold across clusters**

- `enola touched`: which symbols a run of commits changed, and which change most often.
  Walks every reachable commit, or the first-parent line with `--first-parent`, narrowed
  by `--rev`, `--since`, `--until`, `--subject` and `--exclude`. Only each commit's changed
  files are extracted, so a long history costs what its commits changed, not a snapshot
  per commit. A file renamed anywhere in the range keeps its history. `--max-symbols`
  drops sweeping commits from the ranking, `--top` limits it, and `--grain declaration`
  credits a function in a returned object to the factory. JSON documented in
  `docs/schema/touched.md`. The `touched` MCP tool answers the same in a session and
  leaves each row's commits out unless asked.
- `locate`: an `enclosing` match names the nested function a line is in, from the new
  `nested` prop on symbols (TypeScript and JavaScript, Go, Rust), where that function has
  no symbol of its own. A rewrite that changed only the signature reports
  `change: signature`, from the new `inner_hash`. A zero-context pure deletion is read at
  the right line. `repo_prefixed` says when a file path was prefixed by a multi-repo
  snapshot, and the `locate` MCP tool no longer echoes stamps back.
- Identity: a fact id hashes the repository-relative path, so a declaration keeps its id
  alone and in any cluster, in any order. A repository holding a directory of its own name
  no longer loses that directory where the prefix is stripped. Multi-repo files written
  before the mark existed are marked on restore.
- Python: a function nested in a function or method is a symbol of its own, `member_of`
  its parent, with a span and no edges. A line in a callback resolves to it instead of
  the enclosing method, and members stop counting towards exported surface.
- TypeScript: functions in an object a function returns are symbols with no edges,
  including members spread in conditionally.
- Rust dead code: a type written in a type position is a `names` edge, scanned through
  bounds, where clauses, trait headers, method signatures and const and static types,
  skipping `Self`, `_`, generic parameters and undeclared prelude names. Imports are
  scoped to their block and module, renamed imports reach the original, re-exports and
  type aliases resolve to their declarations, and methods resolve through file modules.
  Attributes the runtime or linker calls through are entry points, also under `cfg_attr`.
  Parameterized test macros mark tests, and the members of an external trait impl are
  overrides, not unreferenced.
- Engine: cache version is v511, so existing caches re-extract.
- Benchmarks: the fixed corpus re-measured at v511, with what moved since v481 by cause.

## v0.4.38 — 2026-10-30

**Generated OpenAPI clients, spec-first servers, Swift and Ruby services, and `locate` that tells declarations apart**

- OpenAPI clients: a call through a generated client becomes a client route at the code
  making it, with its caller (`source=generated-client`). The spec's operations become
  `spec_declaration=true` and HTTP matching skips them. Covers clients generated into the
  checkout and clients generated at build time. A spec with no call seen is unchanged.
- OpenAPI servers: each operation of a spec-first server is `handled_by` the method of the
  hand-written type implementing more than half of the spec. An operation documenting a
  route the code registers takes that route's handler. `handler_binding` records which:
  `operation` or `code-route`. A spec the repository implements nothing of, or only calls
  through its generated client, becomes a client spec (`vendored_spec`).
- Swift: Tuist targets are read from the project layout. Client routes come from a
  codebase's own request base class, with the enclosing function as caller. `*ViewController`
  classes are screens. Static calls bind to the nearest declaration of a type declared in
  several modules, and a call bound to an extension also keeps the extended declaration.
  `@testable import` and `import enum X.Y` record the right module.
- Kotlin: bare calls inside `with`, `apply` and `run` are typed by the receiver, and
  `x::member` is `x`'s method. An activity beside a Compose screen is its host.
- Ruby and Rails: event publications and subscriptions are topic operations
  (`ruby-messaging-call`). graphql-ruby `mount_mutation` is `handled_by` its `resolve`. A
  drawn routes file keeps its namespace's controller module, and a verb in a singular
  resource binds to the pluralized controller where one is declared.
- Messaging contracts: a `{name}` segment on either side matches one segment. A parameter
  that fits two contracts leaves the operation ambiguous.
- Cross-repo imports: an import names a repository only by the position a package manager
  puts that name in, and only within its own language family.
- TypeScript: a value used without being called is recorded, and an object literal
  `has_method` its functions. Node events resolve constants and cross files. React Router
  pages are page routes, including route wrappers, optional segments and route-object
  trees. A Vite or Nuxt alias object given by name resolves, including one imported from a
  relative module. tsconfig `paths` take the first target that exists, and a target missing
  from disk is flagged. A Vite HTML entry's module scripts give the page a `file_ref`.
  Pothos builders are read across files. `*.test.js`, `*.spec.js` and everything under
  `__tests__/` are test code.
- Tailwind: a token name several themes declare is one token per theme, resolved through
  the project's imports, presets and `@source`. A v4 `@theme` variable belongs to its
  longest namespace. When one stylesheet `@import`s both projects, the later import's theme
  wins. `@apply` lists use tokens. `package.json` is read from disk, so an index ignoring
  JSON no longer loses Tailwind.
- Next.js: `pages/` and `app/` route only directly in an app root or its `src/`.
  `.next`, `.nuxt`, `.svelte-kit`, `.vercel` and `.turbo` are ignored at any depth.
- Cycles: an import of a stylesheet, image or font is `coupling_kind=asset` and closes no
  cycle.
- Tests: a literal record id in a test's path matches the route's parameter, tried only
  after the path as written misses.
- `locate`: `decl_hash` tells apart declarations sharing an id (a getter and its setter,
  overloads). A new `ambiguous` status lists the candidates and names none, where a stamp
  used to take the first match. `gone` candidates now always mean same name, other code.
  `span_start` extends a symbol's version over its decorators; `line` stays on the
  declaration. JSON documented in `docs/schema/locate.md`.
- Engine: a symlinked repository is read from its resolved checkout, which also stops
  partial output from being cached and served to snapshots of the real path. Paths an
  extractor probes on disk now key its cached facts. Cache version is v500, so existing
  caches re-extract.
- Docs and benchmarks: generated clients, served operations and Swift request bases in the
  extraction docs. Framework answers at 90 of 90 rows, with gitlab added to the key.

## v0.4.37 — 2026-10-28

**Symbol versions: blame follows a function through edits and moves, and `locate` keys records to the graph**

- Spans: symbols carry `line` to `end_line` from every code extractor except F# and
  VB.NET. Added for TypeScript, Python, Go, Java, Kotlin, Scala, C#, Razor, XAML, PHP,
  Rust, Swift, Dart, C and C++. The innermost span holding a line is the declaration it
  sits in; a symbol that stands for its whole file spans the file. A C or C++ prototype
  merged with its definition takes the definition's file, line and end line.
- `body_hash`: a symbol with a span carries a version of its code. The id stays the same
  through a rewrite and `line` moves when anything above it changes; the hash changes
  when the symbol's own code does. It is computed from the span after extraction, so
  cached facts get it without a re-extract. The constraints miner skips it, as it skips
  `doc`.
- `enola blame` reports a symbol that changed between two revisions as one change, not a
  removal and an addition: `shifted` (same code, new line), `rewritten`, `moved` (same
  body and same name inside its module, in another file or package) or `changed` (one
  side has no body version). On fifteen months of one repository's daily history: 43,783
  shifts, 3,412 rewrites, 138 moves. Backfill honours `history.revision_keep`.
- `enola locate` and the `locate` MCP tool: a `file:line`, a range, several at once or a
  diff (`--diff -`) resolve to the innermost symbol with its id, name, `body_hash` and
  span, plus `cited_hash` and `cited_lines` for the cited lines themselves (a single line
  is taken with one line either side). `match` is `span`, or `nearest` for F# and VB.NET.
  `--stamps` checks stored records against the current graph: `current`, `rewritten`,
  `moved` or `gone` with same-name candidates, and for a rewritten stamp whether the
  cited lines are still `intact`. `--facts` answers from a stored `facts.jsonl` with no
  working tree; `--at` answers against a recorded revision.
- Performance: a symbol's hash starts from an indexed line instead of scanning from the
  top of the file, which was quadratic on files with many methods.
- Docs: blame's change kinds in HISTORY.md; keying your own records to the graph with
  `locate` in INTEGRATING.md.
- Benchmarks regenerated at v481: 107 repositories, 9,214,646 facts, byte-identical
  across three runs. Spans and body versions are the only change; the one repository
  with an unchanged `facts.jsonl` is giraffe, whose F# scanner measures no spans.

## v0.4.36 — 2026-10-27

**Framework answers: GraphQL resolvers, Vue stores, the tests behind a route, bundler aliases, Tailwind tokens and in-process events**

- GraphQL: a schema the server loads by path is read as SDL. A field is `handled_by` its
  decorated method or resolver-map member, and the code that writes an operation, or
  imports its `.graphql` document, calls it, so a resolver's dependents reach the
  sending code. An operation no loaded schema answers says why in `unresolved_reason`
  (`no-server-schema-in-repo`, `field-not-found`), cleared when another loaded
  repository serves it.
- Vue, Nuxt, Pinia: what `<script setup>` references is a calls edge on the component,
  so impact runs from a composable or store to the components and pages that render
  its users. A Pinia `defineStore` is a store whose setup function or actions are
  walked. Nuxt auto-imports `stores/`, and `app.component()` registrations resolve
  template tags. A template is read to the `</template>` that balances its root, not
  the first nested one.
- Tests: a test file records the requests, page visits and GraphQL operations it makes
  (Cypress, Playwright, inline queries, intercepted operations), resolved against every
  loaded route as `exercises` relations, never counted as coupling. `*.cy.*` files,
  runner configs and `__fixtures__` are test code.
- Aliases: Vite `resolve.alias` and Nuxt's aliases resolve imports ahead of tsconfig
  `paths`, and each import records `resolved_via`. An alias behind a `customResolver` or
  a computed replacement records `unresolved_reason` instead of a guess; one built from
  a module-scope const of the config is evaluated. A Vite `index.html`'s module scripts
  are read. An import of a folder module binds to the folder, a call through a barrel
  reaches the symbol it re-exports, and tsconfig `paths` are relative to `baseUrl`.
- Tailwind: a token a theme declares (config, preset, plugin, or a v4 `@theme` block) is
  a constant symbol, and each class string names the tokens it uses from the
  declaration it is written in: a component, or a variants constant the components
  reach. Only projects that style with Tailwind are read, a config prefix is honoured,
  and the built-in palette is not a token.
- Events: Medusa subscribers and emits, Directus emitters and hooks, an `EventEmitter`
  declared in the file and BullMQ queues are topic facts. The code on each side
  publishes or subscribes, followed by impact and never counted as coupling. A Node
  event is named for its emitter. Event names in exported constants resolve; a name
  computed at runtime leaves `unresolved_reason`.
- Express: a router's `/` is its mount point, and `app.use(router)` mounts at the
  parent's root.
- `query-loops` names the same path to a query on every run of the same commit.
- Performance: event constants and Tailwind classes are read off the serial path, which
  had doubled cold time on the largest TypeScript repositories.
- Benchmarks regenerated: 107 repositories, 9,210,440 facts, 107/107 reproducing. A new
  section grades six framework questions against a key read in source: 75 of 76 rows
  found, up from 15 at v465.

## v0.4.35 — 2026-10-25

**Calls resolved by receiver type in six languages, the screens behind an endpoint, and lighter agent sessions**

- Receiver typing: a call on a receiver whose type the source states names that type's
  method.
  - Go: locals typed by type assertion, field and collection index, and range values
    over such collections. A field of a predeclared type (`Err error`) is no longer
    qualified into the package.
  - Rust: calls on `self`, typed parameters and `let`s (through `&`, `Arc`, `Rc`, `Box`),
    struct literals, field types and declared return types name the type's method or a
    trait default. `Type::f()` resolves the same way. `Default::default()` and the
    conversion traits no longer instantiate the trait.
  - Swift: calls on `self`, typed parameters and annotated or constructed locals bind to
    the type, its extensions or its nearest supertype. Calls on stored properties bind
    through the property's type; a protocol-typed property binds to its one non-test
    conformer.
  - TypeScript: interface members are declared, so a call through an injected service
    reaches it. Destructured parameters and members of typed locals are typed. A class
    field holding a value is a variable, not a method. `new T()` of a declared or
    imported class is an `instantiates` edge, and `this.method()` takes the method's
    return type.
  - Python: an ALL_CAPS name in a value position is a names edge, not a construction. A
    method that returns its own class types its result, so builder chains resolve.
  - Kotlin: invoking a value calls its `operator invoke`. A bare call in an extension
    function is on the receiver unless the package declares it. An import into a package
    split across directories resolves to the directory that declares the name.
- Kotlin:
  - A call under a prefix operator (`!canRetry(e)`) is recorded.
  - A type used as a value, a `when` condition or an `is` test is a names edge.
  - A class literal (`Foo::class`, `Foo::class.java`) records no call. About a thousand
    edges to undeclared names are gone on the corpus.
  - Top-level declarations with stacked annotations, which the grammar misreads, are
    recovered with their members and annotations.
  - Body-less annotation classes are declared, and types named in annotation arguments
    are names edges.
  - Hilt `@InstallIn` modules are framework-registered.
- Swift: `Type.self` is a names edge. A request's method is read from the request built
  from its path, not from a neighbouring function.
- Test code: Gradle `<target>Test` source sets, Multiplatform test sets and modules named
  for test support (`core-test-utils`, `okhttp-testing-support`) are test code.
- `endpoint_impact` lists the screens that depend on an endpoint: web pages from the new
  `client_pages` on TypeScript client calls, elsewhere the call graph walked up to the
  nearest screen. An action no component takes is no longer counted as sent.
- A graph node that stands for several declarations (overloads, build-tag variants, a
  property and a method of one name) lists each of them, and `traverse`, `find_path`,
  `impact_analysis` and `show_symbol` say its edges are merged. Facts and edges are
  unchanged.
- Performance: a loop over a registry of handlers filled only by constructors,
  providers, registration hooks or `init` is bounded. This was two thirds of the
  call-in-loop findings typed receivers surfaced.
- Agent tools:
  - `show_symbol` takes `names=[...]`, up to 10.
  - Names resolve as code writes them: a Go package by its package clause, a dotted
    module path by its slashed one.
  - `query_facts` in names mode folds a type's members under it.
  - Tool definitions are shorter; a test caps the catalogue size.
- Steering:
  - Claude Code registration uses `alwaysLoad`, and the notes ask for ToolSearch only
    when the tools are deferred.
  - The search gate lets a grep of named files through and refuses only tree searches.
  - `install` in a folder of repositories sets up the session note and the search gate;
    baseline and grading hooks stay per repository. `doctor` reports the folder as
    steered.
  - The server drops the snapshot-first hint when a graph is saved, and says a graph is
    loaded only when its snapshot is on disk.
- Benchmarks regenerated: 100 repositories, 8,983,474 facts, 100/100 reproducing.

## v0.4.34 — 2026-10-23

**Client calls that never run, performance findings ranked by client traffic, and Go libraries linked to their consumers**

- TypeScript client reachability, for Next.js and React apps:
  - Each client call is marked as reachable or not, read by name from the pages and
    entry files, so a call through a hook or a facade counts. Default imports,
    re-exports and `import()` are followed per app.
  - A route called only from code that never runs is `unreached_by_clients`. It stays
    `matched_by_clients`, `unused-routes` reports it as its own finding, and `endpoint`
    callers say which calls never run.
  - A reachable call carries its trigger: poll (with its interval), mount or action, on
    every page or one. A server route carries the strongest trigger among the calls
    that match it.
  - A store's methods run when called and a module's top level runs on load, so a store
    loaded by the root layout no longer spreads its polls to every method.
  - Calls through a request helper exported by another file are client routes,
    including class methods that forward their URL to one (`this.makeRequest(url)`).
- Performance findings name the routes whose handlers reach them, crossing interfaces
  to their implementations, and sort by client traffic within their severity. Severity
  is unchanged.
- Go:
  - Function values across packages (registered handlers, migrations) and package-level
    initializer calls are `calls` edges. `find_orphans` matches a package function by
    its path, so a same-named function elsewhere no longer keeps it alive.
  - Interface implementers are recorded from constructors and method sets, mocks
    excluded. I/O crosses an interface to the repository behind it, and `db_calls` and
    `pure_calls` tell a query from a cursor read. Prepared statements are database
    calls; a ping is not.
  - `query-loops` finds loops that reach a database call through repositories and
    interfaces and prints the path.
  - Event loops (`for`/`select`) and retry loops bounded by a configured limit are not
    per-element loops.
  - In a multi-repo snapshot, another module's type used through an import is a usage
    edge, and a library's symbols are used when a consumer calls them by import path.
  - The module's package list decides whether a type is its own: `net/http.Server` no
    longer marks a local `Server` used.
- Android and JVM:
  - `android-clean` takes its data and domain order from the repository's imports. A
    repository package inside the domain module is domain.
  - Imports of generated code (`R`, `BuildConfig`) stay external, so feature modules no
    longer fuse with the app package into one cycle.
- Ruby:
  - Framework roots resolve bare calls through superclasses and included modules, and
    constants through enclosing namespaces. MaintenanceTasks, Avo and `MCP::Tool`
    entry points are roots.
  - A namespace opening is not a declaration of its name, so real package edges (for
    example actioncable to activesupport) are no longer refused.
- Rust: a `forbid` or `allow-only` rule counts imports of std, core, alloc and external
  crates apart from verdicts not reached.
- Cycles: a large component is a cycle unless every member is autoloaded, and its full
  membership is in `metrics.members`. A test-looking module that production code imports
  is production.
- `impact_analysis` on a package lists every importer and walks imports separately from
  symbols. `traverse` and `impact_analysis` walk one method under several owners as a
  family instead of refusing it as ambiguous.
- `unused-routes` reports a route registered in two files in any snapshot, and says per
  route file how many routes match no client when the list is withheld.
- `query_insights` with a repo filter matches findings that cite that repo's modules.
- `install` for Claude Code tells the session how to load enola's deferred tools, and a
  bounded hook refuses the first two file searches until an enola tool is used.
- Faster: Go required-module lookup, the Python click check, and a warm run with an
  unchanged `facts.jsonl` skips the history delta. A long-running server rehashes a file
  only when its size, times, inode or device changed.
- Fixed:
  - A per-file provider cache keyed by content alone gave two identical files one set
    of facts.
  - `impact` dropped package importers more than three hops away, and the CLI could
    panic on one.
  - A TypeScript import matched a same-named folder before the file.
  - In a multi-repo snapshot, `find_path` found no path between modules a cycle put
    together.
  - Swift type-reference edges named the directory's first file, not the referencing
    one.
  - Package metrics matched a note to another repository's same-named package, and now
    say when the averages cover few packages.
  - The Rubydex fetch could hang on a stalled download, and `enola upgrade` skipped it
    when the release was already current.
  - A bare Ruby call after `..` or `...` was read as having a receiver.
- `cacheVersion` moves to `v441`: every repository re-extracts once.

## v0.4.33 — 2026-10-21

**Plain-language summaries of a repository and of a change, and Go monorepos linked across their modules**

- New `enola --explain --summary`: what the repository is, whether its structure
  holds, where to start reading, what is risky to change and what is worth a look,
  each statement marked with how sure enola is. The sections are fixed and derived by
  rules from the report, so the same repository always reads the same. Generated and
  vendored code is never ranked. `--json` prints it as JSON.
- New `enola check --summary` (`-format summary`, or `summary-json` with `--json`): the
  verdict in plain words. A finding that was excused, exempted or stopped being checked
  is counted as neither better nor worse, and a declined run grades nothing in any
  section. The exit code is the verdict's.
- Go:
  - Imports resolve through every `go.mod` in the repository, not the root's alone. A
    monorepo with one module per service, or a module nested in another, gets its
    imports between them as internal edges to package directories; they were external
    and unresolved. A required module whose path extends the repository's owns its
    imports, as Go decides it.
  - A module named without a dot has its own imports labelled internal, not stdlib.
  - A topic passed to a same-package constructor that sets a consumer group's or
    producer's `Topic` is a topic fact.
- `find_path` takes sets: `from_nodes` and `to_nodes` are answered by one search, and a
  name the graph does not hold is listed. A source file stands for the symbols it
  declares, and an unresolved name gets a suggested candidate.
- `generate_snapshot` sends MCP progress when the request carries a progress token: files
  found, extractors, providers, linking, explainers, renderers and artifacts.
- Ruby and packwerk:
  - New `packwerk` explainer: undeclared (0.9) and unused (0.7) pack dependencies.
    `explore` shows a pack's declared dependencies beside the ones its code references.
  - `impact` on a namespace, directory or pack rolls up the symbols under it, with a
    "Dependents by package" section.
  - A `providers:` entry named `prism` with no command is a built-in answered from the
    Rubydex index, with no Ruby on the machine. Rubydex is fetched at 0.4.1, and
    `install.sh` and `enola upgrade` fetch it once the binary is in place
    (`ENOLA_NO_RUBYDEX_FETCH` opts out).
  - A call in a `Class.new` or `Module.new` block belongs to the method around it, so
    fact names no longer depend on where the repository is checked out.
  - A call to a hardcoded host is an external client route. Files tree-sitter read only
    in part are named and counted as parse errors. A qualified constant resolves only
    to a declaration ending in the whole path.
- Test-only and dead code: a published library's exported API is not test-only (a root
  gemspec, a public npm package, a packable C# library, a publishable Rust crate).
  Out-of-line Rust test modules, `cfg` gates that require a test build, `cfg(fuzzing)`,
  and e2e, cypress and playwright trees are test code. Rails railties, engines and
  generators are roots, and an ASP.NET-bound parameter is a use of its type.
- C#: tree-sitter-c-sharp v0.23.5, so C# 12 body-less types and collection expressions
  parse. Each file is read under one build configuration (an `#if` chain keeps its first
  branch). Attributes, `typeof`, `default` and `nameof` reference the repository's own
  types.
- TypeScript: Express routers nested under a locally mounted router compose their
  prefixes, calls through a request helper declared in the file are client routes,
  binary `.ts` files (MPEG-TS video segments) are skipped, and ORM entities under test
  paths are not storage.
- Rust: a call through a module path inside the crate names its target, so
  `performs_io` crosses modules.
- Fixed:
  - Java and Kotlin lost the relations recorded after a nested declaration.
  - HCL blocks were recorded on the blank line above their keyword.
  - In a multi-repository graph, a bare call name could land on a same-named fact of
    another kind in another repository, and module-edge rollups depended on fact order.
  - Two providers writing the extractor cache at once could panic the engine.
  - `cap_runtime` reported a budget as kept when its capture never reached the part.
    `plan` says when a rule cannot be checked, and its blast radius went from 931 ms to
    9.7 ms on 200,000 facts.
  - `coverage` counted calls the linker had resolved as unresolved: 799 where there
    were 126.
  - `diff_snapshot` with `focus` dropped altered findings.
  - The linker no longer joins different resources that share a path tail, or reads an
    all-parameter prefix as an id.
  - `endpoint` finds the controller for dotted methods, Go handler structs and Grape
    classes.
  - `traverse` and `impact` summaries filed a module under its parent directory.
  - Pi: a server that exits at once no longer throws EPIPE into the session.
- Go 1.26.10.
- `cacheVersion` moves to `v417`: every repository re-extracts once.

## v0.4.32 — 2026-10-17

**Docs for more of the graph, and each comment in full in `docs.jsonl`**

- Modules carry `doc`: the Go package comment (`doc.go` first), the Python
  `__init__.py` docstring, the Java `package-info.java` Javadoc, the JSDoc block
  opening a TypeScript or JavaScript `index` file when it is marked
  `@packageDocumentation`, `@module` or `@fileoverview`, and Rust's `//!`.
- Symbols carry `doc` in Rust, Kotlin, Scala, Swift, Dart and C/C++, read above their
  attributes or annotations. Rust, Swift and Dart count only `///` and `/** */`;
  Kotlin, Scala and C/C++ also count `//` runs. In C/C++ `@brief` opens the
  description, and a definition's own doc wins over its prototype's.
- New `.enola/docs.jsonl`, written by the `docs` renderer, on by default: one line per
  documented symbol or module with its whole comment, up to 8 KiB, joined to
  `facts.jsonl` by `id`. `receipt.json` lists it in `output_hashes`. Schema in
  `docs/schema/docs.md`.
- `doc` in `facts.jsonl` stays the first paragraph. The full text never reaches
  `facts.jsonl`, the diff, the history or the MCP tools.
- `cacheVersion` moves to `v390`: every repository re-extracts once.

## v0.4.31 — 2026-10-16

**More routes bind to their handlers, more entries reach `enola flows`, and TypeScript extracts twice as fast**

- `--help` anywhere in the arguments prints the command's help instead of running it.
  `baseline pin`, `constraints lint` and `upgrade` used to run. New: `enola help
  [command]` and `enola --help <command>`. Every command's help has examples and
  see-also; `providers` and `hook` have help.
- TypeScript extraction is about 2x faster with the same output. tree-sitter now uses
  its own allocator for every language.
- Route binding:
  - Scala: http4s case clauses and pekko-http blocks are handler symbols; Scalatra
    routes are extracted and bound.
  - .NET: a minimal-API lambda or local-function handler is a symbol that owns its calls.
  - Java gRPC services extending a generated `ImplBase` (including Dubbo Triple) bind.
  - Next.js: detected per package, pages bind to their component, re-exported pages
    bind, `route.ts` is one route per exported verb. Apps under `examples/`, `samples/`
    or `demos/` are skipped.
  - SvelteKit form actions are POST routes of type `action`.
  - Go: a local router attached with `Mount` serves under the mount path; a method
    value on a local struct names its handler; a concatenated path is kept only when
    every part is known.
  - Dart go_router: the handler is the screen, not the page wrapping it.
  - WordPress: hooks bind to string, array and REST callbacks. Hooks are route type
    `hook` and stay out of HTTP matching and coverage.
- Flow entries:
  - TypeScript MCP tools (`.tool`, `.registerTool`, project wrappers).
  - Python argparse subcommands and command tables; click commands named by their
    group path, a root group by its console script, imported click targets followed.
  - Kotlin: a capitalized call of a declared function is a call (Compose).
  - Xcode preview apps are `side`. A JVM package's organisation segments no longer
    mark an app `side`.
- TypeScript I/O: Drizzle query chains are read, `performs_io` follows calls through
  interfaces to implementers (`io_members`), a NestJS `setGlobalPrefix` applies to
  controller routes, name-only I/O into non-ORM packages is dropped, and a setter's
  I/O stays off its getter. Dart retrofit/chopper methods are I/O.
- `coverage --unresolved` lists each unresolved call site.
- Fixed: Python annotations with quoted forward references or nested generics named
  bogus targets; Svelte/Vue scripts did not resolve namespace member calls.
- `cacheVersion` moves to `v379`: every repository re-extracts once.

## v0.4.30 — 2026-10-14

**`enola flows` lists the ways into a program and what each one reaches**

- New command `enola flows`. An entry is a served route's handler, a `main`, a command,
  an MCP tool or a symbol a framework invokes; its flow is every symbol its calls reach.
  Flows are ranked by reach. `--show` prints one flow with its stages and a summary,
  `--through` lists the flows that reach a symbol, `--top` limits the list, `--json`
  emits the report.
- Ranking: the program's own flows first, `side` flows (examples, scripts, migrations,
  tooling) last. In a program that serves routes, commands rank after routes. Entries
  that reach the same symbols fold into one flow (`also`), and a flow at least 90%
  inside a larger one is marked `inside`. Each flow counts its unresolved calls.
- `.enola/flows.json`, written by the new `flows` renderer, on by default: every flow,
  the first 50 with stages and a summary. `external_calls` is the part of the unresolved
  calls that go into imported packages, filled for Go and TypeScript. Schema in
  `docs/schema/flows.md`.
- Entries: commands, named as typed (Go string-keyed dispatch with subcommands, cobra,
  urfave/cli, click, typer); MCP tools as `tool <name>` (Go `AddTool`, Python `.tool`);
  Android activities, SwiftUI Apps, XAML Applications, and `Main` on .NET. Rails
  callbacks are not entries.
- The walk follows an interface method into its implementations when there are at most
  three, walks an entry class through its methods, and follows the widgets a Flutter
  widget constructs.
- Symbols carry a `doc` prop, the first paragraph of their comment or docstring: Go,
  Python, TypeScript, Ruby, Java, C# and PHP. `diff_snapshot` ignores a changed `doc`.
- Go routes: the handler is the last argument after middleware; a mount's function
  literal and a local route closure compose their path; the module's own router package
  is recognized, with or without a framework import; `Combo` chains,
  `Mount("/p", pkg.Routes())`, `PathGroup` with `MatchPath`, paths in constants, locals
  and raw strings are read. A wrapped handler names the function inside the wrapper. A
  verb with no handler is not a route.
- Route binding: `handled_by` names a declared symbol or is not emitted.
  - Rails: the handler is looked for in the engine's isolated namespace, on the
    controller's ancestors and under an acronym casing; a singular resource binds to its
    pluralized controller.
  - Express, Fastify, Hono, Koa: the handler is bound. A router imported through a
    barrel composes, and so does a mount prefix that appends a string constant.
  - Axum and utoipa routes are bound. A router built in `#[cfg(test)]` is not a route.
  - Nuxt and SvelteKit pages are bound to their component, a SvelteKit page also to its
    `load`.
  - Dart and Angular: a page named by a bare or package-qualified name resolves to the
    one type that fits, or loses the relation. 239 relations named no symbol.
  - The HTTP linker prefers a repository that registers a path over one that only
    documents it.
- Call resolution: Ruby calls on self, constants looked up from the caller's namespace
  outward, and `Const.new.call`; Laravel static calls on the application's own facades
  reach the class bound in a service provider; TypeScript calls on a namespace import of
  the repository, and method calls on a local built with `new C()` or annotated `C`.
- Fixed: a `doc` from a comment in another encoding is stored as valid UTF-8, the same
  on a cold run and from the cache.
- `cacheVersion` moves to `v351`: every repository re-extracts once.

## v0.4.29 — 2026-10-12

**A Laravel endpoint walks from its URL to its tables, and dead-code and impact follow PHP's wiring**

- `enola endpoint` and `endpoint_impact` work on Laravel: route, controller, models,
  associated models, tables. Every PHP route used to stop at the controller.
- The endpoint walk starts from the method a route is bound to, not from every method
  of its controller. Rails routes are walked as before.
- Laravel routes: every PHP file under a `routes` directory is read, not four fixed
  names. The handler is the fully-qualified `Class::method`, with a `handled_by` edge
  to the method, on the parent class or trait for an inherited action. Action arrays
  (`['uses' => 'Ctrl@method']`), invokable controllers, and `Route::controller` and
  `Route::namespace` groups are read.
- A Laravel routes file is registered under whatever loads it: a group handed the
  file, `withRouting` (the api file under `apiPrefix`), or a `require` inside a group's
  closure. Its routes carry that prefix. `routes/api.php` was stored without `/api`.
- Laravel resources register only the actions `->only` and `->except` leave, name each
  parameter after the singular of its segment, and nest on a dot
  (`/albums/{album}/songs/{song}`). `update` answers to PUT and PATCH.
  `Route::resources` and `apiResources` are read.
- Eloquent: a concrete class that reaches an Eloquent base class is a model, with the
  table it declares or the one Eloquent derives. Relation methods are associations.
- PHP calls on `$this`, on a property or parameter of declared type, and on an object
  created in place resolve to the method they run. The edge is added beside the bare
  method name. A receiver typed by an interface reaches its implementer when exactly
  one class implements it.
- PHP class names resolve through the imports, then the namespace. `extends Controller`
  in the same namespace matched no symbol.
- PHP: a class gains an `injects` edge to each class its constructor takes, and a
  `names` edge from whatever writes `Foo::class`, an enum case, a class constant or a
  static property, file scope included.
- `Class::method` belongs to its class in the graph, so `impact` on a PHP or C++ class
  reaches the callers of its methods. C++ method fan-in rises by one.
- dead-code: the receiver of a `Class::method` call is a use of the class, a route
  handler is a use of its controller, and PHP magic methods are not candidates. A Ruby
  class referenced as `Foo::CONST` is credited too. Candidates on six PHP repositories
  fell by 32% to 56%.
- Cycle and dependency-depth findings print paths along real edges. The members of a
  cyclic component were joined in name order, which named imports that do not exist.
  A cycle finding prints one cycle walked along edges, with the members beside it when
  the component holds more than that cycle. A depth chain prints a cyclic component as
  one braced group. Titles are unchanged; a pinned baseline shows these findings as
  altered once.
- The `forbid_cycles` rule picks the edge to cut from every edge of the circle, not
  only between neighbours in name order.
- Python: references from configuration files (YAML, INI, Dockerfile) mark configured
  entry points as used, and test references include names passed without a call.
- JavaScript: a repository of plain JavaScript with no `package.json` or tsconfig is
  detected. Declarations inside a wrapper function (a script's immediately called
  function, a universal-module factory) are extracted, and what the wrapper returns or
  assigns to the global object or the CommonJS module is exported.
- Fixed: the Swift, Scala (Play routes), Dart (pubspec), Kotlin and JVM line readers
  stopped at a line over their length limit and dropped the rest of the file.
- Benchmarks: the corpus is 95 repositories, with four Laravel applications added, and
  95 of 95 reproduce. `BENCHMARKS.md` gains a measurement from real agent sessions.
- `cacheVersion` moves to `v332`: every repository re-extracts once.

Thanks to [Kairo-blei](https://github.com/Kairo-blei) for the four reports behind the
PHP and cycle work.

## v0.4.28 — 2026-10-11

**Performance findings rest on facts about the callee, and a loop nest states its depth instead of a Big-O**

- `analyze_performance`: a call-in-loop finding is confirmed only by a storage fact or a
  resolved callee marked `performs_io`. A method name, a receiver token or an
  association name still reports the call, at medium. Each callee in a finding carries
  the basis it rests on.
- `performs_io` is computed by one closure for every language, now including Go, Java
  and Kotlin. A bodiless interface or abstract method continues to its implementers; a
  concrete base method does not inherit an override's I/O. Go symbols gain `io_direct`
  and `io_calls`.
- Nested-loop and compounded findings state a depth. `big_o` is set only for a call in
  a single loop and for recursion, and is absent from the other kinds in JSON output.
  The implied complexity was right for 8 of 181 hand-read findings.
- A call's scaling depth is the loops around the call, not the function's deepest nest.
  Loops that add no factor are not counted: a loop over what the outer element holds, a
  loop fixed by name, a batch or paging loop, a poll, a retry, a cursor walk. A call
  made once per batch is not per element.
- A `for` loop is fixed-count only when both ends are constant. Java, C/C++, C# and PHP
  read a descending loop to a literal as constant and dropped it. This adds findings.
- Recursion is flagged only from a call form that can reach the function (Rust, Kotlin,
  PHP, C#, Python), and never in a branch-free function.
- Findings deeper than O(n²) are held at medium for now: 2 of 291 hand-read ones were
  correct.
- One-shot code is recognised in more places: Rails `db/` migrations and rake tasks,
  `cli` and `docs` directories, CI actions. `zz_generated.*` is generated code.
- `analyze_performance` takes `kind` (comma-separated finding kinds) and `offset`. The
  1000 cap made a large repository's result a ranked window; pages are now stable. It
  lists every query-loops finding, not the explainer's fixed number per repository.
- Java, C# and Kotlin: a call on a receiver of declared type is a `calls` edge to the
  declaration in this repository. Kotlin supertypes written by simple name become
  `implements` edges to the type they name.
- TypeScript: a default import binds for direct calls, and a call on a same-file
  function's result resolves by its declared return type. Python: receivers are typed
  by return annotations, module globals and `self` attributes.
- Go client routes: a URL built by concatenation is read left to right, each value
  after the path starts written as a `{}` parameter. It was read as its rightmost
  absolute literal.
- Cross-repo HTTP: a suffix join is refused when both dropped prefixes state a version
  and the versions differ. `/api/v1/orders/{}` matched `/api/v2/orders/{}`. The call is
  reported with `unmatched_reason: version_mismatch`.
- Ruby HTTP clients: a client read off a constant (`Billing.client.post(...)`) is a
  receiver, and constant paths resolve repository-wide (`PATH`, `Foo::PATH`,
  `self.class::PATH`), one route per subclass that assigns it. Coverage is reported as
  `ruby:http-client-constants`.
- OpenAPI: `$ref` path items are followed, so split specs extract their routes. Specs
  under `openapi/clients/` are client specs; read as server routes they made a
  repository the provider of every API it calls.
- Rails: a canonical action declared by symbol (`get :index`) inside a member or
  collection scope, or with `on:`, is served at the scope's own path.
- Ruby: an association inside `with_options` takes its `class_name`. It was dropped,
  along with every `through:` over it.
- C++: a type name declared in several directories resolves per reference: the only
  copy with the member, else the caller's directory, else the one copy its includes
  reach, else unresolved. Every reference used to bind to the last directory indexed.
- C++: definitions displaced by parse-error recovery are extracted in the enclosing
  scope. A function the parser could not close swallowed every later definition.
- Go: struct field edges name every declared type the field mentions, and no longer
  `pkg.string` for a builtin or `pkg.` for a map, slice, chan or func type. A call
  through a parameter or a local closure emits no edge.
- Rust: functions local to test modules stay out of production facts. ABI, framework,
  `ctor`, `divan` and `starlark` registrations are marked as runtime entrypoints, and
  calls evaluated by `tracing::instrument` are recorded. A function declared inside a
  `const` or `static` initializer carries `compile_time_context` and ranks as a
  low-confidence orphan. Foreign declarations are excluded.
- Fixed: `enola check --fail-on=intent` exited `0` on a failed claim. The diff filed
  intent findings as incidental; they never are now, like constraint findings.
- Fixed: `enola check` printed a warning and exited `0` against a union baseline that
  lost a member, and `compare_receipts` reported the pair as equivalent inputs.
- Fixed: history revisions sharing a timestamp were ordered by id, so blame could read
  two snapshots taken within a second in reverse and `--keep-last` could keep the wrong
  one. `history gc <store> --keep-last N`, the documented form, failed to parse.
- `pkg/diff` and `pkg/facts` are removed. They re-exported internal packages.
- Contract goldens pin every MCP tool's answer and every command's output and exit
  code, byte for byte. Architecture tests ratchet hub import counts and the longest
  import chain.
- README restructured around what a reader wants to do.
- Built with Go 1.26.9, for the standard library fixes `govulncheck` reports.
- `cacheVersion` moves to `v318`: every repository re-extracts once.

Thanks to [Gert Lõhmus](https://github.com/GertL) for the Rust work and
[Vasilije](https://github.com/Vasilije1990) for the README.

## v0.4.27 — 2026-10-05

**`enola impact` answers "what breaks if I change this?" from the command line, and a name resolves the same however the graph was loaded**

- `enola impact <target> [repo|config]`: everything that transitively depends on a
  symbol, type or module, grouped by hop depth. Until now only an agent holding an MCP
  session could ask; a pre-commit hook, a CI step or a review bot can ask it too. It
  prints a summary by default, the dependents by depth with `--list`, and with `--json`
  the document `impact_analysis` returns as `output_mode=full`. The command and the tool
  run the same code, and a test holds their output together.
- `enola impact` takes a source file as its target. A file is not a node, so a path
  taken from a diff matched nothing. It now walks back from every symbol the file
  declares and lists them as seeds. A file declaring no symbol is an error, not an empty
  answer.
- The command exits `2` when nothing was traversed: the target matched nothing, or too
  many nodes to pick from. An empty list that exited `0` would read as "nothing depends
  on this".
- Name resolution no longer depends on how the graph got into memory. A graph restored
  from disk and one just generated differ in their label map and in the order of their
  facts, and `impact_analysis`, `traverse`, `find_path` and `explore` could answer the
  same question two ways. Fixed: the `<label> <term>` shorthand found nothing straight
  after `generate_snapshot` on one repository, and an absolute path found nothing in a
  single repository restored from disk.
- Candidates rank in a total order (score, then the shorter name, then name, kind, file,
  repo and line), so a tie no longer falls to store order. A match that keeps the case
  the term was typed in outranks one that only matches folded, so `edgeRoles` and
  `EdgeRoles` each resolve to themselves. A scoped query ranks before it cuts to 500
  matches, so the exact name is never the one dropped.
- A capped walk admits the same nodes on every run: a node's edges are sorted by
  neighbour and relation at build instead of sitting in store order. `explore` lists in
  source order and counts every fact; it summarised the first 100 or 500 under the full
  total.
- Go: a method call resolves through the types the source declares. A call on a
  parameter was recorded as the literal `r.Method`, and a call on a call's result not at
  all, so the method read as uncalled. Parameters, named results, declared return types,
  type assertions and variables assigned from a call now give the receiver its type, and
  a type alias resolves to the type it names.
- Python and C++: a function used as a value counts as used. Python parameter defaults
  and module-level assignment values, and C++ file-scope `static_assert` declarations
  and non-type template defaults, emit edges, so a function reached only through them no
  longer appears dead.
- Fixed: a truncated impact summary reported the walk's visited count as the number
  shown (676 under a cap of 200), fact kinds were pluralised as "dependencys" and
  "storages", and a derived module edge in an appended repository was written without
  its repository label.
- Consumer contract tests run the built binary as a snapshot consumer does and assert
  invariants across `facts.jsonl`, `receipt.json` and `insights.json`, for one
  repository and for a cluster.
- Docs: [Using Enola alongside Cognee](docs/COGNEE.md), for people who got the binary
  through Cognee's `enola-cli` dependency.
- `cacheVersion` moves to `v290`: every repository re-extracts once.

Thanks to [Tal Rotbart](https://github.com/redbeard) for `enola impact` and the label
shorthand fix, his first contribution to enola.

## v0.4.26 — 2026-09-29

**Cross-repo links reach the function that makes a call and the one that serves it**

- Client routes carry `matched_routes`: the server routes the cross-repo HTTP linker
  resolved each call to, by repo, name, file and method, with a confidence and the
  target route's fact id. Only the chosen provider's routes are listed, so a call
  several repositories serve with nothing to choose between them has none.
- Client routes carry `caller` and `caller_id`: the function whose body makes the call.
  Written for TypeScript (fetch, axios, Angular `HttpClient`, configured clients),
  Kotlin Retrofit, Swift URLSession, Java RestTemplate and Feign, Dart and Python. A
  Retrofit or Feign route's caller is the interface method it annotates.
- Python: `requests`, `httpx` and `aiohttp` calls are client routes
  (`python-http-client`). A Python service never appeared as the caller of another
  repository before.
- Server routes name their handler with `handled_by`: at extraction for NestJS,
  Inversify, Spring, Python route decorators and Symfony attributes, and in the binder
  for Go routes registered with a package function and for Play routes written
  `<type fqn>.<method>`. On gitea 699 of 758 routes bind (3 before), on lila 912 of 923
  (0 before). An edge is written only when a symbol carries exactly the handler's name.
- Python: a route handler defined inside a router factory function is a symbol, so its
  routes bind and the calls in its body are its own rather than the factory's.
- TypeScript: a name imported from a package is called by `<package>.<name>`. It fell
  through to a name in the importing directory, which pointed at unrelated local
  symbols. Framework aliases (`$lib`, `~`, `@/`, `#`) and baseUrl paths resolve to the
  file they name.
- TypeScript: `this.<field>.<method>()` resolves through the field's stated type (a
  constructor parameter property, an annotation, `new` or `inject()`), and a function
  held by an object literal is a symbol named `<decl>.<key path>`, so API client
  objects, store actions and RTK Query endpoints name their calls. On grafana the
  client calls naming their caller go from 328 to 982 of 1,005.
- Cross-repo `target_id`: a reference written the way the consumer's source spells it
  (a Go import path, an npm package, a Java, Scala or .NET qualified name) resolves to
  the one fact the providing repository declares for it. The target keeps its spelling,
  so it cannot collide with the consumer's own facts. The graph follows the same
  aliases, and a restored graph rebuilds them.
- Java, Scala and .NET clusters: an import names its provider by qualified name, so
  these clusters get the import dependency they had none of.
- `enola check`: the verdict reports per-package Ca, Ce, I, A and D before and after,
  plus population aggregates, as `package_metrics`. Reported, never graded.
- Orphans rank functions held by TypeScript object literals as low-confidence leads,
  since an object is reached through references more than by name.
- Fixed: `caller_id` and the `matched_routes` ids were kept when facts were read back,
  so the history delta and `diff_snapshot` reported unchanged routes as changed.
- Fixed: the most-depended-upon package insight named a different package on each run
  when two packages tied.
- Across the 91-repository benchmark corpus no fact kind decreases, every repository
  reproduces across cache states, and cold and warm runs take about as long as on
  v0.4.25.
- `cacheVersion` moves to `v287`: every repository re-extracts once.

## v0.4.25 — 2026-09-27

**Scala 3 capture-checked code parses correctly, and Pi runs enola natively**

- Scala: the grammar moves from v0.24.1 to a vendored v0.26.2, regenerated at ABI 14.
  The old grammar misread capture-checked Scala 3 while reporting `parse_errors: 0`:
  methods returning `() ->{this} Unit` vanished, members of a class with a capture
  parameter moved to the enclosing object, and whole objects' members landed at package
  scope. On a 318-file capture-checked codebase, files with parse errors fall from 33
  to 0, 94 symbols return to their correct owner and 19 dropped ones reappear.
- Pi: `enola install --targets pi` writes `.pi/extensions/enola.js`. Pi has no MCP
  client, so the extension launches enola's server, registers every tool as
  `enola_<tool>` and runs the session hooks under `--hooks`. The stop hook runs only
  after a turn with a tree-changing tool call, and tool output defaults to
  `max_tokens=5000` with a 50 KB hard cap.
- Files `enola install` owns inside a repository are ignored by every config, so they
  no longer change the detected languages or leave a baseline ungradable.
- Performance: an unfiltered `query_facts` summary over 3M facts goes from over five
  minutes to 0.2 s, counted in one pass straight off the store.
- Performance: the MCP server serves stdio at once and restores the startup graph in
  the background, so a large graph no longer blocks the handshake.
- Performance: `RemoveWhere` no longer copies the whole store to find that nothing
  matches, which it did at the start of every snapshot.
- Performance: a cancelled snapshot stops walking and hashing instead of holding the
  generate lock until it finishes.
- `generate_snapshot` takes `repo_paths`: several repositories in one call, linked
  once.
- MCP tool descriptions are trimmed; caveats move into the responses that need them,
  and `find_orphans` sends only those for the languages it considered.
- Fixed: agent sessions started in one directory could restore each other's graph.
  Each session now keeps its own, and says once when it restored another's.
- Fixed: `diff_snapshot` says when its baseline belongs to another running session.
- Fixed: `plan_check` planned every target against the primary repository of a
  multi-repo graph instead of the target's own.
- Fixed: the answer to a multi-repository snapshot now names every repository.
- Fixed: sequential appends duplicated binder output.
- Fixed: `append=true` without `repo_path` fell back to the server's working directory;
  it is now refused.
- Fixed: session hooks and startup restore no longer run on a folder of repositories.
- Fixed: `query_facts` states the filters it applied, retries repo-labelled names and
  warns on broad name matches; `explore` finds repo-prefixed modules in a multi-repo
  graph.
- Fixed: `names=` queries returned matches in map order, so offset paging could skip or
  repeat facts.
- `cacheVersion` moves to `v276`: Scala repositories re-extract once.

## v0.4.24 — 2026-09-24

**FastAPI routes in every registration form, at their full mounted path**

- New route forms: `@x.api_route`, `@x.websocket` / `@x.websocket_route` (GET,
  `protocol=websocket`), `add_api_route` / `add_route` and their websocket variants
  (module level and in controller methods), route-decorated defs under a module-level
  `if` / `try`.
- Computed paths and prefixes resolve against the repository's string constants,
  across imports: names, f-strings, `+`, class attributes, and class defaults read
  through `settings = Settings()`. A path that does not resolve is dropped, not
  emitted partially.
- Mounts resolve through relative submodule and subpackage imports,
  `router = build_router()`, routers defined in a package `__init__`, and routers
  built from `APIRouter` subclasses.
- Fixed: `methods=` given as a tuple or set was read as GET.
- Fixed: `from ..x import y` resolved one package too shallow, leaving the reference
  dangling.
- Fixed: `@router.get("")` on an unmounted router was named `""`; it is now `/`.
- `**/build/**`, `**/tmp/**` and `**/dist/**` no longer skip a directory that holds
  `.py` files.
- `--explain` splits routes into served and outbound calls, and says so when a web
  framework is a dependency but no served route was found.
- The MCP `query_facts` summary counts every match instead of the first 500.
- `cacheVersion` moves to `v275`: Python repositories re-extract once, and route
  names change where a mount prefix now resolves.

## v0.4.23 — 2026-09-24

**Performance findings stop counting loops that cannot grow, and `check` quotes the repository it graded**

- `performance` no longer counts a Go loop that cannot grow with its input: a literal
  trip count, a loop advancing an index its enclosing loop already advances, and a
  collection rebuilt from a literal on every iteration. Depth compounds only over
  calls made in loops that scale, and a function that loops over the element its
  caller handed it finishes the caller's walk instead of starting a new one per
  element. High-severity findings on enola itself fall from 250 to 103; ten of the
  removals were read by hand and all ten were over-counts.
- The `package-metrics` "zone of pain" finding claims that many packages depend on
  one, and it used to admit any package coupled at all: four of nine findings on
  enola had an afferent coupling of three or less. The bar is now the larger of 5
  and the repository's 90th percentile, and both renderers print it. The "zone of
  uselessness" corner keeps its old gate, because it claims the opposite.
- Fixed: `enola check` quoted the source line under a finding from the working
  directory instead of the repository it graded. Run on a path from elsewhere it
  printed no excerpt, and from another checkout with the same file names it printed
  that checkout's line under the graded tree's finding. The excerpt now comes from
  the graded repository, a cluster member is found by the label its files carry, and
  nothing is quoted from a file that no longer matches the hash the snapshot
  recorded. Annotation and SARIF paths are resolved the same way, relative to the
  directory the host runs in. The stop hook gets the same fix.
- Fixed: the TypeScript extractor panicked on an absent optional child node. Ten
  extractors carried their own copy of the node-text helper and this one had no nil
  guard; they now share one.
- The ignore globs are compiled once per walk instead of once per file. A cold
  snapshot of a 1 GB repository goes from 2.25s to 2.10s, with `facts.jsonl` and the
  snapshot ID byte-identical.
- `cacheVersion` moves to `v273`: Go repositories re-extract once, and pinned
  baselines over Go code may show a one-time change as performance findings move.
- The README is rewritten around what enola is: one graph of a software system, used
  directly, by a coding agent, or as a foundation for other tools. The material it
  used to carry moved to new pages: [docs/GRAPH.md](docs/GRAPH.md) (what the graph
  contains, how it is built, what it writes to disk), [docs/GATING.md](docs/GATING.md)
  (what a verdict contains and what can fail a build) and
  [docs/LANGUAGES.md](docs/LANGUAGES.md). The documentation checks now require every
  fact kind and relation kind to be documented in docs/GRAPH.md and
  docs/schema/facts.md.

## v0.4.22 — 2026-09-22

**enola installs as a Claude Code plugin, and Go stops reading a function used as a value as dead**

- The repository now ships a Claude Code plugin with a marketplace entry
  (`.claude-plugin/`, `plugins/enola/`). Installing it registers the `enola` MCP
  server, the SessionStart and Stop hooks, and two skills: one routing architecture
  questions to the right tool, and a setup skill that checks for — or installs — the
  CLI. The plugin configures, it does not install: `enola` must be on PATH, and the
  setup skill runs `enola doctor` or the install script.
- A Go function referenced as a value now records a call edge to its callee. The body
  walk followed `CallExpr` only, so a dispatch-table entry, a callback argument, and a
  package-level `var` or `const` initializer all left the callee with no incoming edge,
  and it read as dead code at high confidence — the tier documented as the safest to
  delete. On enola itself, 23 of 27 first-party high-confidence findings were one of
  those two shapes, every one false. Resolution stays narrow: only a bare identifier
  naming the package's own top-level function binds, a redeclared name suppresses the
  edge, and package-level references hang on the package fact, whose holding var has no
  symbol of its own.
- `cacheVersion` moves to `v271`: Go repositories re-extract once and pinned
  baselines over Go code may show a one-time change — callees that read as dead gain
  an incoming edge and the findings that rested on them move.
- An allocation pass over the extraction core, output-identical with no cache effect:
  Scala parses each file once instead of twice, the C++ `#define` scan materialises a
  line only when its first physical line can be a directive (the Linux kernel tree
  allocates 4.8GB and 26M allocations less), and Python builds its symbol index from
  the extraction parse instead of rereading and reparsing every file. Facts route
  every `Props` access through accessors, the engine positions insights without
  deep-copying the fact set, and the name index spends no slice header on the 98% of
  names that hold one fact. Kernel steady heap falls 1,421 to 1,343MiB;
  `facts.jsonl` and `insights.json` hashes are unchanged.
- Fixed: the MCP `generate_snapshot` schema required `repo_path` even though it
  defaults to the configured path; it is now optional, so a host that omits it no
  longer fails validation before the default applies.
- Unused seams in the public `pkg/` surface are removed: `Runner.With*`, the dashboard
  overlay, `RegisterToolWeights`, `pkg/status` footprint, `pkg/facts` re-exports and
  the unwired helpers. `Server.MCP` stays; extension authors linking a removed seam
  need to update.

## v0.4.21 — 2026-09-18

**Dead code, performance and package metrics become part of enola**

- Three analyzers that previously shipped only in a licensed wrapper are now part of
  this repository, with no licence check and no feature flag: `find_orphans`
  (`dead-code`), `analyze_performance` (`performance`) and `package_metrics`
  (`package-metrics`). enola serves twenty-two MCP tools and runs twenty-two
  explainers.
- `dead-code`, `performance` and `package-metrics` are all nameable in
  `enola check --fail-on`. Like every other inferred
  explainer they cap below `1.00`, so naming one changes nothing without
  `--min-confidence`.
- `enola --explain` gains Package metrics, Dead code and Performance sections.
  Package metrics renders beside the hotspot table it shares import edges with;
  the other two render with Code health.
- The dashboard gains a Package Metrics card and its main-sequence scatter, and the
  Insights modal admits findings from all of them.
- The narrower explainers keep their ground: `performance` files no `call-in-loop`
  finding against a symbol `query-loops` already reports, and `dead-code` stays
  silent on a method `dead-methods` already reports. On a large Rails application
  that is a quarter of the `call-in-loop` findings.
- `performance` reports at most 50 findings individually plus a rollup, as
  `dead-code` and `package-metrics` already did. `analyze_performance` still returns
  the full set.
- Rust joins Swift, the JVM, TypeScript and Dart in having its own expensive-call
  gate, so a channel `send` or a constructor in a loop is no longer reported as
  per-iteration I/O. Cargo's `benches/` tree counts as test code.
- A Go package's own top-level function now shadows the predeclared identifier of
  the same name, so a repository carrying its own `min` or `max` helper no longer
  has it reported as dead code while it is being called.
- Dead-code candidates under a directory conventionally holding other projects'
  code rank last, so the capped list is your own code first. Nothing is excluded.
- Every explainer that can flood a findings list now reports at most 50 individually
  plus a rollup naming the remainder, from one shared definition: `dead-methods`
  (955 on a large Rails application), `query-loops` (419), `import-closure` (219)
  and `domain` join the three analyzers. The tool behind each still returns
  everything.
- `cycles`, declared `layers`, `intent` and `constraints` are deliberately NOT
  capped. A diff identifies a finding by explainer and title, so one past a cap
  never reaches `check --fail-on`; on a repository with hundreds of cycles a cap
  would rank a newly introduced one out of sight and the gate would silently stop
  firing.
- `performance` annotates the symbols it reports at high severity (`perf_risk`), so
  a diff can name the function a change made expensive rather than only report that
  a counter moved. `dead-code` and `package-metrics` already did this.
- A `tsconfig.json` that declares no `paths` of its own now follows its `extends`
  chain, rebasing the inherited targets onto the declaring file. A SvelteKit
  repository whose tsconfig extends the generated `.svelte-kit/tsconfig.json` had no
  aliases at all, so every aliased import read as an external dependency. A child's
  own `paths` still replaces the inherited map, as TypeScript does, and an `extends`
  cycle yields no aliases rather than a partial set.
- `kit.alias` literals in `svelte.config.js` fill the aliases the effective tsconfig
  does not declare, and `$lib` falls back to `src/lib`. Computed entries
  (`path.resolve(...)`, spreads) and an `alias` map outside `kit` are skipped.
- SvelteKit's virtual modules (`$app/*`, `$env/*`, `$service-worker`) are recorded as
  framework-provided dependencies instead of unpinned third-party ones.
- `cacheVersion` moves to `v270`: extraction caches are rebuilt and pinned baselines
  may show a one-time change.

**Upgrading:** the added explainers change the insight set, so the snapshot ID
moves and every pinned baseline will report new findings on the first snapshot after
upgrading. That is the new analysis, not a regression. Re-pin with
`enola baseline pin` when you have read them.

## v0.4.20 — 2026-09-15

**A folder of repositories indexes as a cluster, and in-house HTTP clients can be declared**

- `--generate` and MCP `generate_snapshot` on a folder with two or more git repositories
  directly under it index them as a cluster, writing `cluster.yaml` there or reusing the
  existing one. `--no-cluster` (`no_cluster=true` over MCP) indexes the folder as one
  repository. A folder that is itself a git repository is still indexed as one, with a
  warning.
- New `enola cluster init [--dry-run] [dir]` writes `cluster.yaml` for a folder of
  repositories.
- New `clients:` config declares in-house HTTP client wrappers by receiver type, method and
  argument positions. The TypeScript extractor reads their calls as client routes.
- Each declared client gets a coverage account. `enola coverage` prints a Declared clients
  table and flags a client that matched no call site in any loaded repository.
- A `clients:` spec for a language with no client reader yet (`python`, `go`) is skipped
  with a warning instead of failing config load, and does not change the snapshot ID.
- New `service_aliases:` maps a service name passed to a declared client to a repository
  label. It only picks among repositories already serving the path; if the aliased one
  serves none, no edge is drawn (`unmatched_reason: alias_not_serving`).
- New opt-in `linking.match_literal_against_params` lets a server path parameter match a
  literal client segment when no exact match exists. Such endpoints are listed in
  `param_segment_endpoints`.
- `enola endpoint` and `endpoint_impact` report as callers the call sites the cross-repo
  linker matched to the route, under the same config.
- Fixed: a scoped `package.json` dependency was taken as the repository's own npm scope and
  hid the import edge to the repository publishing it.
- Fixed: coverage counts and unmatched reasons now agree for verb-less or generic-path calls
  in a repository with one declared seam (`attributed_by_intent`).
- New example: `examples/custom-client`.
- `cacheVersion` moves to `v267`: extraction caches are rebuilt and pinned baselines may
  show a one-time change.

## v0.4.19 — 2026-09-12

**The Stop hook reports once per session instead of at every stop**

A Stop hook's output prevents the turn from ending: the harness feeds it back to the
model and stops again, setting `stop_hook_active` on that second stop. enola did not
read that flag, and deduplicated only its incomparable-baseline report, so a standing
finding re-emitted the identical report at every stop until the harness overrode the
hook at its consecutive-block cap. The flag is now read before grading, so a suppressed
run costs no snapshot, and the once-per-report rule also covers the regression and
unenforced-finding reports, keyed by the findings themselves and the session id. A new
session, a different finding, or a recurrence after a clean grade is reported again.

## v0.4.18 — 2026-09-10

**install.sh runs under dash and on Windows, and upgrades get their own checksum**

`curl … | sh` failed wherever `sh` is dash, as on Debian and Ubuntu, because dash rejects
`set -o pipefail`; install.sh is now POSIX sh. It also installs the native `enola.exe`
from Git Bash, MSYS2 and Cygwin instead of refusing them, moving a running copy aside so a
re-run can replace it. `enola upgrade` now verifies against a new
`enola-<version>-<os>-<arch>.upgrade.sha256`, the same digest as `.sha256` under a name
only the updater fetches, so release download counts can tell upgrades from fresh
installs. Integrations should keep verifying against `.sha256`. Nothing changed for pip
installs, and this version is not on PyPI.

## v0.4.17 — 2026-09-09

**Refresh loads a newer snapshot, and the dashboard opens on findings**

`enola dashboard` re-reads its snapshot directory on Refresh, rather than only
re-rendering what the process already held. The graph does not move until you ask for it,
so a regeneration in another terminal cannot change the page under an open investigation.
The replacement is published atomically and one request reads store, snapshot and receipt
from a single publication. A repository launch restores that repository's own snapshot; a
multi-repository graph needs an explicit cluster config.

The tabs are now Findings, Architecture, Snapshots, Lifetime usage, Diagnostics and
Quality: processes, ports and paths moved out of the usage tab into Diagnostics. The
module graph condenses each dependency cycle into one node and curves the back edges.
Change summaries read the configured `history.dir`.

Python calls now bind to symbols a package defines in its own `__init__.py`, not only the
ones it re-exports. `from pkg import helper` emitted the target `pkg.helper`, whose prefix
names a directory rather than a module, so absolute resolution failed and the call bound
to nothing.

## v0.4.16 — 2026-09-08

**Constraint checks now report cases they previously skipped**

Three fixes address checks that returned incomplete or misleading results.
`require_defines` now checks both `class` and `struct` symbols; previously, a rule over
Go or another language with struct method owners could select a component without
evaluating its members. `constraints lint` now includes facts compiled from knowledge
pages when resolving components. Its `governed_by` results now agree with the explainer
and constraint check. The intent explainer now emits one notice per policy page when its
anchors name a repository that is not in the snapshot. The anchors remain unchecked,
not dangling, because the referenced repository was not measured. The notice is useful
for clones,
worktrees and CI checkouts whose directory name differs from the repository label in the
policy page.

Yarn lockfile resolution now handles descriptors whose range contains an `@`, including
npm aliases and `git+ssh` ranges. The parser previously split these descriptors at the
last `@`, derived the wrong package name and reported a dependency as unpinned even when
the committed `yarn.lock` pinned it. `cacheVersion` moves to `v265`, so existing
extraction caches are rebuilt and pinned baselines may show a one-time change.

The new `examples/policy-as-code` directory demonstrates a compliance boundary in a
small Go module. Policy pages define which files are in scope, constraints cite the
requirements they implement, exemptions include an owner, reason and date, and
`run.sh` shows the checks before and after three policy violations.

## v0.4.15 — 2026-09-06

**Linux wheels answer to the older tag name as well**

The linux wheels 0.4.14 published were tagged `manylinux_2_17`, which is the PEP 600
spelling, and pip only learned to read it in 20.3. RHEL 8, Rocky 8 and Amazon Linux 2
ship pip 20.2.4, so on exactly the systems the low glibc floor was chosen to reach, the
wheel was invisible and `pip install enola-cli` answered "no matching distribution
found". The linux wheels now carry a compressed tag set naming both the PEP 600 form and
the legacy `manylinux2014` alias, so one file answers to either spelling. Verified
against stock pip 20.2.4 on glibc 2.28.

Nothing else changed. Binaries and extraction are identical to 0.4.14; 0.4.14 itself
keeps the single tag, because an index will not accept a replacement file for a version
it already has.

## v0.4.14 — 2026-09-06

**enola installs with pip, and the binaries reach older systems than they used to**

enola is on PyPI as `enola-cli`, the name `enola` having been taken by someone else. The
command it installs is still `enola`. The wheel carries the same compiled binary the
release tarball does, with no Python launcher in front of it and no Python needed at run
time, so a `pip install enola-cli` costs nothing at startup that `install.sh` does not.
Wheels are published for linux, macOS and Windows on amd64 and arm64.

Because pip records the file it installed, `enola upgrade` refuses on a pip install and
names `pip install -U enola-cli` instead. Replacing the binary there would appear to work
and then be undone by the next pip operation, with the version silently reverting.

The two portability fixes this uncovered apply to `install.sh` and `enola upgrade` as
much as to the wheels, since every route ships the same binary. The linux binaries are
now compiled inside a manylinux_2_28 image rather than on the CI runner, which lowers
what they require at run time from glibc 2.34 to 2.17: RHEL and Rocky 8, Amazon Linux 2,
Ubuntu 20.04 and Debian 11 could not run a 0.4.13 binary and can run this one. The macOS
binaries now declare a deployment target of 12.0, which is Go's own oldest supported
release, rather than inheriting whatever SDK version the build machine happened to have.

## v0.4.13 — 2026-09-04

**Python imports bind to the module they name**

An absolute Python import bound to the enclosing package directory, and one naming the
importer's own package bound to nothing and read as a third-party dependency. Both now
bind to the module, the granularity relative imports always had. Imports that never run
at module-import time (function and class bodies, `if TYPE_CHECKING:`) carry a
`deferred` prop. The new `import-closure` explainer reports what importing a package
executes, including the `__init__.py` files no import statement names, and ranks
barrels by how much each one alone brings in. Informational only.

C++ call resolution binds a bare call when exactly one function in the repository
declares that short name, and resolves `obj.method()` when the receiver has an explicit
type and the method is unique; `auto`, template wrappers and missing methods stay
unresolved. Three TypeScript passes now match inside tree-sitter instead of walking the
tree in Go, cutting allocations with byte-identical output.

`cacheVersion` moves to `v264`. Python and C++ repositories re-extract once; changed
import targets and new call edges can shift findings, so re-pin baselines there.

## v0.4.12 — 2026-09-01

**GraphQL servers join the graph, so client operations have something to match**

enola read GraphQL client operations and graphql-ruby's server field DSL, which left a
schema-first Node server invisible: a TypeScript client's `Query.pageViews` crossed the
repository boundary and found nothing on the other side. Server SDL is now read for Apollo
Server, GraphQL Yoga, Mercurius, express-graphql, graphql-http, GraphQL Tools and
GraphQL.js, along with code-first root fields from NestJS GraphQL, TypeGraphQL, Nexus and
Pothos. Each root field becomes a server-role route in the same name shape the client
emits, which is what the cross-repository `graphql` signal joins on. Activation is a
repository-wide AST signal and package provenance is required, so a documentation example
and a client's codegen copy of its backend's schema both stay inert.

The client half widened to match: Relay's tag joins the `gql` tags, static operation
strings are read in graphql-request modules and plain `fetch` bodies, and tag extraction
now runs inside Vue and Nuxt `<script>` and `<script setup>`. Fixed: a Ruby client literal
holding more than one operation reported only the first. The TypeScript pass reads each
source once instead of rereading every file to build the gRPC stub index. Resolvers are
not read — which root fields exist is in the graph, which function serves one is not.

`cacheVersion` moves to `v259`: every repository re-extracts once, a repository serving
GraphQL gains server-role routes, and baselines on those repositories should be re-pinned.

## v0.4.11 — 2026-08-30

**A Vue component's template is code, and enola now reads it**

Vue and Nuxt extraction stops at the `<script>` block no longer. A Single File
Component's TEMPLATE is where a handler is wired to a button and a child component is
placed, so a component used only from a template read as an orphan and a `@click`
handler read as dead. Interpolations and directive values are now resolved against the
SFC's own declarations, and component tags through default imports, named imports, local
aliases and unambiguous Nuxt `components/` auto-import conventions. The references that
resolve become `calls` edges on the component, and `traverse`, `find_path`,
`impact_analysis` and orphan analysis see them. Resolution is narrow where it cannot be
sure: HTML text, native tags and CSS tokens are not read as code, and a tag two Nuxt
layers could both supply stays unresolved rather than binding to whichever was walked
first.

`<script setup>` compiler macros are recorded as the component's public surface.
`defineProps`, `defineEmits`, `defineSlots`, `defineModel`, `defineExpose` and
`defineOptions` land in `vue_macros` with a boolean prop per macro; the statically
declared prop, emit, slot, model and exposed names land in the matching `vue_*_names`
lists, and generic declaration text is kept in `vue_contract_types`. Macro-looking text
inside a comment or a string is ignored.

Routing covers what the frameworks actually ship. Nuxt file-based routes are emitted for
every supported page extension rather than `.vue` alone, route-group directories are
omitted from the URL, and named-view, `.client` and `.server` suffixes no longer leak
into it. Vue Router `createRouter({ routes })` records with literal paths emit page
routes, nested `children` paths compose onto their parent, and a statically or lazily
imported component becomes a `handled_by` edge; the configuration file keeps its
`router_config` marker fact. A Nuxt auto-imported `useXxx()` call is rebound to its
unique exported declaration under `composables/`, and left unresolved when two layers
export the name.

`cacheVersion` moves to `v258`. Every Vue and Nuxt repository gains facts and existing
ones change shape, so extraction caches from earlier releases are invalidated and the
first snapshot after upgrading re-extracts. Baselines taken on a Vue or Nuxt repository
should be re-pinned: the new template edges can resolve orphan findings and can surface
coupling that was previously invisible.

## v0.4.10 — 2026-08-28

**Snapshot artifacts now have a documented, versioned contract**

The three supported snapshot artifacts — `facts.jsonl`, `insights.json`, and
`receipt.json` — are documented under `docs/schema/`. The reference covers their fields,
fact and relation kinds, contract props, identity rules, and compatibility policy. CI
verifies the documented field names and vocabularies.

`receipt.json` now carries `format_version: 1`. Current writers add an `id` to every fact,
derived from `(repo, kind, name, file)`. Relations carry `target_id` when enola can
resolve the target without ambiguity, preferring candidates in the source fact's
repository. Multiple fact records can share an ID when those four identity fields are
equal.

Insight evidence can carry `fact_id`. Evidence resolution uses `symbol` when present,
otherwise `fact`, and uses `file` to narrow candidates. Unresolved relations and evidence
remain unresolved rather than selecting an arbitrary fact. The MCP and on-disk forms of
an empty insights array are now both `[]`.

The schema documentation also corrects existing assumptions: `repo` is present on
single-repository facts, `declares` points from a declared fact to its containing module,
and `(repo, kind, name)` is not a uniqueness guarantee. It also documents optional route
provenance, test and file reference relations, coupling kinds, cross-repository types,
and messaging props.

`docs/INTEGRATING.md` documents how to pin an enola release, run generation, validate the
receipt, and load the artifacts into another store.

`cacheVersion` remains `v257`, so existing extraction caches remain valid. Snapshot IDs
change after upgrading because fact IDs are part of the serialized facts. Baselines
containing the corrected insight evidence may report content-only changes; no findings
are added or removed.

## v0.4.9 — 2026-08-27

**A dashboard you can start on its own, and a change routed to the people who own what it touched**

`enola dashboard` serves the latest snapshot in the read-only local dashboard without
also starting an MCP server, with `--open` to launch the browser. It regenerates
nothing: a missing snapshot produces the generate-first guidance before any listener is
bound, so no half-started process registers itself. The command stays attached to the
terminal and stops on Ctrl-C — an earlier iteration of this release ran it in the
background with `status` and `stop` subcommands, and that was withdrawn, because a
server whose lifetime is the terminal's is the one nobody has to remember to clean up.
A dashboard-only process registers as an active session like the MCP startup path does,
so Activity does not report zero sessions while serving the very page a reader is
looking at, and it installs no tool callback: this process answers no MCP calls, so its
session count truthfully stays at zero. In an interactive terminal, `--generate`,
`--refresh` and `check --write` each print one line pointing at `dashboard --open` for
the path they just wrote; CI, redirected output, hooks and `ENOLA_NO_PROMPTS=1` suppress
it. Ctrl-C on the MCP server no longer reports the cancellation as a server error and
exits 1.

`enola check --reviewers` reports, per module the change touched, who owns it and
whether the author is a stranger to it while owning something that imports it. That
pairing is the major-minor-dependency from Bird, Nagappan, Murphy, Gall and Devanbu,
[*Don't Touch My Code!*](https://dl.acm.org/doi/10.1145/2025113.2025119) (ESEC/FSE
2011), and spotting it needs the import graph rather than the commit log alone. It is
never graded, is not in the snapshot, and is off by default: without the flag no git
author name is read, computed or printed. The paper's 5% minor-contributor line is a
correlation measured over Windows Vista binaries averaging some 900 commits, not a rule
any repository declared, and a module needs five commits in the window before its shares
are read as evidence of anything — measured on one open-source repository, the top
major-minor-dependency was a module holding its 100% on a single drive-by edit.
`--reviewer-window` sets how many recent commits authorship is measured over (500), and
`--author` names whose change it is when git's identity is not the answer.

Dated rules now grade by git blame rather than by the architecture history, which
annotates them instead. The two answer different questions — whether a finding was
present at the date, versus whether its witness line was last changed before it — and
they disagree whenever an old breach's witness was renamed, moved or reformatted.
Grading with the history made the verdict depend on a per-machine record: the same
commit graded one way on a laptop holding a local history and another in a fresh CI
clone. What decides a verdict has to be reproducible from the checkout. The history's
better answer is still reported, and never subtracted from the failures.

A repository-scoped extraction fact carries the repository's directory name in `File`
rather than a path, and `changedFiles` handed it to callers that read `File` as
something somebody edited. Reviewer routing and guidance then opened with a line about
the root module, measured over the whole repository, on any change that moved an
extractor's coverage counters. It is filtered in `changedFiles` rather than at the
source, since `File` is part of a fact's identity in every snapshot and diff.

A wrapper binary now reports its own version. `pkg/command` read `internal/version`,
which only enola's own release stamps, so a wrapper said "dev" in three places at once:
`doctor`, the SARIF driver it uploads under, and its dashboard instance record.
`cli.Binary` carries the version, and whether a binary can upgrade itself is derived
from the subcommands it dispatches for itself rather than from a new field — `upgrade`
being in that list already is the question. That also gates the update notice, since the
release manifest describes enola releases and measuring another version series against
it would report the distance between two unrelated streams as an upgrade.

Six of the seventeen subcommands — `log`, `show`, `diff`, `blame`, `gc` and `history`,
which is the whole of the architecture-history feature — had been absent from the CLI
reference for as long as they existed, with every other check in the repository passing.
A docslint test now ties the command table in `docs/CLI.md` to what the binary actually
dispatches, in both directions, matching on the table's command column rather than
anywhere in the prose, because a bare `log` or `diff` occurs in ordinary English on
nearly every page. `docs/DASHBOARD.md` and `docs/FIRST-CHANGE.md` are new, clusters and
constraints gained the sections their pages assumed, and the README was cut back.
`govulncheck` moves to v1.7.0: the pin has a floor as well as a ceiling, and v1.1.4
carried a type checker predating this module's `go` directive, refusing all 126 packages
with an error that reads nothing like a vulnerability report — the job stayed red while
reporting on nothing.

`cacheVersion` stays at `v257`. Nothing re-extracts, and a pinned baseline does not
churn.

## v0.4.8 — 2026-08-25

**Declared dependencies become facts, and the gate reports how much of the law is excused**

A `manifests` extractor reads `go.mod`, `package.json`, `Gemfile`, `Cargo.toml`,
`pubspec.yaml`, `requirements.txt` and `pyproject.toml`, emitting one fact per direct
dependency named by its Package URL, carrying the constraint as written, the version a
lockfile resolved it to, and whether it is pinned. Transitive entries are skipped: the
closure runs to tens of thousands of nodes, and top-level is the boundary the Cyber
Resilience Act draws for the products it covers from 11 December 2027.
`enola-intent.yaml` gains a `dependencies:` section with a mandatory `purpose:`, and the
`intent` explainer diffs it against the manifests — a measured package nothing declares
verdicts at `1.0`, a declared package no manifest carries at `0.8`, since a removed
dependency and an extraction miss look the same from here. The rule is H14 from Stanislav
Rumega's position paper [*Tell Your Coding Agent to Work as an Architect
First*](https://github.com/styrumg/Architect-First-Article): every external dependency
declared, pinned, and given a stated purpose.

`pinned` is three-valued. True when a lockfile resolved the package or the constraint
names one version, false when no lockfile resolved a range, and absent — with
`unresolved_lock` naming the file — when a lockfile enola cannot read sits at or above the
manifest. Answering `false` in that third case reported 12 of one TypeScript monorepo's
dependencies as unpinned when its root `yarn.lock` pins every one of them. A `where:`
selector on `pinned` does not select an unanswered package.

Six public repositories corrected the parsers. Cargo's `[dependencies.name]` table form
was skipped entirely, and an async runtime declares its Windows dependency only under
`[target.'cfg(windows)'.dependencies.…]`, so reading the list form alone lost the
dependency rather than its version. Lockfiles are searched for at or above the manifest,
nearest first, because a monorepo keeps one at the workspace root and a manifest in every
package. `yarn.lock` is read in both its formats, and `uv.lock` and `poetry.lock` in the
one they share with `Cargo.lock`. A PEP 621 `dependencies` array is read as quoted spans
rather than split on commas: a comment line interrupting the array became a package, 33 of
them in one Python project, and a single requirement containing commas was split into
fragments. PEP 508 direct references and PEP 503 name normalisation came from the same
corpus. That Python project went from 103 packages with 46 unpinned to 90 with 5; the four
repositories measured against independently parsed manifests now match exactly.

`enola check` prints the declared law's excuse rate as one line beside its census line and
carries a `law` object in `--format json`. `enola constraints ledger` prints the per-rule
table: breaches, the suppressions and exemptions that excused them, each excuse's owner
and age, and the ones that matched nothing in this snapshot. Both read the owner, reason
and date the two carriers already required. It is a report and changes no exit code.
`kind: dependency` is opt-in for components, as `test_ref` and `lint` are, so a rule that
does not name it judges what it judged before, and the shipped `supply-chain` recipe needs
no new rule form.

`cacheVersion` moves to `v257`: every repository re-extracts once, and one whose manifests
enola reads gains facts, so a pinned baseline churns once.

## v0.4.7 — 2026-08-25

**Layers scored per language cohort, and a built-in provider that stops building the facts the configuration throws away**

The layers explainer recognised one architecture per repository and scored every taxonomy
over the whole tree. A taxonomy now declares the languages it may classify and is scored
over that cohort alone; selection runs strongest first and skips a taxonomy whose cohort
another has already claimed, so an ungated one yields rather than competing everywhere. A
repository running two layer orders reports both, with the strongest kept beside them so
the JSON shape does not move. Violation titles carry the taxonomy name, because two
cohorts can produce the same layer pair — that changes finding identity, so a pinned
baseline churns once.

Three classes of false positive are gone. Dependency-injection and configuration packages
are classified but placed in no direction, since every layer both uses them and is used by
them, and matching now prefers an unordered layer, so a wiring directory nested inside an
ordered one no longer inherits the enclosing layer — `core/data/…/data/di` read as data
before. `android-clean` orders data innermost, per Android's own guidance, while
`ios-clean` keeps the opposite order on purpose: the two disagree about which way domain
and data depend, and neither is wrong. The Rails autoload rule stopped claiming `app/`
children Rails does not autoload, which is where front-end applications live. And `core`
left the hexagonal domain patterns, because it names a container rather than a layer: one
platform keeping its product under `src/Core/` had 1,049 of its 1,491 classified modules
read as domain on that segment alone, and 339 findings followed.

`php-layered`, `nuxt` and `sveltekit` are new — the PHP one gated on the language, since
there is no single PHP framework, the other two built from the frameworks' own prescribed
directory structures. Python, Rust, Swift, the routers/services/models Go layout and .NET
were each measured and deliberately left out, with what was measured recorded beside the
taxonomy table: three share no vocabulary that holds across unrelated repositories, one
would re-rank every `services` package on the evidence of a single example, and the .NET
repository that looks layered is the trap — a media server whose `MediaBrowser.Controller`
is its domain abstractions assembly, which dotted-name matching would read as fifty modules
of delivery. Confidence drops the coverage term whose denominator was the layer table
rather than the repository, and its floor applies to the pattern that won rather than at
admission, where it had dropped a thin framework-gated match and handed the repository to
an ungated hexagonal one.

Explainers stated their numbers in prose and every caller parsed them back out of the
title. An insight now carries `Metrics` beside its description, shaped like a fact's props;
layers publishes its denominators, conformance counts and layer order for recognised and
declared patterns alike, which is what lets the digest serve a repository that states its
own architecture rather than one recognised for it. Metrics mirrors rather than replaces:
the numbers stay in the prose the diff gate reads.

That digest is bounded now. Its repository map was one unbounded row per module, so a large
repository spent all 64,000 characters on an alphabetical census and the architecture
section was never reached. Above a row cap the map summarises by area, entry points group
by kind, routes by path prefix, storage by kind and dependency edges by out-degree, and no
one section may take more than its share of the budget — a section over its share is
truncated, not dropped. A large monolith's digest went from 64,000 characters holding two
sections to 28,000 holding ten, with no truncation left to do.

The provider seam drops facts about files the repository's ignore globs exclude, because
a provider walks the tree itself and cannot know what the configuration leaves out. That
holds for an external provider, a separate process handed a repository path. A built-in
runs in the engine's own address space, and its input already carries the predicate.

Rubydex is a built-in, and on a Rails monolith it built 2,155,664 facts so the seam
could discard 1,520,163 of them, each one named, located, given a relation, appended to
a slice growing into the millions and sorted with the rest. Collection now takes the
predicate: an excluded document is skipped before its definitions are read, and an
excluded reference before its fact is built. The census names both counts, so what the
exclusions cost stays visible rather than disappearing quietly. Same configuration, same
globs, 440 seconds before and 193 after, with 1,800,829 facts byte-for-byte identical.
Indexing is untouched — vendored gems and engine directories are still handed to the
indexer, because that is what lets a workspace constant resolve to a declaration outside
it. Indexing is how the graph resolves; emission is what enters it.

The provider work is [Muhamed Isabegović](https://github.com/misabegovic)'s.

## v0.4.6 — 2026-08-24

**A constant reference is never its own predecessor**

Fixed: a Ruby prefix walk that could not terminate. The walk steps back over the
segments written before a leaf on its line, so that `Foo::VERSION` reports `VERSION` as
the dependency and `Foo` as the path it was named through, and it found the previous
segment by comparing columns alone. A reference spanning several lines carries an end
column belonging to its last line, and when that number plus the separator happened to
equal its own start column, the reference was returned as its own predecessor and the
walk went round forever. One reference does this on a Rails monolith; the provider was
killed at 26 minutes holding 6.7GB with nothing written, on a tree the engine indexes in
24 seconds. A second Rails application hung the same way. A candidate now qualifies only
when it is a different reference ending on the line the walk is on, which is what the
adjacency pass twenty lines earlier already asserts.

Two things ride along: the walk appends and reverses once instead of allocating a new
slice at every step, and a declaration's name is fetched across the library boundary
once rather than per reference — that monolith resolves 1,624,360 references to 132,603
declarations. Facts are byte-for-byte identical where both builds complete.

This release is the work of [Muhamed Isabegović](https://github.com/misabegovic).

## v0.4.5 — 2026-08-23

**The verdict where CI reads it, provider facts cached, and detection that stops re-walking the tree**

Most of this release is the work of
[Muhamed Isabegović](https://github.com/misabegovic).

`enola check` has four writers over one verdict: `--format` picks text, json, sarif or
annotations, and nothing is recomputed for a writer. SARIF carries one rule per declared
rule id with the team's `because:` as its description, the evidence span as its region,
and a stable identity under `partialFingerprints`. Annotations place every positioned
finding on its file and line, as GitHub workflow commands or Buildkite markdown grouped
by file; findings with no position are counted at the end rather than placed somewhere
plausible. The host is a flag and never read from the environment, so a laptop renders
what CI rendered.

Every verdict now also says what it could not see. One `could not see:` line and a
census report what each provider contributed and where two of them overlapped, joined
per site. Two providers that spell the same receiver differently produce one edge rather
than two, with the surviving relation stamped `resolution_agreement`; receivers that
genuinely differ are both kept and counted by shape. `since` and `growth` read git blame
per witness file at author time, so a rebase does not restart the clock, and a breach
that cannot be dated names which of three things was unknown instead of defaulting to
now.

**Provider facts are cached.** A per-file provider keeps one entry per file keyed by
content; the built-in Rubydex provider keeps one whole-index entry keyed by its library
version, the Ruby file set and the lockfile. The receipt says how much was reused, so a
warm run that reuses nothing is visible rather than merely slow. On a Rails monolith of
roughly 1.7 million facts, providers were 249 seconds of a 292 second run before this.

**Language detection no longer re-walks the tree.** Every extractor used to answer
`Detect` with its own bounded walk, and every bound was a cliff a real repository falls
off — dotnet/runtime keeps all 3,270 of its C/C++ sources below the three levels the C++
detector scanned, so the extractor never ran at all. Detection is now membership over
the file list the engine already walked. Across a 20-repository polyglot corpus it
recovers 13,496 of the 13,828 files an extractor claimed and no extractor read.

`constraints explain` answers incoming edges as well as outgoing ones, and reports what
moving a file out of its part would cost: the verdicts that would appear and the ones
that would vanish. Rubydex emits one dependency per qualified read, carrying the file
that defines it, and every refusal carries a cause from a closed set.

Fixed: `constraints init` and `constraints explain` returned on success instead of
exiting, so the argument loop re-read `constraints` as an unknown command and exited `1`
after printing a correct report. Their exit codes are now documented beside `lint`'s.

Documentation: a [Rails workflow page](docs/RAILS.md), the declaration standard split
into [INTENT](docs/INTENT.md), [CONSTRAINTS](docs/CONSTRAINTS.md) and
[PROVIDERS](docs/PROVIDERS.md), an [index of the docs tree](docs/README.md), and this
changelog.

## v0.4.4 — 2026-08-23

**Laws written in Ruby, Angular, and the rule forms only a graph can state**

Constraints can be written as Ruby sentences, parsed and never executed, compiling to
the same declaration YAML produces. The rule vocabulary reaches 21 forms, including the
ones that need the whole graph — one owner per table, storage that stays home, a route
that must have a consumer, a file that must be governed by a page — plus `since` and
`growth` as a time dimension, and the smallest cut named beside every breach. Angular is
read the way the framework works: decorator-declared classes, dependency injection,
composed routes, templates, and requests through an injected `HttpClient`. Convention
recipes ship with the binary, so a repository binds `rails-conventions` in one command.
Rubydex joins Prism as a built-in Ruby fact provider.

## v0.4.3 — 2026-08-20

**Rails route parity, fewer query-loop false positives, and utoipa routes**

Rails route derivation matched Rails across a 3,500-route application. This release also adds dead-method detection and utoipa routes, improves query-loop analysis, and cuts a 22-repository cluster rerun from 891s to 224s.

## v0.4.2 — 2026-08-18

**Fact paths fixed on Windows; docs checked against the code**

A declared layer order could silently match zero modules on Windows. Every fact path is now forced to forward slashes regardless of host, and a new CI check catches documentation that has drifted from what the code actually does.

## v0.4.1 — 2026-08-18

**AsyncAPI channels and Kafka call sites, cross-service**

Messaging contracts declared in AsyncAPI now join the graph the same way HTTP routes do, so a missing consumer or an undeclared producer shows up as a finding instead of staying invisible.

## v0.4.0 — 2026-08-17

**Declared architectural law**

Architecture rules you write down are now verdicted against the measured graph, checked before an edit lands, and gateable in CI. Tools Enola does not ship can contribute facts through one seam, and the recorded history moves between machines.

## v0.3.21 — 2026-08-15

**Nothing fails until you name it**

The check gate no longer ships an opinion about which findings should break a build, and repository labels come from the Git remote so a second clone compares against its own baseline.

## v0.3.20 — 2026-08-14

**Express sub-router mounts compose across files**

A router declared in one file and mounted in another now reports its routes at the path they actually serve, which is the layout most Express services use.

## v0.3.19 — 2026-08-14

**Lower peak memory, and a verdict that says why nothing failed**

Cold-run peak heap drops by a quarter to two fifths on large repositories, and advisory findings now name the reason they did not fail the build.

## v0.3.18 — 2026-08-13

**Full Rails route tables, plus Grape**

Rails routes are now read from every routes file, not just the top-level one, and Grape APIs are detected automatically.

## v0.3.17 — 2026-08-12

**Five grammar updates and a protocol bump**

Java, Ruby, C, C++, and PHP move to newer tree-sitter grammars, the bundled MCP SDK updates to the latest protocol, and CI gets hermetic tests and pinned tool versions.

## v0.3.16 — 2026-08-11

**Vendored OpenAPI specs no longer read as your own server routes**

A mobile app vendoring the OpenAPI spec of a backend it calls was indexed as if it served those routes itself, manufacturing inbound edges and unused-route findings that don't exist.

## v0.3.15 — 2026-08-09

**The update-available notice actually gets written now**

The check for a newer enola release only ever ran from two entry points, so most installs never got the cache file it depends on. It now refreshes from any command.

## v0.3.14 — 2026-08-09

**Uninstall leaves nothing behind**

enola uninstall now removes the empty files and directories it leaves behind, instead of stripping its own configuration out and abandoning the shell.

## v0.3.13 — 2026-08-08

**Dart and Flutter extraction, gin routes, and update notices**

Enola now extracts Dart and Flutter apps — widgets, navigation, storage, and outbound calls — plus gin routes in Go, and tells you when a newer enola is available.

## v0.3.12 — 2026-08-08

**Scala extraction and native Codex hooks**

Enola now extracts Scala — call graph, routes, storage, and complexity metrics tuned for its effect-typed idioms — and enola install --hooks wires real session hooks for Codex.

## v0.3.11 — 2026-08-07

**Understand the architecture of an entire .NET solution**

Enola now reads every language in a .NET solution, not just C#, and understands how the pieces are wired together — project references, EF Core storage, outbound HTTP calls, and dependency injection.

## v0.3.10 — 2026-08-07

**C# extraction**

Enola now extracts C#: types and members, dependency injection, and both of ASP.NET Core's routing mechanisms.

## v0.3.9 — 2026-08-06

**Declared architectural intent, five new extraction kinds, and a lower memory footprint**

Repos and knowledge pages can now declare what the architecture is supposed to be, graded against every snapshot. Coverage extends to five new kinds, Ember support is complete, and large graphs use substantially less memory.

## v0.3.8 — 2026-08-04

**Ember and Glimmer extraction**

Enola now resolves routes, templates, services, and data-model relationships in Ember applications.

## v0.3.7 — 2026-08-04

**Incomplete binary releases are no longer published**

A release remains a GitHub draft until binaries and checksums exist for every supported platform.

## v0.3.6 — 2026-08-03

**Architecture history — enola log, show, diff, blame, and backfill**

## v0.3.5 — 2026-08-03

**Cross-repo linking becomes a plugin architecture**

## v0.3.4 — 2026-08-02

**Scope conformance, pluggable measurements & a shared command surface**

## v0.3.3 — 2026-08-01

**Python inheritance edges, and explainer findings that attribute to the right fact**

## v0.3.2 — 2026-07-31

**Config resolution, agent-hook reliability, and reproducibility fixes across explainers and extractors**

## v0.3.1 — 2026-07-30

**See which cross-repo edges resolved, from the CLI**

## v0.3.0 — 2026-07-30

**enola check: grade architectural regressions from the CLI or CI, wired into agent sessions**

## v0.2.9 — 2026-07-30

**Traversal cap fixed to bound output, not the walk, and staleness checks scoped to the loaded graph**

## v0.2.8 — 2026-07-29

**TypeScript server routes, fixed client-call detection, and multi-repo clusters outside MCP sessions**

## v0.2.7 — 2026-07-27

**Query credit scaled by the corpus searched, and seeded across restarts**

## v0.2.6 — 2026-07-27

**Value model re-anchored on measured corpus instead of flat call weights**

## v0.2.5 — 2026-07-26

**Python test-file isolation, package re-export resolution & generated-code dead-code signals**

## v0.2.4 — 2026-07-26

**Python FastAPI route composition, safer install script & cross-repo single-segment route linking**

## v0.2.3 — 2026-07-23

**Running-server instance registry fixes cross-process dashboard and restart state bugs**

## v0.2.2 — 2026-07-22

**Kotlin-on-Maven detection, programmatic servlet routes & Kafka topic cross-repo linking**

## v0.2.1 — 2026-07-21

**Cross-repo shared-symbol linking overhaul: verified matches replace name-only guesses**

## v0.2.0 — 2026-07-21

**CLI gains --help, --list & --status, plus a read-only live dashboard**

## v0.1.40 — 2026-07-20

**Cross-repo linker stops false-linking on Rails boilerplate, Swift XcodeGen app targets sub-divided, graph restore-on-restart**

## v0.1.39 — 2026-07-20

**TypeScript HTTP-client precision fixes & Axum nested-router prefix composition**

## v0.1.38 — 2026-07-19

**Go route-prefix composition, struct-usage edges & Rails route-extraction fixes**

## v0.1.37 — 2026-07-18

**I/O metadata for Rust, PHP & C++, module-graph fixes for nested layouts, SvelteKit route entry points & concurrency-safe snapshots**

## v0.1.36 — 2026-07-17

**Fixed dead-code false positives from macro-defined C/C++ functions, Python closures & guarded imports**

## v0.1.35 — 2026-07-15

**Rust language extractor & Java SPI dead-code fix**

## v0.1.34 — 2026-07-13

**Test-path gating for architecture explainers, findings-diff dedup & TypeScript ORM storage**

## v0.1.33 — 2026-07-12

**Loop-depth parity for Java/C/C++/PHP, Swift override & #if fixes, Flask route detection**

## v0.1.32 — 2026-07-10

**Test-ref parity for Go & TypeScript, Python shadow-guard fix & LLM-context repair**

## v0.1.31 — 2026-07-09

**Cross-repo linking, diff-pairing determinism & skip-accounting fixes**

## v0.1.30 — 2026-07-09

**Python value-ref resolution, relation-kind breakdown & Ruby test-file scoping**

## v0.1.29 — 2026-07-08

**Cross-repo coverage triage, Swift/Rails route fixes & Rails explainer tuning**

## v0.1.28 — 2026-07-08

**Graph-wide receipt for multi-repo snapshots**

## v0.1.27 — 2026-07-08

**Self-update via enola upgrade**

## v0.1.26 — 2026-07-08

**Python gRPC support & call-resolution fixes**

## v0.1.25 — 2026-07-07

**Explainer correctness & determinism fixes**

## v0.1.24 — 2026-07-07

**Python dead-code false-positive fixes & complexity signal improvements**

## v0.1.23 — 2026-07-05

**Gemfile-less Ruby repo detection**

## v0.1.22 — 2026-07-05

**gRPC support & expanded cacheVersion test coverage**

## v0.1.21 — 2026-07-05

**CLI version flag**

## v0.1.20 — 2026-07-04

**Snapshot receipts**

## v0.1.19 — 2026-07-04

**Expanded cross-repo HTTP-client detection**

## v0.1.18 — 2026-07-03

**TypeScript & Kotlin extractor accuracy improvements**

## v0.1.17 — 2026-07-03

**TypeScript monorepo aliases, Swift accuracy & Ruby on Rails graph**

## v0.1.16 — 2026-07-01

**C/C++ macro parsing & Ruby dynamic dispatch**

## v0.1.15 — 2026-06-29

**Diff tool, C support & extractor improvements**

## v0.1.14 — 2026-06-28

**PHP support**

## v0.1.13 — 2026-06-28

**Svelte support, shared MCP result helpers & snapshot refresh fix**

## v0.1.12 — 2026-06-27

**JS/JSX support, query_insights tool & doc fixes**

## v0.1.11 — 2026-06-26

**Unused route detection in cross-repo environments & extended testing**

## v0.1.10 — 2026-06-25

**Coverage insights, HTTP client extraction & extended testing**

## v0.1.9 — 2026-06-24

**Extraction pipeline performance pass**

## v0.1.8 — 2026-06-23

**Security patch — CVE-2026-27896**

## v0.1.7 — 2026-06-23

**Architectural smell detection**

## v0.1.6 — 2026-06-21

**Vue & Nuxt support, per-function complexity metadata & Python polyglot detection**

## v0.1.5 — 2026-06-19

**Adaptive TypeScript project detection & Python symbol indexing**

## v0.1.4 — 2026-06-18

**--explain flag & multi-language fixes**

## v0.1.3 — 2026-06-16

**C++, Java & Ruby tree-sitter rewrite**

## v0.1.2 — 2026-06-16

**Python tree-sitter rewrite**

## v0.1.1 — 2026-06-15

**TypeScript improvements, token economy & release tooling hardening**

## v0.1.0 — 2026-06-12

**First official release — Swift AST parser, HTTP client extraction & install script**

## v0.0.8

**Cross-repo resolution fixes & org migration**

## v0.0.7

**Graph of graphs & first-response latency**

## v0.0.6

**Rebrand to enola**

## v0.0.5

**Kotlin DI detection**

## v0.0.4

**OpenAPI integration**

## v0.0.3

**Ruby extractor & memory improvements**

## v0.0.2

**In-memory graph, query performance & Rails support**

## v0.0.1

**First public release**
