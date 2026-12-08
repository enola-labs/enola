package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestReadsAsCpp(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      bool
	}{
		{"template", "#ifndef A_H\n#define A_H\ntemplate <typename V> struct traits;\n#endif\n", true},
		{"namespace", "namespace gmm {\n  void f();\n}\n", true},
		{"namespace, brace below", "inline namespace a::b // x\n{\n}\n", true},
		{"class", "class Box : public Base<int, 4> {\n};\n", true},
		{"class, brace below", "class API Box\n{\n};\n", true},
		{"access", "struct box {\n  private:\n   int x;\n};\n", true},
		{"a comment", "/*\n template <class T>\n * namespace x {\n */\n// template <class T>\nint f(void);\n", false},
		{"a comment opened after code", "int f(void); /* as\ntemplate <class T>\n*/\n", false},
		{"__cplusplus", "#ifdef __cplusplus\nnamespace std {\ntemplate <class T> class X {};\n}\n#else\nint f(void);\n#endif\n", false},
		{"nested under __cplusplus", "#if defined(__cplusplus)\n#if __GNUC__\ntemplate <class T> T f();\n#endif\nextern \"C\" {\n#endif\nint g(void);\n", false},
		{"written for both", "#ifdef __CUDACC__\ntemplate <class T> void g();\n#endif\n#ifdef __cplusplus\nextern \"C\" {\n#endif\nint f(void);\n", false},
		{"a C++ standard asked for", "#if __cplusplus >= 201103L\n#endif\n#if defined(__cplusplus) && __cplusplus > 1\n#endif\nnamespace x {\n}\n", true},
		{"shared with shaders", "#ifdef __METAL_VERSION__\nnamespace m {\n}\n#endif\nint f(void);\n", false},
		{"a macro", "#define T \\\ntemplate <class T> \\\nclass X {\nint f(void);\n", false},
		{"names C allows", "class = 1;\nint namespace;\nnamespace = template < 3;\nstruct class { int public; };\nunsigned private:1;\n", false},
		{"a forward class", "@class Foo;\nclass Foo;\n", false},
		{"a namespace alias", "namespace fs = std::filesystem;\n", false},
		{"C", "static inline int f(void) { return 1; }\n", false},
	} {
		if got := readsAsCpp([]byte(c.src)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A header-only C++ library has no C++ source to say what its headers are.
func TestHeaderOnlyCppLibraryIsReadAsCpp(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"gmm/conjugated.h": `
namespace gmm {
  template <typename V> struct linalg_traits;
  template <typename V> struct linalg_traits<conjugated<V> > {
    static int size(const V &v) { return 1; }
    static int begin(const V &v) { return size(v); }
  };
}
`,
		"gmm/config.h": "#define GMM 1\nint gmm_version(void);\n",
		"src/main.c":   "int main(void) { return 0; }\n",
	})
	f := mustFact(t, ff, "gmm.gmm::linalg_traits::begin")
	if f.PropString("language") != langCpp || f.PropString("receiver") == "" {
		t.Errorf("begin is a member read as C++: %+v", f.Props)
	}
	if v := mustFact(t, ff, "gmm.gmm_version"); v.PropString("language") != langC {
		t.Errorf("a header with nothing of C++ stays C, got %s", v.PropString("language"))
	}
	if _, ok := findFact(ff, "gmm.begin"); ok {
		t.Error("begin is also a free function")
	}
	if m := mustFact(t, ff, "gmm"); m.Kind != facts.KindModule || m.PropString("language") != langCpp {
		t.Errorf("the module is C++: %+v", m.Props)
	}
}

// What an Objective-C++ source implements is not read, so its header's C++ is not.
func TestHeaderBesideObjectiveCStaysC(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"ios/context.h":  "namespace ios {\nclass Context {\n public:\n  void Make();\n};\n}\n",
		"ios/context.mm": "#include \"context.h\"\nvoid ios::Context::Make() {}\n",
		"src/main.c":     "int main(void) { return 0; }\n",
	})
	if _, ok := findFact(ff, "ios.ios::Context"); ok {
		t.Error("the class of an Objective-C++ source's header is declared")
	}
}

