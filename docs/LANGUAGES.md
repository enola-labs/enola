# Supported languages

Nothing here is a setting. enola looks for the markers below and runs whatever it finds, so a repository that is two languages is indexed as two languages without being told - and a language you don't see listed is a gap worth [reporting](https://github.com/enola-labs/enola/issues), not a verdict on whether enola is for you.

| Language   | Detected by |
|------------|-------------|
| Go         | `go.mod` or any `.go` source (gorilla/mux, chi and gin route composition / gRPC clients / Kafka topics / SQL tables / CLI commands and MCP tools aware) |
| Java       | `pom.xml` (Maven) or `.java` sources (Spring routes / JPA / RestTemplate and Feign clients / Lombok, Dagger and Hilt DI / Dubbo SPI / MyBatis mappers aware) |
| JavaScript | the TypeScript markers below, or a repository with more JavaScript of its own than any other one language (parsed by the TypeScript extractor) |
| TypeScript | `tsconfig.json` / `package.json` with TypeScript (Express, Fastify, Koa, Hono, NestJS and InversifyJS server routes; Next.js, React Router, React Navigation & monorepo aware; Express sub-router mounts composed across files; Prisma / TypeORM / Drizzle storage; KafkaJS, node-rdkafka, kafka-node and BullMQ topics) |
| Vue        | `package.json` with `vue` dependency (Nuxt / Vue Router / Composition API aware) |
| Svelte     | `package.json` with `svelte` dependency (SvelteKit routing / `$lib` alias aware) |
| Ember      | `package.json` with `ember-source` dependency (`.gts`/`.gjs` template tags, `.hbs` templates, router map, ember-data) |
| Angular    | `package.json` with `@angular/core`, or an `angular.json` (component/directive/pipe/service/module roles; constructor and `inject()` DI; `.html` and inline templates in both the `*ngIf` and the `@if` dialect; router paths composed across lazy `loadChildren`; NgModule and standalone composition; `HttpClient` call sites; Nx/`angular.json` project boundaries) |
| Python     | `pyproject.toml`, `requirements.txt`, `setup.py`, … or any `.py` source (FastAPI / Starlette / Flask / Flask-AppBuilder / Django routes; SQLAlchemy and Django models; requests / httpx / aiohttp clients; gRPC stubs; Celery tasks; click and typer commands; handlers named in YAML, INI and Dockerfile configuration; YAML workflow contracts that run other contracts by name, and the message topics contracts subscribe to and publish; Jupyter notebooks) |
| Kotlin     | `build.gradle(.kts)` with Kotlin/Android, or any `.kt`/`.kts` source (Compose / Hilt / Dagger / Metro / Anvil / Room / Retrofit aware; Ktor modules named in configuration; servlet registrations as routes; Kotlin Multiplatform exports to Swift) |
| Swift      | `Package.swift`, `.xcodeproj`, `.xcworkspace` (targets from `Package.swift`, XcodeGen `project.yml`, a Tuist layout, or the Xcode project and workspace themselves; SwiftPM C targets; SwiftUI / UIKit aware) |
| Dart / Flutter | `pubspec.yaml` (root or up to 4 levels deep), or any non-generated `.dart` source (pub packages as modules; go_router / auto_route / core `routes:` navigation; `http`, `dio`, retrofit & chopper clients; drift / isar / hive / objectbox / floor / Firestore storage; generated `.g.dart`, `.freezed.dart`, `.mocks.dart` skipped) |
| Ruby       | `Gemfile`, any loose `.rb`/`.rake`, or a Rails **engine** (`config/routes.rb` beside `lib/**/engine.rb`) — Rails routes across every engine and plugin route file, `mount` composed into the mounted engine's own routes, controller actions resolved from `resources`; **Grape** APIs found by transitive inheritance with mount prefixes composed across files; ActiveRecord / Sequel / Packwerk aware |
| Rust       | `Cargo.toml` (workspace or single crate; crate/module/`impl`/trait aware; Axum route DSL and `#[utoipa::path]` aware; Diesel queries read as I/O) |
| Scala      | an sbt/Mill/Maven/Gradle build naming Scala, or any `.scala` source (Play `conf/routes`, Pekko/Akka HTTP, http4s and Scalatra routes; Slick storage; sttp clients; `for … yield` read as a bind, not a loop) |
| C / C++    | `.c`/`.h` (tree-sitter-c) or `.cpp`/`.hpp`/… (tree-sitter-cpp), or `CMakeLists.txt`/`Makefile` + header (per-fact `language`, header/source method merging, namespaces, templates) |
| Metal      | any `.metal` source (functions with their stage, types, includes and the calls between them; Metal headers; host names; linked to the Swift code that loads a function by name; parsed by the C / C++ extractor) |
| .NET       | `.sln`/`.slnx`/`.csproj`/`.fsproj`/`.vbproj`, or any `.cs`/`.vb`/`.fs`/`.razor`/`.cshtml`/`.xaml` source (C#, VB.NET, F#, Razor/Blazor, XAML; MSBuild `ProjectReference` as the assembly graph; ASP.NET Core attribute, minimal-API and conventional routing; EF Core/Dapper storage; `HttpClient`/Refit clients; `partial` types merged across files and languages) |
| PHP        | `composer.json`, WordPress markers, or any `.php` source (WordPress / Laravel / Symfony / Nextcloud route + outbound HTTP-client aware; Laravel route files composed under what loads them; Eloquent models and relations; instance calls resolved through declared types) |
| Terraform / HCL | any `.tf`/`.hcl` file (blocks as Terraform addresses; prefixed and declared-set bare references; local module sources draw directory dependencies) |
| Ansible    | `ansible.cfg` or a role directory (`roles/<name>/tasks/` and the like) (plays → roles by name; `include_role`/`import_role`; templates counted, never rendered) |
| Helm       | a `Chart.yaml` (charts, subcharts and dependencies; named templates and the `include`/`template` calls between them; resources by template file; CRDs; values as symbols read through `.Values`, so an unread value is dead code; nothing rendered) |
| Kubernetes | a kustomization, or YAML under a manifests directory or named for a kind (objects as symbols; selectors, backends, mounted ConfigMaps/Secrets/claims, service accounts, role bindings and scaler targets as edges; kustomizations as builds with their patches and generators; env and ConfigMap addresses of Services; workloads joined to the code skaffold builds them from; Argo CD Applications with their destination, project, source and chart, and the image, replicas, resources, env and addresses their remote chart's values files state, each address an edge to the Application serving it; nothing rendered) |
| AsyncAPI   | any AsyncAPI 2.x/3.x YAML or JSON spec (channels and producer/consumer operations → messaging topics; local `$ref` and payload-schema identity) |
| dbt        | a `dbt_project.yml`: models and snapshots → symbols `<project>.<model>` (framework roots) with `depends_on` edges from `ref()`/`source()`; `sources:` tables → `storage` facts named `<source>.<table>`; model descriptions → docs |
| LookML     | `.lkml`/`.lookml`: views → symbols `lookml.<view>` depending on the table they read (joined to the dbt model that builds it); explores → `lookml.<model>.<explore>` depending on their views; all framework roots |
| Avro       | `.avdl` IDL and `.avsc` JSON: named types → symbols `avro.<namespace>.<name>` with `depends_on` edges to the types their fields use; records name their full name, joining a topic of that name |
| Rego       | `.rego` policies (tests excluded): rules → symbols `<package>.<rule>` (framework roots) with `depends_on` edges to the rules they reference locally, through `data.` paths and through import aliases |
| Vespa      | any Vespa schema definition (`.sd`): each `document` type → a `storage` fact (`storage_kind: document_type`, `engine: vespa`), with the types it inherits; YQL `select … from <type>` in code reaches the same node |
| OpenAPI    | any spec with an `openapi:` / `swagger:` key |
| gRPC       | any `.proto` file (proto services → routes; TypeScript gRPC-web client calls detected) |
| GraphQL    | graphql-ruby root types (server) + gql tags, `.graphql` operation documents and Ruby operation strings (clients); operation documents activate detection without a TypeScript root |

Framework- and platform-specific detection for each language is described in **[ARCHITECTURE.md → Supported languages](../ARCHITECTURE.md#supported-languages)**.

> Python, Ruby, PHP, Rust and Dart are parsed with tree-sitter and contribute call and dependency edges to the graph, so `traverse`, `find_path`, and `impact_analysis` reach into them - not just modules and routes.
