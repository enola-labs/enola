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
