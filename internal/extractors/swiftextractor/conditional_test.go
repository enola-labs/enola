package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// An import inside #if is a conditional dependency with its condition, and a call
// made only inside a block is listed in conditional_calls with the branch's
// condition; a call made outside a block as well is made in every build.
func TestSwiftImportAndCallInsideIfAreConditional(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": `// swift-tools-version:5.9
import PackageDescription
let package = Package(name: "K", targets: [
  .target(name: "Faults"),
  .target(name: "App", dependencies: ["Faults"]),
])
`,
		"Sources/Faults/Faults.swift": "public func inject() -> Int { 1 }\npublic func trace() {}\npublic func both() {}\n",
		"Sources/App/App.swift": `#if WITH_FAULTS
  import Faults
#endif
import Foundation

func local() -> Int { 0 }
func debugOnly() -> Int { 0 }

public func run() -> Int {
  both()
  #if WITH_FAULTS
    both()
    return inject()
  #elseif DEBUG
    trace()
    return debugOnly()
  #else
    return local()
  #endif
}
`,
	})
	var dep, plain, run facts.Fact
	for _, f := range ff {
		switch f.Name {
		case "Sources/App -> Sources/Faults":
			dep = f
		case "Sources/App -> Foundation":
			plain = f
		case "Sources/App.run":
			run = f
		}
	}
	if !dep.PropBool(facts.PropConditional) || dep.PropString(facts.PropCondition) != "WITH_FAULTS" {
		t.Errorf("Faults import props = %v, want conditional under WITH_FAULTS", dep.Props)
	}
	if plain.PropBool(facts.PropConditional) {
		t.Errorf("Foundation import props = %v, want unconditional", plain.Props)
	}
	if run.PropBool(facts.PropConditional) {
		t.Errorf("run is declared outside a block: %v", run.Props)
	}
	want := map[string]string{
		"Sources/Faults.inject": "WITH_FAULTS",
		"Sources/Faults.trace":  "!WITH_FAULTS && DEBUG",
		"Sources/App.debugOnly": "!WITH_FAULTS && DEBUG",
		"Sources/App.local":     "!WITH_FAULTS && !DEBUG",
	}
	for target, cond := range want {
		if got, ok := facts.ConditionOfCall(run, target); !ok || got != cond {
			t.Errorf("call to %s: condition %q (listed %v), want %q", target, got, ok, cond)
		}
	}
	if slices.Contains(run.PropStrings(facts.PropConditionalCalls), "Sources/Faults.both") {
		t.Errorf("both() is also called outside the block: %v", run.PropStrings(facts.PropConditionalCalls))
	}
	if run.PropAny(propCondNotes) != nil {
		t.Errorf("the walker's notes leaked: %v", run.Props)
	}
}

// A member call made only inside a block is conditional too, whether it is bound
// through its type (`Faults.inject()`), a receiver of stated type or Self; a
// member call made outside the block as well is not.
func TestSwiftMemberCallInsideIfIsConditional(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.executableTarget(name: \"App\")])\n",
		"Sources/App/App.swift": `enum Faults {
  static func inject() -> Int { 1 }
  static func both() {}
}

final class Tracer {
  func trace() {}
  static func reset() {}
  func run() {
  #if DEBUG
    Self.reset()
  #endif
  }
}

func run(_ tracer: Tracer) -> Int {
  Faults.both()
  #if WITH_FAULTS
    Faults.both()
    tracer.trace()
    return Faults.inject()
  #else
    return 0
  #endif
}
`,
		"Sources/App/main.swift": "print(run(Tracer()))\n",
	})
	run, _ := factNamed(ff, "Sources/App.run")
	tracerRun, _ := factNamed(ff, "Sources/App.Tracer.run")
	for _, c := range []struct {
		f            facts.Fact
		target, cond string
	}{
		{run, "Sources/App.Faults.inject", "WITH_FAULTS"},
		{run, "Sources/App.Tracer.trace", "WITH_FAULTS"},
		{tracerRun, "Sources/App.Tracer.reset", "DEBUG"},
	} {
		if !hasRelation(c.f, facts.RelCalls, c.target) {
			t.Errorf("%s relations %v, want calls %s", c.f.Name, c.f.Relations, c.target)
		}
		if got, ok := facts.ConditionOfCall(c.f, c.target); !ok || got != c.cond {
			t.Errorf("%s call to %s: condition %q (listed %v), want %q", c.f.Name, c.target, got, ok, c.cond)
		}
	}
	if slices.Contains(run.PropStrings(facts.PropConditionalCalls), "Sources/App.Faults.both") {
		t.Errorf("both() is also called outside the block: %v", run.PropStrings(facts.PropConditionalCalls))
	}
}
