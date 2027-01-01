# Kotlin — what enola extracts

Parsed with tree-sitter. Detected by `build.gradle.kts` / `build.gradle` with Kotlin or
Android. Gradle alone is not enough to pick the Java extractor instead — the build file
has to say which.

Fixture: [`kotlin_sample`](../../internal/engine/testdata/repos/kotlin_sample/)

## At a glance

| You write | enola stores | Kind |
|---|---|---|
| a Gradle module / source directory | one module with `module_role` | `module` |
| `class`, `interface`, `object` | a symbol with `symbol_kind` | `symbol` |
| `: Base<T>()`, `: Listener<T>`, `by` delegation | an `implements` edge to the type, never to its type argument | `symbol` |
| `data class` | `data_class=true` | props |
| `override fun` | `override=true` | props |
| a function that calls itself | `recursive_self=true` | props |
| `@GET("…")` or `@GET(value = "…")` on a Retrofit interface | a client route | `route` |
| `@Entity` / `@Dao` (Room) | a storage entity and a DAO | `storage` |
| a `@Query`/`@Insert` DAO method | `io_direct=true`, `performs_io=true` | props |
| `@Module` / `@Component` / `@Binds` (Dagger, Hilt) | `di_module`, `di_component`, `di_provider` | props |
| `@HiltViewModel`, repositories, … | `android_component=…`, `framework=android` | props |

## Supertypes

```kotlin
class Screen : Base<State>(), Holder.Listener<State>      // implements Base and Holder.Listener
class Cached(inner: Store<State>) : Store<State> by inner  // implements Store
```

A supertype is the type written: annotations before it and type arguments after it are
read as uses of their own types. A nested type is looked up inside the type its path
starts with, and a supertype written by a `typealias` is the type the alias stands for. A
function type has no name and draws no edge. A path that starts with a package
(`com.acme.Base`) keeps its simple name and is not bound.

The declared type of a property, a parameter or a return follows the same rule: a
`List<Item>` is not an `Item`. What a class is injected with is the exception: a
`Provider`, a `Lazy` or a multibound collection hands over what it holds, and a library's
generic type (`DataStore<Settings>`) hands over both.

## Calls on a typed receiver

A call on a receiver is recorded by its bare member name, and beside it as an edge to the
method where the receiver's type is plain from the source: a declared type, a construction
(`Svc().run()`), a cast, a member of a typed value (`h.inner.run()`, `Holder.DEFAULT.run()`,
an enum entry), a top-level property of the package or an imported one, what a declared
function returns, `a ?: b` and `if`/`else` when both sides have one type, the variable of a
`for` over a `List<Svc>` or another collection, `xs[i]` on one, and the parameter of `let`,
`also` and `use`. A local, a lambda parameter or a member of the same name comes before a
top-level property, whether or not its type is known. The parameter of any other lambda
(`xs.forEach { it.run() }`) keeps the bare name only.

## Classes named by their qualified name

