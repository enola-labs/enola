package orphans

import "testing"

// A file only tests use is test support when it also says it serves them: a test
// double's name, a test framework import, or a dev-only workspace package. Without
// that, it is production code its tests keep alive, which is a finding.
func TestTestSupportFileIsTestCode(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"example.com/app/pkg/api.NewMockServer","file":"pkg/api/mock.go","props":{"symbol_kind":"function","language":"go"},"relations":[{"kind":"calls","target":"example.com/app/pkg/api.newRouter"}]}
{"kind":"symbol","name":"example.com/app/pkg/api.newRouter","file":"pkg/api/mock.go","props":{"symbol_kind":"function","language":"go"}}
{"kind":"symbol","name":"example.com/app/pkg/api.NewStubClient","file":"pkg/api/stub_client.go","props":{"symbol_kind":"function","language":"go"}}
{"kind":"symbol","name":"example.com/app/cmd.run","file":"cmd/run.go","props":{"symbol_kind":"function","language":"go"},"relations":[{"kind":"calls","target":"example.com/app/pkg/api.NewStubClient"}]}
{"kind":"symbol","name":"example.com/app/pkg/api.parseLimit","file":"pkg/api/limit.go","props":{"symbol_kind":"function","language":"go"}}
{"kind":"test_ref","name":"pkg/api/server_test.go","file":"pkg/api/server_test.go","props":{"language":"go"},"relations":[{"kind":"calls","target":"example.com/app/pkg/api.NewMockServer"},{"kind":"calls","target":"example.com/app/pkg/api.NewStubClient"},{"kind":"calls","target":"example.com/app/pkg/api.parseLimit"}]}
{"kind":"symbol","name":"integrations.getRandomPort","file":"integrations/utils.ts","props":{"symbol_kind":"function","language":"typescript"}}
{"kind":"dependency","name":"integrations -> vitest","file":"integrations/utils.ts","props":{"language":"typescript"},"relations":[{"kind":"imports","target":"vitest"}]}
{"kind":"symbol","name":"integrations.SpawnedProcess","file":"integrations/utils.ts","props":{"symbol_kind":"class","language":"typescript"}}
{"kind":"symbol","name":"integrations.SpawnedProcess.flush","file":"integrations/utils.ts","props":{"symbol_kind":"method","language":"typescript"}}
{"kind":"symbol","name":"crates/scanner.Writer.write","file":"crates/scanner/lib.rs","props":{"symbol_kind":"method","language":"rust"},"relations":[{"kind":"calls","target":"flush"}]}
{"kind":"symbol","name":"integrations.helpers.slugify","file":"integrations/helpers.ts","props":{"symbol_kind":"function","language":"typescript"}}
{"kind":"test_ref","name":"integrations/vite/nuxt.test.ts","file":"integrations/vite/nuxt.test.ts","props":{"language":"typescript"},"relations":[{"kind":"calls","target":"integrations.getRandomPort"},{"kind":"calls","target":"integrations.helpers.slugify"}]}
{"kind":"module","name":"js-packages/jest-config/src/bootstrap","file":"js-packages/jest-config/src/bootstrap","props":{"language":"typescript","package_name":"@acme/jest-config"}}
{"kind":"dependency","name":"pkg:npm/@acme/jest-config","file":"core/js/package.json","props":{"ecosystem":"npm","package_name":"@acme/jest-config","dev":true}}
{"kind":"symbol","name":"js-packages/jest-config/src/bootstrap.bootstrapAdmin","file":"js-packages/jest-config/src/bootstrap/admin.js","props":{"symbol_kind":"function","language":"typescript"},"relations":[{"kind":"declares","target":"js-packages/jest-config/src/bootstrap"}]}
{"kind":"test_ref","name":"core/js/tests/admin.test.ts","file":"core/js/tests/admin.test.ts","props":{"language":"typescript"},"relations":[{"kind":"calls","target":"js-packages/jest-config/src/bootstrap.bootstrapAdmin"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))

	cases := []struct {
		name  string
		class string // "" means not reported
	}{
		{"example.com/app/pkg/api.NewMockServer", ""},         // mock.go, only tests use it
		{"example.com/app/pkg/api.newRouter", ""},             // called from inside the same file
		{"example.com/app/pkg/api.NewStubClient", ""},         // production calls it: not test support, and used
		{"example.com/app/pkg/api.parseLimit", classTestOnly}, // no hint: production code its test keeps alive
		{"integrations.getRandomPort", ""},
		{"integrations.SpawnedProcess", ""},                          // a type follows its file: a bare flush elsewhere is no production use of it                           // its file imports vitest
		{"integrations.helpers.slugify", classTestOnly},              // same suite, no hint in its own file
		{"js-packages/jest-config/src/bootstrap.bootstrapAdmin", ""}, // a package every consumer lists in devDependencies
	}
	for _, c := range cases {
		o, reported := got[c.name]
		switch {
		case c.class == "" && reported:
			t.Errorf("%s: reported as %s, want not reported", c.name, o.Class)
		case c.class != "" && !reported:
			t.Errorf("%s: not reported, want %s", c.name, c.class)
		case c.class != "" && o.Class != c.class:
			t.Errorf("%s: class %s, want %s", c.name, o.Class, c.class)
		}
	}

	// Asked for with include_tests, test support is reported like test code is.
	withTests := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all", IncludeTests: true}))
	if _, ok := withTests["example.com/app/pkg/api.NewMockServer"]; !ok {
		t.Errorf("include_tests: a test-support file's symbol is still left out")
	}
}

