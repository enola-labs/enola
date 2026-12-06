package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const requirementsManifest = "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.target(name: \"Lib\")])\n"

// A protocol's function requirement is a method symbol, and a call on a value
// typed by the protocol, written plainly, `some`, `any` or `(any P)?`, binds to it.
// A call on the concrete type keeps binding to that type's method.
func TestSwiftCallThroughAProtocolBindsToTheRequirement(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/Store.swift": `public protocol Store {
  func flush() -> Int
}
public struct DiskStore: Store { public func flush() -> Int { 1 } }
public struct MemoryStore: Store { public func flush() -> Int { 2 } }
public func flushSome(_ store: some Store) -> Int { store.flush() }
public func flushAny(_ store: any Store) -> Int { store.flush() }
public func flushPlain(_ store: Store) -> Int { store.flush() }
public func flushOptional(_ store: (any Store)?) -> Int? { store?.flush() }
public func flushDisk(_ store: DiskStore) -> Int { store.flush() }
`,
	})
	var req facts.Fact
	for _, f := range ff {
		if f.Name == "Sources/Lib.Store.flush" {
			req = f
		}
	}
	if !req.PropBool(propRequirement) || req.PropString("receiver") != "Store" || req.PropString("symbol_kind") != facts.SymbolMethod {
		t.Fatalf("requirement fact = %+v", req)
	}
	for _, fn := range []string{"flushSome", "flushAny", "flushPlain", "flushOptional"} {
		if got := freeCallTargets(ff, "Sources/Lib."+fn); !slices.Equal(got, []string{"Sources/Lib.Store.flush"}) {
			t.Errorf("%s calls %v, want the requirement", fn, got)
		}
	}
	if got := freeCallTargets(ff, "Sources/Lib.flushDisk"); !slices.Equal(got, []string{"Sources/Lib.DiskStore.flush"}) {
		t.Errorf("flushDisk calls %v", got)
	}
}

// With one conformer the call still binds to the requirement. The conformer sits in
// a target the caller does not import, so binding to it gave the caller's module an
// edge into a target it does not depend on.
func TestSwiftCallThroughAProtocolWithOneConformerBindsToTheRequirement(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": `// swift-tools-version:5.9
import PackageDescription
let package = Package(name: "K", targets: [
  .target(name: "StoreContract"),
  .target(name: "DiskCore", dependencies: ["StoreContract"]),
  .target(name: "SaveCore", dependencies: ["StoreContract"]),
])
`,
		"Sources/StoreContract/Store.swift": "public protocol Store {\n  func flush() -> Int\n}\n",
		"Sources/DiskCore/DiskStore.swift":  "import StoreContract\n\npublic struct DiskStore: Store {\n  public init() {}\n  public func flush() -> Int { 1 }\n}\n",
		"Sources/SaveCore/Save.swift":       "import StoreContract\n\npublic func save(_ store: any Store) -> Int {\n  store.flush()\n}\n",
	})
	if got := freeCallTargets(ff, "Sources/SaveCore.save"); !slices.Equal(got, []string{"Sources/StoreContract.Store.flush"}) {
		t.Errorf("save calls %v, want the requirement Sources/StoreContract.Store.flush", got)
	}
}

// A protocol extension's default implementation is the one symbol of the name, an
// ordinary method; a requirement is no candidate for a bare call by name, so the
// one implementation of a name still binds an untyped receiver's call.
func TestSwiftRequirementWithADefaultAndBareCalls(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": requirementsManifest,
		"Sources/Lib/Monitor.swift": `public protocol Monitor {
  func didCancel()
  func didFinish()
}
extension Monitor {
  public func didCancel() {}
}
public protocol Delegate {
  func readyToPerform()
}
final class Session: Delegate {
  func readyToPerform() {}
}
final class Request {
  func resume(_ run: (() -> Void) -> Void) { run { self.pending.forEach { $0.readyToPerform() } } }
  var pending = [Session]()
}
`,
	})
	n := 0
	for _, f := range ff {
		if f.Name == "Sources/Lib.Monitor.didCancel" {
			n++
			if f.PropBool(propRequirement) || f.Line != 6 {
				t.Errorf("default implementation = line %d %v", f.Line, f.Props)
			}
		}
	}
	if n != 1 {
		t.Errorf("Monitor.didCancel emitted %d times", n)
	}
	if got := freeCallTargets(ff, "Sources/Lib.Request.resume"); !slices.Contains(got, "Sources/Lib.Session.readyToPerform") {
		t.Errorf("resume calls %v, want the one implementation", got)
	}
}

// A SwiftPM target is a compilation unit whose imports the extractor read, so its
// module fact says so; a loose directory no target describes does not.
func TestSwiftTargetModulesMarkTheirImportsComplete(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":            requirementsManifest,
		"Sources/Lib/Lib.swift":    "public func compute() -> Int { 1 }\n",
		"Scripts/Tools/Tool.swift": "func tool() {}\n",
	})
	modules := map[string]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindModule {
			modules[f.Name] = f
		}
	}
	if !modules["Sources/Lib"].PropBool(facts.PropImportsComplete) {
		t.Errorf("Sources/Lib = %v, want %s", modules["Sources/Lib"].Props, facts.PropImportsComplete)
	}
	if m, ok := modules["Scripts/Tools"]; !ok || m.PropBool(facts.PropImportsComplete) {
		t.Errorf("Scripts/Tools = %v (present %v), want a module without the mark", m.Props, ok)
	}
}
