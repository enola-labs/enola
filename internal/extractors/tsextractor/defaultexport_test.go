package tsextractor

import (
	"context"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// TestDefaultImport_ReachesDeclaration pins that a default import bound under a name of
// its own reaches what the module default-exports, however the module writes it.
func TestDefaultImport_ReachesDeclaration(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"function":         {map[string]string{"lib/w.ts": `export default function widget() {}`}, "lib.widget"},
		"async function":   {map[string]string{"lib/w.ts": `export default async function widget() {}`}, "lib.widget"},
		"generator":        {map[string]string{"lib/w.ts": `export default function* widget() {}`}, "lib.widget"},
		"class":            {map[string]string{"lib/w.ts": `export default class Widget {}`}, "lib.Widget"},
		"abstract class":   {map[string]string{"lib/w.ts": `export default abstract class Widget<T> extends B {}`}, "lib.Widget"},
		"interface":        {map[string]string{"lib/w.ts": `export default interface Widget {}`}, "lib.Widget"},
		"overloads":        {map[string]string{"lib/w.ts": "export default function widget(a: string): void\nexport default function widget(a: any) {}"}, "lib.widget"},
		"by name":          {map[string]string{"lib/w.ts": "function widget() {}\nexport default widget"}, "lib.widget"},
		"typed name":       {map[string]string{"lib/w.ts": "const widget = {}\nexport default widget as Record<string, string>;"}, "lib.widget"},
		"satisfies":        {map[string]string{"lib/w.ts": "const widget = {}\nexport default widget satisfies X"}, "lib.widget"},
		"name, comment":    {map[string]string{"lib/w.ts": "const widget = {}\nexport default widget // the widget\n\nexport const x = 1"}, "lib.widget"},
		"name, then":       {map[string]string{"lib/w.ts": "export default widget\nfunction widget() {}"}, "lib.widget"},
		"listed":           {map[string]string{"lib/w.ts": "function widget() {}\nexport { widget as default }"}, "lib.widget"},
		"wrapper const":    {map[string]string{"lib/w.ts": "function V() {}\nconst Widget = memo(V)\nexport default Widget"}, "lib.Widget"},
		"unnamed function": {map[string]string{"lib/w.ts": `export default function () {}`}, "lib.W"},
		"unnamed class":    {map[string]string{"lib/w.ts": `export default class extends B {}`}, "lib.W"},
		"arrow":            {map[string]string{"lib/w.ts": `export default async (a) => a`}, "lib.W"},
		"bare arrow":       {map[string]string{"lib/w.ts": `export default a => a`}, "lib.W"},
		"call":             {map[string]string{"lib/w.ts": `export default connect(x)(View)`}, "lib.W"},
		"member call":      {map[string]string{"lib/w.ts": "const app = make()\nexport default app\n  .use(x)"}, "lib.W"},
		"imported":         {map[string]string{"lib/w.ts": "import { widget } from '../src/w'\nexport default widget", "src/w.ts": `export function widget() {}`}, "src.widget"},
		"re-exported":      {map[string]string{"lib/w.ts": `export { default } from '../src/w'`, "src/w.ts": `export default function widget() {}`}, "src.widget"},
		"named as default": {map[string]string{"lib/w.ts": `export { widget as default } from '../src/w'`, "src/w.ts": `export function widget() {}`}, "src.widget"},
		"import, listed":   {map[string]string{"lib/w.ts": "import w, { other } from '../src/w'\nexport { w as default, other }", "src/w.ts": "export const other = 1\nexport default function widget() {}"}, "src.widget"},
		"chain":            {map[string]string{"lib/w.ts": `export { default } from '../a'`, "a/index.ts": `export { default } from '../src/w'`, "src/w.ts": "export class Widget {}\nexport { Widget as default }"}, "src.Widget"},
		"type list":        {map[string]string{"lib/w.ts": "interface Widget {}\nexport type { Widget as default }"}, "lib.Widget"},
		"emitted ext":      {map[string]string{"lib/w.ts": `export { default } from '../src/w.js'`, "src/w.ts": `export default function widget() {}`}, "src.widget"},
		"vue":              {map[string]string{"lib/w.ts": `export { default } from '../src/panel.vue'`, "src/panel.vue": "<script setup lang=\"ts\">\n</script>\n<template><p/></template>"}, "src.Panel"},
		// Names bind through what the module says, not through what its folder declares.
		"folder declares the local name": {map[string]string{"lib/w.ts": `export default function widget() {}`, "lib/x.ts": `export function Other() {}`}, "lib.widget"},
		"module declares it too":         {map[string]string{"lib/w.ts": "export function Other() {}\nexport default function widget() {}"}, "lib.widget"},
		// A declaration a value is made from keeps the import that carries its name.
		"wrapped under its own name":  {map[string]string{"lib/w.ts": "function Other() {}\nexport default connect(x)(Other)"}, "lib.Other"},
		"wrapped in a variable":       {map[string]string{"lib/w.ts": "function Other() {}\nconst widget = withAuth(Other)\nexport default widget"}, "lib.Other"},
		"wrapped on a condition":      {map[string]string{"lib/w.ts": "function Other() {}\nlet widget =\n  // note\n  process.env.X ? withAuth(Other) : undefined\nexport default widget"}, "lib.Other"},
		"constructed in a variable":   {map[string]string{"lib/w.ts": "class Other {}\nconst widget = (globalThis.o = new Other())\nexport { widget as default }"}, "lib.Other"},
		"called in a function's body": {map[string]string{"lib/w.ts": "function Other() {}\nconst widget = () => Other()\nexport default widget"}, "lib.widget"},
		"declared after":              {map[string]string{"lib/w.ts": "const widget = make()\nfunction Other() {}\nexport default widget"}, "lib.widget"},
		"called in a callback":        {map[string]string{"lib/w.ts": "function Other() {}\nconst widget = memo(() => Other())\nexport default widget"}, "lib.widget"},
		"a member of an object":       {map[string]string{"lib/w.ts": "function Other() {}\nconst widget = { run: Other() }\nexport default widget"}, "lib.widget"},
	} {
		tc.files["app/u.tsx"] = `import Other from '../lib/w'
export function go() { Other() }
export class C { make() { return new Other() } }
export const list = { Other }
export const view = () => <Other/>`
		tc.files["app/n.ts"] = `import { default as Other } from '../lib/w'
export function named() { Other() }`
		ff := extractAll(t, tc.files, false)
		for _, f := range []string{"app.go", "app.named"} {
			if got, _ := findFact(ff, f); !hasRelation(got, facts.RelCalls, tc.want) {
				t.Errorf("%s: %s does not call %s: %v", name, f, tc.want, got.Relations)
			}
		}
		if got, _ := findFact(ff, "app.list"); !hasRelation(got, facts.RelNames, tc.want) {
			t.Errorf("%s: list does not name %s: %v", name, tc.want, got.Relations)
		}
		if got, _ := findFact(ff, "app.C.make"); !hasRelation(got, facts.RelInstantiates, tc.want) && !hasRelation(got, facts.RelCalls, tc.want) {
			t.Errorf("%s: make does not construct %s: %v", name, tc.want, got.Relations)
		}
		for _, f := range ff {
			if (f.File == "app/u.tsx" || f.File == "app/n.ts") && f.Kind == facts.KindSymbol && tc.want != "lib.Other" && hasRelation(f, facts.RelCalls, "lib.Other") {
				t.Errorf("%s: %s still bound to lib.Other", name, f.Name)
			}
			if f.Kind == facts.KindFileRef && f.Name == "app/u.tsx" && !hasRelation(f, facts.RelCalls, tc.want) {
				t.Errorf("%s: the file does not refer to %s: %v", name, tc.want, f.Relations)
			}
		}
	}
}

