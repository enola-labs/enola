package swiftextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const recoveryManifest = "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.target(name: \"Entry\"), .executableTarget(name: \"App\", dependencies: [\"Entry\"])])\n"

func factNamed(ff []facts.Fact, name string) (facts.Fact, bool) {
	for _, f := range ff {
		if f.Name == name {
			return f, true
		}
	}
	return facts.Fact{}, false
}

// A variable named like a declaration modifier, at the start of a statement after
// another one in a switch case, no longer swallows the methods after the function.
func TestSwiftModifierNamedVariableInASwitchCaseParses(t *testing.T) {
	for _, name := range []string{"open", "lazy", "weak", "override", "mutating"} {
		src := strings.ReplaceAll(writerSource, "open", name)
		ff := extractRepo(t, map[string]string{"Package.swift": recoveryManifest, "Sources/App/Writer.swift": src})
		consume, _ := factNamed(ff, "Sources/App.Writer.consume")
		if consume.EndLine != 32 {
			t.Errorf("%s: consume spans %d-%d, want 15-32", name, consume.Line, consume.EndLine)
		}
		for _, m := range []string{"Sources/App.Writer.step", "Sources/App.Writer.owe"} {
			if _, ok := factNamed(ff, m); !ok {
				t.Errorf("%s: no symbol %s", name, m)
			}
		}
		calls := swCalls(t, ff, "Sources/App.Writer.consume")
		for _, want := range []string{"Sources/App.Writer.step", "Sources/App.Writer.owe"} {
			if !slices.Contains(calls, want) {
				t.Errorf("%s: consume calls %v, want %s", name, calls, want)
			}
		}
	}
}

// A function declared without a body under @_silgen_name no longer turns main.swift
// into one error: the top-level code after it records its calls.
func TestSwiftBodilessSilgenDeclarationKeepsTopLevelCalls(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":              recoveryManifest,
		"Sources/Entry/Entry.swift":  "@_cdecl(\"sample_entry\")\npublic func sampleEntry(_ value: Int32) -> Int32 { value + 1 }\n",
		"Sources/App/Greeting.swift": "func greeting() -> String { \"hello\" }\n",
		"Sources/App/main.swift":     "@_silgen_name(\"sample_entry\")\nfunc entry(_ value: Int32) -> Int32\n\nprint(entry(1))\nprint(greeting())\n",
	})
	if calls := swCalls(t, ff, "Sources/App.main"); !slices.Contains(calls, "Sources/App.greeting") {
		t.Errorf("main calls %v, want Sources/App.greeting", calls)
	}
}

const writerSource = `struct Member { var written = 0 }

struct Failure: Error {}

enum State {
  case idle
  case writing(Member)
}

enum Verdict { case accepted, refused }

final class Writer {
  var state = State.writing(Member())

  func consume() {
    switch state {
    case .idle:
      return
    case .writing(var open):
      open.written += 1
      open.written += 1
      do { try step() }
      catch { return }
      switch owe(&open) {
      case .accepted:
        break
      case .refused:
        return
      }
      state = .writing(open)
    }
  }

  func step() throws {
    if case .idle = state { throw Failure() }
  }

  func owe(_ member: inout Member) -> Verdict {
    member.written > 1 ? .accepted : .refused
  }
}
`
