package swiftextractor

import (
	"slices"
	"testing"
)

// An init is a member named by its labels, and a construction calls the init its
// labels name, or the type's only init; a type with no declared init, or several
// none of which matches, keeps the instantiation alone.
func TestSwiftConstructionCallsTheInitItsLabelsName(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/Types.swift": `public final class Box {
  public let value: Int
  public init(value: Int) { self.value = value }
  public init(_ other: Box) { self.value = other.value; audit() }
}
public struct Single {
  public init(count: Int = 0) {}
}
public struct Memberwise { var a: Int }
func audit() {}
func make() {
  _ = Box(value: 1)
  _ = Box(Box(value: 2))
  _ = Box(missing: 3)
  _ = Single()
  _ = Memberwise(a: 1)
  _ = URL(string: "x")
}
`,
	})
	calls := freeCallTargets(ff, "Sources/Lib.make")
	for _, want := range []string{"Sources/Lib.Box.init(value:)", "Sources/Lib.Box.init(_:)", "Sources/Lib.Single.init(count:)"} {
		if !slices.Contains(calls, want) {
			t.Errorf("make calls %v, want %s", calls, want)
		}
	}
	for _, c := range calls {
		if c == "Sources/Lib.Box.init(missing:)" || c == "Box.init(missing:)" || c == "Memberwise.init(a:)" || c == "URL.init(string:)" {
			t.Errorf("make calls %v: %s is no declared init", calls, c)
		}
	}
	if got := freeCallTargets(ff, "Sources/Lib.Box.init(_:)"); !slices.Contains(got, "Sources/Lib.audit") {
		t.Errorf("Box.init(_:) calls %v, want its body's audit", got)
	}
}

// self.init, super.init, Type.init and an implicit .init whose type the context
// states each call the init they delegate to.
func TestSwiftInitDelegationCallsTheInit(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/Types.swift": `public final class Box {
  public init(value: Int) {}
  public convenience init() { self.init(value: 0) }
}
class Base { init(name: String) {} }
final class Derived: Base { init() { super.init(name: "d") } }
func explicit() { _ = Box.init(value: 1) }
func implicit() -> Box { .init(value: 2) }
`,
	})
	for fn, want := range map[string]string{
		"Sources/Lib.Box.init()":     "Sources/Lib.Box.init(value:)",
		"Sources/Lib.Derived.init()": "Sources/Lib.Base.init(name:)",
		"Sources/Lib.explicit":       "Sources/Lib.Box.init(value:)",
		"Sources/Lib.implicit":       "Sources/Lib.Box.init(value:)",
	} {
		if got := freeCallTargets(ff, fn); !slices.Equal(got, []string{want}) {
			t.Errorf("%s calls %v, want %s", fn, got, want)
		}
	}
}
