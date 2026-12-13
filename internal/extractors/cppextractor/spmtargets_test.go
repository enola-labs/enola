package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const spmCShimManifest = `// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Kit",
    targets: [
        .target(name: "CShim"),
        .target(name: "Lib", dependencies: ["CShim"]),
    ]
)
`

// A SwiftPM C target is one module: its include/ directory is the module's
// interface, not a module of its own, so the function the header declares and the
// .c file defines is one symbol, and the module carries the target's identity.
func TestSPMCTargetIsOneModule(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"Package.swift":                  spmCShimManifest,
		"Sources/CShim/include/shim.h":   "int shim_flush(void);\n",
		"Sources/CShim/shim.c":           "#include \"shim.h\"\nint shim_flush(void) { return helper(); }\nstatic int helper(void) { return 0; }\n",
		"Sources/CShim/detail/helpers.c": "int detail_helper(void) { return shim_flush(); }\n",
	})
	var modules []facts.Fact
	symbols := map[string]facts.Fact{}
	for _, f := range ff {
		switch f.Kind {
		case facts.KindModule:
			modules = append(modules, f)
		case facts.KindSymbol:
			if _, dup := symbols[f.Name]; dup {
				t.Errorf("symbol %s emitted twice", f.Name)
			}
			symbols[f.Name] = f
		case facts.KindDependency:
			t.Errorf("an #include inside the target is no dependency: %s", f.Name)
		}
	}
	if len(modules) != 1 || modules[0].Name != "Sources/CShim" {
		t.Fatalf("modules = %v, want only Sources/CShim", modules)
	}
	m := modules[0]
	if m.PropString("spm_target") != "CShim" || m.PropString("spm_package") != "Kit" ||
		m.PropString("language") != "c" || m.PropString("module_role") != facts.ModuleRoleProduction {
		t.Errorf("module props = %v", m.Props)
	}
	shim, ok := symbols["Sources/CShim.shim_flush"]
	if !ok {
		t.Fatalf("no Sources/CShim.shim_flush among %v", keys(symbols))
	}
	if shim.File != "Sources/CShim/shim.c" {
		t.Errorf("shim_flush filed at %s, want the definition", shim.File)
	}
	detail := symbols["Sources/CShim.detail_helper"]
	called := false
	for _, r := range detail.Relations {
		called = called || (r.Kind == facts.RelCalls && r.Target == "Sources/CShim.shim_flush")
	}
	if !called {
		t.Errorf("detail_helper's calls = %v, want Sources/CShim.shim_flush", detail.Relations)
	}
}

// A directory the target's `sources:` leaves out, or its `exclude:` names, is no part
// of the target, so its definitions keep their own module beside the target's.
func TestSPMCTargetSourcesAndExclude(t *testing.T) {
	for _, args := range []string{`sources: ["common", "src/one.c"], publicHeadersPath: "."`, `exclude: ["legacy"]`} {
		ff := extractProject(t, map[string]string{
			"Package.swift":    "import PackageDescription\nlet package = Package(name: \"z\", targets: [.target(name: \"libz\", path: \"lib\", " + args + ")])\n",
			"lib/z.h":          "int z_run(void);\n",
			"lib/common/mem.c": "typedef unsigned BYTE;\nint z_run(void) { return 0; }\n",
			"lib/src/one.c":    "int one(void) { return 1; }\n",
			"lib/legacy/v01.c": "typedef unsigned BYTE;\nint v01(void) { return 1; }\n",
		})
		files := map[string]string{}
		for _, f := range ff {
			if f.Kind == facts.KindSymbol {
				files[f.Name] = f.File
			}
		}
		for name, file := range map[string]string{
			"lib.z_run": "lib/common/mem.c", "lib.BYTE": "lib/common/mem.c", "lib.one": "lib/src/one.c",
			"lib/legacy.BYTE": "lib/legacy/v01.c", "lib/legacy.v01": "lib/legacy/v01.c",
		} {
			if files[name] != file {
				t.Errorf("%s: %s in %q, want %q (all: %v)", args, name, files[name], file, files)
			}
		}
	}
}

// Without a Package.swift nothing folds: every directory stays its module.
func TestNoManifestNoFold(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"Sources/CShim/include/shim.h": "int shim_flush(void);\n",
		"Sources/CShim/shim.c":         "#include \"shim.h\"\nint shim_flush(void) { return 0; }\n",
	})
	modules := map[string]bool{}
	for _, f := range ff {
		if f.Kind == facts.KindModule {
			modules[f.Name] = true
		}
	}
	if !modules["Sources/CShim"] || !modules["Sources/CShim/include"] {
		t.Errorf("modules = %v, want both directories", modules)
	}
}

func keys(m map[string]facts.Fact) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A C target named as test support is test code wherever the manifest puts it
// (bughunt 394).
func TestSPMCTestSupportTargetIsTestCode(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"Package.swift": `// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Kit",
    targets: [
        .target(name: "CShim"),
        .target(name: "CShimTestSupport", path: "Sources/Support/CShimTestSupport"),
    ]
)
`,
		"Sources/CShim/shim.c":                      "int shim_flush(void) { return 0; }\n",
		"Sources/Support/CShimTestSupport/census.c": "int census(void) { return 0; }\n",
	})
	roles := map[string]string{}
	for _, f := range ff {
		if f.Kind == facts.KindModule {
			roles[f.Name] = f.PropString("module_role")
		}
	}
	if roles["Sources/CShim"] != facts.ModuleRoleProduction || roles["Sources/Support/CShimTestSupport"] != facts.ModuleRoleTest {
		t.Errorf("module roles = %v", roles)
	}
}