// TestDefaultImport_UnreadDefaultKeepsLocalName pins that a default that is no symbol
// binds nothing new.
func TestDefaultImport_UnreadDefaultKeepsLocalName(t *testing.T) {
	for name, src := range map[string]string{
		"object":    "export const W = 1\nexport default { a: 1 }",
		"instance":  `export default new Store()`,
		"member":    "const app = make()\nexport default app.store",
		"external":  `export { default } from 'lodash'`,
		"two texts": "const t = `\nexport default one\n`\nfunction two() {}\nexport default two",
		"cycle":     `export { default } from './w'`,
		"commonjs":  `module.exports = function () {}`,
	} {
		ff := extractAll(t, map[string]string{
			"lib/w.ts": src,
			"app/u.ts": "import Other from '../lib/w'\nexport function go() { Other() }",
		}, false)
		if got, _ := findFact(ff, "app.go"); !hasRelation(got, facts.RelCalls, "lib.Other") {
			t.Errorf("%s: %v", name, got.Relations)
		}
	}
}

// TestDefaultImport_InstanceMembersAreItsClass pins that a member called on a default
// import of an instance is the class's, while the import itself is the instance.
func TestDefaultImport_InstanceMembersAreItsClass(t *testing.T) {
	const class = "class Svc { constructor(a: any) {} run() {} }\n"
	for name, tc := range map[string]struct{ src, value string }{
		"named":         {class + "const svc = new Svc(')')\nexport default svc", "lib.svc"},
		"typed":         {class + "export const svc: Svc = new Svc({ a: fn(1) });\nexport default svc;", "lib.svc"},
		"in place":      {class + "export default new Svc(1)", "lib.Svc"},
		"no arguments":  {class + "const svc = new Svc\nexport default svc", "lib.svc"},
		"imported":      {"import { Svc } from './svc'\nconst svc = new Svc()\nexport default svc", "lib.svc"},
		"listed":        {class + "const svc = new Svc()\nexport { svc as default }", "lib.svc"},
		"built":         {class + "const svc = new Svc().build()\nexport default svc", ""},
		"built, broken": {class + "const svc = new Svc()\n  .build()\nexport default svc", ""},
	} {
		files := map[string]string{
			"lib/w.ts": tc.src,
			"app/u.ts": "import Svc from '../lib/w'\nimport api from '../lib/w'\nexport function go() { api.run(); return Svc }\nexport function up() { Svc.run() }",
		}
		if name == "imported" {
			files["lib/svc.ts"] = "export " + class
		}
		ff := extractAll(t, files, false)
		g, _ := findFact(ff, "app.go")
		u, _ := findFact(ff, "app.up")
		for _, f := range []facts.Fact{g, u} {
			// Bound under the class's name, an import of what it made names the class.
			want := tc.value != "" || f.Name == "app.up"
			if got := hasRelation(f, facts.RelCalls, "lib.Svc.run"); got != want {
				t.Errorf("%s: %s calls Svc.run: %v: %v", name, f.Name, got, f.Relations)
			}
		}
		if tc.value != "" && !hasRelation(g, facts.RelNames, tc.value) {
			t.Errorf("%s: go does not name %s: %v", name, tc.value, g.Relations)
		}
	}
}

