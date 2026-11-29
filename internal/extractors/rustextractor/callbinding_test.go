package rustextractor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestRustFreeCallsRejectInvalidOwnersBeforeRebasing(t *testing.T) {
	calls := []rustFreeCall{{owner: -1}, {owner: 0}, {owner: 1}, {owner: 2}}
	got := appendRustFreeCalls(nil, calls, 3, 2)
	want := []rustFreeCall{{owner: 3}, {owner: 4}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rebased calls = %+v, want %+v", got, want)
	}
}

func TestRustFreeCallResolverIgnoresInvalidOwners(t *testing.T) {
	for _, owner := range []int{-1, 1, 20} {
		t.Run(fmt.Sprint(owner), func(t *testing.T) {
			all := []facts.Fact{{Kind: facts.KindFileRef, Name: "src/lib.rs", File: "src/lib.rs",
				Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "src.load"}}}}
			before := append([]facts.Relation(nil), all[0].Relations...)
			resolveRustFunctionCalls(all, []rustFreeCall{{owner: owner, target: "src.load", file: "src/a.rs", name: "src.load"}}, nil, nil, nil, nil)
			if !reflect.DeepEqual(all[0].Relations, before) {
				t.Fatalf("invalid owner changed an unrelated fact: %+v", all[0])
			}
		})
	}
}

func TestRustCallsKeepFileModuleIdentity(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": "mod a; mod b; mod caller;",
		"src/a.rs":   `pub fn load() {} pub fn local() { load(); }`,
		"src/b.rs":   `pub fn load() {} pub fn local() { load(); }`,
		"src/caller.rs": `
use crate::a::load as load_a;
use crate::b::{self as other};
pub fn run() {
    load_a();
    crate::b::load();
    other::local();
}

`,
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/a.rs:local":    {"src/a.rs:load"},
		"src/b.rs:local":    {"src/b.rs:load"},
		"src/caller.rs:run": {"src/a.rs:load", "src/b.rs:load", "src/b.rs:local"},
	})
}

func TestRustModuleCallUsesDeclaredFileBeforeDirectory(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":           "[package]\nname = \"sample\"\n",
		"src/lib.rs":           "mod payload; pub fn run() { crate::payload::str_col(); }",
		"src/payload.rs":       "mod child; pub fn str_col() {}",
		"src/payload/child.rs": "pub fn str_col() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run": {"src/payload.rs:str_col"},
	})
}

func TestRustCallBindingsDoNotGuessShadowedOrUnknownCalls(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": "mod a; mod b;",
		"src/a.rs": `
pub fn load() {}
pub fn parameter(load: fn()) { load(); }
pub fn local() { let load = || {}; load(); }
pub fn unknown(x: Unknown) { x.load(); mystery::load(); }
pub fn missing() { crate::b::absent(); }
`,
		"src/b.rs": "pub fn load() {}",
		"src/c.rs": "pub fn absent() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/a.rs:parameter": {}, "src/a.rs:local": {}, "src/a.rs:unknown": {},
		"src/a.rs:missing": {},
	})
}

func TestRustCallBindingsKeepTestsAndFunctionValues(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": `mod a; mod b; pub fn run() { accept(crate::a::load); } fn accept(f: fn()) {}
#[cfg(test)] mod tests { #[test] fn uses() { crate::b::load(); } }`,
		"src/a.rs": "pub fn load() {}",
		"src/b.rs": "pub fn load() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run":       {"src/a.rs:load", "src/lib.rs:accept"},
		"src/lib.rs:@test_ref": {"src/b.rs:load"},
	})
}

func TestRustCallBindingsDoNotGuessPathAttributes(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":    "[package]\nname = \"sample\"\n",
		"src/lib.rs":    `#[path = "actual.rs"] mod a; mod b; pub fn run() { crate::a::load(); }`,
		"src/a.rs":      "pub fn load() {}",
		"src/actual.rs": "pub fn load() {}",
		"src/b.rs":      "pub fn load() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{"src/lib.rs:run": {"src/actual.rs:load"}})
}

