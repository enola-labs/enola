package tsextractor

import (
	"context"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// exportListFiles export declarations in a list: renamed (NgForOf as NgFor), as they
// are (an unexported local), and beside an import the list passes on.
var exportListFiles = map[string]string{
	"src/dir/ng_for.ts":  "class NgForOf {}\nfunction plain() {}\nexport { NgForOf, NgForOf as NgFor, // both names\n  plain }\n",
	"src/index.ts":       "export * from './dir/ng_for'\n",
	"src/named/index.ts": "export { NgFor } from '../dir/ng_for'\n",
}

// TestBarrelExports_LocalExportListFollowed pins that a name a module exports in a list
// of its own declarations binds to the declaration, under its new name where the list
// renames it: from the module itself, through a star and through a named re-export.
func TestBarrelExports_LocalExportListFollowed(t *testing.T) {
	files := map[string]string{
		"main.ts": `import { NgFor, plain } from './src'
import { NgFor as Named } from './src/named'
import { NgFor as Direct } from './src/dir/ng_for'
export function star() { new NgFor(); plain() }
export function named() { new Named() }
export function direct() { new Direct() }`,
	}
	for k, v := range exportListFiles {
		files[k] = v
	}
	ff := extractAll(t, files, false)
	for name, want := range map[string][2]string{
		"..star":   {facts.RelInstantiates, "src/dir.NgForOf"},
		"..named":  {facts.RelInstantiates, "src/dir.NgForOf"},
		"..direct": {facts.RelInstantiates, "src/dir.NgForOf"},
	} {
		f, ok := findFact(ff, name)
		if !ok {
			t.Fatalf("%s not extracted", name)
		}
		if !hasRelation(f, want[0], want[1]) {
			t.Errorf("%s: missing %s to %s: %v", name, want[0], want[1], f.Relations)
		}
	}
	if star, _ := findFact(ff, "..star"); !hasRelation(star, facts.RelCalls, "src/dir.plain") {
		t.Errorf("a local exported in a list stayed at the barrel: %v", star.Relations)
	}
}

// TestExtractTestRefs_RenamedExportListFollowed pins that a test's reference to a
// renamed export reaches the declaration, unless the folder declares the name itself.
func TestExtractTestRefs_RenamedExportListFollowed(t *testing.T) {
	files := map[string]string{
		"test/use.spec.ts": `import { NgFor } from '../src'` + "\n" + `import { Own } from '../own'` + "\n" + `NgFor(); Own()`,
		"own/index.ts":     `export { plain as Own } from '../src/dir/ng_for'` + "\n",
		"own/own.ts":       `export default class Own {}`,
	}
	prod := []string{"own/index.ts", "own/own.ts"}
	for k, v := range exportListFiles {
		files[k] = v
		prod = append(prod, k)
	}
	dir := setupTSProject(t, files, false)
	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"test/use.spec.ts"}, prod)
	if err != nil {
		t.Fatal(err)
	}
	got := testRefTargets(t, ff, "test/use.spec.ts")
	if !got["src/dir.NgForOf"] || got["src.NgFor"] {
		t.Errorf("renamed export not followed: %v", got)
	}
	if !got["own.Own"] {
		t.Errorf("a name the folder declares moved: %v", got)
	}
}

// TestBarrelExports_PackageSpecifierFollowed pins that a re-export from a package of
// the repository, a workspace member or a tsconfig path, is followed as a relative one
// is, and one from an external package is not.
func TestBarrelExports_PackageSpecifierFollowed(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"package.json":                 `{"name":"root","private":true,"workspaces":["packages/*"],"devDependencies":{"typescript":"5"}}`,
		"packages/core/package.json":   `{"name":"@acme/core","main":"src/index.ts"}`,
		"packages/core/src/index.ts":   `export * from './lib/run'`,
		"packages/core/src/lib/run.ts": `export function run() {}` + "\n" + `export function walk() {}`,
		"packages/app/package.json":    `{"name":"@acme/app"}`,
		"packages/app/tsconfig.json":   `{"compilerOptions":{"paths":{"@lib/*":["./lib/*"]}}}`,
		"packages/app/lib/deep.ts":     `export const deep = () => 1`,
		"packages/app/src/index.ts": `export { run as go } from '@acme/core'
export * from '@lib/deep'
import { walk } from '@acme/core'
export { walk }
export { performance } from 'node:perf_hooks'
`,
		"packages/app/src/lib/performance.ts": `export function performance() {}`,
		"packages/app/bin/main.ts": `import { go, deep, walk, performance } from '../src'
export function main() { go(); deep(); walk(); performance() }`,
	}, false)
	m, ok := findFact(ff, "packages/app/bin.main")
	if !ok {
		t.Fatal("main not extracted")
	}
	for _, want := range []string{"packages/core/src/lib.run", "packages/app/lib.deep", "packages/core/src/lib.walk", "packages/app/src.performance"} {
		if !hasRelation(m, facts.RelCalls, want) {
			t.Errorf("missing call to %s: %v", want, m.Relations)
		}
	}
}

// TestBarrelExports_UnimportedNameIsNotRewritten pins that a name a file neither
// imports from the repository nor declares, a global or an external package's, does
// not bind to what its directory re-exports under that name.
func TestBarrelExports_UnimportedNameIsNotRewritten(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/net.ts":      "function customFetch() {}\nfunction customRender() {}\nexport { customFetch as fetchIt, customRender as Render }\n",
		"src/index.ts":    "export { deep } from './lib/deep'\n",
		"src/lib/deep.ts": "export function deep() {}\n",
		"src/use.tsx": `import { Render } from '@testing-library/react'
export function use() { fetchIt(); deep(); return <Render/> }
fetchIt(); deep()`,
		"src/own.ts": `import { fetchIt } from './net'
import { deep } from '.'
export function own() { fetchIt(); deep() }`,
	}, false)
	for _, wrong := range []string{"src.customFetch", "src.customRender", "src/lib.deep"} {
		if hasCallTo(ff, "src/use.tsx", wrong) {
			t.Errorf("an unimported name bound to %s", wrong)
		}
	}
	own, _ := findFact(ff, "src.own")
	for _, want := range []string{"src.customFetch", "src/lib.deep"} {
		if !hasRelation(own, facts.RelCalls, want) {
			t.Errorf("missing call to %s: %v", want, own.Relations)
		}
	}
}
