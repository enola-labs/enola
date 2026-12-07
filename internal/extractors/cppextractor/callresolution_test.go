package cppextractor

import (
	"bytes"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

type cppWireFact struct {
	ID, Kind, Name, File string
	Line                 int
	Props                map[string]any
	Relations            []struct {
		Kind, Target string
		TargetFile   string `json:"target_file"`
		TargetID     string `json:"target_id"`
	}
}

func cppExport(t *testing.T, ff []facts.Fact) []cppWireFact {
	t.Helper()
	s := facts.NewStore()
	s.Add(ff...)
	var buf bytes.Buffer
	if err := s.WriteJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	var out []cppWireFact
	for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		var f cppWireFact
		if err := json.Unmarshal(line, &f); err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

func cppExactCall(t *testing.T, ff []facts.Fact, sourceFile string, sourceLine int, targetFile string, targetLine int) {
	t.Helper()
	wire := cppExport(t, ff)
	byID := map[string][]cppWireFact{}
	for _, f := range wire {
		byID[f.ID] = append(byID[f.ID], f)
	}
	for _, f := range wire {
		if f.Kind != facts.KindSymbol || f.File != sourceFile || f.Line != sourceLine {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind != facts.RelCalls {
				continue
			}
			targets := byID[r.TargetID]
			if len(targets) == 1 && targets[0].File == targetFile && targets[0].Line == targetLine {
				return
			}
		}
	}
	t.Errorf("no exact exported call from %s:%d to %s:%d", sourceFile, sourceLine, targetFile, targetLine)
}

func TestCppIncludeHasPhysicalHeaderEndpoint(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/use.cpp":    "#include \"api/one.h\"\n#include \"api/two.h\"\n#include \"detail.cpp\"\n",
		"src/api/one.h":  "#pragma once\n",
		"src/api/two.h":  "#pragma once\n",
		"src/detail.cpp": "void detail() {}",
	})
	wire := cppExport(t, ff)
	byID := map[string][]cppWireFact{}
	for _, f := range wire {
		byID[f.ID] = append(byID[f.ID], f)
	}
	for line, expected := range map[int]string{1: "src/api/one.h", 2: "src/api/two.h", 3: "src/detail.cpp"} {
		found := false
		moduleFound := false
		for _, f := range wire {
			if f.Kind != facts.KindDependency || f.File != "src/use.cpp" || f.Line != line {
				continue
			}
			if imports := countImports(f); imports != 1 {
				t.Errorf("include line %d has %d imports, want one carrying both identities", line, imports)
			}
			for _, r := range f.Relations {
				targets := byID[r.TargetID]
				if r.Kind == facts.RelImports && r.TargetFile == expected && len(targets) == 1 && targets[0].File == expected {
					found = true
				}
				// The module stays the relation's target by name.
				if r.Kind == facts.RelImports && r.Target == path.Dir(expected) {
					moduleFound = true
				}
			}
		}
		if !found {
			t.Errorf("include line %d lacks physical endpoint %s", line, expected)
		}
		if !moduleFound {
			t.Errorf("include line %d lost module import %s", line, path.Dir(expected))
		}
	}
}

// The header an include lands on is reachable from the including files' file_refs,
// and the module the include names still is reachable as before.
func TestCppReverseImportsOfAHeaderFindItsIncluders(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/use.cpp":   "#include \"api/one.h\"\n",
		"src/other.cpp": "#include \"api/one.h\"\n",
		"src/api/one.h": "#pragma once\n",
		"src/api/two.h": "#pragma once\n",
	})
	g := facts.NewGraph(ff)
	files := map[string]bool{}
	for _, f := range g.ReverseFacts("src/api/one.h", facts.RelImports) {
		// The including file's file_ref relays the include; an include dependency is
		// not a dependent of the header.
		if f.Kind != facts.KindFileRef {
			t.Errorf("importer %s is a %s, want the including file's file_ref", f.Name, f.Kind)
		}
		files[f.File] = true
	}
	if len(files) != 2 || !files["src/use.cpp"] || !files["src/other.cpp"] {
		t.Errorf("includers of src/api/one.h = %v, want src/use.cpp and src/other.cpp", files)
	}
	if got := g.ReverseFacts("src/api/two.h", facts.RelImports); len(got) != 0 {
		t.Errorf("an unincluded header has importers: %+v", got)
	}
	if got := g.ReverseFacts("src/api", facts.RelImports); len(got) == 0 {
		t.Error("the module the include names lost its importers")
	}
}

