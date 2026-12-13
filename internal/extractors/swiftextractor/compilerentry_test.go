package swiftextractor

import (
	"slices"
	"testing"
)

const compilerEntryUses = `struct Normaliser {
  static func normalise(_ text: String) -> String { text.lowercased() }

  func all(_ texts: [String]) -> [String] { texts.map(Self.normalise) }
}

struct Money {
  var cents: Int

  static func + (lhs: Money, rhs: Money) -> Money { Money(cents: lhs.cents + rhs.cents) }
}

@resultBuilder
enum ListBuilder {
  static func buildBlock(_ parts: Int...) -> [Int] { parts }
  static func helper() -> Int { 0 }
}
`

const syntaxEnteredUses = `struct Shout {
  func callAsFunction(_ text: String) -> String { text.uppercased() }
  func appendInterpolation(_ text: String) {}
}

struct Path { let parts: [String] }

extension String.StringInterpolation {
  mutating func appendInterpolation(_ path: Path) { appendLiteral(path.parts.joined()) }
  mutating func appendPath(_ path: Path) {}
}

func callAsFunction() {}
`

// callAsFunction runs when a value is called, and a StringInterpolation type's
// appendInterpolation when an interpolation segment is written: both are entered
// by the compiler (bughunt 396). Elsewhere the names are ordinary.
func TestSwiftSyntaxEnteredMethodsAreRegistered(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":          recoveryManifest,
		"Sources/App/Uses.swift": syntaxEnteredUses,
	})
	for name, want := range map[string]bool{
		"Sources/App.Shout.callAsFunction":                           true,
		"Sources/App.Shout.appendInterpolation":                      false,
		"Sources/App.String.StringInterpolation.appendInterpolation": true,
		"Sources/App.String.StringInterpolation.appendPath":          false,
		"Sources/App.callAsFunction":                                 false,
	} {
		f, ok := factNamed(ff, name)
		if !ok {
			t.Errorf("no symbol %s", name)
			continue
		}
		if got := f.PropBool("framework_registered"); got != want {
			t.Errorf("%s framework_registered = %v, want %v", name, got, want)
		}
	}
}

// An operator, a result builder's build… methods and a function exported under a C
// symbol are entered by the compiler or the linker: framework_registered. A
// builder's other methods are not. `Self.f` in value position is a use of f.
func TestSwiftCompilerEnteredDeclarationsAreRegistered(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":             recoveryManifest,
		"Sources/App/Uses.swift":    compilerEntryUses,
		"Sources/Entry/Entry.swift": "@_cdecl(\"sample_entry\")\npublic func sampleEntry(_ value: Int32) -> Int32 { value + 1 }\n",
	})
	for name, want := range map[string]bool{
		"Sources/App.Money.+":                true,
		"Sources/App.ListBuilder.buildBlock": true,
		"Sources/App.ListBuilder.helper":     false,
		"Sources/Entry.sampleEntry":          true,
		"Sources/App.Normaliser.normalise":   false,
	} {
		f, ok := factNamed(ff, name)
		if !ok {
			t.Errorf("no symbol %s", name)
			continue
		}
		if got := f.PropBool("framework_registered"); got != want {
			t.Errorf("%s framework_registered = %v, want %v", name, got, want)
		}
	}
	if entry, _ := factNamed(ff, "Sources/Entry.sampleEntry"); entry.PropString(propCSymbol) != "sample_entry" {
		t.Errorf("sampleEntry props = %v, want c_symbol sample_entry", entry.Props)
	}
	if calls := swCalls(t, ff, "Sources/App.Normaliser.all"); !slices.Contains(calls, "Sources/App.Normaliser.normalise") {
		t.Errorf("all calls %v, want Self.normalise as a use", calls)
	}
}

// A call to a bodiless @_silgen_name("x") declaration is a call to the function
// that exports x.
func TestSwiftSilgenCallBindsToTheCdeclFunction(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":             recoveryManifest,
		"Sources/Entry/Entry.swift": "@_cdecl(\"sample_entry\")\npublic func sampleEntry(_ value: Int32) -> Int32 { value + 1 }\n",
		"Sources/App/main.swift":    "@_silgen_name(\"sample_entry\")\nfunc entry(_ value: Int32) -> Int32\n\nprint(entry(1))\n",
	})
	if calls := swCalls(t, ff, "Sources/App.main"); !slices.Contains(calls, "Sources/Entry.sampleEntry") || slices.Contains(calls, "Sources/App.entry") {
		t.Errorf("main calls %v, want Sources/Entry.sampleEntry", calls)
	}
}
