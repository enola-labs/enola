package cppextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// An unqualified call is looked up as C++ does: in the caller's enclosing
// namespaces, innermost first, among the declarations the caller's file may see.
// A function of the same short name declared in another directory, which the file
// cannot include, does not hide it.

func TestCppUnqualifiedCallFindsTheEnclosingNamespace(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"bench/runner.cpp": `
namespace db {
static int ParseGroup(int x) { return x; }
static int helper(int x) { return x; }
int Run(int v) { return ParseGroup(v) + helper(v); }
}
`,
		"tests/sql/other.cpp": `
static int ParseGroup(int x) { return x; }
static int helper(int x) { return x; }
int Register() { return ParseGroup(1) + helper(2); }
`,
	})
	run := mustFact(t, ff, "bench.db::Run")
	for _, want := range []string{"bench.db::ParseGroup@runner_cpp", "bench.db::helper@runner_cpp"} {
		if !hasRelation(run, facts.RelCalls, want) {
			t.Errorf("Run should call %s, got %+v", want, run.Relations)
		}
	}
	reg := mustFact(t, ff, "tests/sql.Register")
	for _, r := range reg.Relations {
		if strings.HasPrefix(r.Target, "bench.") {
			t.Errorf("a global caller in another directory does not see db::, got %+v", r)
		}
	}
}

func TestCppUnqualifiedCallInOutOfLineConstructorInitializer(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"bench/include/bench.hpp": `
namespace db {
class Benchmark { public: Benchmark(bool, int); };
class Interpreted : public Benchmark { public: Interpreted(int path); };
}
`,
		"bench/interpreted.cpp": "#include \"include/bench.hpp\"\n" + `
namespace db {
static int ParseGroupFromPath(int file) { return file; }
Interpreted::Interpreted(int path) : Benchmark(true, ParseGroupFromPath(path)) {}
}
`,
		"tests/sql/logic.cpp": `
static int ParseGroupFromPath(int file) { return file; }
`,
	})
	ctor := mustFact(t, ff, "bench.db::Interpreted::Interpreted")
	if !hasRelation(ctor, facts.RelCalls, "bench.db::ParseGroupFromPath@interpreted_cpp") {
		t.Errorf("the constructor should call db::ParseGroupFromPath, got %+v", ctor.Relations)
	}
}

func TestCppUnqualifiedCallBindsToTheIncludedDeclaration(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/include/db/util.hpp": `namespace db { int Compute(int); }`,
		"src/util/util.cpp":       "#include \"db/util.hpp\"\n" + `namespace db { int Compute(int x) { return x; } }`,
		"src/exec/exec.cpp":       "#include \"db/util.hpp\"\n" + `namespace db { int Exec(int x) { return Compute(x); } }`,
		"tools/shell/shell.cpp":   `int Compute(int x) { return x; }`,
	})
	exec := mustFact(t, ff, "src/exec.db::Exec")
	if !hasRelation(exec, facts.RelCalls, "src/util.db::Compute") {
		t.Errorf("Exec should call the definition of the db::Compute its file includes, got %+v", exec.Relations)
	}
	for _, r := range exec.Relations {
		if strings.HasPrefix(r.Target, "tools/") {
			t.Errorf("Exec includes nothing from tools, got %+v", r)
		}
	}
}

func TestCppUnqualifiedCallOutOfSightStaysUnbound(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"a/one.cpp":  `namespace db { int Shared(int x) { return x; } }`,
		"b/two.cpp":  `namespace db { int Shared(int x) { return x; } }`,
		"c/user.cpp": `namespace db { int Use(int x) { return Shared(x); } }`,
	})
	use := mustFact(t, ff, "c.db::Use")
	for _, r := range use.Relations {
		if strings.HasPrefix(r.Target, "a.") || strings.HasPrefix(r.Target, "b.") {
			t.Errorf("c includes neither copy of db::Shared, got %+v", r)
		}
	}
}