func countImports(f cppWireFact) int {
	n := 0
	for _, r := range f.Relations {
		if r.Kind == facts.RelImports {
			n++
		}
	}
	return n
}

func TestCppFileLocalFunctionsAreNotMerged(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"plan/a.cpp": "namespace DB {\nstatic int getTraits() { return 1; }\nint first() { return getTraits(); }\n}",
		"plan/b.cpp": "namespace DB {\nstatic int getTraits(bool flag) { return flag; }\nint second() { return getTraits(true); }\n}",
	})
	cppExactCall(t, ff, "plan/a.cpp", 3, "plan/a.cpp", 2)
	cppExactCall(t, ff, "plan/b.cpp", 3, "plan/b.cpp", 2)
}

func TestCppInlineHeaderIncludedByTwoTranslationUnitsHasOneDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/shared.hpp": "inline int shared(int n) { return n; }",
		"src/a.cpp":      "#include \"shared.hpp\"\nint first() { return shared(1); }",
		"src/b.cpp":      "#include \"shared.hpp\"\nint second() { return shared(2); }",
	})
	definitions := 0
	for _, f := range ff {
		if cppCallable(f) && f.PropBool("has_body") && lastScopeComponent(f.Name) == "shared" {
			definitions++
			if f.File != "src/shared.hpp" || f.Line != 1 {
				t.Errorf("inline definition moved to %s:%d", f.File, f.Line)
			}
		}
	}
	if definitions != 1 {
		t.Fatalf("got %d shared inline definitions, want one", definitions)
	}
	cppExactCall(t, ff, "src/a.cpp", 2, "src/shared.hpp", 1)
	cppExactCall(t, ff, "src/b.cpp", 2, "src/shared.hpp", 1)
}

func TestCppInlineDefinitionsInSeparateFilesRetainSourceIdentity(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/a.cpp": "inline int shared(int n) { return n; }\nint first() { return shared(1); }",
		"src/b.cpp": "inline int shared(int n) { return n; }\nint second() { return shared(2); }",
	})
	// One name, as for any overloads; each definition keeps its file and line, and
	// the file makes their ids apart.
	files := map[string]bool{}
	for _, f := range ff {
		if cppCallable(f) && f.PropBool("has_body") && lastScopeComponent(f.Name) == "shared" {
			if f.Name != "src.shared" || f.Line != 1 {
				t.Errorf("inline definition is %s at %s:%d", f.Name, f.File, f.Line)
			}
			files[f.File] = true
		}
	}
	if len(files) != 2 || !files["src/a.cpp"] || !files["src/b.cpp"] {
		t.Fatalf("inline source locations lost: %v", files)
	}
	ids := map[string]string{}
	for _, f := range cppExport(t, ff) {
		if previous, exists := ids[f.ID]; exists && f.Kind == facts.KindSymbol {
			t.Errorf("duplicate exported ID %s at %s and %s", f.ID, previous, f.File)
		}
		ids[f.ID] = f.File
	}
}

func TestCppSameFileOverloadsShareOneName(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"io/buffer.hpp": "class Buffer { public:\nint read(char & c) { return 1; }\nint read(char * data, int n) { return n; }\n};",
	})
	var names []string
	for _, f := range ff {
		if cppCallable(f) && lastScopeComponent(f.Name) == "read" {
			names = append(names, f.Name)
		}
	}
	if len(names) != 2 || names[0] != names[1] || strings.Contains(names[0], "#") {
		t.Errorf("overloads of read are named %v, want two facts sharing one plain name", names)
	}
}

func cppNoExactCalls(t *testing.T, ff []facts.Fact, file string, lines ...int) {
	t.Helper()
	seen := map[int]bool{}
	for _, f := range cppExport(t, ff) {
		if f.File != file || f.Kind != facts.KindSymbol || f.Props["has_body"] != true {
			continue
		}
		for _, line := range lines {
			if f.Line != line {
				continue
			}
			seen[line] = true
			for _, r := range f.Relations {
				if r.Kind == facts.RelCalls && r.TargetID != "" {
					t.Errorf("%s:%d unexpectedly has exact call %+v", file, line, r)
				}
			}
		}
	}
	for _, line := range lines {
		if !seen[line] {
			t.Errorf("missing callable body at %s:%d", file, line)
		}
	}
}

func TestCppDiamondInheritanceKeepsSharedDeclaration(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/diamond.cpp": "class Base { public:\nvoid work() {}\n};\nclass Left : public virtual Base {};\nclass Right : public virtual Base {};\nclass Diamond : public Left, public Right { public:\nvoid run() { work(); }\n};",
	})
	cppExactCall(t, ff, "src/diamond.cpp", 7, "src/diamond.cpp", 2)
}

