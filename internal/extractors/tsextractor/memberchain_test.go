package tsextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// TestCallsThroughSeveralMembers: each member's type is declared on the one before it,
// in another file, on a base class, or by an initializer.
func TestCallsThroughSeveralMembers(t *testing.T) {
	ff := extractTSFiles(t, map[string]string{
		"src/svc.ts": `export class Root { ping() { return 1 } }
export class Svc extends Root { run() { return 1 } }
export class Holder { inner = new Svc(); written: Svc; other: Unknown; next: Holder }
export class Kept extends Holder { own = 1 }
`,
		"src/use.ts": `import { Svc, Holder, Kept } from "./svc"

export class Base { protected kept: Kept }
export class Fields extends Base {
  constructor(private readonly h: Holder, private readonly direct: Svc) { super() }
  chain() { return this.h.inner.run() }
  written() { return this.h.written.run() }
  long() { return this.h.next.next.inner.run() }
  sure() { return this.h!.inner!.run() }
  inheritedField() { return this.kept.inner.run() }
  inheritedMethod() { return this.h.inner.ping() }
  unknown() { return this.h.other.run() }
  missing() { return this.h.inner.nothing() }
  loops(xs: string[]) { for (const x of xs) { this.h.inner.run(x); this.h.other.save(x) } }
}
export function local() { const h = new Holder(); return h.inner.run() }
export function param(h: Holder) { return h.next.inner.run() }
`,
	})
	for from, want := range map[string]string{
		"src.Fields.chain":           "src.Svc.run",
		"src.Fields.written":         "src.Svc.run",
		"src.Fields.long":            "src.Svc.run",
		"src.Fields.sure":            "src.Svc.run",
		"src.Fields.inheritedField":  "src.Svc.run",
		"src.Fields.inheritedMethod": "src.Svc.ping", // moved to Root by the binder
		"src.Fields.unknown":         "",
		"src.Fields.missing":         "",
		"src.local":                  "src.Svc.run",
		"src.param":                  "src.Svc.run",
	} {
		var got []string
		for _, r := range symbolNamed(t, ff, from).Relations {
			if r.Kind == facts.RelCalls && !strings.HasSuffix(r.Target, "Holder") {
				got = append(got, r.Target)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s calls %v, want %q", from, got, want)
		}
	}
	loops := symbolNamed(t, ff, "src.Fields.loops")
	for prop, want := range map[string]string{
		"calls_in_loop":         "src.Svc.run this.h.other.save",
		"calls_on_loop_element": "src.Svc.run",
	} {
		if got := strings.Join(loops.PropStrings(prop), " "); got != want {
			t.Errorf("%s = %q, want %q", prop, got, want)
		}
	}
	for _, f := range ff {
		for _, r := range f.Relations {
			if strings.Contains(r.Target, memberSep) {
				t.Errorf("%s: deferred target %q leaked", f.Name, r.Target)
			}
		}
	}
}
