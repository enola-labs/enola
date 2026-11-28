package tsextractor

import (
	"context"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// importExportFiles pass names on with `import { X } from './x'; export { X }`: from
// a module other than an index (src/b/api.ts), from an index (src/c), through an
// index that re-exports that index (src/d), and through a chain of such modules
// (src/e/api.ts reading src/b/api.ts).
var importExportFiles = map[string]string{
	"src/a/impl.ts":  `export function f() { return 1 }` + "\n" + `export function g() { return 2 }` + "\n" + `export class Foo {}`,
	"src/b/api.ts":   "import { f, Foo } from '../a/impl';\nexport { f, Foo };\n",
	"src/c/index.ts": "import { g } from '../a/impl';\nexport { g };\n",
	"src/d/index.ts": `export { g } from '../c'` + "\n",
	"src/e/api.ts":   "import { f as ff } from '../b/api';\nexport { ff };\n",
}

// TestBarrelExports_ImportThenExportFollowed pins that a name a module imports and
// exports in a separate statement binds to its declaration, from any module and
// through a chain of re-exporting modules.
func TestBarrelExports_ImportThenExportFollowed(t *testing.T) {
	files := map[string]string{
		"main.ts": `import { f } from './src/b/api'
import { g } from './src/d'
import { ff } from './src/e/api'
export function main() { return f() + g() + ff() }`,
	}
	for k, v := range importExportFiles {
		files[k] = v
	}
	ff := extractAll(t, files, false)
	m, ok := findFact(ff, "..main")
	if !ok {
		t.Fatal("main not extracted")
	}
	for _, want := range []string{"src/a.f", "src/a.g"} {
		if !hasRelation(m, facts.RelCalls, want) {
			t.Errorf("missing call to %s: %v", want, m.Relations)
		}
	}
	for _, wrong := range []string{"src/b.f", "src/d.g", "src/c.g", "src/e.ff"} {
		if hasRelation(m, facts.RelCalls, wrong) {
			t.Errorf("call left at %s: %v", wrong, m.Relations)
		}
	}
}

// TestBarrelExports_EveryEdgeKindRewritten pins that `new Foo()` with Foo imported
// through a barrel instantiates the declaration, as a call through it does.
func TestBarrelExports_EveryEdgeKindRewritten(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/a/a.ts":   `export class Foo { run() { return 1 } }`,
		"src/index.ts": `export * from './a/a'`,
		"main.ts":      `import { Foo } from './src'` + "\n" + `export function main() { return new Foo() }`,
	}, false)
	m, ok := findFact(ff, "..main")
	if !ok {
		t.Fatal("main not extracted")
	}
	if !hasRelation(m, facts.RelInstantiates, "src/a.Foo") {
		t.Errorf("missing instantiates src/a.Foo: %v", m.Relations)
	}
	if hasRelation(m, facts.RelInstantiates, "src.Foo") {
		t.Errorf("instantiates edge kept the barrel target: %v", m.Relations)
	}
}

// TestExtractTestRefs_BarrelRewriteNeedsADeclaration pins that a test reference
// through a barrel moves only to a name a file of the new folder declares: a name
// the barrel passes on from a module that re-exports it from a package stays as
// written. Names imported and exported again are followed as in production.
func TestExtractTestRefs_BarrelRewriteNeedsADeclaration(t *testing.T) {
	files := map[string]string{
		"lib/index.ts":   `export { ext } from './sub/gen'` + "\n" + `export { Foo } from '../src/b/api'` + "\n",
		"lib/sub/gen.ts": `export { ext } from 'some-package'` + "\n",
		"tests/use.ts": `import { ext, Foo } from '../lib'
import { g } from '../src/d'
ext(); g(); new Foo()`,
	}
	prod := []string{"lib/index.ts", "lib/sub/gen.ts"}
	for k, v := range importExportFiles {
		files[k] = v
		prod = append(prod, k)
	}
	dir := setupTSProject(t, files, false)
	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"tests/use.ts"}, prod)
	if err != nil {
		t.Fatal(err)
	}
	got := testRefTargets(t, ff, "tests/use.ts")
	for _, want := range []string{"lib.ext", "src/a.g", "src/a.Foo"} {
		if !got[want] {
			t.Errorf("missing target %s; got %v", want, got)
		}
	}
	for _, wrong := range []string{"lib/sub.ext", "src/c.g", "src/d.g", "lib.Foo"} {
		if got[wrong] {
			t.Errorf("target %s; got %v", wrong, got)
		}
	}
}
