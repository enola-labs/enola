# Swift — what enola extracts

Parsed with the [tree-sitter-swift](https://github.com/alex-pinkus/tree-sitter-swift)
grammar, vendored under
[`internal/extractors/swiftextractor/grammar/`](../../internal/extractors/swiftextractor/grammar/).
Detected by `Package.swift`, `.xcodeproj` or `.xcworkspace`.

Fixture: [`swift_sample`](../../internal/engine/testdata/repos/swift_sample/)

## At a glance

| You write | enola stores | Kind |
|---|---|---|
| an SPM target | a module with `spm_package`, `spm_target`, `module_role` | `module` |
| an SPM C target | one module with `language=c` and `spm_target`, its `include/` folded in | `module` |
| an Xcode framework target | a module with `xcode_target`, `xcode_type`, `module_role` | `module` |
| an Xcode app target | **several** modules, one per source directory | `module` |
| `class`, `struct`, `enum`, `protocol` | a symbol with `symbol_kind`, `final`, `enum` | `symbol` |
| a `struct` of stored properties with no method, subscript, operator or computed `body`, in its body or any extension | `data_holder`, which spares its package the "extract interfaces" advice | prop |
| a method | a symbol with `receiver`, `async`, `override` | `symbol` |
| a protocol's function requirement | a method symbol with `requirement=true`, `receiver` the protocol | `symbol` |
| `init(value:)` | a method symbol `Type.init(value:)` | `symbol` |
| `Box(value: 1)` | `instantiates` the type and `calls` the init its labels name | relations |
| `compute()` declared in an imported target | `calls` that target's function | relation |
| a C function called from Swift | `calls` the function in the imported C target | relation |
| `@_cdecl("x")`, or `@_silgen_name("x")` with a body | `framework_registered`, `c_symbol=x` | props |
| a call to a bodiless `@_silgen_name("x")` declaration | `calls` the function that exports `x` | relation |
| an operator function, a `@resultBuilder` type's `build…` methods, a type's `callAsFunction`, a `…StringInterpolation` type's `appendInterpolation` | `framework_registered` (the compiler enters them) | props |
| `.map(Self.normalise)`, `[f]`, `("label", f)` | `calls` the method, listed in `value_refs` | relation |
| `Digest(3)` where `Digest` is a function, not a type | `calls` the function, by the rule a lowercase call follows | relation |
| `clock()` inside a type whose stored property `clock` holds a closure | `calls` the property `Type.clock` | relation |
| `Lib.compute(1)`, `Swift.max(1, 2)` | `calls Sources/Lib.compute`; the module name is no callee | relation |
| `Config.make()`, `Self.make().describe()`, `DispatchQueue.main.async { … }` | `calls` the member (`Sources/App.Config.make`); a type at the root of the chain is named (`names Sources/App.Config`), not called, and `Self` or a framework type records no edge | relations |
| `Report.make()`, `.make()`, where `static func make() -> Report` (or `-> Self`, `-> Self?`, a `class func`) | `calls` the method and `instantiates Sources/App.Report`, as `Report()` does; a static method returning another type, an array or a `Result` of it is a call alone | relations |
| `@inlinable`, `@usableFromInline`, `@inline(…)`, `@_alwaysEmitIntoClient`, `@frozen`, `@_specialize` | `inlinable`, `usable_from_inline` + `abi_public`, `inline`, `always_emit_into_client`, `frozen`, `specialize` | props |
| a method that calls itself | `recursive_self=true`; not when the name is a local binding or nested function, or the call sits in a closure no synchronous iterator runs (`asyncAfter { self?.blink() }`) | props |
| loops | `loop_depth` counts nesting; an iterator in a `for` collection, an Optional's `map` (`x?.map`, `x.map { … } ?? d`), a `for` over an array literal and a literal `stride` (negative steps too) add none | props |
| loops through a function | an iterator method given a function in place of a closure is a loop: `xs.forEach(f)`, `xs.reduce(0, +)`, `xs.sorted(by: <)`, `xs.first(where: p)`, `xs.compactMap(\.x)`. `map` and `flatMap`, which Optional has too, count only in a chain that shows a sequence (`xs.map(String.init).joined()`, `xs.split(separator: ",").map(String.init)`); a call that builds the function (`r.map(const(x))`) and a labelled `reduce(into:action:)` are none | props |
| `URLSession.shared.data(for:)` | `io_direct=true` **and** a client route | props + `route` |
| a method that only *calls* one that does I/O | `performs_io=true`, transitively | props |
| `#if DEBUG` around a declaration | `conditional=true`, `condition=DEBUG` | props |
| `#if WITH_FAULTS` around an `import` | the dependency with `conditional=true`, `condition=WITH_FAULTS` | `dependency` |
| a call made only inside `#if WITH_FAULTS` | the call listed in `conditional_calls`, its condition in `conditional_call_conditions` | props |
| a `TargetType`-style endpoint enum | one client route per case, at the composed path | `route` |
| in an app, a SwiftUI `App`, `View` or `Scene`, an `ObservableObject` or `@Observable` view model, a UIKit view controller or view | `ios_component` (`swiftui_app`, `swiftui_view`, `viewmodel`, `viewcontroller`, ...) and `framework` | props |
| in an app, `API.Request(urlPathComponent: "orders/\(id)", method: .delete)` through a request wrapper | a client route at the call site | `route` |
| `import OtherTarget` | a dependency with `spm=true` and the manifest that declares it (`manifest`, `manifest_line`) | `dependency` |
| a dependency `Package.swift` declares and no file of the target imports | the same, with `declared_only=true` | `dependency` |

## Modules — SPM targets and the Xcode app-target problem

```
module ./Sources/CoreKit    props: spm_package=CoreKit, spm_target=CoreKit, module_role=production
module Tests/CoreKitTests   props: spm_package=CoreKit, spm_target=CoreKitTests, module_role=test
dependency Tests/CoreKitTests -> ./Sources/CoreKit
           props: source=internal, spm=true, manifest=Package.swift
```

`module_role` separates production from test targets, so a test target's imports do not
count as production coupling.
A library target whose name says it supports tests (ending in `Testing`, `TestHelpers`,
`TestSupport` or `TestUtils`, as `VaporTesting` or `LibTestSupport`) is `module_role=test`
too, wherever the manifest puts its directory, and dead-code analysis reads every file of a
test-role target as test code. So is a library target that no declared product exports and
that only test code depends on, whatever its name. A manifest that declares no products, or
builds its products in code, infers nothing: such a library stays production, and when only
the tests calling it keep its code alive, it reads as test-only.

An `import` that `Package.swift` also declares is one dependency fact, filed at the import.
A dependency the manifest declares and no file of the target imports is kept, since the
build still orders and links the targets, and carries `declared_only=true`. The graph
derives a dependency's source module from its file, so such a fact is filed in a source
file of the depending target, with no line; `manifest` and `manifest_line` name where it
is declared.

A **C target** is one module, `language=c` with `spm_target`: its `include/` directory is
the module's interface, not a module of its own, so a function its header declares and its
`.c` file defines is one symbol. A **plugin** target lives in `Plugins/<name>`.

An **Xcode app target** is the awkward case: a whole iOS app is often one target, which
would collapse the entire application into a single module and make every architectural
question about it unanswerable. App and app-extension targets declared in an XcodeGen
project are therefore subdivided into **one module per source directory**, with
intra-target type references contributing coupling between them. Frameworks and SPM
packages stay whole, because there the target boundary is already the architecture.

Targets are read from an XcodeGen `project.yml` when there is one, and otherwise from the
Xcode projects themselves: every `<Name>.xcodeproj/project.pbxproj` in the repository, and
those a `.xcworkspace` names. A native target's product type, the files of its Sources
build phase, its synchronized folders (Xcode 16, less their membership exceptions), its
target and Swift package dependencies, and its module name (a literal `PRODUCT_MODULE_NAME`
or `PRODUCT_NAME`, else the target's name) give the same modules and dependencies
`project.yml` does. A target on a folder a `Package.swift` declares stays the package's,
and a test bundle none of whose files is indexed is left out, as a SwiftPM test target is.

A **Tuist** project is described in Swift, usually through helpers the project writes,
so its targets are read from the layout Xcode encourages instead: a folder beside a
`Project.swift` is a target when its name is a module some Swift file imports
(production, carrying `xcode_target`), ends in `Tests` (test), or ends in `Demo`,
`DemoApp` or `DemoApplication` (tooling). Every folder of a project that is itself a
test bundle is test code. `import Name` then resolves to the target's folder; a name two
folders share stays unresolved. Manifests, `Tuist/` helpers and Xcode file templates are
tooling.

```
Features/Orders/Project.swift
Features/Orders/OrdersContract/…         module  props: xcode_target=OrdersContract, module_role=production
Features/Orders/OrdersImplementation/…   module  props: xcode_target=OrdersImplementation, module_role=production
Features/Orders/OrdersTests/…            module  props: module_role=test
```

An import names its module past attributes and an import kind: `@testable import X` and
`import enum X.Route` both import X.

An app is a repository with an Info.plist or an asset catalog in its top three
directory levels, or whose `project.yml` or `.xcodeproj` declares an application target.
An app whose Info.plist is generated and that has no asset catalog is still one; a
command-line tool target is not.

## Symbols

```
symbol …CoreKit.FeedService            props: symbol_kind=class, final=true,
                                              signature="let baseURL: URL\nfunc fetchFeed() async throws -> Data\n…"
symbol …CoreKit.FeedService.fetchFeed  props: async=true, io_direct=true, performs_io=true, receiver=FeedService
symbol …CoreKit.FeedService.loadFeed   props: async=true, performs_io=true, receiver=FeedService
symbol …CoreKit.TreeWalker.walk        props: recursive_self=true, cyclomatic=2
symbol …CoreKit.SelectableCell.setSelected  props: override=true
symbol …CoreKit.Gate                   props: conditional=true, final=true
```

### `io_direct` versus `performs_io`

```swift
func fetchFeed() async throws -> Data {
    let (data, _) = try await URLSession.shared.data(for: request)   // io_direct
}

func loadFeed() async throws -> Data {
    return try await fetchFeed()                                     // performs_io, transitively
}
```

`io_direct` means this function itself invokes a network primitive. `performs_io` is
propagated up the call graph, so a caller three hops from `URLSession` still reports that
it reaches the network. That is the difference between "this function does I/O" and "this
function is on an I/O path", and only the second answers *is it safe to call this in a
loop?*

Building a `URLRequest` sends nothing and is neither. Loading one in a web view
(`webView.load(request)`) is a network call.

## Routes — endpoint enums with a protocol-extension prefix

The version prefix is not in the enum. It is a default implementation on the protocol, in
a different declaration:

```swift
protocol APIEndpoint {
    var urlPrefixComponent: String { get }
    var urlPathComponent: String { get }
    var method: HTTPMethod { get }
}

extension APIEndpoint {
    var urlPrefixComponent: String { "v2" }      // repo-wide default
}

enum ReportsEndpoint: APIEndpoint {              // declares no prefix of its own
    case list
    case send([String: Any])
}

extension ReportsEndpoint {
    var urlPathComponent: String {
        switch self { case .list: return "reports.json"; case .send: return "reports.json" }
    }
    var method: HTTPMethod {
        switch self { case .list: return .get; case .send: return .post }
    }
}
```

Every case inherits `"v2"`, so the client routes are `v2/reports.json` for `GET` and for
`POST` — composed across a protocol extension that may be three files away. The default
is read from whichever file declares the `urlPrefixComponent` requirement, so an app whose
Info.plist is generated and that has no asset catalog, or a networking Swift package, gets
it too. The verb is read whether `method` returns an enum case (`.post`), a string
(`"POST"` or `"post"`) or a raw-value initializer (`HTTPMethod(rawValue: "POST")`), per
case or as one value for every case. A direct `URLSession` call is picked up too:

```
route  feed/items   Sources/CoreKit/Networking.swift:17
       props: role=client, framework=urlsession, source=urlsession, method=GET, api=Networking
```

This is the iOS half of *if I change this endpoint, which screens break?* — the mobile
client's call has to reach the backend route, and it only does if the prefix was resolved.

## Routes — a request base class

An app's own request type takes the path as `endpoint: String` and the verb as a
`method:` with a default. A type whose initializer has that shape is a request base,
whatever it is called, and every request made through it is a client route at the code
making it:

```swift
open class Request<T> {
    init(endpoint: String, method: HTTPMethod = .get, params: Params = [:]) { … }
}

final class Follow: Request<Empty> {
    init(id: Int) { super.init(endpoint: "users/\(id)/follow", method: .post) }
}

static var settings: Request<Settings> { .init(endpoint: "settings") }

let endpoint = Paths.normalize("/api/v1/items")      // generated client
return Request(host: .gateway, endpoint: endpoint, gatewayEndpointPrefix: "/catalogue")
```

```
route  users/{}/follow       POST   caller=…Follow.init
route  settings              GET    caller=…settings
route  catalogue/api/v1/items GET   caller=…ItemsAPI.listRoute
```

The `method:` default and the verb passed for it may be written as an enum case, a string
or a raw-value initializer, as in an endpoint enum.

The endpoint is read from a literal, a call whose only argument is one, or a local bound
to either earlier in the file; a literal `gatewayEndpointPrefix:` is joined in. A path
held in a property set elsewhere stays `{}`.

## Calls across targets, into C and through protocols

A bare call binds to the function the file can see by the rule a type name follows: its
own module first, then the targets its module imports, then what those re-export. A name
two visible targets declare stays unbound rather than guessed.

```swift
import Lib                  // Lib declares compute(); App's run() calls Sources/Lib.compute
import CShim                // a SwiftPM C target; shim_flush() calls Sources/CShim.shim_flush
```

A call on a value typed by a protocol, written `Store`, `some Store`, `any Store` or
`(any Store)?`, binds to the requirement `Store.flush`, however many types conform. Which
implementation runs is decided at run time, and the conformer may sit in a target the
caller does not import, so the graph does not guess it. `impact`, `traverse`, `find_path`
and flows cross from the requirement to every implementation, so `impact` on
`DiskStore.flush` lists the callers that reach it through `Store`. A
conformance names the protocol's declaration (`implements Sources/Lib.Store`); a framework
protocol stays as written. A requirement a protocol extension implements by default is that
implementation's symbol. Dead-code analysis does not report a requirement on its own, as it
does not report an override.
A conformance also names the nested types that witness the protocol's associated types
(`typealias Value = Int`), including those declared on a protocol it refines, at any depth.

`Box(value: 1)` instantiates `Box` and calls `Box.init(value:)`: the init whose labels the
call writes, else the type's only init when the call leaves out only labels it may (a
defaulted parameter, a trailing closure). `String(x)` does not call an extension's
`init(urlQueryFragmentValue:)`. `Box.init(value: 1)` and an implicit `.init(value:)`
whose type the context states do the same, and so does a static factory written that way
(`paint(.pulsing(4))`). The context states it through:

- a return type or a property's annotation;
- a function's parameter, labelled or not;
- an init's parameter, `Window(pane: .make())`: the init the call's labels pick, or, for a
  type that declares none, the memberwise init, whose parameter is the stored property of
  that label;
- an enum case's associated value, `.orphan(referencedBy: .make())` or `.lone(.make())`,
  the case written implicitly or with its type;
- an array's element type: an element of a literal assigned to a `[T]` or `Array<T>`
  annotation, local or stored property, and the value passed to `append` or `insert` on
  one, or added with `+= [ … ]`.

`self.init(…)` calls the enclosing type's init and `super.init(…)` the superclass's. A type
with no declared init (a memberwise one) or a framework type keeps the `instantiates` edge
alone.

`super.save()` calls the `save` of the nearest superclass that declares it, in an extension
or in its body, then of a protocol extension a superclass conforms to. The class's own
override and the protocols it adds itself are no part of `super`. Where the superclass is
a framework's, the name goes to the `unresolved_super` prop instead of an edge.

A local or stored property with no annotation has the type it is constructed from, with or
without type arguments: after `let box = Box<Int>(value: 1)` a call on `box` binds to
`Box`'s method. When no Swift source declares the type (`NSCache<NSString, AnyObject>()`),
the call is a framework call and binds to no class or struct member of the same name. So is
a call on a `let` read from a chain rooted at such a type: after
`let center = NotificationCenter.default`, `center.addObserver(…)` is
`NotificationCenter.default.addObserver(…)` written out. A `var`, which may hold another
value later, is not followed this way.

A bare call of a parameter, closure parameter or local, `completion()`, calls the value and
records no call. The binding is read lexically: in `guard let retrier = retrier(for: r)` the
call is the function's, and a parameter binds its internal name, not its argument label.

A value typed by a generic parameter is a value of its constraint: in
`func f<T: Store>(_ s: T)`, `where T: Store`, or a stored property of
`class Interceptor<A: Store>`, a call on it binds as a call on `Store` does. A static call
on the parameter itself, `T.build()`, binds the same way, to the requirement `Store.build`.

## Calls into Kotlin

A call on a Kotlin file's facade, `Main_iosKt.MainViewController()`, binds to the Kotlin
function when the file imports the Kotlin Multiplatform framework that exports it. The rule
is in [Kotlin](kotlin.md#functions-exported-to-swift).

## Metal functions

```swift
library.makeFunction(name: "scale_values")            // makeScaler names Sources/Lib.scale_values
ShaderLibrary.bundle(.module).ripple(.float(t))       // names the stitchable ripple
Operation(fragmentFunctionName: "sepia")              // names sepia, if the init passes it on
```

A symbol that gives a [Metal](cpp.md#metal) function's name to `makeFunction(name:)`,
`ShaderFunction(library:name:)` or `ShaderLibrary` records it in `metal_functions`, and a
`names` edge joins it to the function, so `impact` on a kernel reaches the Swift code that
loads it. A name binds to the one function of that name in the symbol's module, or else in
the repository; with several, or none, there is no edge.

The name may pass through parameters on the way: a function, an init, `super.init`, or a
shader library of one's own (`subscript(dynamicMember:)` over `ShaderLibrary`). The edge
starts where the literal is written. A string that only equals a kernel's name, in no call
that reaches Metal, is no link.

## Attributes

```swift
@frozen public struct Pair {                       // frozen=true
  @inlinable public func sum() -> Int { add(a, b) } // inlinable=true
}
@usableFromInline func add(_ x: Int, _ y: Int)     // usable_from_inline=true, abi_public=true, exported=false
@inline(never) public func cold()                  // inline=never
@_specialize(where T == Int) func twice<T>(_ x: T) // specialize=["T == Int"]
```

`abi_public` marks a declaration that is internal in source and part of the module's
binary interface; `exported-surface` counts it. These record what the source states.
Which calls the optimizer inlines depends on the build configuration, which enola does not
evaluate.

## What is deliberately not extracted

- **Runtime-composed URLs.** A path assembled from a computed property with no literal
  binding is not guessed.
- **Objective-C interop.** Bridged call sites are not traced, and a Swift call into an
  Objective-C target is not bound (a C target's is). A `#selector` operand is recorded as
  a use of the method it names.
- **Metal names composed at run time.** A name built by interpolation, stored in a property
  first, or chosen by an expression (`name ?? fallback`) is not followed to its shader.
- **Unmatched initializer labels.** A construction whose labels match none of a type's
  several inits (a defaulted parameter left out, a trailing closure) keeps the
  `instantiates` edge alone. `Outer.Inner.init(…)` binds the rooted type, not the init.
- **Dead code matches unresolved calls by name.** A call the extractor cannot bind keeps
  its bare name (`addObserver`), and the dead-code detector counts it as a use of every
  repository member of that name, and of the types declaring one, as for .NET. Unused code
  that shares a name with such a call is not reported. The extractor binds or drops what
  it can (framework values above, calls of locals), so fewer names stay bare.
- **Non-function requirements.** A protocol's property, subscript and init requirements are
  not symbols.
- **Xcode build settings.** `.xcconfig` files are not read; a module name built from
  variables falls back to the target's name.
- **`#if` branches** are all parsed; enola does not evaluate build configurations, but the
  affected declarations and imports carry `conditional=true` and the condition as
  written (`!WITH_FAULTS && DEBUG` for an `#elseif`), so you can tell. A call is labelled
  on the calling function instead, which carries no `conditional` itself: the callee in
  `conditional_calls`, its condition in `conditional_call_conditions`. A call counts as
  conditional only when every call of that name in the function sits inside a block. A
  constraint breach on such an edge names the condition.

---

Measured on real Swift repositories: [BENCHMARKS.md](../BENCHMARKS.md).
