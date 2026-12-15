package swiftextractor

import (
	"slices"
	"testing"
)

// A type, or Self, at the root of a member chain that ends in a call is no callee:
// the call is to the member, and the type is named, as a static read names it. A
// framework type at the root (CommandLine, DispatchQueue) leaves no edge at all.
func TestSwiftTypeRootedCallNamesTheType(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.executableTarget(name: \"App\")])\n",
		"Sources/App/Chains.swift": `import Dispatch

struct Config {
  static let name = "sample"
  static func make() -> Int { 2 }
}

struct Report {
  static func helper() -> Int { 3 }
  static func make() -> Report { Report() }
  func describe() -> Int { 4 }
  func chained() -> Int { Self.make().describe() }
  func single() -> Int { Self.helper() }
}

func staticCall() -> Int { Config.make() }
func argumentsThenCall() -> Int { Array(CommandLine.arguments.dropFirst()).count }
func argumentsOnly() -> Int { CommandLine.arguments.count }
func dispatch() { DispatchQueue.main.async { print("later") } }
func staticProperty() -> Int { Config.name.count }
func hubCall() -> Int { Config.make() + Report.make().describe() }
`,
		"Sources/App/main.swift": "print(staticCall(), argumentsThenCall(), argumentsOnly(), staticProperty(), hubCall())\ndispatch()\n",
	})
	rels := func(fn, kind string) []string {
		t.Helper()
		f, ok := factNamed(ff, fn)
		if !ok {
			t.Fatalf("no fact %s", fn)
		}
		var got []string
		for _, r := range f.Relations {
			if r.Kind == kind {
				got = append(got, r.Target)
			}
		}
		return got
	}
	cases := []struct {
		fn              string
		calls, names    []string
		notCalls, notNm []string
	}{
		{"Sources/App.staticCall", []string{"Sources/App.Config.make"}, []string{"Sources/App.Config"}, []string{"Sources/App.Config", "Config"}, nil},
		{"Sources/App.argumentsThenCall", nil, nil, []string{"CommandLine"}, []string{"CommandLine"}},
		{"Sources/App.dispatch", nil, nil, []string{"DispatchQueue"}, []string{"DispatchQueue"}},
		{"Sources/App.Report.chained", []string{"Sources/App.Report.make", "Sources/App.Report.describe"}, nil, []string{"Self"}, []string{"Self"}},
		{"Sources/App.hubCall", []string{"Sources/App.Config.make", "Sources/App.Report.make", "Sources/App.Report.describe"}, []string{"Sources/App.Config", "Sources/App.Report"}, []string{"Sources/App.Config", "Sources/App.Report"}, nil},
		// Controls: a read through a type, and a single call on Self.
		{"Sources/App.argumentsOnly", nil, nil, []string{"CommandLine"}, nil},
		{"Sources/App.staticProperty", nil, []string{"Sources/App.Config"}, []string{"Sources/App.Config"}, nil},
		{"Sources/App.Report.single", []string{"Sources/App.Report.helper"}, nil, []string{"Self"}, nil},
	}
	for _, c := range cases {
		calls, names := rels(c.fn, "calls"), rels(c.fn, "names")
		for _, w := range c.calls {
			if !slices.Contains(calls, w) {
				t.Errorf("%s calls %v, want %s", c.fn, calls, w)
			}
		}
		for _, w := range c.notCalls {
			if slices.Contains(calls, w) {
				t.Errorf("%s calls %v, want no %s", c.fn, calls, w)
			}
		}
		for _, w := range c.names {
			if !slices.Contains(names, w) {
				t.Errorf("%s names %v, want %s", c.fn, names, w)
			}
		}
		for _, w := range c.notNm {
			if slices.Contains(names, w) {
				t.Errorf("%s names %v, want no %s", c.fn, names, w)
			}
		}
	}
}

// In a loose project nothing is imported, so the types a directory's code names are
// its coupling to the directory that declares them: a type reached only through a
// member chain (`Manager.shared.load()`) or a static read (`Theme.accent`) couples
// as an annotation does. A framework type couples nothing.
func TestSwiftNamedTypeCouplesLooseDirectories(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"App/Core/Manager.swift": "final class Manager {\n  static let shared = Manager()\n  func load() -> Int { 1 }\n}\n",
		"App/Style/Theme.swift":  "enum Theme {\n  static let accent = 2\n}\n",
		"App/Images/Remote.swift": `import Foundation

final class Remote {
  func fetch() -> Int { Manager.shared.load() + Theme.accent + Int(Date().timeIntervalSince1970) }
  func later() { DispatchQueue.main.async {} }
}
`,
	})
	for _, to := range []string{"App/Core", "App/Style"} {
		if !hasDepEdge(ff, "App/Images", to, "internal") {
			t.Errorf("no App/Images -> %s dependency", to)
		}
	}
	if hasDepEdge(ff, "App/Core", "App/Images", "internal") || hasDepEdge(ff, "App/Style", "App/Images", "internal") {
		t.Error("a dependency points back at the directory that names the types")
	}
}

// A member call on a local constant read from a chain rooted at a type is the call
// written out: on a framework type's value (`NotificationCenter.default`) it binds
// no repository class's method of its name, however many declare one; on a
// repository type's chain it binds as before.
func TestSwiftCallOnLocalReadFromATypeChain(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Unused.swift": `
final class EntryRegistry { func addObserver(_ cb: @escaping () -> Void) -> Int { 1 } }
final class Repo {
    static let shared = Repo()
    func fetch() -> Int { 1 }
}
final class RunLoopBox {
    func performExpired() {}
}
`,
		"Sources/App/main.swift": `
import Foundation
func listen() {
    let center = NotificationCenter.default
    _ = center.addObserver(forName: .init("ping"), object: nil, queue: nil) { _ in }
}
func load() -> Int {
    let repo = Repo.shared
    return repo.fetch()
}
func perform(_ info: UnsafeMutableRawPointer) {
    let box = Unmanaged<RunLoopBox>.fromOpaque(info).takeUnretainedValue()
    box.performExpired()
}
`,
	})
	if got := freeCallTargets(ff, "Sources/App.listen"); len(got) != 0 {
		t.Errorf("listen calls %v, want none: addObserver is NotificationCenter's", got)
	}
	if got := freeCallTargets(ff, "Sources/App.load"); !slices.Contains(got, "Sources/App.Repo.fetch") {
		t.Errorf("load calls %v, want Repo.fetch", got)
	}
	// A specialized root can hand back its argument: Unmanaged<T> gives a T.
	if got := freeCallTargets(ff, "Sources/App.perform"); !slices.Contains(got, "Sources/App.RunLoopBox.performExpired") {
		t.Errorf("perform calls %v, want RunLoopBox.performExpired", got)
	}
}
