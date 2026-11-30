package tsextractor

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// hasCallTo reports whether any fact of the file draws a call to target.
func hasCallTo(ff []facts.Fact, file, target string) bool {
	return slices.ContainsFunc(ff, func(f facts.Fact) bool {
		return f.File == file && hasRelation(f, facts.RelCalls, target)
	})
}

// TestLocalNames_CallToALocalBindsNothing pins that a bare call, and a name handed to a
// call, binds nothing when a function of the file binds the name there: as a parameter
// (its defaults included), a destructured, local, caught or loop binding, or a nested
// declaration.
func TestLocalNames_CallToALocalBindsNothing(t *testing.T) {
	for name, body := range map[string]string{
		"parameter":          `export function f(helper: () => void) { helper() }`,
		"arrow parameter":    `export const f = () => new Promise(helper => setTimeout(() => helper()))`,
		"parameter default":  `export function f(helper: () => void, x = helper()) { return x }`,
		"destructured":       `export function f({ helper }: any) { helper() }`,
		"renamed":            `export function f({ a: helper }: any) { helper() }`,
		"nested pattern":     `export function f({ a: [helper] }: any) { helper() }`,
		"rest":               `export function f(...helper: any) { helper() }`,
		"const":              `export function f() { const helper = make(); helper() }`,
		"array pattern":      `export function f() { const [, helper] = make(); helper() }`,
		"before declaration": `export function f() { run(); function run() { helper() }; function helper() {} }`,
		"var hoists":         `export function f(x: any) { if (x) { var helper = x } helper() }`,
		"caught":             `export function f() { try { x() } catch (helper) { helper() } }`,
		"for of":             `export function f(xs: any) { for (const helper of xs) helper() }`,
		"method parameter":   `export class C { m(helper: any) { helper() } }`,
		"in a nested arrow":  `export function f(helper: any) { return () => [1].map(() => helper()) }`,
		"handed on":          `export function f(helper: any) { run(helper) }`,
		"wrapper parameter":  `(function (helper) { function f() { helper() } f() })(x)`,
		"wrapper variable":   `(function () { var helper = wp.helper; function f() { helper() } f() })()`,
		"class field":        `export class C { run = (helper: any) => helper() }`,
		"module block":       `for (const helper of xs) { helper() }`,
	} {
		ff := extractAll(t, map[string]string{"src/a.ts": body, "src/b.ts": `export function helper() {}`}, false)
		if hasCallTo(ff, "src/a.ts", "src.helper") {
			t.Errorf("%s: a local bound to src.helper", name)
		}
	}
}

// TestLocalNames_CallOutsideTheScopeStillBinds pins what a binding does not cover.
func TestLocalNames_CallOutsideTheScopeStillBinds(t *testing.T) {
	for name, body := range map[string]string{
		"another function":     `export function g(helper: any) { helper() }` + "\n" + `export function f() { helper() }`,
		"outside a block":      `export function f(x: any) { if (x) { const helper = x } helper() }`,
		"module function":      `export function helper() {}` + "\n" + `export function f() { helper() }`,
		"recursion":            `export const helper = function helper() { helper() }`,
		"default is read":      `export function f({ helper: own = helper }: any) { helper() }`,
		"namespace":            `namespace N { function helper() {} function g() { helper() } }`,
		"wrapper function":     `(function () { function helper() {} function f() { helper() } f() })()`,
		"wrapper destructured": `(function () { const { helper } = load("x"); function f() { helper() } f() })()`,
		"a type's name":        `export function f(cb: (helper: string) => void) { helper() }`,
		"a property":           `export function f() { const x = { helper: 1 }; helper() }`,
	} {
		ff := extractAll(t, map[string]string{"src/a.ts": body}, false)
		if !hasCallTo(ff, "src/a.ts", "src.helper") {
			t.Errorf("%s: the call to src.helper was lost", name)
		}
	}
	ff := extractAll(t, map[string]string{"src/a.ts": `export const helper = function helper() { helper() }`}, false)
	if h, _ := findFact(ff, "src.helper"); h.Props["recursive_self"] != true {
		t.Error("a function expression calling itself by its declared name is not recursive")
	}
}

