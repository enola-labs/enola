package tsextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// srcCalls returns the repository's own names a symbol calls.
func srcCalls(t *testing.T, ff []facts.Fact, name string) []string {
	t.Helper()
	f := tsSym(t, ff, name)
	var calls []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls && strings.HasPrefix(r.Target, "src") {
			calls = append(calls, r.Target)
		}
	}
	return calls
}

// A call on a class of the same file names its method, unless a binding of the function
// hides the class or the name is an interface's.
func TestStaticCall_OnAClassOfTheSameFile(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/use.ts": `import { build } from "lib"
export class Cfg {
  static apply() { return 1 }
  static set() { return Cfg.apply() }
}
abstract class Shared { static of() { return 1 } }
export interface Shape { area(): number }
export const Shape = build()
export function sameFile() { return Cfg.apply() }
export function abstracted() { return (Shared).of() }
export function hidden(Cfg: any) { return Cfg.apply() }
export function hiddenLocal() { const Cfg = build(); return Cfg.apply() }
export function onInterface() { return Shape.area() }
`,
	})
	for name, want := range map[string][]string{
		"Cfg.set":     {"src.Cfg.apply"},
		"sameFile":    {"src.Cfg.apply"},
		"abstracted":  {"src.Shared.of"},
		"hidden":      nil,
		"hiddenLocal": nil,
		"onInterface": nil,
	} {
		if got := srcCalls(t, ff, "src."+name); !slices.Equal(got, want) {
			t.Errorf("%s calls %v, want %v", name, got, want)
		}
	}
}

// new C().m() names the method, as it does through a local.
func TestCallOnConstruction_NamesTheMethod(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/lib/svc.ts": `export class Svc { run() { return 1 } }
`,
		"src/use.ts": `import { Svc } from "./lib/svc"
import { Svc as Other } from "./lib/svc"
class Own { go() { return this } }
export function construct() { return new Svc().run() }
export function paren() { return (new Svc()).run() }
export function bare() { return (new Other).run() }
export function own() { return new Own().go() }
export function global() { return new Date().toISOString() }
export function hidden(Svc: any) { return new Svc().run() }
`,
	})
	for name, want := range map[string][]string{
		"construct": {"src/lib.Svc.run"},
		"paren":     {"src/lib.Svc.run"},
		"bare":      {"src/lib.Svc.run"},
		"own":       {"src.Own.go"},
		"global":    nil,
		"hidden":    nil,
	} {
		if got := srcCalls(t, ff, "src."+name); !slices.Equal(got, want) {
			t.Errorf("%s calls %v, want %v", name, got, want)
		}
	}
}
