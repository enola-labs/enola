package tsextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// super.m() runs the nearest parent's m, however the file names that parent, and gets
// no edge where the parent is a package's or an expression.
func TestSuperCall_RunsTheParentsMethod(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/base/repo.ts": `export class Root { deep() { return 1 } }
export class Repo extends Root {
  save(n: number) { return fetch("/x") }
  static make() { return 1 }
  arrow = () => 1
}
export default class Main { boot() { return 1 } }
`,
		"src/base/index.ts": `export { Repo } from "./repo"
`,
		"src/use/kids.ts": `import { Repo } from "../base"
import { Repo as Aliased } from "../base/repo"
import * as ns from "../base/repo"
import Main from "../base/repo"
import { Component } from "react"

interface Kid { extra: string }
export class Kid extends Repo {
  save(n: number) { return super.save(n) }
  flush(ids: number[]) { for (const id of ids) { super.save(id) } }
  later(ids: number[]) { return ids.map((id) => super.save(id)) }
  viaThis() { return this.save(1) }
  deep() { return super.deep() }
  static make() { return super.make() }
  arrow = () => super.arrow()
  nested() { return class extends Main { boot() { return super.boot() } } }
  literal() { return { save() { return super.save() } } }
}
export class Al extends Aliased { save(n: number) { return super.save(n) } }
export class Ns extends ns.Repo { save(n: number) { return super.save(n) } }
export class App extends Main { boot() { return super.boot() } }
export class View extends Component { render() { return super.render() } save() { return super.save() } }
export class Mixed extends mix(Repo) { save(n: number) { return super.save(n) } }
class Local extends Kid { flush(ids: number[]) { super.flush(ids) } }
`,
	})
	for name, want := range map[string]struct {
		calls      []string
		unresolved []string
	}{
		"Kid.save":    {[]string{"src/base.Repo.save"}, nil},
		"Kid.flush":   {[]string{"src/base.Repo.save"}, nil},
		"Kid.later":   {[]string{"src/base.Repo.save"}, nil},
		"Kid.viaThis": {[]string{"src/use.Kid.save"}, nil},
		"Kid.deep":    {[]string{"src/base.Root.deep"}, nil},
		"Kid.make":    {[]string{"src/base.Repo.make"}, nil},
		"Kid.nested":  {nil, nil},
		"Kid.literal": {nil, nil},
		"Al.save":     {[]string{"src/base.Repo.save"}, nil},
		"Ns.save":     {[]string{"src/base.Repo.save"}, nil},
		"App.boot":    {[]string{"src/base.Main.boot"}, nil},
		"View.render": {nil, []string{"render"}},
		"View.save":   {nil, []string{"save"}},
		"Mixed.save":  {nil, []string{"save"}},
		"Local.flush": {[]string{"src/use.Kid.flush"}, nil},
	} {
		f := tsSym(t, ff, "src/use."+name)
		var calls []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && strings.HasPrefix(r.Target, "src/") {
				calls = append(calls, r.Target)
			}
		}
		if !slices.Equal(calls, want.calls) || !slices.Equal(f.PropStrings(facts.PropUnresolvedSuper), want.unresolved) {
			t.Errorf("%s calls %v, unresolved %v; want %v, %v", name, calls, f.PropStrings(facts.PropUnresolvedSuper), want.calls, want.unresolved)
		}
	}
	if f := tsSym(t, ff, "Kid.flush"); !slices.Equal(f.PropStrings("calls_in_loop"), []string{"src/base.Repo.save"}) {
		t.Errorf("calls_in_loop = %v", f.PropStrings("calls_in_loop"))
	}
	if f := tsSym(t, ff, "Kid.save"); !f.PropBool("performs_io") || f.PropBool("recursive_self") {
		t.Errorf("save does its parent's I/O and is no recursion: %v", f.Props)
	}
	for _, f := range ff {
		if f.PropString(facts.PropSuperBase) != "" || f.PropStrings(facts.PropSuperCalls) != nil {
			t.Errorf("%s keeps the working props", f.Name)
		}
	}
}