// TestDefaultImport_LoadedModule pins the default of a module loaded where it is used.
func TestDefaultImport_LoadedModule(t *testing.T) {
	for name, body := range map[string]string{
		"await import":   `export async function go() { const { default: other } = await import('../lib/w'); other() }`,
		"member":         `export async function go() { const other = (await import('../lib/w')).default; other() }`,
		"of a namespace": `export async function go() { const m = await import('../lib/w'); const other = m.default; other() }`,
		"then":           `export function go() { return import('../lib/w').then(({ default: other }) => other()) }`,
		"require":        `export function go() { const other = require('../lib/w').default; other() }`,
	} {
		ff := extractAll(t, map[string]string{"lib/w.ts": `export default function widget() {}`, "app/u.ts": body}, false)
		if got, _ := findFact(ff, "app.go"); !hasRelation(got, facts.RelCalls, "lib.widget") {
			t.Errorf("%s: %v", name, got.Relations)
		}
	}
	for name, body := range map[string]string{
		"arrow body":        `export const view = lazy(() => import('../lib/w'))`,
		"loader map":        `export const views = { a: () => import(/* webpackChunkName: 'a' */ '../lib/w'), b: async () => (await import('../lib/x')) }`,
		"returned":          `export function load() { return import('../lib/w') }`,
		"then member":       `export const view = lazy(() => import('../lib/w').then((m) => m.default))`,
		"then bare param":   `export const view = lazy(() => import('../lib/w').then(m => ({ default: m.default })))`,
		"load member":       `export const view = async () => ({ c: (await import('../lib/w')).default })`,
		"namespace":         "import * as ns from '../lib/w'\nregister(ns.default)",
		"require at top":    "const other = require('../lib/w').default\nregister(other)",
		"require destructs": "const { default: other } = require('../lib/w')\nregister(other)",
		"export from":       `export { default as Panel } from '../lib/w'`,
		"import alone":      `import Other from '../lib/w'`,
	} {
		files := map[string]string{"lib/w.ts": `export default function widget() {}`, "app/u.ts": body}
		ff := extractAll(t, files, false)
		if !hasCallTo(ff, "app/u.ts", "lib.widget") {
			t.Errorf("%s: no use of lib.widget", name)
		}
		if hasCallTo(ff, "app/u.ts", "lib.W") {
			t.Errorf("%s: the file-named guess is still drawn", name)
		}
	}
}

