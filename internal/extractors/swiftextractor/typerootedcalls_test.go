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
