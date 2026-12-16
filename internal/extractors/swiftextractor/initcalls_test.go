package swiftextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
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

// The type's only init is a fallback for labels a call leaves out, never for labels
// it cannot take: an extension's init(urlQueryFragmentValue:) on a framework type is
// not what String(x) or .init(decoding:as:) runs (bughunt 433).
func TestSwiftOnlyInitFallbackNeedsCompatibleLabels(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Ext.swift": `
struct Wrapper {
    init(urlQueryFragmentValue: String) {}
}
struct Defaulted {
    init(value: Int = 0, then: () -> Void = {}) {}
}
func explicitWrong(s: String) { _ = Wrapper(s) }
func implicitWrong() -> Wrapper { .init(decoding: 1, as: 2) }
func explicitRight() { _ = Wrapper(urlQueryFragmentValue: "a") }
func defaulted() { _ = Defaulted() }
func trailing() { _ = Defaulted { } }
func implicitDefaulted() -> Defaulted { .init() }
`,
	})
	for fn, want := range map[string]bool{
		"Sources/App.explicitWrong":     false,
		"Sources/App.implicitWrong":     false,
		"Sources/App.explicitRight":     true,
		"Sources/App.defaulted":         true,
		"Sources/App.trailing":          true,
		"Sources/App.implicitDefaulted": true,
	} {
		target := "Sources/App.Wrapper.init(urlQueryFragmentValue:)"
		if strings.Contains(fn, "efaulted") || fn == "Sources/App.trailing" {
			target = "Sources/App.Defaulted.init(value:then:)"
		}
		if got := slices.Contains(swCalls(t, ff, fn), target); got != want {
			t.Errorf("%s calls %s = %v, want %v (calls %v)", fn, target, got, want, swCalls(t, ff, fn))
		}
	}
	// .init(decoding:as:) still makes a Wrapper, by an init the repository does not declare.
	f, _ := findFact(ff, "Sources/App.implicitWrong")
	if !f.HasRelation(facts.RelInstantiates, "Sources/App.Wrapper") {
		t.Errorf("implicitWrong relations %v, want instantiates Wrapper", f.Relations)
	}
}

// An init referenced by its labels, `xs.map(Resp.init(entries:))`, names that init
// exactly; it needs no fallback to the type's only init.
func TestSwiftInitReferencedByLabels(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/R.swift": `
public struct Resp {
  public let entries: [Int]
  public init(entries: [Int]) { self.entries = entries }
  public init(entries: [Int], count: Int) { self.entries = entries }
}
func one(xs: [[Int]]) -> [Resp] { xs.map(Resp.init(entries:)) }
func two(xs: [[Int]]) -> [Resp] { xs.map { Resp.init(entries: $0, count: 1) } }
`,
	})
	if calls := swCalls(t, ff, "Sources/App.one"); !slices.Contains(calls, "Sources/App.Resp.init(entries:)") {
		t.Errorf("one calls %v, want Resp.init(entries:)", calls)
	}
	if calls := swCalls(t, ff, "Sources/App.two"); !slices.Contains(calls, "Sources/App.Resp.init(entries:count:)") {
		t.Errorf("two calls %v, want Resp.init(entries:count:)", calls)
	}
}