func TestCppAnonymousNamespaceFunctionsKeepFileIdentity(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/a.cpp": "namespace {\nint local() { return 1; }\n}\nint first() { return local(); }",
		"src/b.cpp": "namespace {\nint local() { return 2; }\n}\nint second() { return local(); }",
	})
	cppExactCall(t, ff, "src/a.cpp", 4, "src/a.cpp", 2)
	cppExactCall(t, ff, "src/b.cpp", 4, "src/b.cpp", 2)
}

func TestCppConflictingBasesDoNotFallBackToNamespace(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/a.cpp": "void next() {}\nclass Left { public: void next() {} };\nclass Right { public: void next() {} };\nclass Both : public Left, public Right { public: void run() { next(); } };",
	})
	cppNoExactCalls(t, ff, "src/a.cpp", 4)
}

func TestCppOverloadsKeepSeparateBodiesAndReachBoth(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"io/buffer.hpp": "class Buffer { public:\nint read(char & c) { return 1; }\nint read(char * data, int n) { return n; }\nvoid strict(char * data, int n);\n};",
		"io/buffer.cpp": "#include \"buffer.hpp\"\nvoid Buffer::strict(char * data, int n) { read(data, n); }",
	})
	// Both overloads keep their body and location, and share the name the call
	// names: the call reaches the pair.
	cppCallLinesIn(t, ff, "io/buffer.cpp", 2, "io/buffer.hpp", []int{2, 3})
}

func TestCppBareCallFindsInheritedMember(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"io/buffer.hpp": "class Writer { public:\nvoid next() {}\n};\nclass Descriptor : public Writer { public: void sync(); };\nclass Reader { public: bool next() { return true; } };",
		"io/buffer.cpp": "#include \"buffer.hpp\"\nvoid Descriptor::sync() { next(); }",
	})
	cppExactCall(t, ff, "io/buffer.cpp", 2, "io/buffer.hpp", 2)
}

func TestCppBareCallThroughTemplateBaseKeepsConcreteType(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"io/buffer.hpp": "namespace DB {\nclass Writer { public: void next() {} };\nclass Reader { public: bool next() { return true; } };\ntemplate<typename Base> class OwnMemory : public Base {};\nclass FileBase : public OwnMemory<Writer> {};\nclass Descriptor : public FileBase { public: void sync(); };\nclass ReaderDescriptor : public OwnMemory<Reader> { public: void refill(); };\n}",
		"io/buffer.cpp": "#include \"buffer.hpp\"\nnamespace DB {\nvoid Descriptor::sync() { next(); }\nvoid ReaderDescriptor::refill() { next(); }\n}",
	})
	cppExactCall(t, ff, "io/buffer.cpp", 3, "io/buffer.hpp", 2)
	cppExactCall(t, ff, "io/buffer.cpp", 4, "io/buffer.hpp", 3)
}

func TestCppAmbiguousOverloadAndConstrainedTemplateReachEveryCandidate(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/a.cpp": "void pick(int n) {}\nvoid pick(double n) {}\nvoid run(int n) { pick(n); }\ntemplate<typename T> class Local { public:\nint get() const requires Small<T> { return 1; }\nint get() const requires (!Small<T>) { return 2; }\nint use() const { return get(); }\n};",
	})
	wire := cppExport(t, ff)
	// Argument conversion and constraints are not modeled: every overload the
	// call could name stays reachable, and no declaration is merged away.
	cppCallLines(t, ff, "src/a.cpp", 3, []int{1, 2})
	cppCallLines(t, ff, "src/a.cpp", 7, []int{5, 6})
	for _, line := range []int{1, 2, 5, 6} {
		found := false
		for _, f := range wire {
			if f.Kind == facts.KindSymbol && f.Line == line {
				found = true
			}
		}
		if !found {
			t.Errorf("declaration at line %d was merged away", line)
		}
	}
}

func TestCppExplicitTemplateArgumentCountReachesTheSharedName(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/a.cpp": "class Store { public:\ntemplate<typename T, int slot> static T load() { return T(); }\ntemplate<int slot> static int load() { return 0; }\nint use() { return load<3>(); }\n};",
	})
	// Overloads of one file share a name: the call reaches both, and the template
	// argument count that would pick one is not modeled.
	cppCallLines(t, ff, "src/a.cpp", 4, []int{2, 3})
}

