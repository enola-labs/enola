package tsextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const copySvcFixture = `export class Svc { run() { return 1 } }
export class Other { run() { return 1 } }
export const Exported = Svc
export interface Bag { svc: Svc | null; items: readonly Svc[] }
export class Base {
  protected based = new Svc()
  protected many: Svc[] = []
  protected make(): Svc | undefined { return this.based }
}
export class Holder { inner = new Svc(); get got(): Svc { return this.inner } get list(): Svc[] { return [] } }
`

// callsRun returns the run methods a function calls, in the order it calls them.
func callsRun(t *testing.T, ff []facts.Fact, name string) string {
	t.Helper()
	var got []string
	for _, r := range symbolNamed(t, ff, name).Relations {
		if strings.Contains(r.Target, memberSep) {
			t.Errorf("%s: deferred target %q leaked", name, r.Target)
		}
		if r.Kind == facts.RelCalls && strings.HasSuffix(r.Target, "run") {
			got = append(got, r.Target)
		}
	}
	return strings.Join(got, " ")
}

// TestCopiesNullablesAndAssertionsHaveTheirType: a name whose type is stated somewhere
// else than in its own declaration.
func TestCopiesNullablesAndAssertionsHaveTheirType(t *testing.T) {
	ff := extractTSFiles(t, map[string]string{
		"src/svc.ts": copySvcFixture,
		"src/use.ts": `import { Svc, Other, Holder, Base, Bag, Exported } from "./svc"
import { Lib } from "lib"

export class Use extends Base {
  private maybe: Svc | null = null
  private lib: Lib | null = null
  private either: Svc | Other
  constructor(private readonly svc: Svc, private readonly h: Holder, private readonly opt: undefined | Svc) { super() }
  localFromField() { const s = this.svc; return s.run() }
  localFromBase() { const s = this.based; return s.run() }
  destructured() { const { svc } = this; return svc.run() }
  renamed() { const { svc: s } = this; return s.run() }
  nullable() { return this.maybe?.run() }
  sure() { return this.maybe!.run() }
  property() { return this.opt?.run() }
  self() { const self = this; return self.svc.run() }
  getter() { return this.h.got.run() }
  through() { const h = this.h; return h.inner.run() }
  fallback(o?: Svc) { const s = o ?? this.svc; return s.run() }
  result() { const s = this.make(); return s?.run() }
  union() { return this.either.run() }
  library(xs: string[]) { const l = this.lib; for (const x of xs) { l.run(x) } }
}
export function localFromLocal(a: Svc) { const b = a; return b.run() }
export function nullableParam(s: Svc | undefined) { return s?.run() }
export function nullableLocal() { let s: Svc | null = null; s = make(); return s.run() }
export function asserted(x: unknown) { const s = x as Svc; return s.run() }
export function assertedInPlace(x: unknown) { return (x as Svc).run() }
export function exportedAlias() { const s = new Exported(); return s.run() }
export function ofBag(bag: Bag) { const { svc } = bag; return svc?.run() }
export function setLater(h: Holder) { let s; s = h.inner; return s.run() }
export function twoTypes(h: Holder, o: Other) { let s = h.inner; s = o; return s.run() }
export function unknownLater(h: Holder, o: any) { let s = h.inner; s = o; return s.run() }
export function shadowed(h: Holder, xs: any[]) { const s = h.inner; xs.map(s => s.run()); return s }
export function blocks(h: Holder, o: Other) { { const s = h.inner; s.run() } { const s = o; s.run() } }
`,
	})
	for name, want := range map[string]string{
		"Use.localFromField": "src.Svc.run", "Use.localFromBase": "src.Svc.run", "Use.destructured": "src.Svc.run",
		"Use.renamed": "src.Svc.run", "Use.nullable": "src.Svc.run", "Use.sure": "src.Svc.run", "Use.property": "src.Svc.run",
		"Use.self": "src.Svc.run", "Use.getter": "src.Svc.run", "Use.through": "src.Svc.run", "Use.fallback": "src.Svc.run",
		"Use.result": "src.Svc.run", "Use.union": "", "Use.library": "",
		"localFromLocal": "src.Svc.run", "nullableParam": "src.Svc.run", "nullableLocal": "src.Svc.run",
		"asserted": "src.Svc.run", "assertedInPlace": "src.Svc.run", "exportedAlias": "src.Svc.run", "ofBag": "src.Svc.run",
		"setLater": "src.Svc.run", "twoTypes": "", "unknownLater": "", "shadowed": "",
		"blocks": "src.Svc.run src.Other.run",
	} {
		if got := callsRun(t, ff, "src."+name); got != want {
			t.Errorf("%s calls %q, want %q", name, got, want)
		}
	}
	if got := strings.Join(symbolNamed(t, ff, "src.Use.library").PropStrings("calls_in_loop"), " "); got != "l.run" {
		t.Errorf("a call on a library's type is listed as %q, want its text", got)
	}
}

