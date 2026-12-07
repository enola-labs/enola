package swiftextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// callsOf returns the calls targets of the one symbol whose name starts with prefix.
func callsOf(t *testing.T, ff []facts.Fact, prefix string) []string {
	t.Helper()
	var names []string
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && strings.HasPrefix(f.Name, prefix) {
			names = append(names, f.Name)
		}
	}
	if len(names) != 1 {
		t.Fatalf("symbols named %s*: %v, want one", prefix, names)
	}
	return freeCallTargets(ff, names[0])
}

// A call on a stored property declared in the type's own body, made from an
// extension in another file, takes the property's stated type; a generic
// parameter's is the bound the extension's where clause gives it (`:` or `==`),
// else the declaration's. A bound to a framework type leaves the call unbound
// where only project structs declare the name, not bound back to the caller.
func TestSwiftCallOnAPropertyDeclaredOutsideTheExtensionTakesItsType(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/Wrapper.swift": `public struct Wrapper<Base> {
  public private(set) var type: Base
  public init(_ type: Base) { self.type = type }
}
public protocol Wrappable {
  associatedtype Base
  var wrapped: Wrapper<Base> { get }
}
public protocol Store { func flush() -> Int }
public struct A: Store { public func flush() -> Int { 1 } }
public struct B: Store { public func flush() -> Int { 2 } }
public struct Solo { public func flush() -> Int { 3 } }
public struct Holder { let store: Solo }
`,
		"Sources/Lib/Uses.swift": `import Foundation
extension Bundle: Wrappable {}
extension Wrapper where Base: Bundle {
  public func paths(forResourcesOfTypes types: [String]) -> [String] {
    Array(Set(types.flatMap { type.paths(forResourcesOfType: $0, inDirectory: nil) }))
  }
}
extension Wrapper where Base: Store {
  func viaProtocol() -> Int { type.flush() }
}
extension Wrapper where Base == Solo {
  func viaEquality() -> Int { self.type.flush() }
}
extension Holder {
  func plain() -> Int { store.flush() }
  func shadowed(_ xs: [A]) -> [Int] { xs.map { store in store.flush() } }
}
`,
	})
	if got := callsOf(t, ff, "Sources/Lib.Wrapper.paths"); len(got) != 0 {
		t.Errorf("paths calls %v, want none: type is a Bundle", got)
	}
	if got := callsOf(t, ff, "Sources/Lib.Wrapper.viaProtocol"); !slices.Equal(got, []string{"Sources/Lib.Store.flush"}) {
		t.Errorf("viaProtocol calls %v, want the requirement", got)
	}
	if got := callsOf(t, ff, "Sources/Lib.Wrapper.viaEquality"); !slices.Equal(got, []string{"Sources/Lib.Solo.flush"}) {
		t.Errorf("viaEquality calls %v, want Solo's", got)
	}
	if got := callsOf(t, ff, "Sources/Lib.Holder.plain"); !slices.Equal(got, []string{"Sources/Lib.Solo.flush"}) {
		t.Errorf("plain calls %v, want Solo's", got)
	}
	if got := callsOf(t, ff, "Sources/Lib.Holder.shadowed"); slices.Contains(got, "Sources/Lib.Solo.flush") {
		t.Errorf("shadowed calls %v: the closure parameter is not the property", got)
	}
}
