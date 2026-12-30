package tsextractor

import (
	"context"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// depAt returns the dependency fact an import at file:line produced.
func depAt(t *testing.T, ff []facts.Fact, file string, line int) facts.Fact {
	t.Helper()
	for _, f := range ff {
		if f.Kind == facts.KindDependency && f.File == file && f.Line == line {
			return f
		}
	}
	t.Fatalf("no dependency at %s:%d", file, line)
	return facts.Fact{}
}

func depTarget(f facts.Fact) string {
	if len(f.Relations) == 0 {
		return ""
	}
	return f.Relations[0].Target
}

func TestViteAliases(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"web/vite.config.ts": `import path from 'node:path'
import { fileURLToPath, URL } from 'node:url'
export default defineConfig({
  resolve: {
    alias: [
      { find: 'fs', replacement: path.resolve(__dirname, 'shim.ts') },
      { find: '@', replacement: fileURLToPath(new URL('./src', import.meta.url)) },
      { find: 'dep', replacement: '@scope/real-dep' },
      { find: /^lib\/(.*)/, replacement: ` + "`${path.resolve(import.meta.dirname, 'src/lib')}/$1`" + ` },
      { find: /^\/\//, replacement: path.join(import.meta.dirname, 'src/') },
      { find: 'magic', replacement: path.resolve(__dirname, 'x.ts'), customResolver(id) { return id } },
      { find: 'computed', replacement: someFn() },
    ],
  },
  test: { alias: { '@': '/elsewhere' } },
})`,
		"web/shim.ts":         `export const msg = 1`,
		"web/src/util.ts":     `export const u = 1`,
		"web/src/lib/deep.ts": `export const d = 1`,
		"web/src/main.ts": `import { msg } from 'fs'
import { u } from '@/util'
import d from 'dep'
import { d as dd } from 'lib/deep'
import m from 'magic'
import c from 'computed'
import r from 'react'
import { x } from './local'
import { u as u2 } from '//util'`,
		"web/src/local.ts": `export const x = 1`,
	}, false)
	cases := []struct {
		line           int
		target, source string
		via, reason    string
	}{
		{1, "web/shim.ts", "internal", aliasViaVite, ""},
		{2, "web/src/util", "internal", aliasViaVite, ""},
		{3, "@scope/real-dep", "external", aliasViaVite, ""},
		{4, "web/src/lib/deep", "internal", aliasViaVite, ""},
		{5, "magic", "external", "", aliasUnresolvedCustomResolver},
		{6, "computed", "external", "", aliasUnresolvedDynamic},
		{7, "react", "external", "", ""},
		{8, "web/src/local", "internal", "", ""},
		{9, "web/src/util", "internal", aliasViaVite, ""},
	}
	for _, c := range cases {
		f := depAt(t, ff, "web/src/main.ts", c.line)
		if got := depTarget(f); got != c.target {
			t.Errorf("line %d: target %q, want %q", c.line, got, c.target)
		}
		if f.Props["source"] != c.source {
			t.Errorf("line %d: source %v, want %s", c.line, f.Props["source"], c.source)
		}
		if got, _ := f.Props["resolved_via"].(string); got != c.via {
			t.Errorf("line %d: resolved_via %q, want %q", c.line, got, c.via)
		}
		if got, _ := f.Props["unresolved_reason"].(string); got != c.reason {
			t.Errorf("line %d: unresolved_reason %q, want %q", c.line, got, c.reason)
		}
	}
}