A class a `META-INF` file registers has that file as its caller, as in
[Java](java.md#registration-files-a-caller-that-is-not-code). A string literal that is
exactly the qualified name of a class the repository declares
(`Class.forName("com.acme.MainActivity")`) is a `names` edge to it, under the same limits.

## Retrofit — the client half of a mobile-to-backend edge

Both argument forms are read. Kotlin lets any single-argument annotation be written
with its argument named, and real Android codebases mix the two freely — matching only
the positional form once yielded *zero* routes for an entire application, and a
Retrofit interface with no routes contributes no mobile-to-backend edges at all.

```kotlin
interface ApiService {
    @GET("/api/users/active")
    suspend fun getActiveUsers(): Response<List<User>>      // line 19

    @POST("auth/login")
    suspend fun login(@Body body: LoginRequest): Response<Token>   // line 22

    @GET(value = "topics")                                         // named argument
    suspend fun topics(): Response<List<Topic>>
}
```

```
route  /api/users/active   ApiService.kt:19
       props: role=client, framework=retrofit, source=retrofit, method=GET, api=ApiService
route  auth/login          ApiService.kt:22
       props: role=client, framework=retrofit, source=retrofit, method=POST, api=ApiService
route  topics               ApiService.kt:25
       props: role=client, framework=retrofit, source=retrofit, method=GET, api=ApiService

symbol …ApiService.getActiveUsers   props: io_direct=true, performs_io=true, receiver=ApiService
```

Note that `auth/login` is stored **without** a leading slash, exactly as written. Retrofit
resolves relative paths against the base URL of the Retrofit instance that creates the
interface, so `@GET("products")` under `.baseUrl("https://host/api/v1/")` requests
`/api/v1/products`. enola joins that path when it can read it with certainty:

```kotlin
val api = Retrofit.Builder()
    .baseUrl(BuildConfig.API_BASE_URL)   // buildConfigField("String", "API_BASE_URL", "\"https://host/api/v1/\"")
    .build()
    .create(ApiService::class.java)
```

```
route  /api/users/active   ApiService.kt:19    (a leading slash replaces the base path)
route  /api/v1/auth/login  ApiService.kt:22
route  /api/v1/topics      ApiService.kt:25
```

The builder is tied to the interface named in `.create(X::class.java)` or `.create<X>()`,
directly on the chain or on the property the built instance is kept in. A builder written
in Java counts the same (`new Retrofit.Builder()`, `.create(X.class)`, a variable
the built instance is kept in), whichever language the interface is in. The base URL is
read from a string literal, a `const val` or a Java `final String` holding one, or a
`BuildConfig` field set by a literal `buildConfigField` in the module's
`build.gradle.kts` or `build.gradle`. A field
set per build type or flavor counts only when every value has the same path. A function
parameter counts by its default only when the function has callers in the repository and
none of them passes that argument; with no visible caller, a DI framework or reflection
supplies the value.

Otherwise the path is stored as written: when the base URL is computed, when two builders
create the interface with different paths, when the base path does not end in `/`
(Retrofit rejects it), and when the base URL is a host alone (`auth/login` is then what
it is). Matching reconciles a relative path of two or more segments with the server's by
suffix; a single-segment one matches exactly only, so it reaches a backend under a
version prefix only through a base path enola could read. Inventing a prefix would
produce a confident edge to the wrong route.

A base URL read this way also names the host of every call on the interface that does
not name its own, a leading-slash path included, so those routes are tagged
`external: true` with that `host`, exactly as a full URL in the annotation is, a host
alone included. The name is not changed. A call that no loaded repository serves is
then counted as external rather than as an unresolved blind spot; one that a loaded
service does serve still matches it, since the host may be that service. No tag when the
base URL cannot be read, when the builders creating the interface name different hosts
(build types or flavors on a debug and a release host, say), or on a path starting with
a template enola could not read, which may hold a URL of its own.

## Room — storage with its DAO

```
storage  ….UserEntity   UserDao.kt:10   props: framework=room, storage_kind=entity
storage  ….UserDao      UserDao.kt:16   props: framework=room, storage_kind=dao
symbol   ….UserDao.getAll  props: io_direct=true, performs_io=true
```

The entity and the DAO are separate facts because they answer different questions: *what
tables does this app have* and *what code touches them*. `io_direct` on the DAO method
means an N+1 finding on a caller is about real database round-trips.

## Dependency injection

```
symbol ….NetworkModule                 props: di_module=true, android_component=di_module, framework=android
symbol ….NetworkModule.bindUserRepository  props: di_provider=true
symbol ….AppComponent                  props: di_component=true, framework=android
symbol ….UserRepository                props: android_component=repository
```

As in [Java](java.md#dependency-injection-which-is-where-callers-disappear), the point is
that a `@Binds` provider has no direct caller. Marking it as wiring rather than dead code
is the difference between a useful dead-code report and one nobody reads.

## Methods Spring calls

Listeners, scheduled methods, message handlers, exception handlers and advice are read
as in [Java](java.md#methods-spring-calls), annotation classes that carry an entry
annotation included. A stereotype counts only when it is imported from
`org.springframework`.

## Kafka topics

`@KafkaListener(topics = ["orders"])`, `template.send(Topics.ORDERS, …)`,
`ProducerRecord("orders", …)` and `consumer.subscribe(listOf("orders"))` are read by the rules
of [Java](java.md#kafka-topics), with Kafka Streams and Spring properties
(`"\${orders.topic}"`), string templates over constants included, and inside `use`,
`also`, `let`, `apply` and `run` on a consumer.

## Loops and recursion

```
symbol ….HomeViewModel.updateItem  props: loop_count=1, loop_depth=1, scaling_loop_depth=0,
                                          calls_in_loop=[….HomeViewModel.updateItem],
                                          calls_in_scaling_loop=[]
symbol ….fib                       props: recursive_self=true, cyclomatic=2
```

Same model as the other languages: a bounded loop records its calls but leaves the scaling
set empty, and self-recursion is marked rather than reported as a cycle.

A call that passes an argument by a name the function does not declare is another
function, so it is not recursion. That is every Gradle convention plugin: `apply(plugin =
"…")` inside `apply(target: Project)` is `Project.apply`.

The shared loop rules, including inner loops reached through the outer element (`for (dep
in config.dependencies)`), are in [the index](README.md#loops-what-counts-as-nesting).

## Compose and Android components

Composable functions, ViewModels, repositories and Hilt entry points are tagged with
`android_component` so a UI-layer question (*which screens read this repository?*) can be
answered by filtering rather than by guessing from file paths.

## Functions exported to Swift

```kotlin
// shared/src/iosMain/kotlin/app/main.ios.kt, in a module that builds the framework "shared"
fun MainViewController() = ComposeUIViewController { App() }
```

```swift
import shared
Main_iosKt.MainViewController()     // calls shared/src/iosMain/kotlin/app.MainViewController
```

A Kotlin Multiplatform module that builds an Apple framework exports the top-level
functions of its Apple source sets to Swift, as members of a class named after the file.
Each such function carries `kmp_framework` and `kotlin_facade`. A Swift call binds when the
Swift file imports that framework and exactly one function qualifies, including a name
Kotlin/Native prefixes with `do` (`initApp` is `doInitApp`). `impact` on the Kotlin function
then reaches the Swift code that calls it.

Not bound: classes and members, a framework the Swift file does not import, and a member
two functions share.

## What is deliberately not extracted

- **KSP / kapt generated sources.** `**/generated/**` and `build/` are ignored by default;
  a Room DAO implementation or a Hilt component generated at build time is not indexed.
  The annotated declaration is what carries the meaning.
- **Imports of generated code.** `import ….R`, `import ….BuildConfig` and an import from
  an undeclared lowercase sub-package (View Binding's `….databinding.HomeBinding`) stay
  external dependencies. They name a Gradle module's namespace, which often no source file
  declares, and resolving them to the nearest declared package made every feature module
  import the application package.
- **Non-literal Retrofit paths.** `@GET(pathConstant)` is not resolved.
- **Kotlin multiplatform expect/actual pairing** across source sets.
- **Extension-function dispatch** resolves to the declared extension, not to receivers.

---

Measured on real Kotlin repositories: [BENCHMARKS.md](../BENCHMARKS.md).
