package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A call to a static or class method that returns its own type instantiates the
// type; a static method returning something else, or an instance method, does not.
// A factory called only under #if makes the type under the same condition.
func TestSwiftStaticFactoryCallInstantiatesTheType(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.executableTarget(name: \"App\")])\n",
		"Sources/App/Factories.swift": `struct Report {
  let n: Int
  static func make() -> Report { Report(n: 1) }
  static func parse(_ s: String) -> Self? { s.isEmpty ? nil : Self(n: 2) }
  static func count() -> Int { 3 }
  static func many() -> [Report] { [Report(n: 4)] }
  static func checked() -> Result<Report, Error> { .success(Report(n: 5)) }
  static func again() -> Report { again() }
  func copy() -> Report { Report(n: n) }
}

extension Int {
  static func seven() -> Int { 7 }
}

final class Node {
  class func root() -> Node { Node() }
}

func viaType() -> Int { Report.make().n }
func viaOptional() -> Int { Report.parse("x")?.n ?? 0 }
func viaClass() -> Node { Node.root() }
func implicitClass() -> Node { .root() }
func implicit() -> Int { let r: Report = .make(); return r.n }
func notFactories() -> Int { Report.count() + Report.many().count }
func notResult() -> Bool { (try? Report.checked().get()) != nil }
func instanceCopy(_ r: Report) -> Int { r.copy().n }
func frameworkExtension() -> Int { Int.seven() }

func underFlag() -> Int {
#if WITH_FAULTS
  return Report.make().n
#else
  return 0
#endif
}
`,
		"Sources/App/main.swift": "print(viaType(), viaOptional(), viaClass(), implicitClass(), implicit(), notFactories(), notResult(), instanceCopy(Report(n: 0)), frameworkExtension(), underFlag())\n",
	})
	const report, node = "Sources/App.Report", "Sources/App.Node"
	check := func(fn string, calls string, want, notWant []string) {
		t.Helper()
		f, ok := factNamed(ff, fn)
		if !ok {
			t.Fatalf("no fact %s", fn)
		}
		if calls != "" && !hasRelation(f, facts.RelCalls, calls) {
			t.Errorf("%s relations %v, want calls %s", fn, f.Relations, calls)
		}
		for _, w := range want {
			if !hasRelation(f, facts.RelInstantiates, w) {
				t.Errorf("%s relations %v, want instantiates %s", fn, f.Relations, w)
			}
		}
		for _, w := range notWant {
			if hasRelation(f, facts.RelInstantiates, w) {
				t.Errorf("%s relations %v, want no instantiates %s", fn, f.Relations, w)
			}
		}
	}
	check("Sources/App.viaType", report+".make", []string{report}, nil)
	check("Sources/App.viaOptional", report+".parse", []string{report}, nil)
	check("Sources/App.viaClass", node+".root", []string{node}, nil)
	check("Sources/App.implicit", report+".make", []string{report}, nil)
	// A class method alone keeps `class` out of the modifiers.
	check("Sources/App.implicitClass", node+".root", []string{node}, nil)
	check("Sources/App.notFactories", report+".count", nil, []string{report})
	check("Sources/App.notResult", report+".checked", nil, []string{report})
	check("Sources/App.instanceCopy", "", nil, []string{report})
	if f, _ := factNamed(ff, "Sources/App.frameworkExtension"); slices.ContainsFunc(f.Relations, func(r facts.Relation) bool { return r.Kind == facts.RelInstantiates }) {
		t.Errorf("frameworkExtension relations %v, want no instantiation of a type the repository does not declare", f.Relations)
	}
	// A factory calling itself makes nothing more than it already does.
	check(report+".again", "", nil, []string{report})

	f, _ := factNamed(ff, "Sources/App.underFlag")
	check("Sources/App.underFlag", report+".make", []string{report}, nil)
	targets, _ := f.PropAny(facts.PropConditionalCalls).([]string)
	conds, _ := f.PropAny(facts.PropConditionalCallConditions).([]string)
	if i := slices.Index(targets, report); i < 0 || conds[i] != "WITH_FAULTS" {
		t.Errorf("underFlag conditional_calls %v %v, want %s under WITH_FAULTS", targets, conds, report)
	}
	for _, x := range ff {
		if x.PropAny(propStaticFactory) != nil {
			t.Errorf("%s keeps %s", x.Name, propStaticFactory)
		}
	}
}
