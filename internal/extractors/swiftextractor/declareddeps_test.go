package swiftextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// An `import Lib` that Package.swift also declares is one dependency carrying the
// manifest, filed at the import. A dependency the manifest declares and no file
// imports is kept, marked declared_only.
func TestImportAndDeclaredDependencyAreOneFact(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": `// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Kit",
    targets: [
        .target(name: "Lib"),
        .executableTarget(name: "Helper"),
        .executableTarget(name: "App", dependencies: ["Lib", "Helper"]),
    ]
)
`,
		"Sources/Lib/Lib.swift":        "public func compute() -> Int { 1 }\n",
		"Sources/Helper/main.swift":    "print(1)\n",
		"Sources/App/App.swift":        "import Lib\n\nfunc run() -> Int { compute() }\n",
		"Sources/App/Other.swift":      "import Lib\n",
		"Sources/App/Foundation.swift": "import Foundation\n",
	})
	byName := map[string][]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindDependency {
			byName[f.Name] = append(byName[f.Name], f)
		}
	}
	if got := byName["Sources/App -> Lib"]; len(got) != 0 {
		t.Errorf("the bare-named import survived beside the declared one: %v", got)
	}
	lib := byName["Sources/App -> Sources/Lib"]
	if len(lib) != 2 {
		t.Fatalf("App -> Lib facts = %v, want one per importing file", lib)
	}
	for _, f := range lib {
		if spm, _ := f.PropAny("spm").(bool); !spm || f.PropString("manifest") != "Package.swift" {
			t.Errorf("import %s:%d lacks the manifest's props: %v", f.File, f.Line, f.Props)
		}
		if f.PropAny(propDeclaredOnly) != nil {
			t.Errorf("an imported dependency is marked declared_only: %s", f.File)
		}
		if f.Line != 1 {
			t.Errorf("import filed at line %d, want the import's", f.Line)
		}
		if ml, _ := f.PropAny("manifest_line").(int); ml != 9 {
			t.Errorf("import %s manifest_line = %v, want 9", f.File, f.PropAny("manifest_line"))
		}
	}
	helper := byName["Sources/App -> Sources/Helper"]
	if len(helper) != 1 {
		t.Fatalf("App -> Helper facts = %v", helper)
	}
	if only, _ := helper[0].PropAny(propDeclaredOnly).(bool); !only {
		t.Errorf("a dependency no file imports is not declared_only: %v", helper[0].Props)
	}
	// No line of the source file it is filed in states the edge: the manifest's line
	// is its own property (bughunt 398).
	if helper[0].Line != 0 {
		t.Errorf("declared-only %s:%d carries a line of another file", helper[0].File, helper[0].Line)
	}
	if ml, _ := helper[0].PropAny("manifest_line").(int); ml != 9 {
		t.Errorf("declared-only manifest_line = %v, want 9", helper[0].PropAny("manifest_line"))
	}
	if f := byName["Sources/App -> Foundation"]; len(f) != 1 || f[0].PropAny("spm") != nil {
		t.Errorf("an undeclared import changed: %v", f)
	}
}

// A C target gets its module from the C/C++ extractor; the manifest emits no Swift
// module for it. A plugin target lives in Plugins/<name>.
func TestManifestCTargetAndPluginModules(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": `// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Kit",
    targets: [
        .target(name: "CShim"),
        .target(name: "Lib", dependencies: ["CShim"], plugins: ["Gen"]),
        .plugin(name: "Gen", capability: .buildTool()),
    ]
)
`,
		"Sources/CShim/include/shim.h": "int shim_flush(void);\n",
		"Sources/CShim/shim.c":         "int shim_flush(void) { return 0; }\n",
		"Sources/Lib/Disk.swift":       "import CShim\n\nfunc flushDisk() { shim_flush() }\n",
		"Plugins/Gen/Gen.swift":        "import PackagePlugin\n\nstruct Gen {}\n",
	})
	modules := map[string]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindModule {
			if _, dup := modules[f.Name]; dup {
				t.Errorf("module %s emitted twice", f.Name)
			}
			modules[f.Name] = f
		}
	}
	if m, ok := modules["Sources/CShim"]; ok {
		t.Errorf("the Swift extractor emitted a module for a C target: %v", m.Props)
	}
	for _, f := range ff {
		if f.Kind == facts.KindDependency && f.File == "Sources/Lib/Disk.swift" {
			if f.Name != "Sources/Lib -> Sources/CShim" || f.PropAny(propDeclaredOnly) != nil {
				t.Errorf("import CShim = %s %v, want the imported C target's module", f.Name, f.Props)
			}
		}
	}
	if _, ok := modules["Sources/Gen"]; ok {
		t.Error("a plugin target got a module under Sources/")
	}
	if m := modules["Plugins/Gen"]; m.PropString("spm_target") != "Gen" {
		t.Errorf("Plugins/Gen = %v, want spm_target Gen", m.Props)
	}
}

// An Objective-C target the C/C++ extractor reads nothing of keeps the module its
// manifest declares: one of .m files alone, and one whose only C-family file beside
// them is a header in a repository that extractor does not run on.
func TestManifestObjectiveCTargetKeepsItsModule(t *testing.T) {
	files := map[string]string{
		"Package.swift": `// swift-tools-version:5.9
