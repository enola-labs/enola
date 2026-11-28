package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const freeFuncManifest = `// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Kit",
    targets: [
        .target(name: "Lib"),
        .target(name: "Other"),
        .target(name: "Third"),
        .executableTarget(name: "App", dependencies: ["Lib", "Other", "Third"]),
    ]
)
`

func freeCallTargets(ff []facts.Fact, name string) []string {
	var out []string
	for _, f := range ff {
		if f.Name != name {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls {
				out = append(out, r.Target)
			}
		}
	}
	return out
}

// A call to a free function another target declares binds to it when the file's
// module imports that target, and its loop entry follows.
func TestSwiftCallToAFreeFunctionOfAnImportedTarget(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":         freeFuncManifest,
		"Sources/Lib/Lib.swift": "public func compute() -> Int { 1 }\nfunc doubled() -> Int { compute() * 2 }\n",
		"Sources/App/App.swift": "import Lib\n\nfunc run() -> Int { compute() }\nfunc loop(_ n: Int) { for _ in 0..<n { _ = compute() } }\n",
	})
	if got := freeCallTargets(ff, "Sources/App.run"); !slices.Equal(got, []string{"Sources/Lib.compute"}) {
		t.Errorf("run calls %v, want Sources/Lib.compute", got)
	}
	if got := freeCallTargets(ff, "Sources/Lib.doubled"); !slices.Equal(got, []string{"Sources/Lib.compute"}) {
		t.Errorf("doubled calls %v", got)
	}
	for _, f := range ff {
		if f.Name == "Sources/App.loop" {
			if got, _ := f.PropAny("calls_in_loop").([]string); !slices.Equal(got, []string{"Sources/Lib.compute"}) {
				t.Errorf("calls_in_loop = %v, want Sources/Lib.compute", got)
			}
		}
	}
}

// A name two imported targets declare is ambiguous and stays as written; a target
// the file does not import is not seen at all.
func TestSwiftFreeFunctionCallNeedsOneVisibleDeclaration(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":             freeFuncManifest,
		"Sources/Lib/Lib.swift":     "public func compute() -> Int { 1 }\npublic func only() {}\n",
		"Sources/Other/Other.swift": "public func compute() -> Int { 2 }\n",
		"Sources/Third/Third.swift": "public func hidden() {}\n",
		"Sources/App/App.swift":     "import Lib\nimport Other\n\nfunc run() -> Int { compute() }\nfunc unseen() { hidden() }\nfunc seen() { only() }\n",
	})
	if got := freeCallTargets(ff, "Sources/App.run"); !slices.Equal(got, []string{"Sources/App.compute"}) {
		t.Errorf("an ambiguous call bound: %v", got)
	}
	if got := freeCallTargets(ff, "Sources/App.unseen"); !slices.Equal(got, []string{"Sources/App.hidden"}) {
		t.Errorf("a call bound into a target the file does not import: %v", got)
	}
	if got := freeCallTargets(ff, "Sources/App.seen"); !slices.Equal(got, []string{"Sources/Lib.only"}) {
		t.Errorf("seen calls %v, want Sources/Lib.only", got)
	}
}

// The caller's own module wins over an imported one.
func TestSwiftFreeFunctionOwnModuleFirst(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":         freeFuncManifest,
		"Sources/Lib/Lib.swift": "public func compute() -> Int { 1 }\n",
		"Sources/App/App.swift": "import Lib\n\nfunc compute() -> Int { 3 }\nfunc run() -> Int { compute() }\n",
	})
	if got := freeCallTargets(ff, "Sources/App.run"); !slices.Equal(got, []string{"Sources/App.compute"}) {
		t.Errorf("run calls %v, want its own module's compute", got)
	}
}