// TestLocalNames_LoadedModuleBindings pins that a name a function takes off a module
// it loads names the module's export.
func TestLocalNames_LoadedModuleBindings(t *testing.T) {
	for name, body := range map[string]string{
		"await import":     `export async function f() { const { run } = await import('../lib/run'); run() }`,
		"emitted ext":      `export async function f() { const { run } = await import('../lib/run.js'); run() }`,
		"renamed":          `export async function f() { const { run: go } = await import('../lib/run'); go() }`,
		"default":          `export async function f() { const { default: run } = await import('../lib/run'); run() }`,
		"member":           `export async function f() { const go = (await import('../lib/run')).run; go() }`,
		"member default":   `export async function f() { const run = (await import('../lib/run')).default; run() }`,
		"of a namespace":   `export async function f() { const m = await import('../lib/run'); const go = m.run; go() }`,
		"then":             `export function f() { return import('../lib/run').then(({ run }) => run()) }`,
		"assigned":         `export function f() { let run: any; before(async () => { ({ run } = await import('../lib/run')) }); return () => run() }`,
		"assigned member":  `export function f() { let go: any; before(async () => { const m = await import('../lib/run'); go = m.run }); return () => go() }`,
		"Promise.all":      `export async function f() { const [{ run }, x] = await Promise.all([import('../lib/run'), import('../lib/other'),]); run() }`,
		"require":          `export function f() { const { run } = require('../lib/run'); run() }`,
		"importActual":     `export async function f() { const { run } = await vi.importActual<any>('../lib/run'); run() }`,
		"require the file": `export function f() { const run = require('../lib/run'); run() }`,
	} {
		ff := extractAll(t, map[string]string{
			"src/a.ts":     body,
			"src/b.ts":     `export function run() {}`,
			"lib/run.ts":   `export function run() {}`,
			"lib/other.ts": `export function other() {}`,
		}, false)
		f, _ := findFact(ff, "src.f")
		if !hasRelation(f, facts.RelCalls, "lib.run") {
			t.Errorf("%s: missing call to lib.run: %v", name, f.Relations)
		}
		if hasCallTo(ff, "src/a.ts", "src.run") {
			t.Errorf("%s: bound to the directory's run", name)
		}
	}
	dir := setupTSProject(t, map[string]string{
		"lib/run.ts":    `export function run() {}`,
		"src/a.test.ts": `describe('x', () => { const load = async () => { const { run } = await import('../lib/run'); return run } })`,
	}, false)
	refs, err := New().ExtractTestRefs(context.Background(), dir, []string{"src/a.test.ts"}, []string{"lib/run.ts"})
	if err != nil || !hasCallTo(refs, "src/a.test.ts", "lib.run") {
		t.Errorf("a loaded export returned by a helper is not a use: %v, %v", refs, err)
	}
	ff := extractAll(t, map[string]string{
		"src/a.ts": `export async function f() { const { createServer } = await import('node:http'); createServer() }`,
		"src/b.ts": `export function createServer() {}`,
	}, false)
	if hasCallTo(ff, "src/a.ts", "src.createServer") {
		t.Error("an external module's export bound to the directory's function")
	}
}

// TestLocalNames_ObjectMemberBindings pins that a name taken off an object whose
// members are symbols names the member.
func TestLocalNames_ObjectMemberBindings(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/api.ts": `export const api = { list: () => fetch('/x') }`,
		"app/a.ts": `import { api } from '../src/api'
export function f() { const { list } = api; list() }
export function g(api: any) { const { list } = api; list() }`,
	}, false)
	if f, _ := findFact(ff, "app.f"); !hasRelation(f, facts.RelCalls, "src.api.list") {
		t.Errorf("missing call to src.api.list: %v", f.Relations)
	}
	if g, _ := findFact(ff, "app.g"); hasRelation(g, facts.RelCalls, "src.api.list") {
		t.Errorf("a parameter's member bound to the import's: %v", g.Relations)
	}
}

// TestLocalNames_HandedOnValueKeepsItsCall pins that a prop named as a module value the
// file hands on under that name (react-redux's connect) is that value, and that a
// parameter shadowing an import the file does not hand on is not.
func TestLocalNames_HandedOnValueKeepsItsCall(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"state/actions.ts": `export function save() {}` + "\n" + `export function drop() {}`,
		"app/Page.tsx": `import { connect } from 'react-redux'
import { save, drop } from '../state/actions'
const mapDispatch = { save }
export function Page({ save }: any) { return save() }
export function Other({ drop }: any) { return drop() }
export default connect(null, mapDispatch)(Page)`,
	}, false)
	if p, _ := findFact(ff, "app.Page"); !hasRelation(p, facts.RelCalls, "state.save") {
		t.Errorf("missing call to the connected action: %v", p.Relations)
	}
	if o, _ := findFact(ff, "app.Other"); hasRelation(o, facts.RelCalls, "state.drop") {
		t.Errorf("a parameter bound to the import it shadows: %v", o.Relations)
	}
}

