package rustextractor

import "testing"

func TestRustConditionalPathAliasesFollowImportsAndInlineScopes(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"sample\"\n",
		"src/lib.rs": `
#[cfg_attr(unix, path = "unix.rs")]
#[cfg_attr(windows, cfg_attr(feature = "process", path = "windows.rs"))]
mod imp;
use self::imp as backend;
pub fn run() { backend::load(); }
mod payload;
`,
		"src/unix.rs":    "pub fn load() {}",
		"src/windows.rs": "pub fn load() {}",
		"src/imp.rs":     "pub fn load() {}",
		"src/payload.rs": `mod inner {
#[path = "alt.rs"] mod implementation;
pub fn run() { implementation::load(); }
}`,
		"src/payload/inner/alt.rs":            "pub fn load() {}",
		"src/payload/inner/implementation.rs": "pub fn load() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run":           {"src/imp.rs:load", "src/unix.rs:load", "src/windows.rs:load"},
		"src/payload.rs:inner.run": {"src/payload/inner/alt.rs:load"},
	})
}

func TestRustPathAliasesDoNotFallBackWhenDeclaredTargetIsMissing(t *testing.T) {
	for _, attr := range []string{`#[path = "missing.rs"]`, `#[path = concat!("actual", ".rs")]`, `#[path = "actual.rs"]`} {
		t.Run(attr, func(t *testing.T) {
			ff := extractRustRepo(t, map[string]string{
				"Cargo.toml":    "[package]\nname = \"sample\"\n",
				"src/lib.rs":    attr + "\nmod imp; pub fn run() { imp::load(); }",
				"src/imp.rs":    "pub fn load() {}",
				"src/actual.rs": "pub fn different() {}",
				"src/other.rs":  "pub fn load() {}",
			})
			assertRustExportCallFiles(t, ff, map[string][]string{"src/lib.rs:run": {}})
		})
	}
}

// Without evaluating cfg, a module redirected only by cfg_attr is also the
// conventional file wherever the attribute does not apply.
func TestRustCfgAttrPathKeepsTheConventionalImplementation(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":       "[package]\nname = \"sample\"\n",
		"src/lib.rs":       "#[cfg_attr(feature = \"alternate\", path = \"alternate.rs\")]\nmod imp;\npub fn run() { imp::load(); }",
		"src/imp.rs":       "pub fn load() {}",
		"src/alternate.rs": "pub fn load() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run": {"src/alternate.rs:load", "src/imp.rs:load"},
	})
}

// A module loaded by #[path] owns its directory: `imp::child::load` finds
// platform/child.rs beside platform/mod.rs, as `mod child;` there would.
func TestRustRedirectedModuleResolvesItsChildFiles(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":            "[package]\nname = \"sample\"\n",
		"src/lib.rs":            "#[path = \"platform/mod.rs\"]\nmod imp;\npub fn run() { imp::child::load(); imp::top(); }",
		"src/platform/mod.rs":   "pub mod child;\npub fn top() {}",
		"src/platform/child.rs": "pub fn load() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run": {"src/platform/child.rs:load", "src/platform/mod.rs:top"},
	})
}

// The same for a redirected file that is not named mod.rs, and a child laid out
// as child/mod.rs.
func TestRustRedirectedModuleFileOwnsItsDirectory(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":        "[package]\nname = \"sample\"\n",
		"src/lib.rs":        "#[path = \"os/linux.rs\"]\nmod imp;\npub fn run() { imp::sys::load(); }",
		"src/os/linux.rs":   "pub mod sys;",
		"src/os/sys/mod.rs": "pub fn load() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run": {"src/os/sys/mod.rs:load"},
	})
}

// A child module written inline in the redirected file is no file: an unrelated
// child.rs beside it is not that module, and its function takes no call.
func TestRustRedirectedModuleWithInlineChildIgnoresAnUnrelatedFile(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml":            "[package]\nname = \"sample\"\n",
		"src/lib.rs":            "#[path = \"platform/mod.rs\"]\nmod imp;\npub fn run() { imp::child::load(); }",
		"src/platform/mod.rs":   "pub mod child { pub fn load() {} }",
		"src/platform/child.rs": "pub fn load() {}",
	})
	assertRustExportCallFiles(t, ff, map[string][]string{
		"src/lib.rs:run": {"src/platform/mod.rs:load"},
	})
}