// A header read as C++ by its content may name its classes behind an export macro
// (`class DLL_API Name {`), which the grammar reads as a function returning
// `class DLL_API`; the class's members then leak out as free functions.
func TestClassBehindMacroInHeaderReadByContent(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"ann/include/ann/perf.h": `
#ifdef _WIN32
#define DLL_API __declspec(dllexport)
#else
#define DLL_API
#endif
class DLL_API PointSet {
public:
	virtual ~PointSet() {}
	virtual int nPoints() = 0;
};
class DLL_API Tree : public PointSet {
public:
	int nPoints() { return 0; }
};
class DLL_API SampStat {
	int n;
public :
	void reset()
	{
		n = 0;
	}
	SampStat() { reset(); }
	void operator+=(double x) { n++; }
	int samples() { return n; }
};
`,
		"src/main.c": "int main(void) { return 0; }\n",
	})
	for _, name := range []string{"ann/include/ann.SampStat::samples", "ann/include/ann.SampStat::reset",
		"ann/include/ann.Tree::nPoints", "ann/include/ann.PointSet"} {
		mustFact(t, ff, name)
	}
	for _, name := range []string{"ann/include/ann.samples", "ann/include/ann.reset", "ann/include/ann.operator+="} {
		if f, ok := findFact(ff, name); ok {
			t.Errorf("%s is a free %s", name, f.PropString("symbol_kind"))
		}
	}
	if f := mustFact(t, ff, "ann/include/ann.SampStat"); f.PropString("symbol_kind") != "class" {
		t.Errorf("SampStat is a %s", f.PropString("symbol_kind"))
	}
}

func TestBlankClassMacros(t *testing.T) {
	macros := macroTable{"DLL_API": {}, "ATTR": {}, "FN": {params: []string{"x"}}}
	for _, c := range []struct{ src, want string }{
		{"class DLL_API Box {", "class         Box {"},
		{"  struct DLL_API ATTR Box : public Base", "  struct              Box : public Base"},
		{"class DLL_API Box final", "class         Box final"},
		{"class DLL_API Box\n{", "class         Box\n{"},
		{"class DLL_API Box;", "class DLL_API Box;"},
		{"struct DLL_API box = {0};", "struct DLL_API box = {0};"},
		{"class DLL_API Box::Inner {", "class DLL_API Box::Inner {"},
		{"class UNDEFINED_API Box {", "class UNDEFINED_API Box {"},
		{"class FN Box {", "class FN Box {"},
		{"class Box final {", "class Box final {"},
		{"class Box {", "class Box {"},
	} {
		if got := string(blankClassMacros([]byte(c.src), macros)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.src, got, c.want)
		}
	}
}

func TestNamespaceMacroInHeaderReadByContent(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"json/config.h": "#define JSON_NAMESPACE json\n#define JSON_NAMESPACE_BEGIN namespace JSON_NAMESPACE {\n#define JSON_NAMESPACE_END }\n",
		"json/internal/pow.h": `#include "../config.h"
JSON_NAMESPACE_BEGIN
namespace internal {
inline int PowByIndex(int i) { return i; }
inline int Pow(int e) { return PowByIndex(e); }
} // namespace internal
JSON_NAMESPACE_END
`,
		"src/main.c": "int main(void) { return 0; }\n",
	})
	pow := mustFact(t, ff, "json/internal.json::internal::Pow")
	if !hasRelation(pow, facts.RelCalls, "json/internal.json::internal::PowByIndex") {
		t.Errorf("Pow calls PowByIndex, got %+v", pow.Relations)
	}
}

// An opening whose expansion is longer than the macro's name cannot replace it in
// place: the lines are blanked and the declarations read without the namespace.
func TestNamespaceMacroLongerThanItsNameIsBlanked(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"json/config.h": "#define JSON_NAMESPACE json\n#define JSON_BEGIN namespace JSON_NAMESPACE {\n#define JSON_END }\n",
		"json/internal/pow.h": `#include "../config.h"
JSON_BEGIN
namespace internal {
inline int PowByIndex(int i) { return i; }
inline int Pow(int e) { return PowByIndex(e); }
} // namespace internal
JSON_END
`,
		"src/main.c": "int main(void) { return 0; }\n",
	})
	pow := mustFact(t, ff, "json/internal.internal::Pow")
	if !hasRelation(pow, facts.RelCalls, "json/internal.internal::PowByIndex") {
		t.Errorf("Pow calls PowByIndex, got %+v", pow.Relations)
	}
}

func TestNamespaceExpansion(t *testing.T) {
	macros := macroTable{}
	collectMacros([]byte("#define A namespace a { namespace b::c {\n#define Z } }\n#define F(x) namespace x {\n#define E extern \"C\" {\n#define N\n"), macros)
	for name, want := range map[string]bool{"A": true, "Z": true, "F": false, "E": false, "N": false, "missing": false} {
		if _, got := namespaceExpansion(macros, name); got != want {
			t.Errorf("namespaceExpansion(%s) ok = %v, want %v", name, got, want)
		}
	}
	collectMacros([]byte("#define NS my::json\n#define B namespace NS { namespace detail {\n"), macros)
	if got, _ := namespaceExpansion(macros, "B"); got != "namespace my::json { namespace detail {" {
		t.Errorf("namespaceExpansion(B) = %q", got)
	}
}