func TestCppVariadicAndDefaultTemplateOverloadsAreReachedByName(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/a.cpp": "void pick() {}\nvoid pick(...) {}\nvoid run() { pick(); }\ntemplate<class T = int> void choose() {}\nvoid choose() {}\nvoid use() { choose<>(); }",
	})
	cppCallLines(t, ff, "src/a.cpp", 3, []int{1, 2})
	cppCallLines(t, ff, "src/a.cpp", 6, []int{4, 5})
}

func TestCppIncludeInsideInitializerIsRecordedOnce(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/table.c":  "#include \"values.h\"\nint values[] = {\n#include \"values.h\"\n};",
		"src/values.h": "1,2,3,",
	})
	seen := map[int]int{}
	for _, f := range ff {
		if f.Kind == facts.KindDependency && f.File == "src/table.c" {
			seen[f.Line]++
		}
	}
	if seen[1] != 1 || seen[3] != 1 {
		t.Errorf("include counts by line = %v", seen)
	}
}

func TestCppFluentCallsFollowDeclaredReturns(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/parser.hpp": "class Parser { public:\nParser & users() { return *this; }\nParser & roles() { return *this; }\nParser & all() { return *this; }\n};",
		"src/parser.cpp": "#include \"parser.hpp\"\nvoid parse() { Parser p; p.users().roles().all(); }",
	})
	for _, line := range []int{2, 3, 4} {
		cppExactCall(t, ff, "src/parser.cpp", 2, "src/parser.hpp", line)
	}
}

func TestCppNestedClassCanCallOuterStaticField(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/store.hpp": "class Storage { public:\nvoid destroy() {}\nstatic Storage storage;\nstruct Cleaner;\n};",
		"src/store.cpp": "#include \"store.hpp\"\nstruct Storage::Cleaner {\nvoid run() { storage.destroy(); }\n};",
	})
	cppExactCall(t, ff, "src/store.cpp", 3, "src/store.hpp", 2)
}

func TestCppInlineNestedClassCanCallOuterStaticField(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/store.cpp": "class Storage { public: void destroy() {} };\nclass Owner { public: static Storage storage;\nstruct Cleaner {\nvoid run() { storage.destroy(); }\n};\n};",
	})
	cppExactCall(t, ff, "src/store.cpp", 4, "src/store.cpp", 1)
}

func TestCppNestedTypeDoesNotBindAnUnqualifiedConstructionOutsideOwner(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/nested.cpp": "class Outer { public: struct Inner { int value; }; };\nvoid qualified() { Outer::Inner value; }\nvoid bare() { Inner value; }",
	})
	qualified := mustFact(t, ff, "src.qualified")
	if !hasRelation(qualified, facts.RelInstantiates, "src.Outer::Inner") {
		t.Errorf("qualified nested type did not bind: %+v", qualified.Relations)
	}
	bare := mustFact(t, ff, "src.bare")
	for _, r := range bare.Relations {
		if r.Kind == facts.RelInstantiates {
			t.Errorf("unqualified nested type escaped its owner: %+v", r)
		}
	}
}

func TestCppNestedReceiverDoesNotSkipAFieldOrLocalShadow(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/store.cpp": "class Storage { public: void destroy() {} static Storage storage;\nstruct Cleaner {\nint storage;\nvoid run() { storage.destroy(); }\nvoid local(int storage) { storage.destroy(); }\n};\n};",
	})
	cppNoExactCalls(t, ff, "src/store.cpp", 4, 5)
}

func TestCppConditionalMembersAndSmartPointerArrowCalls(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/context.hpp":     "class Context;\nusing ContextPtr = std::shared_ptr<const Context>;\nclass Context { public:\n#if FEATURE\nint first();\n#else\nint second();\n#endif\nstatic ContextPtr instance() { return {}; }\nint kind() const { return 1; }\n};",
		"src/context.cpp":     "#include \"context.hpp\"\nint run() { return Context::instance()->kind(); }\nint wrapperOnly() { return Context::instance().kind(); }\n#include \"extra/alias.hpp\"",
		"src/extra/alias.hpp": "#include \"../context.hpp\"\nusing ContextPtr = std::shared_ptr<const Context>;",
	})
	cppExactCall(t, ff, "src/context.cpp", 2, "src/context.hpp", 9)
	cppExactCall(t, ff, "src/context.cpp", 2, "src/context.hpp", 10)
	wrapperSeen := false
	for _, f := range cppExport(t, ff) {
		if f.File != "src/context.cpp" || f.Line != 3 || f.Props["has_body"] != true {
			continue
		}
		wrapperSeen = true
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && r.Target == "src.Context::kind" {
				t.Error("dot call on smart pointer resolved to pointee")
			}
		}
	}
	if !wrapperSeen {
		t.Error("wrapperOnly callable body is missing")
	}
	for _, name := range []string{"src.Context::first", "src.Context::second"} {
		mustFact(t, ff, name)
	}
}