func TestRustCfgAttrPathOverridesRequirePathAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, attribute string
		overrides       bool
	}{
		{"unrelated_name", `#[cfg_attr(feature = "x", something_path)]`, false},
		{"condition_name", `#[cfg_attr(path, allow(dead_code))]`, false},
		{"documentation", `#[cfg_attr(feature = "x", doc = "path = other.rs")]`, false},
		{"nested_other_attribute", `#[cfg_attr(feature = "x", custom(path = "other.rs"))]`, false},
		{"qualified_attribute", `#[cfg_attr(feature = "x", custom::path)]`, false},
		{"actual_path", `#[cfg_attr(feature = "x", path = "actual.rs")]`, true},
		{"nested_cfg_attr", `#[cfg_attr(feature = "x", cfg_attr(feature = "y", path = "actual.rs"))]`, true},
		{"comments_and_raw_string", `#[cfg_attr(feature = "x", path /* annotation */ = r"actual.rs")]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ff := extractRustRepo(t, map[string]string{
				"Cargo.toml":    "[package]\nname = \"sample\"\n",
				"src/lib.rs":    tc.attribute + "\nmod a; pub fn run() { crate::a::load(); }",
				"src/a.rs":      "pub fn load() {}",
				"src/actual.rs": "pub fn load() {}",
			})
			var targets []string
			if tc.overrides {
				// Only a cfg_attr redirects the module: the conventional file is the
				// module wherever the attribute does not apply.
				targets = []string{"src/a.rs:load", "src/actual.rs:load"}
			} else {
				targets = []string{"src/a.rs:load"}
			}
			assertRustExportCallFiles(t, ff, map[string][]string{"src/lib.rs:run": targets})
		})
	}
}

func assertRustExportCallFiles(t *testing.T, ff []facts.Fact, want map[string][]string) {
	t.Helper()
	s := facts.NewStore()
	s.Add(ff...)
	var buf bytes.Buffer
	if err := s.WriteJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	byID := map[string][]string{}
	for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		var r map[string]any
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
		if r["kind"] == facts.KindSymbol {
			byID[r["id"].(string)] = append(byID[r["id"].(string)], r["file"].(string)+":"+facts.ShortName(r["name"].(string)))
		}
	}
	got := map[string]map[string]bool{}
	for _, r := range records {
		if r["kind"] != facts.KindSymbol && r["kind"] != facts.KindTestRef {
			continue
		}
		source := r["file"].(string) + ":" + facts.ShortName(r["name"].(string))
		qualified := r["file"].(string) + ":" + strings.TrimPrefix(r["name"].(string), path.Dir(r["file"].(string))+".")
		if _, requested := want[qualified]; requested {
			source = qualified
		}
		if r["kind"] == facts.KindTestRef {
			source = r["file"].(string) + ":@test_ref"
		}
		if _, ok := want[source]; !ok {
			continue
		}
		if got[source] == nil {
			got[source] = map[string]bool{}
		}
		rels, _ := r["relations"].([]any)
		for _, raw := range rels {
			rel := raw.(map[string]any)
			if rel["kind"] != facts.RelCalls {
				continue
			}
			id, _ := rel["target_id"].(string)
			if endpoints := byID[id]; len(endpoints) == 1 {
				got[source][endpoints[0]] = true
			}
		}
	}
	for source, targets := range want {
		if _, present := got[source]; !present {
			t.Errorf("missing source fact %s", source)
		}
		if len(got[source]) != len(targets) {
			t.Errorf("%s: exact targets %v, want %v", source, got[source], targets)
		}
		for _, target := range targets {
			if !got[source][target] {
				t.Errorf("%s: no exact exported call to %s; got %v", source, target, got[source])
			}
		}
	}
}

func TestRustPlatformPathAliasesKeepBothDeclaredImplementations(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": "mod process;",
		"src/process/mod.rs": `
#[path = "unix/mod.rs"] #[cfg(unix)] mod imp;
#[path = "windows.rs"] #[cfg(windows)] mod imp;
use self::imp::build_child as build;
pub struct Command;
impl Command { pub fn build_child() { imp::build_child(); } }
pub struct ChildStdin;
impl ChildStdin { pub fn from_std() { imp::stdio(); } }
pub fn imported() { build(); }
`,
		"src/process/unix/mod.rs": "pub fn build_child() {} pub fn stdio() {}",
		"src/process/windows.rs":  "pub fn build_child() {} pub fn stdio() {}",
		"src/process/imp.rs":      "pub fn build_child() {} pub fn stdio() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/process/mod.rs:Command.build_child": {"src/process/unix/mod.rs:build_child", "src/process/windows.rs:build_child"},
		"src/process/mod.rs:ChildStdin.from_std": {"src/process/unix/mod.rs:stdio", "src/process/windows.rs:stdio"},
		"src/process/mod.rs:imported":            {"src/process/unix/mod.rs:build_child", "src/process/windows.rs:build_child"},
	})
}

// A module file may re-export a function declared in a child module
// (context.rs and context/runtime.rs). The call must reach the
// declaration, not a name no file declares.
func TestRustModuleCallToReexportedChildFunctionKeepsDeclaration(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":             "[package]\nname = \"sample\"\n",
		"src/lib.rs":             "mod context; pub fn run() { crate::context::enter(); }",
		"src/context.rs":         "mod runtime; pub(crate) use runtime::enter;",
		"src/context/runtime.rs": "pub(crate) fn enter() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run": {"src/context/runtime.rs:enter"},
	})
}

// A module in its own directory (context/mod.rs) shares that directory with the
// children it re-exports from, so the name it exports is one a sibling declares.
func TestRustModuleCallFollowsReexports(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": `mod context; mod other; mod deep;
pub use context::stop as halt;
pub fn named() { crate::context::enter(); }
pub fn renamed() { crate::context::begin(); }
pub fn wildcard() { crate::context::leave(); }
pub fn chained() { crate::deep::pass(); }
pub fn module() { crate::context::inner::turn(); }
pub fn in_macro() { crate::context::now(); }
pub fn missing() { crate::context::runtime::leave(); }`,
		"build.rs": "fn main() {}",
		"src/context/mod.rs": `mod runtime; mod tail;
cfg_rt! { mod now; pub use now::now; }
pub(crate) use runtime::{runtime, enter, enter as begin, stop};
pub use self::tail::*;
pub use crate::other as inner;`,
		"src/context/runtime.rs": "pub(crate) fn enter() {} pub fn stop() {} pub fn runtime() {}",
		"src/context/now.rs":     "pub fn now() {}",
		"src/context/tail.rs":    "pub fn leave() {}",
		"src/deep/mod.rs":        "mod a; pub use a::pass;",
		"src/deep/a/mod.rs":      "mod b; pub use b::*;",
		"src/deep/a/b.rs":        "pub fn pass() {}",
		"src/other.rs":           "pub fn turn() { crate::halt(); }",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:named":    {"src/context/runtime.rs:enter"},
		"src/lib.rs:renamed":  {"src/context/runtime.rs:enter"},
		"src/lib.rs:wildcard": {"src/context/tail.rs:leave"},
		"src/lib.rs:chained":  {"src/deep/a/b.rs:pass"},
		"src/lib.rs:module":   {"src/other.rs:turn"},
		"src/lib.rs:in_macro": {"src/context/now.rs:now"},
		"src/lib.rs:missing":  {},
		"src/other.rs:turn":   {"src/context/runtime.rs:stop"},
	})
}

// Paths that spell themselves again end.
func TestRustReexportCyclesEnd(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": `mod a; mod b;
mod imp { pub use super::imp::*; pub mod imp { pub use crate::imp::*; } }
mod x { pub fn x() {} }
pub use imp::*;
pub use x::x;
pub fn run() { crate::absent(); crate::imp::absent(); crate::x::y::z(); crate::x::x(); }`,
		"src/a.rs": "pub use crate::b::*; pub fn go() { absent(); }",
		"src/b.rs": "pub use crate::a::*;",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run": {"src/lib.rs:x"},
		"src/a.rs:go":    {},
	})
}

// cfg alternatives declare one name several times in one file; there is one
// symbol id for all of them, and the call reaches it.
func TestRustCallReachesCfgAlternativesOfOneFile(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": `pub fn run() { usage(); }
#[cfg(unix)] fn usage() {}
#[cfg(windows)] fn usage() {}`,
	})
	assertRustCallTargets(t, ff, "src.run", []string{"src.usage"})
}