// TestLocalNames_InComponentsAndTests pins the rule in the script of a single-file
// component, whose top level is module scope, and in the reference pass over tests.
func TestLocalNames_InComponentsAndTests(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"package.json": `{"dependencies":{"vue":"3"}}`,
		"src/C.vue":    "<script setup lang=\"ts\">\nconst go = () => helper()\nfunction own(patch: any) { patch() }\n</script>\n<template><a @click=\"go\"/></template>",
		"src/b.ts":     `export function helper() {}` + "\n" + `export function patch() {}`,
	}, false)
	if !hasCallTo(ff, "src/C.vue", "src.helper") || hasCallTo(ff, "src/C.vue", "src.patch") {
		t.Error("script setup scopes misread")
	}
	dir := setupTSProject(t, map[string]string{
		"src/b.ts":      `export function helper() {}`,
		"src/b.test.ts": `describe('x', () => { const helper = vi.fn(); it('y', () => helper()) })`,
		"src/c.test.ts": `describe('x', () => { it('y', async () => { const { helper } = await import('./b'); helper() }) })`,
	}, false)
	refs, err := New().ExtractTestRefs(context.Background(), dir, []string{"src/b.test.ts", "src/c.test.ts"}, []string{"src/b.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCallTo(refs, "src/b.test.ts", "src.helper") || !hasCallTo(refs, "src/c.test.ts", "src.helper") {
		t.Errorf("test references misread: %v", refs)
	}
}

// TestLocalNames_FileKeepsItsFact pins that a file whose only references are to names
// its functions bind keeps a fact, and with it its directory's module.
func TestLocalNames_FileKeepsItsFact(t *testing.T) {
	ff := extractAll(t, map[string]string{"public/sw.js": `self.addEventListener('push', (event) => { show(event) ; function show() {} })`, "package.json": `{"dependencies":{"react":"18"}}`}, false)
	if !slices.ContainsFunc(ff, func(f facts.Fact) bool { return f.Kind == facts.KindModule && strings.HasSuffix(f.Name, "public") }) {
		t.Error("the directory's module was lost")
	}
}

// TestLocalNames_PassedOnNameIsNotTheDirectorys pins that a name a file neither
// imports from the repository nor declares, a global or an external package's, does
// not bind to what a module of its directory re-exports from elsewhere.
func TestLocalNames_PassedOnNameIsNotTheDirectorys(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/index.ts":    "export { deep, Deep } from './lib/deep'\n",
		"src/lib/deep.ts": "export function deep() {}\nexport const Deep = () => null\n",
		"src/use.tsx": `import { Deep } from '@acme/ui'
export function use() { deep(); return <Deep/> }
deep()`,
		"src/own.ts": `import { deep } from '.'
export function own() { deep() }`,
	}, false)
	for _, wrong := range []string{"src/lib.deep", "src/lib.Deep"} {
		if hasCallTo(ff, "src/use.tsx", wrong) {
			t.Errorf("an unimported name bound to %s", wrong)
		}
	}
	if own, _ := findFact(ff, "src.own"); !hasRelation(own, facts.RelCalls, "src/lib.deep") {
		t.Errorf("missing call through the import: %v", own.Relations)
	}
}

// TestLocalNames_MemberTakenOffAnObject pins that a use of a name taken off an object
// whose type is not known is recorded under the file by the member's name, where it
// is no symbol and still evidence that some member of that name is used.
func TestLocalNames_MemberTakenOffAnObject(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/a.tsx": `export function Row({ onSave, onDrop: drop }: any) { onSave(); run(drop); return null }`,
		"src/b.ts":  `export function onSave() {}` + "\n" + `export function onDrop() {}`,
	}, false)
	for _, want := range []string{"src/a.tsx.onSave", "src/a.tsx.onDrop"} {
		if !hasCallTo(ff, "src/a.tsx", want) {
			t.Errorf("missing use of %s", want)
		}
	}
	if hasCallTo(ff, "src/a.tsx", "src.onSave") || hasCallTo(ff, "src/a.tsx", "src.onDrop") {
		t.Error("a member bound to the directory's function")
	}
}

// TestLocalNames_ImportHandedOnByShorthandIsAUse pins `{ drop }` at file scope as a use
// of an imported name.
func TestLocalNames_ImportHandedOnByShorthandIsAUse(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"state/actions.ts": `export function drop() {}`,
		"app/a.ts": `import { drop } from '../state/actions'
export default connect(null, d => bind({ drop }, d))
`,
	}, false)
	if !hasCallTo(ff, "app/a.ts", "state.drop") {
		t.Error("a shorthand use of an import was lost")
	}
}