// A class and its inline accessor live in a header, the
// out-of-line method in a .cpp elsewhere. The bare call is the class's member,
// even when another class in the repository also has a method of that name.
func TestCppBareCallInOutOfLineMethodReachesHeaderInlineMember(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/lib/types.hpp":         "#pragma once\nnamespace lib {\nclass LogicalType {\npublic:\n\tLogicalType(int a, int b);\n\tint id() const { return 1; }\n\tLogicalType Copy() const;\n};\n}\n",
		"src/common/types.cpp":          "#include \"lib/types.hpp\"\nnamespace lib {\nLogicalType LogicalType::Copy() const {\n\treturn LogicalType(id(), 2);\n}\n}\n",
		"third_party/thirdparty/prog.h": "namespace thirdparty {\nclass Prog {\npublic:\n\tclass Inst {\n\tpublic:\n\t\tint id() const { return 2; }\n\t};\n};\n}\n",
	})
	cppExactCall(t, ff, "src/common/types.cpp", 3, "include/lib/types.hpp", 6)
}

// cppCallLines asserts that the callable body at file:line calls exactly the
// declarations starting at wantLines, in the same file.
func cppCallLines(t *testing.T, ff []facts.Fact, file string, line int, wantLines []int) {
	t.Helper()
	cppCallLinesIn(t, ff, file, line, file, wantLines)
}

// cppCallLinesIn is cppCallLines for targets declared in targetFile.
func cppCallLinesIn(t *testing.T, ff []facts.Fact, file string, line int, targetFile string, wantLines []int) {
	t.Helper()
	wire := cppExport(t, ff)
	byID := map[string][]cppWireFact{}
	for _, f := range wire {
		byID[f.ID] = append(byID[f.ID], f)
	}
	var got []int
	for _, f := range wire {
		if f.Kind != facts.KindSymbol || f.File != file || f.Line != line || f.Props["has_body"] != true {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind != facts.RelCalls || r.TargetID == "" {
				continue
			}
			// Facts of one name and file share an identity: the call reaches each.
			for _, target := range byID[r.TargetID] {
				if target.File == targetFile {
					got = append(got, target.Line)
				}
			}
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, wantLines) {
		t.Errorf("%s:%d calls declarations at lines %v, want %v", file, line, got, wantLines)
	}
}

// an alias): they are one function. A second overload that only a prototype
// declares must not be merged into it.
func TestCppPrototypeSpelledDifferentlyMergesWithItsDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/f.hpp": "#define BF_ARG int, int\nvoid BF_NodeX(BF_ARG);\nvoid BF_Wide(BF_ARG);\nvoid pick(int n);\nvoid pick(double n);\n",
		"src/f.cpp": "#include \"f.hpp\"\n#define ARGS int a, int b\nvoid BF_NodeX(ARGS) {}\nvoid BF_Wide(int a, int b, int c) {}\nvoid pick(int n) {}\n",
	})
	count := map[string]int{}
	for _, f := range ff {
		if cppCallable(f) {
			count[f.Name]++
		}
	}
	if n := count["src.BF_NodeX"]; n != 1 {
		t.Errorf("BF_NodeX has %d facts, want its prototype and definition merged into 1", n)
	}
	if n := count["src.BF_Wide"]; n != 1 {
		t.Errorf("BF_Wide has %d facts: a macro parameter list merges with the definition whatever its count", n)
	}
	if n := count["src.pick"]; n != 2 {
		t.Errorf("pick has %d facts, want 2: the double overload is only declared", n)
	}
}

// Equal parameter counts say nothing when the types are distinct: a prototype of
// f(double) is not the declaration of a definition of f(int).
func TestCppPrototypeOfADifferentTypeDoesNotMergeWithAnEqualCountDefinition(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/f.hpp": "void scale(double v);\nvoid keep(Widget w);\n",
		"src/f.cpp": "#include \"f.hpp\"\nvoid scale(int v) {}\nvoid keep(Gadget g) {}\n",
	})
	count := map[string]int{}
	for _, f := range ff {
		if cppCallable(f) {
			count[f.Name]++
		}
	}
	if count["src.scale"] != 2 || count["src.keep"] != 2 {
		t.Errorf("scale has %d facts and keep %d, want 2 each: their parameter types differ", count["src.scale"], count["src.keep"])
	}
}

