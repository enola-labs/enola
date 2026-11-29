package tsextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A framework alias or a baseUrl path names a repository file when exactly one known
// file ends in it; a package name never does, even when a file shares its last word.
func TestFileIndex_ResolvesInternalSpecifiersOnly(t *testing.T) {
	ix := newTSFileIndex(map[string]bool{
		"web/src/lib/modals/timezone-utils.ts": true,
		"apps/web/app/_utils.ts":               true,
		"src/components/Button/index.tsx":      true,
		"src/lib/react.ts":                     true,
		"a/shared/format.ts":                   true,
		"b/shared/format.ts":                   true,
		"web/src/lib/utils.ts":                 true,
		"server/src/utils.ts":                  true,
	})
	for spec, want := range map[string]string{
		"$lib/modals/timezone-utils": "web/src/lib/modals/timezone-utils.ts",
		"app/_utils":                 "apps/web/app/_utils.ts",
		"~/components/Button":        "src/components/Button/index.tsx",
		"react":                      "",                     // a bare package name
		"@acme/sdk/lib/react":        "",                     // a scoped package subpath
		"shared/format":              "",                     // two files end in it, equally near
		"$lib/utils":                 "web/src/lib/utils.ts", // the one nearer the importer
		"lodash/merge":               "",                     // no file ends in it
	} {
		got, ok := ix.resolve(spec, "web/src/lib/modals/Modal.svelte")
		if got != want || ok != (want != "") {
			t.Errorf("resolve(%q) = %q, %v; want %q", spec, got, ok, want)
		}
	}
}

// A baseUrl path names a file of the importing package only. A sibling workspace
// package's file ending in a package subpath (a shim of `next/navigation`) is not
// what another package's `next/navigation` import names; an alias still reaches it.
func TestFileIndex_BaseURLPathStaysInItsPackage(t *testing.T) {
	ix := newTSFileIndex(map[string]bool{
		"apps/studio/compat/next/navigation.ts": true,
		"apps/studio/lib/api/client.ts":         true,
		"apps/www/components/Menu.tsx":          true,
		"apps/studio/pages/index.tsx":           true,
	})
	ix.packages = map[string]string{"apps/studio": "studio", "apps/www": "www"}
	for _, c := range []struct{ spec, from, want string }{
		{"next/navigation", "apps/www/components/Menu.tsx", ""},
		{"next/navigation", "apps/studio/pages/index.tsx", "apps/studio/compat/next/navigation.ts"},
		{"lib/api/client", "apps/www/components/Menu.tsx", ""},
		{"lib/api/client", "apps/studio/pages/index.tsx", "apps/studio/lib/api/client.ts"},
		{"~/lib/api/client", "apps/www/components/Menu.tsx", "apps/studio/lib/api/client.ts"},
	} {
		got, ok := ix.resolve(c.spec, c.from)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("resolve(%q from %s) = %q, %v; want %q", c.spec, c.from, got, ok, c.want)
		}
	}
}

func TestEsmSourceStemMapsJsSpecifierOntoTypeScriptSource(t *testing.T) {
	known := map[string]bool{"src/a/settings.ts": true, "src/a/real.js": true, "src/a/both.ts": true, "src/a/both.js": true, "src/a/dir/index.ts": true}
	ix := &tsFileIndex{known: known}
	for resolved, want := range map[string]string{
		"src/a/settings.js": "src/a/settings",   // TS ESM spelling of a .ts source
		"src/a/real.js":     "src/a/real.js",    // a genuine .js file stays as written
		"src/a/both.js":     "src/a/both.js",    // the file the specifier names exists
		"src/a/missing.js":  "src/a/missing.js", // not indexed: never guessed
		"src/a/dir.js":      "src/a/dir.js",     // a folder index is no .js spelling
		"src/a/settings":    "src/a/settings",   // already a stem
	} {
		if got := esmSourceStem(resolved, ix); got != want {
			t.Errorf("esmSourceStem(%q) = %q, want %q", resolved, got, want)
		}
	}
	if got := esmSourceStem("src/a/settings.js", nil); got != "src/a/settings.js" {
		t.Errorf("nil index changed the specifier: %q", got)
	}
}

func TestBindImportFilesRecordsTheFileBesideTheStem(t *testing.T) {
	known := map[string]bool{"src/a.ts": true, "src/b.ts": true, "src/dir/index.ts": true, "src/C.svelte": true}
	dep := func(target string) facts.Fact {
		return facts.Fact{Kind: facts.KindDependency, File: "src/a.ts", Props: map[string]any{"source": "internal"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: target}}}
	}
	ext := dep("lodash")
	ext.Props = map[string]any{"source": "external"}
	out := bindImportFiles([]facts.Fact{dep("src/b"), dep("src/dir"), dep("src/C.svelte"), dep("src/missing"), ext}, known)
	want := []string{"src/b.ts", "src/dir/index.ts", "src/C.svelte", "", ""}
	for i, w := range want {
		r := out[i].Relations[0]
		if got := out[i].PropString(facts.PropImportFile); got != w {
			t.Errorf("import %d: import file = %q, want %q", i, got, w)
		}
		if r.Target != []string{"src/b", "src/dir", "src/C.svelte", "src/missing", "lodash"}[i] {
			t.Errorf("import %d: Target changed to %q", i, r.Target)
		}
	}
	refs := map[string]bool{}
	for _, f := range out {
		if f.Kind == facts.KindFileRef {
			refs[f.Name] = true
		}
	}
	for _, f := range []string{"src/b.ts", "src/dir/index.ts", "src/C.svelte"} {
		if !refs[f] {
			t.Errorf("no file_ref endpoint for %s", f)
		}
	}
	if len(refs) != 3 {
		t.Errorf("file_refs = %v, want only the three resolved files", refs)
	}
}