func TestCppUnqualifiedCallInMethodPrefersAnInheritedMember(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/include/base.hpp": `namespace db {
class Base { public: int Flush(int); };
class Derived : public Base { public: int Work(int); };
int Flush(int);
}`,
		"src/core/derived.cpp": "#include \"base.hpp\"\n" + `namespace db {
int Flush(int x) { return x; }
int Derived::Work(int x) { return Flush(x); }
}`,
	})
	work := mustFact(t, ff, "src/include.db::Derived::Work")
	for _, r := range work.Relations {
		if r.Kind == facts.RelCalls && (r.Target == "src/core.db::Flush" || r.Target == "src/include.db::Flush") {
			t.Errorf("Flush inside Derived names the inherited Base::Flush, not db::Flush, got %+v", r)
		}
	}
}

// A using-directive can bring a nested namespace's overload into the caller's
// lookup (`using namespace Bevel;` inside a function). The extractor does not
// record those, so a name a nested namespace in sight also declares is left to the
// other passes rather than bound to the outer one.
func TestCppUnqualifiedCallSkipsANameANestedNamespaceAlsoDeclares(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mesh/split.hpp": `namespace geo {
void edge_split(int mesh);
namespace bevel { int edge_split(int mesh, double radius); }
void bevel_all(int mesh) {
	using namespace bevel;
	edge_split(mesh, 0.5);
}
}`,
	})
	fn := mustFact(t, ff, "mesh.geo::bevel_all")
	if hasRelation(fn, facts.RelCalls, "mesh.geo::edge_split") {
		t.Errorf("edge_split may be bevel::edge_split through the using-directive, got %+v", fn.Relations)
	}
}

// A header #included only inside a namespace block is read as part of that
// namespace, as the compiler reads it, so the includer's out-of-line member
// definitions name its class and their calls bind to its members.
func TestCppHeaderIncludedInsideANamespaceIsInIt(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"mesh/tet.h":       "class tetmesh {\n public:\n  void init();\n  bool rebuild();\n};\n",
		"mesh/recover.cpp": "namespace tet {\n#include \"tet.h\"\n  void helper() {}\n  void tetmesh::init() {}\n  bool tetmesh::rebuild() {\n    init();\n    helper();\n    return true;\n  }\n} // namespace tet\n",
		// Included outside a namespace too, so read as written.
		"geo/shared.h": "class shape {\n public:\n  void draw();\n};\n",
		"geo/a.cpp":    "namespace a {\n#include \"shared.h\"\n}\n",
		"geo/b.cpp":    "#include \"shared.h\"\nvoid shape::draw() {}\n",
	})
	mustFact(t, ff, "mesh.tet::tetmesh")
	f := mustFact(t, ff, "mesh.tet::tetmesh::rebuild")
	calls := map[string]bool{}
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls {
			calls[r.Target] = true
		}
	}
	if !calls["mesh.tet::tetmesh::init"] || !calls["mesh.tet::helper"] {
		t.Errorf("rebuild calls %v", calls)
	}
	mustFact(t, ff, "geo.shape::draw")
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && (f.Name == "mesh.tetmesh" || strings.HasPrefix(f.Name, "geo.a::")) {
			t.Errorf("read outside its namespace: %s", f.Name)
		}
		if _, ok := f.Props[namespaceProp]; ok {
			t.Errorf("%s keeps %s", f.Name, namespaceProp)
		}
	}
}

// A namespace named by an object-like macro of a name is that namespace, so a
// caller that writes the expansion binds to its members.
func TestCppNamespaceNamedByAMacroIsItsExpansion(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"http/lib.hpp": "#define HTTPLIB_NS app_http\nnamespace HTTPLIB_NS {\nclass Result {\n public:\n  int error() const { return 0; }\n};\n}\n",
		"main/use.cpp": "#include \"../http/lib.hpp\"\nint check(const app_http::Result &res) {\n  return res.error();\n}\n",
	})
	mustFact(t, ff, "http.app_http::Result::error")
	f := mustFact(t, ff, "main.check")
	if !hasRelation(f, facts.RelCalls, "http.app_http::Result::error") {
		t.Errorf("check calls %+v", f.Relations)
	}
}