// Overloads of a member that two bases both declare are as ambiguous as one member:
// the call names neither base.
func TestCppOverloadedMemberOfConflictingBasesIsNotBound(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/a.cpp": "void next() {}\nclass Left { public: void next() {}\nvoid next(int n) {} };\nclass Right { public: void next() {}\nvoid next(double n) {} };\nclass Both : public Left, public Right { public: void run() { next(); } };",
	})
	cppNoExactCalls(t, ff, "src/a.cpp", 6)
}

// A function named like a class (a factory for the type it returns) must not
// stop a written use of the class from instantiating it.
func TestCppFunctionNamedLikeAClassStillInstantiatesTheClass(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"core/h.hpp": "template <int N> class IVec { public: int a; };\nint f() {\n  IVec<2> x;\n  return 0;\n}\ntemplate <int N> IVec<N> IVec(int a) { IVec<N> r; return r; }\n",
	})
	for _, f := range ff {
		if f.Name == "core.f" && containsRelation(f.Relations, facts.Relation{Kind: facts.RelInstantiates, Target: "core.IVec"}) {
			return
		}
	}
	t.Error("f no longer instantiates the class IVec once a function shares its name")
}

// A nested struct used by its simple name
// inside the owner's out-of-line method. The local's type is the nested class.
func TestCppNestedTypeLocalInOwnersMethodResolvesItsMembers(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"inc/format.hpp": "namespace duck {\nclass Format {\npublic:\n\tstruct Result {\n\t\tbool Fail() const;\n\t};\n\tbool Try() const;\n};\n}\n",
		"src/format.cpp": "#include \"format.hpp\"\nnamespace duck {\nbool Format::Try() const {\n\tResult r;\n\treturn r.Fail();\n}\n}\n",
	})
	cppCallLinesIn(t, ff, "src/format.cpp", 3, "inc/format.hpp", []int{5})
}

// A file-local function called from an inline method of a nested class: the
// enclosing scopes of the method include the nested class, which is a type
// under its qualified name only.
func TestCppNestedClassMethodCallsFileLocalFunction(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/merge.cpp": "namespace duck {\nstatic bool IsSame(int a, int b) { return a == b; }\nclass Merger {\npublic:\n\tclass Index {\n\tpublic:\n\t\tbool Contains(int x) const { return IsSame(x, 1); }\n\t};\n};\n}\n",
	})
	cppExactCall(t, ff, "src/merge.cpp", 7, "src/merge.cpp", 2)
}

// An all-caps parameter type is a macro only on evidence: the project defines the
// name and declares no type of it. ID is a struct here, and EXTERN is defined
// nowhere, so neither prototype is the declaration of the double definition.
func TestCppUppercaseParameterTypeIsNoMacroWithoutEvidence(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/f.hpp": "struct ID { int v; };\nvoid choose(ID id);\nvoid pick(EXTERN e);\n",
		"src/f.cpp": "#include \"f.hpp\"\nvoid choose(double d) {}\nvoid pick(double d) {}\n",
	})
	count := map[string]int{}
	for _, f := range ff {
		if cppCallable(f) {
			count[f.Name]++
		}
	}
	if count["src.choose"] != 2 || count["src.pick"] != 2 {
		t.Errorf("choose has %d facts and pick %d, want 2 each: ID is a struct and EXTERN no macro", count["src.choose"], count["src.pick"])
	}
}

