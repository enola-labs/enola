package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// Inlining, binary-interface and specialization attributes are props of the
// declaration they are written on.
func TestSwiftInliningAndABIAttributesAreRecorded(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/Lib.swift": `@frozen
public struct Pair {
  public var a: Int
  @inlinable public init(a: Int) { self.a = a }
  @inlinable public func sum() -> Int { add(a, a) }
  @usableFromInline var cached: Int { a }
}
@usableFromInline internal func add(_ x: Int, _ y: Int) -> Int { x + y }
@inline(__always) public func square(_ x: Int) -> Int { x * x }
@inline(never) public func cold() {}
@_alwaysEmitIntoClient public func clientOnly() {}
@_specialize(where T == Int)
@_specialize(exported: true, where T == Double)
public func twice<T: AdditiveArithmetic>(_ x: T) -> T { x + x }
func plain() {}
`,
	})
	byName := map[string]facts.Fact{}
	for _, f := range ff {
		byName[f.Name] = f
	}
	check := func(name, prop string, want any) {
		t.Helper()
		got := byName[name].PropAny(prop)
		if w, ok := want.([]string); ok {
			if g, _ := got.([]string); !slices.Equal(g, w) {
				t.Errorf("%s.%s = %v, want %v", name, prop, got, want)
			}
			return
		}
		if got != want {
			t.Errorf("%s.%s = %v, want %v", name, prop, got, want)
		}
	}
	check("Sources/Lib.Pair", propFrozen, true)
	check("Sources/Lib.Pair.init(a:)", propInlinable, true)
	check("Sources/Lib.Pair.sum", propInlinable, true)
	check("Sources/Lib.Pair.cached", propABIPublic, true)
	check("Sources/Lib.add", propUsableFromInline, true)
	check("Sources/Lib.add", propABIPublic, true)
	check("Sources/Lib.add", "exported", false)
	check("Sources/Lib.square", propInline, "always")
	check("Sources/Lib.cold", propInline, "never")
	check("Sources/Lib.clientOnly", propAlwaysEmitIntoClient, true)
	check("Sources/Lib.twice", propSpecialize, []string{"T == Int", "T == Double"})
	for _, p := range []string{propInlinable, propABIPublic, propInline, propAlwaysEmitIntoClient, propSpecialize} {
		check("Sources/Lib.plain", p, nil)
	}
}