func TestViteAliasOverridesTSConfigPaths(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/tsconfig.json":  `{"compilerOptions": {"paths": {"@/*": ["./old/*"]}}}`,
		"app/vite.config.js": `export default { resolve: { alias: { '@': path.resolve(__dirname, 'src') } } }`,
		"app/src/a.ts":       `export const a = 1`,
		"app/src/b.ts":       `import { a } from '@/a'`,
	}, false)
	f := depAt(t, ff, "app/src/b.ts", 1)
	if depTarget(f) != "app/src/a" || f.Props["resolved_via"] != aliasViaVite {
		t.Errorf("vite alias should win: target %q via %v", depTarget(f), f.Props["resolved_via"])
	}
}

func TestViteAliasThroughModuleConst(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/vite.config.mts": `import path from 'node:path'
const root = path.resolve(__dirname, 'app/js')
export const loop = loop
export default defineConfig({
  resolve: { alias: { '@/': ` + "`${root}/`" + `, '~/': loop } },
})`,
		"app/app/js/a.ts": `export const a = 1`,
		"app/app/js/b.ts": `import { a } from '@/a'
import { z } from '~/z'`,
	}, false)
	f := depAt(t, ff, "app/app/js/b.ts", 1)
	if depTarget(f) != "app/app/js/a" || f.Props["resolved_via"] != aliasViaVite {
		t.Errorf("const-built alias: target %q via %v", depTarget(f), f.Props["resolved_via"])
	}
	if f := depAt(t, ff, "app/app/js/b.ts", 2); f.Props["unresolved_reason"] != aliasUnresolvedDynamic {
		t.Errorf("self-bound const: reason %v, want %s", f.Props["unresolved_reason"], aliasUnresolvedDynamic)
	}
}

// The alias object may be a name: a const of the config written as the shorthand
// `{ alias }`, or a const a module beside the config exports.
func TestViteAliasNamedOrImported(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"web/vite.shared.ts": `import path from 'path'
export const aliases = {
  shared: path.resolve('./app/javascript/shared'),
  dashboard: path.resolve(__dirname, 'app/javascript/dashboard'),
}`,
		"web/vite.config.ts": `import { aliases as shared } from './vite.shared'
export default defineConfig({ resolve: { alias: shared } })`,
		"lib/vite.config.ts": `const alias = { '@lib': '/src' }
export default defineConfig({ resolve: { alias } })`,
		"web/app/javascript/shared/helpers/Validators.js": `export const isValid = () => true`,
		"web/app/javascript/dashboard/Form.ts":            `import { isValid } from 'shared/helpers/Validators'` + "\n" + `import x from 'dashboard/Form'`,
		"lib/src/a.ts":                                    `export const a = 1`,
		"lib/src/main.ts":                                 `import { a } from '@lib/a'`,
	}, false)
	for _, c := range []struct {
		file string
		line int
		want string
	}{
		{"web/app/javascript/dashboard/Form.ts", 1, "web/app/javascript/shared/helpers/Validators"},
		{"web/app/javascript/dashboard/Form.ts", 2, "web/app/javascript/dashboard/Form"},
		{"lib/src/main.ts", 1, "lib/src/a"},
	} {
		f := depAt(t, ff, c.file, c.line)
		if depTarget(f) != c.want || f.Props["resolved_via"] != aliasViaVite {
			t.Errorf("%s:%d: target %q via %v, want %q via vite-alias", c.file, c.line, depTarget(f), f.Props["resolved_via"], c.want)
		}
	}
}

func TestTSConfigPathsProvenance(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"pkg/tsconfig.app.json": `{"compilerOptions": {"paths": {"~lib/*": ["./src/lib/*"]}}}`,
		"pkg/src/lib/x.ts":      `export const x = 1`,
		"pkg/src/y.ts":          `import { x } from '~lib/x'`,
	}, false)
	f := depAt(t, ff, "pkg/src/y.ts", 1)
	if depTarget(f) != "pkg/src/lib/x" || f.Props["resolved_via"] != aliasViaTSConfig {
		t.Errorf("tsconfig.app.json paths: target %q via %v", depTarget(f), f.Props["resolved_via"])
	}
}

func TestNuxtAliases(t *testing.T) {
	ff := extractVue(t, map[string]string{
		"nuxt.config.ts": `export default defineNuxtConfig({
  future: { compatibilityVersion: 4 },
  alias: { semver: resolve('./mocks/semver'), 'change-case': 'scule' },
  nitro: { alias: { 'isomorphic-ws': './mocks/ws' } },
})`,
		"app/constants/index.ts": `export const K = 1`,
		"config/emojis.ts":       `export const E = 1`,
		"shared/types/index.ts":  `export interface T {}`,
		"mocks/semver.ts":        `export const v = 1`,
		"app/composables/use.ts": `import { K } from '~/constants'
import { E } from '~~/config/emojis'
import type { T } from '#shared/types'
import { v } from 'semver'
import c from 'change-case'
import ws from 'isomorphic-ws'
import { useRoute } from '#app'`,
	}, true)
	cases := []struct {
		line           int
		target, source string
	}{
		{1, "app/constants", "internal"},
		{2, "config/emojis", "internal"},
		{3, "shared/types", "internal"},
		{4, "mocks/semver", "internal"},
		{5, "scule", "external"},
		{6, "isomorphic-ws", "external"},
		{7, "#app", "external"},
	}
	for _, c := range cases {
		f := depAt(t, ff, "app/composables/use.ts", c.line)
		if got := depTarget(f); got != c.target || f.Props["source"] != c.source {
			t.Errorf("line %d: %q (%v), want %q (%s)", c.line, got, f.Props["source"], c.target, c.source)
		}
	}
	if f := depAt(t, ff, "app/composables/use.ts", 1); f.Props["resolved_via"] != aliasViaNuxt {
		t.Errorf("~ resolved_via %v, want %s", f.Props["resolved_via"], aliasViaNuxt)
	}
}

func TestNuxt3SourceDirIsTheRoot(t *testing.T) {
	ff := extractVue(t, map[string]string{
		"constants/index.ts": `export const K = 1`,
		"app/constants/x.ts": `export const X = 1`,
		"composables/use.ts": `import { K } from '~/constants'`,
	}, true)
	if got := depTarget(depAt(t, ff, "composables/use.ts", 1)); got != "constants" {
		t.Errorf("Nuxt 3 ~ resolved to %q, want the root's constants", got)
	}
}

func TestViteHTMLModuleScripts(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"site/vite.config.js": `export default { resolve: { alias: { fs: path.resolve(__dirname, 'shim.js') } } }`,
		"site/shim.js":        `export const msg = 1`,
		"site/src/main.ts":    `export const m = 1`,
		"site/show.js":        `export function show() {}`,
		"site/index.html": `<!doctype html>
<script type="module" src="/src/main.ts"></script>
<script type="module" src="/src/missing.ts"></script>
<script src="/legacy.js"></script>
<script type="module">
  import { msg } from 'fs'
  function show(x) {}
  show(msg)
</script>
<script type="module">
  import { m } from './src/main.ts'
  console.log(m)
</script>`,
		"other/index.html": `<script type="module">import a from './a.js'</script>`,
	}, false)
	// The page declares no symbol; its file_ref is what impact walks back to.
	var page []facts.Fact
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.Name == "site/index.html" {
			page = append(page, f)
		}
	}
	if len(page) != 1 {
		t.Fatalf("%d file_refs for site/index.html, want one for both module scripts", len(page))
	}
	for _, want := range []string{"site.msg", "site/src.m"} {
		if !hasRelation(page[0], facts.RelCalls, want) {
			t.Errorf("page file_ref does not name %s: %v", want, page[0].Relations)
		}
	}
	// show is the script's own function, not site/show.js's.
	if hasRelation(page[0], facts.RelCalls, "site.show") {
		t.Errorf("page file_ref names a sibling file's symbol for its own function: %v", page[0].Relations)
	}
	entry := depAt(t, ff, "site/index.html", 2)
	if depTarget(entry) != "site/src/main.ts" || entry.Props["html_entry"] != true {
		t.Errorf("module script src: %q %v", depTarget(entry), entry.Props)
	}
	if f := depAt(t, ff, "site/index.html", 6); depTarget(f) != "site/shim.js" || f.Props["resolved_via"] != aliasViaVite {
		t.Errorf("inline module import: %q via %v", depTarget(f), f.Props["resolved_via"])
	}
	for _, f := range ff {
		if f.Kind == facts.KindDependency && (f.File == "other/index.html" || depTarget(f) == "site/src/missing.ts" || depTarget(f) == "site/legacy.js") {
			t.Errorf("dependency that should not exist: %s", f.Name)
		}
	}
}

func TestVueImportOfAFolderModule(t *testing.T) {
	ff := extractVue(t, map[string]string{
		"src/views/shell/index.ts": `import WidgetShell from './widget-shell/widget-shell.vue'
export { WidgetShell }`,
		"src/views/shell/widget-shell/widget-shell.vue": `<template><div /></template>`,
		"src/pages/home.vue": `<script setup lang="ts">
import { WidgetShell } from '../views/shell'
</script><template><WidgetShell /></template>`,
	}, false)
	home, _ := findFact(ff, "src/pages.Home")
	if !hasRelation(home, facts.RelCalls, "src/views/shell/widget-shell.WidgetShell") {
		t.Errorf("import through a barrel did not reach the component: %v", home.Relations)
	}
}

func TestBarrelExports(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"lib/index.ts":       `export { a, b as bee } from './a'` + "\n" + `export type { T } from './a'`,
		"lib/a.ts":           `export function a() {}` + "\n" + `export function b() {}` + "\n" + `export type T = {}`,
		"app/use.ts":         `import { a, bee } from '../lib'` + "\n" + `export function run() { a(); bee() }`,
		"app/local/index.ts": `export function local() {}` + "\n" + `export { local as again }`,
	}, false)
	run, _ := findFact(ff, "app.run")
	for _, want := range []string{"lib.a", "lib.b"} {
		if !hasRelation(run, facts.RelCalls, want) {
			t.Errorf("call through barrel not rewritten to %s: %v", want, run.Relations)
		}
	}
}

func TestTSConfigPathsTakeTheFirstTargetThatExists(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/tsconfig.json":       `{"compilerOptions": {"paths": {"@fallback/*": ["./src/*", "./fallback/*"], "@cfg": ["./src/cfg.ts", "./fallback/cfg.ts"]}}}`,
		"app/fallback/only.js":    `export default 1`,
		"app/src/both.ts":         `export default 1`,
		"app/fallback/both.ts":    `export default 2`,
		"app/fallback/cfg.ts":     `export default 3`,
		"app/fallback/styles.css": ``,
		"app/main.ts": `import a from '@fallback/only'
import b from '@fallback/both'
import c from '@fallback/none'
import d from '@cfg'
import '@fallback/styles.css'`,
	}, false)
	for line, want := range map[int]string{
		1: "app/fallback/only", // only the second target exists
		2: "app/src/both",      // both exist: the first wins
		3: "app/src/none",      // neither: the first, flagged below
		4: "app/fallback/cfg.ts",
		5: "app/src/styles.css", // not a module: the indexed set cannot tell, so the first
	} {
		if got := depTarget(depAt(t, ff, "app/main.ts", line)); got != want {
			t.Errorf("line %d: %q, want %q", line, got, want)
		}
	}
	for line, want := range map[int]string{1: "", 2: "", 3: aliasUnresolvedMissingTarget, 4: "", 5: ""} {
		dep := depAt(t, ff, "app/main.ts", line)
		if got, _ := dep.Props["unresolved_reason"].(string); got != want {
			t.Errorf("line %d: unresolved_reason %q, want %q", line, got, want)
		}
		if dep.Props["source"] != "internal" {
			t.Errorf("line %d: source %v, want internal", line, dep.Props["source"])
		}
	}
}

// An alias to a path that does not exist must not bind its names to a module that
// happens to sit in the path's parent directory.
func TestMissingAliasTargetBindsNothing(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/vite.config.js": `import path from 'node:path'
export default { resolve: { alias: [{ find: 'fs-dir', replacement: path.resolve(import.meta.dirname, 'dir/module') }] } }`,
		"app/dir/module/index.js": `export function msg() {}`,
		"app/main.ts":             `import { msg } from 'fs-dir/test'` + "\n" + `export function run() { msg() }`,
	}, false)
	dep := depAt(t, ff, "app/main.ts", 1)
	if dep.Props["unresolved_reason"] != aliasUnresolvedMissingTarget {
		t.Fatalf("props %v, want unresolved_reason %s", dep.Props, aliasUnresolvedMissingTarget)
	}
	for _, f := range ff {
		for _, r := range f.Relations {
			if r.Target == "app/dir/module.msg" {
				t.Errorf("%s %s -> %s: an edge through a missing alias target", f.Name, r.Kind, r.Target)
			}
		}
	}
}

// A target that exists but is not indexed (an ignored vendor/ folder, a directory of
// stylesheets) is not missing.
func TestAliasTargetOnDiskIsNotMissing(t *testing.T) {
	files := map[string]string{
		"tsconfig.json":      `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}}`,
		"src/vendor/data.ts": `export const Vendor = 1`,
		"src/css/app.css":    ``,
		"src/gone/.keep":     ``,
		"src/main.ts":        "import { Vendor } from '@/vendor/data'\nimport css from '@/css'\nimport g from '@/gone/x'",
	}
	dir := setupTSProject(t, files, false)
	ff, err := New().Extract(context.Background(), dir, []string{"tsconfig.json", "src/main.ts"})
	if err != nil {
		t.Fatal(err)
	}
	for line, want := range map[int]string{1: "", 2: "", 3: aliasUnresolvedMissingTarget} {
		if got, _ := depAt(t, ff, "src/main.ts", line).Props["unresolved_reason"].(string); got != want {
			t.Errorf("line %d: unresolved_reason %q, want %q", line, got, want)
		}
	}
}

// The paths looked for on disk are recorded for the cache key: the missing target and
// the unindexed one that was found, never an indexed file.
func TestAliasTargetDiskProbesAreRecorded(t *testing.T) {
	files := map[string]string{
		"tsconfig.json":      `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}}`,
		"src/vendor/data.ts": `export const Vendor = 1`,
		"src/gone/.keep":     ``,
		"src/main.ts":        "import { Vendor } from '@/vendor/data'\nimport g from '@/gone/x'",
	}
	dir := setupTSProject(t, files, false)
	ctx, probes := plugin.WithDiskProbes(context.Background())
	if _, err := New().Extract(ctx, dir, []string{"tsconfig.json", "src/main.ts"}); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range probes.Paths() {
		got[p] = true
	}
	for _, want := range []string{"src/vendor/data", "src/gone/x", "src/gone/x.ts", "src/gone/x.d.ts"} {
		if !got[want] {
			t.Errorf("probe %q not recorded; got %v", want, probes.Paths())
		}
	}
	if got["src/main.ts"] {
		t.Errorf("an indexed file was probed: %v", probes.Paths())
	}
}

func TestTSConfigPathsRelativeTargetsUseBaseURL(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"dashboard/tsconfig.json": `{"compilerOptions": {"baseUrl": "./src", "paths": {"@/*": ["./*"], "@/e2e/*": ["../e2e/*"]}}}`,
		"dashboard/e2e/env.ts":    `export const URL = ''`,
		"dashboard/src/lib/a.ts":  `export const a = 1`,
		"dashboard/e2e/spec.ts":   `import { URL } from '@/e2e/env'` + "\n" + `import { a } from '@/lib/a'`,
	}, false)
	for line, want := range map[int]string{1: "dashboard/e2e/env", 2: "dashboard/src/lib/a"} {
		if got := depTarget(depAt(t, ff, "dashboard/e2e/spec.ts", line)); got != want {
			t.Errorf("line %d: %q, want %q (paths are relative to baseUrl)", line, got, want)
		}
	}
}

// Laravel's Vite plugin aliases @ to resources/js where the config does not say.
func TestLaravelVitePluginAlias(t *testing.T) {
	main := "import { u } from '@/util'\n"
	for name, c := range map[string]struct{ config, want, via string }{
		"default":    {"import laravel from 'laravel-vite-plugin';\nexport default { plugins: [laravel({ input: 'resources/js/app.js' })] }\n", "resources/js/util", "vite-alias"},
		"configured": {"import laravel from 'laravel-vite-plugin';\nimport path from 'node:path';\nexport default { plugins: [laravel({})], resolve: { alias: { '@': path.resolve(__dirname, 'resources/ts') } } }\n", "resources/ts/util", "vite-alias"},
		"no plugin":  {"// not from 'laravel-vite-plugin'\nexport default {}\n", "@/util", ""},
	} {
		ff := extractAll(t, map[string]string{
			"vite.config.js":       c.config,
			"resources/js/util.js": "export const u = 1\n",
			"resources/ts/util.js": "export const u = 1\n",
			"resources/js/app.js":  main,
		}, false)
		dep := depAt(t, ff, "resources/js/app.js", 1)
		if got := depTarget(dep); got != c.want {
			t.Errorf("%s: target %q, want %q", name, got, c.want)
		}
		if got := dep.PropString("resolved_via"); got != c.via {
			t.Errorf("%s: resolved_via %q, want %q", name, got, c.via)
		}
	}
}

// A tsconfig declares its paths for the files under it at any depth, and the
// nearest one above a file is the one that applies to it.
func TestTSConfigPathsAtAnyDepth(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"apps/tsconfig.json":                  `{"compilerOptions": {"paths": {"@/*": ["./shared/*"]}}}`,
		"apps/shared/lib/x.ts":                `export const x = 0`,
		"apps/web/page.ts":                    `import { x } from '@/lib/x'`,
		"apps/api/v2/tsconfig.json":           `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}}`,
		"apps/api/v2/src/lib/x.ts":            `export const x = 1`,
		"apps/api/v2/src/m.ts":                `import { x } from '@/lib/x'`,
		"a/b/c/d/e/tsconfig.json":             `{"compilerOptions": {"paths": {"#deep/*": ["./src/*"]}}}`,
		"a/b/c/d/e/src/y.ts":                  `export const y = 1`,
		"a/b/c/d/e/src/z.ts":                  `import { y } from '#deep/y'`,
		"node_modules/p/q/r/tsconfig.json":    `{"compilerOptions": {"paths": {"#nm/*": ["./src/*"]}}}`,
		"a/b/c/d/e/src/uses_skipped_alias.ts": `import { w } from '#nm/w'`,
	}, false)
	for _, c := range []struct {
		file, want string
	}{
		{"apps/api/v2/src/m.ts", "apps/api/v2/src/lib/x"},
		{"apps/web/page.ts", "apps/shared/lib/x"},
		{"a/b/c/d/e/src/z.ts", "a/b/c/d/e/src/y"},
		{"a/b/c/d/e/src/uses_skipped_alias.ts", "#nm/w"},
	} {
		if got := depTarget(depAt(t, ff, c.file, 1)); got != c.want {
			t.Errorf("%s: import resolves to %q, want %q", c.file, got, c.want)
		}
	}
}

// A tsconfig paths target inside node_modules is that installed package, as it is
// for a bundler alias: the import stays external, named by the package.
func TestTSConfigPathIntoNodeModulesIsThePackage(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"packages/admin/plugin/tsconfig.json": `{"compilerOptions": {"paths": {"@babel/types": ["../../../node_modules/@babel/types"], "#vendor/*": ["../../../node_modules/vendor-lib/*"]}}}`,
		"packages/admin/plugin/src/babel.ts":  "import * as t from '@babel/types'\nimport { v } from '#vendor/sub'",
	}, false)
	for line, want := range map[int]string{1: "@babel/types", 2: "vendor-lib/sub"} {
		f := depAt(t, ff, "packages/admin/plugin/src/babel.ts", line)
		if got := depTarget(f); got != want {
			t.Errorf("line %d resolves to %q, want %q", line, got, want)
		}
		if src, _ := f.Props["source"].(string); src != "external" {
			t.Errorf("line %d source = %q, want external", line, src)
		}
	}
}

// A regex find is replaced in place, so a replacement's trailing slash is part of it.
func TestViteRegexAliasKeepsTheReplacementsSlash(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"web/vite.config.ts": `export default defineConfig({ resolve: { alias: [
  { find: /^src\//, replacement: '/src/' },
  { find: /^lib\//, replacement: fileURLToPath(new URL('./src/lib/', import.meta.url)) },
] } })`,
		"web/src/core/api.ts": `export function call() {}`,
		"web/src/lib/deep.ts": `export function dig() {}`,
		"web/src/app/main.ts": `import { call } from 'src/core/api'
import { dig } from 'lib/deep'
export function run() { call(); dig() }`,
	}, false)
	f := tsSym(t, ff, "web/src/app.run")
	for _, want := range []string{"web/src/core.call", "web/src/lib.dig"} {
		if !f.HasRelation(facts.RelCalls, want) {
			t.Errorf("run does not call %s: %v", want, f.Relations)
		}
	}
}

// A replacement from the project's root names the same folder when the config is at the
// root of the repository as when it is below it.
func TestViteRootAbsoluteAliasInARootConfig(t *testing.T) {
	for _, alias := range []string{
		`{ '@': '/src' }`,
		`[{ find: '@', replacement: '/src' }]`,
		`[{ find: /^@\//, replacement: '/src/' }]`,
	} {
		ff := extractAll(t, map[string]string{
			"vite.config.ts":  `export default defineConfig({ resolve: { alias: ` + alias + ` } })`,
			"src/core/api.ts": `export function call() {}`,
			"src/app/main.ts": `import { call } from '@/core/api'
export function run() { call() }`,
		}, false)
		if f := tsSym(t, ff, "src/app.run"); !f.HasRelation(facts.RelCalls, "src/core.call") {
			t.Errorf("alias %s: run does not call src/core.call: %v", alias, f.Relations)
		}
	}
}