// Two classes nest a type of one name: a local says which by its qualified type, and
// a factory by the class it is called in.
func TestCppNestedTypesOfOneNameKeepTheirOwner(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/bits.h": `#include <memory>
namespace app {
class Bits { public: class Iterator { public: void Advance(); }; };
class Maps { public: class Iterator { public: void Advance(); }; };
class One { struct impl { int a; }; std::unique_ptr<impl> p; public: void make(); };
class Two { struct impl { int a; }; std::unique_ptr<impl> p; public: void make(); };
void walk();
}`,
		"src/bits.cpp": `#include "bits.h"
namespace app {
void Bits::Iterator::Advance() {}
void Maps::Iterator::Advance() {}
void walk() { Bits::Iterator it; it.Advance(); }
void One::make() { p = std::make_unique<impl>(); }
void Two::make() { p = std::make_unique<impl>(); }
}`,
	})
	want := map[string]string{
		"src.app::walk":      "calls src.app::Bits::Iterator::Advance",
		"src.app::One::make": "instantiates src.app::One::impl",
		"src.app::Two::make": "instantiates src.app::Two::impl",
	}
	for _, f := range ff {
		w, ok := want[f.Name]
		if !ok || f.Kind != facts.KindSymbol {
			continue
		}
		var got []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls || r.Kind == facts.RelInstantiates {
				got = append(got, r.Kind+" "+r.Target)
			}
		}
		if !slices.Contains(got, w) {
			t.Errorf("%s: %v, want %s", f.Name, got, w)
		}
	}
}

// A short name two libraries declare binds to the one the caller's includes reach
// when the other is out of its sight altogether.
func TestCppAmbiguousShortNameBindsToTheOneInSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"third_party/http/http.hpp":  "namespace detail { inline int parse_int(const char *s) { return 0; } }\n",
		"third_party/float/float.h":  "namespace ff { inline int parse_int(const char *s) { return 1; } }\n",
		"third_party/http/server.cc": "#include \"http.hpp\"\nint quality(const char *s) { return parse_int(s); }\n",
		"src/both.cc":                "#include \"../third_party/http/http.hpp\"\n#include \"../third_party/float/float.h\"\nint both(const char *s) { return parse_int(s); }\n",
	})
	if q := mustFact(t, ff, "third_party/http.quality"); !hasRelation(q, facts.RelCalls, "third_party/http.detail::parse_int") {
		t.Errorf("quality sees only the http parse_int, got %+v", q.Relations)
	}
	for _, r := range mustFact(t, ff, "src.both").Relations {
		if r.Kind == facts.RelCalls && strings.HasSuffix(r.Target, "::parse_int") {
			t.Errorf("both sees two parse_int: no binding, got %+v", r)
		}
	}
}

// A header's static is declared only in the files that include that header: a
// file whose directory reaches the header's directory, but not that header, calls
// another function of the name (a system header's), so the call stays open.
func TestCppAmbiguousShortNameDoesNotBindAHeaderStaticOfADirectoryInSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"lib/hx/api.h":    "int hx_run(void);\n",
		"lib/hx/hx_omp.h": "static inline int thread_num(void) { return 0; }\n",
		"lib/hx/hx.c":     "#include \"hx_omp.h\"\nint hx_run(void) { return thread_num(); }\n",
		"gk/omp.c":        "int thread_num(void) { return 0; }\n",
		"app/msg.cpp":     "#include \"../lib/hx/api.h\"\n#include <omp.h>\nint current(void) { return thread_num(); }\n",
	})
	if run := mustFact(t, ff, "lib/hx.hx_run"); !hasRelation(run, facts.RelCalls, "lib/hx.thread_num@hx_omp_h") {
		t.Errorf("hx_run includes the header: its static, got %+v", run.Relations)
	}
	for _, r := range mustFact(t, ff, "app.current").Relations {
		if r.Kind == facts.RelCalls && strings.Contains(r.Target, "thread_num") && r.Target != "app.thread_num" {
			t.Errorf("current never includes hx_omp.h: no binding, got %+v", r)
		}
	}
}

// A pointer receiver of a class's nested type, written by its simple name in a
// member, is that nested type, not a namesake elsewhere that has the member.
func TestCppPointerReceiverOfANestedTypeIsTheNestedType(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"jit/ren.h":                 "#include <stack.h>\nclass Ren {\n  struct Node;\n  class Stack {\n   public:\n    Node* Top() { return 0; }\n  };\n  void Dump(Stack* stack);\n};\n",
		"jit/ren.cpp":               "#include \"ren.h\"\nvoid Ren::Dump(Stack* stack) { stack->Top(); }\n",
		"inc/stack.h":               "class Stack { public: void Push(int); };\n",
		"ext/json/internal/stack.h": "namespace internal {\nclass Stack { public: int* Top() { return 0; } };\n}\n",
		"ext/json/a.cpp":            "int a() { return 0; }\n",
	})
	if dump := mustFact(t, ff, "jit.Ren::Dump"); !hasRelation(dump, facts.RelCalls, "jit.Ren::Stack::Top") {
		t.Errorf("Dump calls its own nested Stack's Top, got %+v", dump.Relations)
	}
}

// A single-header library calls its own function by a short name another library
// in sight also declares: the one in the caller's file is the one it means.
func TestCppAmbiguousShortNameBindsToTheOneInTheCallersFile(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"third_party/http/http.hpp": "#include \"../float/float.h\"\nnamespace detail { inline int parse_int(const char *s) { return 0; } }\nint quality(const char *s) { return parse_int(s); }\n",
		"third_party/float/float.h": "namespace ff { inline int parse_int(const char *s) { return 1; } }\n",
		"src/main.cc":               "int main() { return 0; }\n",
	})
	if q := mustFact(t, ff, "third_party/http.quality"); !hasRelation(q, facts.RelCalls, "third_party/http.detail::parse_int") {
		t.Errorf("quality calls the parse_int its own file declares, got %+v", q.Relations)
	}
}

// A member of a class template defined out of line names the class's nested type
// by its simple name: the nested one, not a namespace-level namesake elsewhere.
func TestCppReceiverInAnOutOfLineTemplateMemberIsTheNestedType(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"platform/tree.h":     "namespace dart {\ntemplate <typename K, class V>\nclass Tree {\n public:\n  class Node {\n   public:\n    Node* left() { return left_; }\n    Node* left_;\n  };\n  void Walk();\n  Node* root_;\n};\n}\n",
		"platform/tree-inl.h": "#include \"tree.h\"\nnamespace dart {\ntemplate <typename K, class V>\nvoid Tree<K, V>::Walk() {\n  Node* node = root_;\n  node->left();\n}\n}\n",
		"platform/utils.cc":   "#include \"tree-inl.h\"\n",
		"heap/node.h":         "namespace dart {\nclass Node {\n public:\n  Node* left() { return 0; }\n};\n}\n",
		"heap/heap.cc":        "#include \"node.h\"\n#include \"../platform/tree-inl.h\"\n",
	})
	walk := mustFact(t, ff, "platform.dart::Tree<K, V>::Walk")
	if !hasRelation(walk, facts.RelCalls, "platform.dart::Tree::Node::left") || hasRelation(walk, facts.RelCalls, "heap.dart::Node::left") {
		t.Errorf("Walk calls its own nested Node's left, got %+v", walk.Relations)
	}
}

// A class template another directory copies, which the grammar cannot read here,
// does not lend the copy's nested type to an out-of-line member: the copy is only
// maybe in sight.
func TestCppOutOfLineTemplateMemberIgnoresAnotherCopysNestedType(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"inc/shash.h":     "template <typename T>\nclass EMPTY_BASES SHash : public T {\n public:\n  class EMPTY_BASES Iterator : public Index {};\n  Iterator Begin() const;\n};\n",
		"inc/shash.inl":   "#include \"shash.h\"\n#include \"rhassert.h\"\ntemplate <typename T>\ntypename SHash<T>::Iterator SHash<T>::Begin() const {\n  return Iterator(this);\n}\n",
		"inc/util.cpp":    "#include \"shash.inl\"\n",
		"aot/shash.h":     "template <typename T>\nclass SHash {\n public:\n  class Iterator {\n   public:\n    Iterator(const SHash* h) {}\n  };\n  Iterator Begin() const;\n};\n",
		"aot/runtime.cpp": "#include \"shash.h\"\n",
		"aot/rhassert.h":  "int rh_assert(int);\n",
		"gc/rhassert.h":   "int gc_assert(int);\n",
	})
	for _, f := range ff {
		if f.File != "inc/shash.inl" {
			continue
		}
		for _, r := range f.Relations {
			if strings.HasPrefix(r.Target, "aot.") {
				t.Errorf("%s reaches into the other copy: %+v", f.Name, r)
			}
		}
	}
}

// A pointer receiver's type named like a class of the caller's namespace that the
// caller cannot see is not that class: the one it includes keeps the call.
func TestCppPointerReceiverIgnoresANamespaceNamesakeOutOfSight(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"fml/task_runner.h":      "namespace fml {\nclass TaskRunner {\n public:\n  void PostTask(int task);\n};\n}\n",
		"fml/task_runner.cc":     "#include \"task_runner.h\"\nnamespace fml {\nvoid TaskRunner::PostTask(int task) {}\n}\n",
		"windows/task_runner.h":  "namespace flutter {\nclass TaskRunner {\n public:\n  void Post(int task);\n};\n}\n",
		"windows/task_runner.cc": "#include \"task_runner.h\"\nnamespace flutter {\nvoid TaskRunner::Post(int task) {}\n}\n",
		"ui/response.cc":         "#include \"../fml/task_runner.h\"\nnamespace flutter {\nvoid Complete(TaskRunner* runner) {\n  runner->PostTask(1);\n}\n}\n",
	})
	if c := mustFact(t, ff, "ui.flutter::Complete"); !hasRelation(c, facts.RelCalls, "fml.fml::TaskRunner::PostTask") {
		t.Errorf("Complete calls the TaskRunner it includes, got %+v", c.Relations)
	}
}
