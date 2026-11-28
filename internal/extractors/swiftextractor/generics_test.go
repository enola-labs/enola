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