// A bare call to a glob-imported function, and one written inside a macro.
func TestRustBareCallsThroughGlobImportsAndMacros(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": "mod a; mod b; mod c;",
		"src/a.rs":   "pub fn load() {} pub fn check() {}",
		"src/b.rs":   "pub fn load() {} pub fn check() {}",
		"src/c.rs": `use crate::a::*;
pub fn wildcard() { load(); }
pub fn in_macro() { assert!(check(), "bad"); }
pub fn scoped_in_macro() { assert!(crate::b::check(), "bad"); }`,
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/c.rs:wildcard":        {"src/a.rs:load"},
		"src/c.rs:in_macro":        {"src/a.rs:check"},
		"src/c.rs:scoped_in_macro": {"src/b.rs:check"},
	})
}

// A test module's super is the module it is written in, and a test file reached
// through #[path] belongs to the module that declares it.
func TestRustTestModulesResolveSuper(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":       "[package]\nname = \"sample\"\n",
		"src/lib.rs":       "pub mod h;",
		"src/h/mod.rs":     "mod a; mod b;",
		"src/h/a.rs":       "pub fn load() {} pub fn list() {}\n#[cfg(test)] mod tests { use super::load; #[test] fn t() { load(); super::list(); } }",
		"src/h/b.rs":       "pub fn load() {} pub fn list() {}\n#[cfg(test)] #[path = \"b_tests.rs\"] mod tests;",
		"src/h/b_tests.rs": "use super::*; #[test] fn t() { load(); super::list(); }",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/h/a.rs:@test_ref":       {"src/h/a.rs:load", "src/h/a.rs:list"},
		"src/h/b_tests.rs:@test_ref": {"src/h/b.rs:load", "src/h/b.rs:list"},
	})
}