import PackageDescription
let package = Package(name: "Kit", targets: [.target(name: "Bare"), .target(name: "Shim"), .target(name: "Lib", dependencies: ["Shim"])])
`,
		"Sources/Bare/bare.m":         "",
		"Sources/Shim/shim.m":         "",
		"Sources/Shim/include/shim.h": "",
		"Sources/Lib/Lib.swift":       "import Shim\n",
	}
	modules := func() map[string]bool {
		out := map[string]bool{}
		for _, f := range extractRepo(t, files) {
			if f.Kind == facts.KindModule {
				out[f.Name] = true
			}
		}
		return out
	}
	if m := modules(); !m["Sources/Bare"] || !m["Sources/Shim"] {
		t.Errorf("modules = %v, want both Objective-C targets", m)
	}
	// With a C source in the repository the header is the C/C++ extractor's.
	files["tools/gen.c"] = "int main(void) { return 0; }\n"
	if m := modules(); !m["Sources/Bare"] || m["Sources/Shim"] {
		t.Errorf("modules with a C source = %v, want Sources/Bare and not Sources/Shim", m)
	}
}

// A library target named as test support is test code wherever the manifest puts
// its directory; one whose name does not say so stays production (bughunt 394).
func TestSPMTestSupportTargetRoleFollowsTheManifest(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift": `// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Kit",
    targets: [
        .target(name: "Lib"),
        .target(name: "LibTestSupport", dependencies: ["Lib"]),
        .target(name: "NestedTestSupport", dependencies: ["Lib"], path: "Sources/Support/NestedTestSupport"),
        .target(name: "LibProbe", path: "Sources/Support/LibProbe"),
        .target(name: "Testing", path: "Sources/Support/Testing"),
        .testTarget(name: "LibTests", dependencies: ["Lib", "LibTestSupport", "NestedTestSupport", "LibProbe"]),
    ]
)
`,
		"Sources/Lib/Lib.swift":                              "public func area() -> Int { 1 }\n",
		"Sources/LibTestSupport/Builders.swift":              "public func makeSquare() -> Int { 1 }\n",
		"Sources/Support/NestedTestSupport/Rectangles.swift": "public func makeRectangle() -> Int { 1 }\n",
		"Sources/Support/LibProbe/Probe.swift":               "public func probeCount() -> Int { 1 }\n",
		"Sources/Support/Testing/Feature.swift":              "public func feature() -> Int { 1 }\n",
		"Tests/LibTests/LibTests.swift":                      "import Lib\n",
	})
	roles := map[string]string{}
	for _, f := range ff {
		if f.Kind == facts.KindModule {
			roles[f.Name] = f.PropString("module_role")
		}
	}
	for dir, want := range map[string]string{
		"Sources/Lib":                       facts.ModuleRoleProduction,
		"Sources/LibTestSupport":            facts.ModuleRoleTest,
		"Sources/Support/NestedTestSupport": facts.ModuleRoleTest,
		"Sources/Support/LibProbe":          facts.ModuleRoleProduction,
		"Sources/Support/Testing":           facts.ModuleRoleProduction,
		"Tests/LibTests":                    facts.ModuleRoleTest,
	} {
		if roles[dir] != want {
			t.Errorf("%s module_role = %q, want %q", dir, roles[dir], want)
		}
	}
}