// Test-support files may use each other: a Jest bootstrap's admin.js and forum.js both
// call common.js, which reads factory.ts. Tests name admin.js alone, and the chain is
// test support. Two hinted files that only use each other, with no test behind them,
// are not.
func TestTestSupportFilesUsingEachOther(t *testing.T) {
	jsonl := `{"kind":"module","name":"jest-config/src","file":"jest-config/src","props":{"language":"typescript","package_name":"@acme/jest-config"}}
{"kind":"dependency","name":"pkg:npm/@acme/jest-config","file":"core/package.json","props":{"ecosystem":"npm","package_name":"@acme/jest-config","dev":true}}
{"kind":"symbol","name":"jest-config/src.bootstrapAdmin","file":"jest-config/src/admin.js","props":{"symbol_kind":"function","language":"typescript"},"relations":[{"kind":"declares","target":"jest-config/src"},{"kind":"calls","target":"jest-config/src.bootstrap"}]}
{"kind":"symbol","name":"jest-config/src.bootstrapForum","file":"jest-config/src/forum.js","props":{"symbol_kind":"function","language":"typescript"},"relations":[{"kind":"declares","target":"jest-config/src"},{"kind":"calls","target":"jest-config/src.bootstrap"}]}
{"kind":"symbol","name":"jest-config/src.bootstrap","file":"jest-config/src/common.js","props":{"symbol_kind":"function","language":"typescript"},"relations":[{"kind":"declares","target":"jest-config/src"},{"kind":"calls","target":"jest-config/src.makeUser"}]}
{"kind":"symbol","name":"jest-config/src.makeUser","file":"jest-config/src/factory.ts","props":{"symbol_kind":"function","language":"typescript"},"relations":[{"kind":"declares","target":"jest-config/src"}]}
{"kind":"test_ref","name":"core/tests/admin.test.ts","file":"core/tests/admin.test.ts","props":{"language":"typescript"},"relations":[{"kind":"calls","target":"jest-config/src.bootstrapAdmin"}]}
{"kind":"symbol","name":"pkg/fakes.NewFakeA","file":"pkg/fakes/fake_a.go","props":{"symbol_kind":"function","language":"go"},"relations":[{"kind":"calls","target":"pkg/fakes.NewFakeB"}]}
{"kind":"symbol","name":"pkg/fakes.NewFakeB","file":"pkg/fakes/fake_b.go","props":{"symbol_kind":"function","language":"go"},"relations":[{"kind":"calls","target":"pkg/fakes.NewFakeA"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))

	for _, name := range []string{"jest-config/src.bootstrapAdmin", "jest-config/src.bootstrap", "jest-config/src.makeUser"} {
		if o, ok := got[name]; ok {
			t.Errorf("%s: reported as %s, want test support", name, o.Class)
		}
	}
	// Nothing calls forum.js, tests included: it is dead code, wherever it lives.
	if o := got["jest-config/src.bootstrapForum"]; o.Class != classUnreferenced {
		t.Errorf("an unused helper of a test-support package: class %q, want %s", o.Class, classUnreferenced)
	}
	for _, sym := range syms {
		if sym.TestSupport && (sym.Name == "pkg/fakes.NewFakeA" || sym.Name == "pkg/fakes.NewFakeB") {
			t.Errorf("%s: marked test support with no test behind it", sym.Name)
		}
	}
}

// A SwiftPM target the manifest makes test code (module_role=test with
// spm_target) is test code wherever its directory is: its symbols are no
// findings, and what it calls is test use (bughunt 394).
func TestSPMTestTargetAnywhereIsTestCode(t *testing.T) {
	jsonl := `{"kind":"module","name":"Sources/Lib","file":"Sources/Lib","props":{"language":"swift","spm_target":"Lib","module_role":"production"}}
{"kind":"module","name":"Sources/Support/NestedTestSupport","file":"Sources/Support/NestedTestSupport","props":{"language":"swift","spm_target":"NestedTestSupport","module_role":"test"}}
{"kind":"module","name":"Sources/Support/LibProbe","file":"Sources/Support/LibProbe","props":{"language":"swift","spm_target":"LibProbe","module_role":"production"}}
{"kind":"symbol","name":"Sources/Lib.area","file":"Sources/Lib/Lib.swift","props":{"symbol_kind":"function","language":"swift"},"relations":[{"kind":"declares","target":"Sources/Lib"}]}
{"kind":"symbol","name":"Sources/Lib.perimeter","file":"Sources/Lib/Lib.swift","props":{"symbol_kind":"function","language":"swift"},"relations":[{"kind":"declares","target":"Sources/Lib"}]}
{"kind":"symbol","name":"Sources/Support/NestedTestSupport.makeRectangle","file":"Sources/Support/NestedTestSupport/Rectangles.swift","props":{"symbol_kind":"function","language":"swift"},"relations":[{"kind":"declares","target":"Sources/Support/NestedTestSupport"},{"kind":"calls","target":"Sources/Lib.perimeter"}]}
{"kind":"symbol","name":"Sources/Support/NestedTestSupport.unused","file":"Sources/Support/NestedTestSupport/Rectangles.swift","props":{"symbol_kind":"function","language":"swift"},"relations":[{"kind":"declares","target":"Sources/Support/NestedTestSupport"}]}
{"kind":"symbol","name":"Sources/Support/LibProbe.probeCount","file":"Sources/Support/LibProbe/Probe.swift","props":{"symbol_kind":"function","language":"swift"},"relations":[{"kind":"declares","target":"Sources/Support/LibProbe"}]}
{"kind":"test_ref","name":"Tests/LibTests/LibTests.swift","file":"Tests/LibTests/LibTests.swift","props":{"language":"swift"},"relations":[{"kind":"calls","target":"Sources/Lib.area"},{"kind":"calls","target":"Sources/Support/NestedTestSupport.makeRectangle"},{"kind":"calls","target":"Sources/Support/LibProbe.probeCount"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	for name, want := range map[string]string{
		"Sources/Lib.area":                                classTestOnly, // the target under test: only tests call it
		"Sources/Lib.perimeter":                           classTestOnly, // its one caller is test-support code
		"Sources/Support/NestedTestSupport.makeRectangle": "",
		"Sources/Support/NestedTestSupport.unused":        "",
		"Sources/Support/LibProbe.probeCount":             classTestOnly, // nothing says it is test support
	} {
		if g := got[name].Class; g != want {
			t.Errorf("%s class = %q, want %q", name, g, want)
		}
	}
}

// A vendored library's API the project does not call is no finding, as a generated
// file's is not; what it calls still counts (bughunt 393).
func TestVendoredSymbolsAreNoFindings(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"Sources/CWrapper.mini_mul","file":"Sources/CWrapper/upstream/minilib.c","props":{"symbol_kind":"function","language":"c","vendored":true},"relations":[{"kind":"calls","target":"Sources/CWrapper.own_helper"}]}
{"kind":"symbol","name":"Sources/CWrapper.own_helper","file":"Sources/CWrapper/helper.c","props":{"symbol_kind":"function","language":"c"}}
{"kind":"symbol","name":"Sources/CWrapper.own_unused","file":"Sources/CWrapper/helper.c","props":{"symbol_kind":"function","language":"c"}}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if _, ok := got["Sources/CWrapper.mini_mul"]; ok {
		t.Errorf("vendored mini_mul reported")
	}
	if _, ok := got["Sources/CWrapper.own_helper"]; ok {
		t.Errorf("own_helper reported, though vendored code calls it")
	}
	if _, ok := got["Sources/CWrapper.own_unused"]; !ok {
		t.Errorf("own_unused not reported")
	}
}
