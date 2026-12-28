package tsextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// TestValuesBuiltByAnExpressionHaveTheirType: parentheses, a conditional, a fallback, an
// array literal's elements and a constant that renames a class. Sides that differ, or
// one of unknown type, give none.
func TestValuesBuiltByAnExpressionHaveTheirType(t *testing.T) {
	ff := extractTSFiles(t, map[string]string{
		"src/svc.ts": `export class Svc { static make() { return new Svc() } run() { return 1 } }
export class Other { run() { return 1 } }
`,
		"src/use.ts": `import { Svc, Other } from "./svc"

const Alias = Svc
const Again = Alias
let Loose = Svc
Loose = Other

export function paren() { const a = (new Svc()); return a.run() }
export function ternary(x: boolean) { const a = x ? new Svc() : new Svc(); return a.run() }
export function maybe(x: boolean) { const a = x ? new Svc() : null; return a?.run() }
export function fallback(s?: Svc) { const a = s ?? new Svc(); return a.run() }
export function loop() { for (const a of [new Svc(), new Svc()]) { a.run() } }
export function alias() { const a = new Alias(); return a.run() }
export function again() { return new Again().run() }
export function differ(x: boolean) { const a = x ? new Svc() : new Other(); return a.run() }
export function unknown(s: any) { const a = s || new Svc(); return a.run() }
export function mixedLoop() { for (const a of [new Svc(), new Other()]) { a.run() } }
export function keys() { for (const a in [new Svc()]) { a.run() } }
export function loose() { const a = new Loose(); return a.run() }

export class Fields {
  private s
  private early = null
  private twice
  private late
  private stated: string | Svc
  private built = (new Svc())
  constructor(s?: Svc) {
    this.s = s ?? new Svc()
    this.early = new Svc()
    this.twice = new Svc()
    this.stated = new Svc()
    function other() { this.late = new Svc() }
  }
  swap() { this.twice = new Other(); this.late = new Svc(); this.s = null }
  viaFallback() { return this.s.run() }
  viaEarly() { return this.early.run() }
  viaBuilt() { return this.built.run() }
  viaTwice() { return this.twice.run() }
  viaLate() { return this.late.run() }
  viaStated() { return this.stated.run() }
}
`,
	})
	svc := map[string]bool{"paren": true, "ternary": true, "maybe": true, "fallback": true, "loop": true, "alias": true,
		"again": true, "Fields.viaFallback": true, "Fields.viaEarly": true, "Fields.viaBuilt": true}
	for _, name := range []string{"paren", "ternary", "maybe", "fallback", "loop", "alias", "again", "differ", "unknown",
		"mixedLoop", "keys", "loose", "Fields.viaFallback", "Fields.viaEarly", "Fields.viaBuilt", "Fields.viaTwice",
		"Fields.viaLate", "Fields.viaStated"} {
		var got []string
		for _, r := range symbolNamed(t, ff, "src."+name).Relations {
			if r.Kind == facts.RelCalls {
				got = append(got, r.Target)
			}
		}
		want := ""
		if svc[name] {
			want = "src.Svc.run"
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s calls %v, want %q", name, got, want)
		}
	}
	if !symbolNamed(t, ff, "src.alias").HasRelation(facts.RelInstantiates, "src.Svc") {
		t.Error("alias does not instantiate Svc")
	}
}