// TestElementsOfATypedCollectionHaveTheirType: the variable of a for…of loop and the
// parameter of a callback, each only where it is bound.
func TestElementsOfATypedCollectionHaveTheirType(t *testing.T) {
	ff := extractTSFiles(t, map[string]string{
		"src/svc.ts": copySvcFixture,
		"src/use.ts": `import { Svc, Other, Holder, Base, Bag } from "./svc"

export class Use extends Base {
  private set = new Set<Svc>()
  private byName = new Map<string, Svc>()
  constructor(private readonly items: Svc[], private readonly generic: Array<Svc> | null, private readonly h: Holder) { super() }
  loop() { for (const s of this.items) { s.run() } }
  callback() { this.items.forEach(s => s.run()) }
  parens() { this.items.map((s, i) => s.run()) }
  ofGeneric() { this.generic?.some(s => s.run()) }
  ofSet() { for (const s of this.set) { s.run() } }
  ofBase() { this.many.forEach(function (s) { s.run() }) }
  chained() { this.items.filter(s => s).forEach(s => s.run()) }
  viaLocal() { const { items } = this; for (const s of items) { s.run() } }
  spread() { for (const s of [...this.items].sort()) { s.run() } }
  getter() { this.h.list.forEach(s => s.run()) }
  reduced() { this.items.reduce((sum, s) => sum + s.run(), 0) }
  accumulator() { this.items.reduce((s, x) => s.run(), 0 as any) }
  map() { this.byName.forEach(s => s.run()) }
  index() { for (const s in this.items) { s.run() } }
  mapped() { this.items.map(s => s.name).forEach(s => s.run()) }
}
export function paramArray(xs: Svc[]) { for (const s of xs) { s.run() } }
export function member(bag: Bag) { for (const s of bag.items) { s.run() } }
export function holders(hs: Holder[]) { for (const { inner } of hs) { inner.run() } }
export function twoLoops(xs: Svc[], ys: any[]) { ys.forEach(s => s.run()); xs.forEach(s => s); ys.map(s => s.run()) }
export function twoTypes(xs: Svc[], ys: Other[]) { xs.forEach(s => s.run()); ys.forEach(s => s.run()) }
`,
	})
	none := map[string]bool{"Use.accumulator": true, "Use.map": true, "Use.index": true, "Use.mapped": true, "twoLoops": true}
	for _, name := range []string{"Use.loop", "Use.callback", "Use.parens", "Use.ofGeneric", "Use.ofSet", "Use.ofBase", "Use.chained",
		"Use.viaLocal", "Use.spread", "Use.getter", "Use.reduced", "Use.accumulator", "Use.map", "Use.index", "Use.mapped",
		"paramArray", "member", "holders", "twoLoops"} {
		want := "src.Svc.run"
		if none[name] {
			want = ""
		}
		if got := callsRun(t, ff, "src."+name); got != want {
			t.Errorf("%s calls %q, want %q", name, got, want)
		}
	}
	if got := callsRun(t, ff, "src.twoTypes"); got != "src.Svc.run src.Other.run" {
		t.Errorf("twoTypes calls %q", got)
	}
	loop := symbolNamed(t, ff, "src.Use.loop")
	for _, prop := range []string{"calls_in_loop", "calls_on_loop_element"} {
		if got := strings.Join(loop.PropStrings(prop), " "); got != "src.Svc.run" {
			t.Errorf("%s = %q", prop, got)
		}
	}
}

// TestCallOnATypeOfAPackageIndexNamesItsDeclaration: a type imported from a folder's
// index is declared in another folder, and so are its methods.
func TestCallOnATypeOfAPackageIndexNamesItsDeclaration(t *testing.T) {
	ff := extractTSFiles(t, map[string]string{
		"lib/index.ts": `export { Svc } from "./deep/svc"`,
		"lib/deep/svc.ts": `export class Root { stop() { return 1 } }
export class Svc extends Root { run() { return 1 } }
`,
		"app/use.ts": `import { Svc } from "../lib"
import { app } from "electron"

export class Use {
  constructor(private readonly svc: Svc) {}
  field() { return this.svc.run() }
  missing() { return this.svc.nothing() }
  self() { const app = this; app.field(); app.field() }
  loop(xs: string[]) { for (const x of xs) { this.svc.run(x) } }
  named() { const view = new Svc(); view.run(); { const view = this.unknown.current; view.run() } }
}
`,
	})
	for name, want := range map[string]string{
		"app.Use.field": "lib/deep.Svc.run", "app.Use.named": "lib/deep.Svc.run",
		"app.Use.missing": "lib.Svc.nothing", "app.Use.self": "app.Use.field",
	} {
		var got []string
		for _, r := range symbolNamed(t, ff, name).Relations {
			if r.Kind == facts.RelCalls {
				got = append(got, r.Target)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s calls %v, want %q", name, got, want)
		}
	}
	if got := strings.Join(symbolNamed(t, ff, "app.Use.loop").PropStrings("calls_in_loop"), " "); got != "lib/deep.Svc.run" {
		t.Errorf("calls_in_loop = %q", got)
	}
}

// TestClassesOfOneNameKnowTheFieldsOfBoth: they are one symbol.
func TestClassesOfOneNameKnowTheFieldsOfBoth(t *testing.T) {
	ff := extractTSFiles(t, map[string]string{
		"src/svc.ts": copySvcFixture,
		"src/a.ts": `import { Svc } from "./svc"
export class Client { private one: Svc | null; run1() { return this.one.run() } }
`,
		"src/b.ts": `import { Svc } from "./svc"
export class Client { private two: Svc | null; run2() { return this.two.run() } }
`,
	})
	for _, name := range []string{"src.Client.run1", "src.Client.run2"} {
		if got := callsRun(t, ff, name); got != "src.Svc.run" {
			t.Errorf("%s calls %q", name, got)
		}
	}
}
