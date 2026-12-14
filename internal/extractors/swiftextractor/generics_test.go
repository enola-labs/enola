package swiftextractor

import (
	"slices"
	"testing"
)

// A value typed by a generic parameter is a value of its constraint: the
// parameter list's, a composition's first protocol, or a where clause's, of the
// function or of the enclosing type, the inner shadowing the outer.
func TestSwiftCallOnAGenericParameterBindsThroughItsConstraint(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/L.swift": `public protocol Store { func flush() -> Int }
public protocol Other {}
public struct A: Store { public func flush() -> Int { 1 } }
public struct B: Store { public func flush() -> Int { 2 } }
public struct Solo { public func flush() -> Int { 3 } }
func param<T: Store>(_ s: T) -> Int { s.flush() }
func composed<T: Store & Other>(_ s: T) -> Int { s.flush() }
func clause<T>(_ s: T) -> Int where T: Store { s.flush() }
final class Interceptor<Auth: Store> {
  let auth: Auth
  init(auth: Auth) { self.auth = auth }
  func adapt() -> Int { auth.flush() + self.auth.flush() }
  func shadow<Auth: Solo>(_ a: Auth) -> Int { a.flush() }
}
`,
	})
	for _, fn := range []string{"Sources/Lib.param", "Sources/Lib.composed", "Sources/Lib.clause", "Sources/Lib.Interceptor.adapt"} {
		if got := freeCallTargets(ff, fn); !slices.Equal(got, []string{"Sources/Lib.Store.flush"}) {
			t.Errorf("%s calls %v, want the requirement", fn, got)
		}
	}
	if got := freeCallTargets(ff, "Sources/Lib.Interceptor.shadow"); !slices.Equal(got, []string{"Sources/Lib.Solo.flush"}) {
		t.Errorf("shadow calls %v, want its own parameter's bound", got)
	}
}

// A static call on a generic parameter, `T.build()`, is a static call on a type
// conforming to its constraint and binds to the requirement, as a call on a value
// does. An unconstrained parameter binds nothing.
func TestSwiftStaticCallOnAGenericParameterBindsThroughItsConstraint(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/L.swift": `public protocol Maker { static func build() -> Int; static var shared: Maker { get } }
public struct A: Maker {
  public static func build() -> Int { 1 }
  public static var shared: Maker { A() }
}
public struct B: Maker {
  public static func build() -> Int { 2 }
  public static var shared: Maker { B() }
}
public struct Other { public static func build() -> Int { 3 } }
func param<T: Maker>(_: T.Type) -> Int { T.build() }
func clause<T>(_: T.Type) -> Int where T: Maker { T.build() }
struct Holder<M: Maker> { func run() -> Int { M.build() } }
func free<T>(_: T.Type) -> Int { T.build() }
`,
	})
	for _, fn := range []string{"Sources/Lib.param", "Sources/Lib.clause", "Sources/Lib.Holder.run"} {
		if got := freeCallTargets(ff, fn); !slices.Equal(got, []string{"Sources/Lib.Maker.build"}) {
			t.Errorf("%s calls %v, want the requirement", fn, got)
		}
	}
	if got := freeCallTargets(ff, "Sources/Lib.free"); len(got) != 0 {
		t.Errorf("free calls %v, want nothing for an unconstrained parameter", got)
	}
}

// A static call on a specialized generic type binds to the type's method however the
// grammar reads it: as a type (`Storage<Int>.first() + Storage<Int>.second()`), or as
// two comparisons, also for a name with a leading underscore
// (`_Storage<Element>.make()`). A real comparison of values calls nothing, and a
// framework type's static member binds no repository method of its name.
func TestSwiftStaticCallOnSpecializedGenericType(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Storage.swift": `
final class Storage<Element> {
    static func first() -> Int { 2 }
    static func second() -> Int { 3 }
}
final class _Storage<Element> {
    init() {}
    static func makeUnderscored() -> _Storage<Element> { _Storage<Element>() }
}
enum Outer { struct Box<T> { static func open() -> Int { 1 } } }
struct Numbers { static func repeating() -> Int { 0 } }
func sums() -> Int {
    return Storage<Int>.first() + 4 + Storage<Int>.second()
}
struct Deque<Element> {
    var underscored: _Storage<Element>
    init() { underscored = _Storage<Element>.makeUnderscored() }
}
func qualified() -> Int { Outer.Box<Int>.open() }
func compare(a: Int, b: Int, c: Int) -> Bool { a < b }
func framework() -> [Int] { Array<Int>.init(repeating: 0, count: 1) }
`,
	})
	if got := freeCallTargets(ff, "Sources/App.sums"); !slices.Contains(got, "Sources/App.Storage.first") || !slices.Contains(got, "Sources/App.Storage.second") {
		t.Errorf("sums calls %v, want Storage.first and Storage.second", got)
	}
	if got := freeCallTargets(ff, "Sources/App.Deque.init()"); !slices.Contains(got, "Sources/App._Storage.makeUnderscored") {
		t.Errorf("Deque.init calls %v, want _Storage.makeUnderscored", got)
	}
	if got := freeCallTargets(ff, "Sources/App.qualified"); !slices.Contains(got, "Sources/App.Outer.Box.open") {
		t.Errorf("qualified calls %v, want Outer.Box.open", got)
	}
	if got := freeCallTargets(ff, "Sources/App.compare"); len(got) != 0 {
		t.Errorf("compare calls %v, want nothing", got)
	}
	if got := freeCallTargets(ff, "Sources/App.framework"); slices.Contains(got, "Sources/App.Numbers.repeating") {
		t.Errorf("framework calls %v: Array's member is not the repository's", got)
	}
}
