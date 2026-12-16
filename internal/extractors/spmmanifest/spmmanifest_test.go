package spmmanifest

import "testing"

func TestTargetDirDefaults(t *testing.T) {
	for _, c := range []struct{ kind, path, want string }{
		{KindTarget, "", "Pkg/Sources/X"},
		{KindExecutable, "", "Pkg/Sources/X"},
		{KindTest, "", "Pkg/Tests/X"},
		{KindPlugin, "", "Pkg/Plugins/X"},
		{KindPlugin, "Tools/Gen", "Pkg/Tools/Gen"},
	} {
		if got := TargetDir("Pkg", c.kind, "X", c.path); got != c.want {
			t.Errorf("TargetDir(%s, %q) = %s, want %s", c.kind, c.path, got, c.want)
		}
	}
}

func TestParseReadsKindsAndDeps(t *testing.T) {
	m, ok := Parse([]byte(`// swift-tools-version:5.9
import PackageDescription
let package = Package(
    name: "Kit",
    targets: [
        .target(name: "Lib", dependencies: [.product(name: "Dep", package: "dep"), "CShim"]),
        .plugin(name: "Gen", capability: .buildTool()),
    ]
)
`), "Package.swift")
	if !ok || m.Package != "Kit" || len(m.Targets) != 2 {
		t.Fatalf("Parse = %+v, %v", m, ok)
	}
	lib := m.Targets[0]
	if lib.Kind != KindTarget || len(lib.Deps) != 2 || !lib.Deps[0].External || lib.Deps[1].External {
		t.Errorf("Lib = %+v", lib)
	}
	if g := m.Targets[1]; g.Kind != KindPlugin || g.Dir != "Plugins/Gen" {
		t.Errorf("Gen = %+v", g)
	}
}

func TestTargetOnlyTestsDependOnIsTestCode(t *testing.T) {
	const head = `// swift-tools-version:5.9
import PackageDescription
let package = Package(
    name: "Kit",
`
	const tail = `    targets: [
        .target(name: "Kit", dependencies: ["Core"]),
        .target(name: "Core"),
        .target(name: "Fixtures", dependencies: ["Core"]),
        .target(name: "Mocks", dependencies: ["Fixtures"]),
        .target(name: "Unused"),
        .testTarget(name: "KitTests", dependencies: ["Kit", "Mocks"]),
    ]
)
`
	role := func(src string) map[string]bool {
		m, ok := Parse([]byte(src), "Package.swift")
		if !ok {
			t.Fatalf("Parse failed")
		}
		out := map[string]bool{}
		for _, tg := range m.Targets {
			out[tg.Name] = tg.IsTestCode()
		}
		return out
	}
	got := role(head + `    products: [.library(name: "Kit", targets: ["Kit"])],
` + tail)
	for name, want := range map[string]bool{"Kit": false, "Core": false, "Fixtures": true, "Mocks": true, "Unused": false, "KitTests": true} {
		if got[name] != want {
			t.Errorf("%s test code = %v, want %v", name, got[name], want)
		}
	}
	// A product that exports it ships it.
	if got := role(head + `    products: [.library(name: "Kit", targets: ["Kit", "Mocks"])],
` + tail); got["Mocks"] || got["Fixtures"] {
		t.Errorf("exported Mocks counted as test code: %v", got)
	}
	// Products that are not all known infer nothing; neither does a package that
	// declares none.
	if got := role(head + tail); got["Mocks"] {
		t.Errorf("inferred without products: %v", got)
	}
	if got := role(head + `    products: libraryProducts,
` + tail); got["Mocks"] {
		t.Errorf("unknown products still inferred: %v", got)
	}
	if got := role(head + `    products: [.library(name: "Kit", targets: ["Kit"])],
` + tail + `package.products.append(.library(name: "Mocks", targets: ["Mocks"]))
`); got["Mocks"] {
		t.Errorf("appended product ignored: %v", got)
	}
}