// A name that had to be qualified keeps the references nothing could place: they
// reached every declaration while the name was shared, and still do. A call to a
// local binding of that name never reached any.
func TestRustUnplacedReferencesReachEveryQualifiedDeclaration(t *testing.T) {
	fn := func(name, file string) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Props: map[string]any{"symbol_kind": facts.SymbolFunc}}
	}
	unplaced, shadowed := fn("src.run", "src/c.rs"), fn("src.shadow", "src/c.rs")
	for _, f := range []*facts.Fact{&unplaced, &shadowed} {
		f.Relations = []facts.Relation{{Kind: facts.RelCalls, Target: "src.load"}}
		f.SetProp("calls_in_loop", []string{"src.load", "src.other"})
		f.SetProp("calls_in_scaling_loop", []string{"src.other", "src.load"})
		f.SetProp("calls_in_scaling_loop_depth", []int{1, 2})
	}
	all := []facts.Fact{fn("src.load", "src/a.rs"), fn("src.load", "src/b.rs"), unplaced, shadowed}
	resolveRustFunctionCalls(all, []rustFreeCall{{owner: 3, target: "src.load", local: true}}, nil, nil, nil, nil)
	assertRustCallTargets(t, all, "src.run", []string{"src.a.rs.load", "src.b.rs.load"})
	assertRustCallTargets(t, all, "src.shadow", []string{"src.load"})
	if got := all[2].PropAny("calls_in_loop"); !reflect.DeepEqual(got, []string{"src.a.rs.load", "src.b.rs.load", "src.other"}) {
		t.Errorf("calls_in_loop = %v", got)
	}
	if got := all[2].PropAny("calls_in_scaling_loop_depth"); !reflect.DeepEqual(got, []int{1, 2, 2}) {
		t.Errorf("calls_in_scaling_loop_depth = %v, not parallel to the calls", got)
	}
}

// An integration test is a crate of its own, kept from the production files: its
// calls reach the functions the crate it names exports.
func TestRustIntegrationTestsReachQualifiedFunctions(t *testing.T) {
	repo, files := writeRustRepo(t, map[string]string{
		"Cargo.toml":   "[package]\nname = \"sample\"\n",
		"src/lib.rs":   "pub mod h;",
		"src/h/mod.rs": "mod a; mod b; pub use a::load; pub use b::load as load_b;",
		"src/h/a.rs":   "pub fn load() {}",
		"src/h/b.rs":   "pub fn load() {}",
		"tests/api.rs": "use sample::h::load; #[test] fn t() { load(); sample::h::load_b(); }",
	})
	var prod []string
	for _, f := range files {
		if f != "tests/api.rs" {
			prod = append(prod, f)
		}
	}
	ff, err := New().ExtractWithTests(context.Background(), repo, prod, []string{"tests/api.rs"})
	if err != nil {
		t.Fatal(err)
	}
	assertRustExportCallFiles(t, ff, map[string][]string{
		"tests/api.rs:@test_ref": {"src/h/a.rs:load", "src/h/b.rs:load"},
	})
}

// A function stored in a constructor is reachable and not run: its I/O is not the
// storing function's, also where its name had to be qualified by file. One that is
// called as well, or handed to an iterator, is run.
func TestRustStoredFunctionsAreNotRun(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": "mod a; mod b;",
		"src/a.rs": `fn handler() { std::fs::write("x", "y"); }
pub fn stores() { register(Some(handler)); }
pub fn runs() { register(Some(handler)); handler(); }
pub fn maps(v: Vec<i32>) { v.iter().map(handler); }
fn register(f: Option<fn()>) {}`,
		"src/b.rs": "fn handler() {}",
	})
	want := map[string]bool{"src.stores": false, "src.runs": true, "src.maps": true}
	for _, f := range ff {
		expected, ok := want[f.Name]
		if !ok || f.Kind != facts.KindSymbol {
			continue
		}
		if got := f.PropBool("performs_io"); got != expected {
			t.Errorf("%s performs_io = %v, want %v (%v)", f.Name, got, expected, f.Relations)
		}
	}
}

func assertRustCallTargets(t *testing.T, ff []facts.Fact, name string, want []string) {
	t.Helper()
	for _, f := range ff {
		if f.Kind != facts.KindSymbol || f.Name != name {
			continue
		}
		var got []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls {
				got = append(got, r.Target)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s calls %v, want %v", name, got, want)
		}
		return
	}
	t.Fatalf("no symbol %s", name)
}