// TestDefaultImport_ReadModuleIsNotItsDefault pins that a dynamic import something is
// read off, or that is not handed on, is no use of the module's default.
func TestDefaultImport_ReadModuleIsNotItsDefault(t *testing.T) {
	for name, body := range map[string]string{
		"then member":       `export const view = lazy(() => import('../lib/w').then((m) => m.other))`,
		"then destructured": `export const view = lazy(() => import('../lib/w').then(({ other }) => ({ default: other })))`,
		"destructured":      `export async function go() { const { other } = await import('../lib/w'); return other }`,
		"member":            `export const view = async () => (await import('../lib/w')).other`,
		"side effect":       `export async function go() { await import('../lib/w') }`,
		"required":          `export const view = () => require('../lib/w')`,
	} {
		ff := extractAll(t, map[string]string{"lib/w.ts": "export const other = 1\nexport default function widget() {}", "app/u.ts": body}, false)
		if hasCallTo(ff, "app/u.ts", "lib.widget") {
			t.Errorf("%s: credited with the default", name)
		}
	}
}

// TestDefaultImport_BaseTypes pins that a class extending or implementing a default
// import under another name is a subtype of the declaration.
func TestDefaultImport_BaseTypes(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"lib/w.ts": `export default interface Widget { run(): void }`,
		"lib/k.ts": `export interface Kept { run(): void }`,
		"app/u.ts": "import Other from '../lib/w'\nimport { Kept, Kept as Mine } from '../lib/k'\nimport { Ext as E } from 'ext'\nexport class C implements Other, Kept, Mine, E { run() {} }",
	}, false)
	c, _ := findFact(ff, "app.C")
	for _, want := range []string{"lib.Widget", "Kept", "lib.Kept", "E"} {
		if !hasRelation(c, facts.RelImplements, want) {
			t.Errorf("missing implements %s: %v", want, c.Relations)
		}
	}
}

// TestDefaultImport_PackagesAndTests pins the workspace package spelling, a barrel that
// names a module's default, and the test-ref pass.
func TestDefaultImport_PackagesAndTests(t *testing.T) {
	files := map[string]string{
		"package.json":                `{"name":"root","workspaces":["packages/*"]}`,
		"packages/ui/package.json":    `{"name":"@acme/ui","main":"src/index.ts"}`,
		"packages/ui/src/index.ts":    "export { default } from './widget'\nexport { default as Panel } from './panel'",
		"packages/ui/src/widget.ts":   "class Widget {}\nexport default Widget",
		"packages/ui/src/panel.ts":    `export default function buildPanel() {}`,
		"packages/app/package.json":   `{"name":"@acme/app"}`,
		"packages/app/src/main.ts":    "import Other, { Panel } from '@acme/ui'\nexport function go() { new Other(); Panel() }",
		"packages/app/src/go.test.ts": "import Other from '@acme/ui'\nimport build from '../../ui/src/panel'\nit('x', () => { new Other(); build() })",
	}
	ff := extractAll(t, files, false)
	g, _ := findFact(ff, "packages/app/src.go")
	if !hasRelation(g, facts.RelInstantiates, "packages/ui/src.Widget") && !hasRelation(g, facts.RelCalls, "packages/ui/src.Widget") {
		t.Errorf("package default not followed: %v", g.Relations)
	}
	if !hasRelation(g, facts.RelCalls, "packages/ui/src.buildPanel") {
		t.Errorf("a barrel's name for a default not followed: %v", g.Relations)
	}
	dir := setupTSProject(t, files, false)
	var prod []string
	for f := range files {
		if !isTSTestFile(f) {
			prod = append(prod, f)
		}
	}
	refs, err := New().ExtractTestRefs(context.Background(), dir, []string{"packages/app/src/go.test.ts"}, prod)
	if err != nil {
		t.Fatal(err)
	}
	got := testRefTargets(t, refs, "packages/app/src/go.test.ts")
	for _, want := range []string{"packages/ui/src.Widget", "packages/ui/src.buildPanel"} {
		if !got[want] {
			t.Errorf("test does not reach %s: %v", want, got)
		}
	}
}
