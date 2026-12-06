package swiftextractor

import (
	"slices"
	"testing"
)

// A capitalized call to a function is a call to it, in the caller's module and
// through an import; a call through a closure property binds to the property; a
// module name that qualifies a call is no callee.
func TestSwiftCallShapesBindToWhatTheNameIs(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":         "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.target(name: \"Lib\"), .executableTarget(name: \"App\", dependencies: [\"Lib\"])])\n",
		"Sources/Lib/Lib.swift": "public func Digest(_ value: Int) -> Int { value }\npublic func compute(_ value: Int) -> Int { value }\n",
		"Sources/App/Calls.swift": `import Lib

func Local(_ value: Int) -> Int { value * 2 }

func useDigest() -> Int { Digest(3) + Local(4) }

final class Clocked {
  let clock: () -> Int

  init(clock: @escaping () -> Int) { self.clock = clock }

  func tick() -> Int { clock() + 1 }
}

func useQualified() -> Int { Lib.compute(1) + Swift.max(1, 2) }

func Wrap(_ value: Int, extra: Int) -> Int { Wrap(value) }
`,
		"Sources/App/main.swift": "print(useDigest())\n",
	})
	check := func(fn string, want, notWant []string) {
		t.Helper()
		var got []string
		if f, ok := factNamed(ff, fn); ok {
			for _, r := range f.Relations {
				if r.Kind != "declares" {
					got = append(got, r.Kind+" "+r.Target)
				}
			}
		}
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("%s relations %v, want %q", fn, got, w)
			}
		}
		for _, w := range notWant {
			if slices.Contains(got, w) {
				t.Errorf("%s relations %v, want no %q", fn, got, w)
			}
		}
	}
	check("Sources/App.useDigest", []string{"calls Sources/Lib.Digest", "calls Sources/App.Local"}, []string{"instantiates Digest", "instantiates Local"})
	check("Sources/App.Clocked.tick", []string{"calls Sources/App.Clocked.clock"}, []string{"calls Sources/App.clock"})
	check("Sources/App.useQualified", []string{"calls Sources/Lib.compute"}, []string{"calls Lib", "calls Swift"})
	check("Sources/App.Wrap", nil, []string{"calls Sources/App.Wrap"})
}
