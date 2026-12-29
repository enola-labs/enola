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

// A base class no import resolves to is bound where the source still says which class it
// is, and to nothing where only its name matches.
func TestBindBases_ByWhereTheFileTakesTheBase(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/core/state/store.ts":   `export class Store { load() {} }`,
		"app/core/api.service.ts":   `export default class ApiService { url() {} }`,
		"web/event.js":              `class Target { fire() {} }`,
		"node/event.js":             `class Target { fire() {} }`,
		"app/prompt.ts":             `export class Prompt { render() {} } export class Error { stack() {} } export class Button {} export class Component {}`,
		"plugin/a/aliased.ts":       `import { Store } from 'core-app/core/state/store'; export class Aliased extends Store { go() { this.load() } }`,
		"plugin/a/tilde.ts":         `import ApiService from '~/api.service'; export class Tilde extends ApiService {}`,
		"plugin/a/object.js":        `const ApiService = Shop.Classes.ApiService; class Taken extends ApiService {}`,
		"plugin/a/pattern.js":       `const { ApiService } = Shop.Classes; class Pattern extends ApiService {}`,
		"plugin/a/loaded.js":        `const { Target } = core.load("ext:my_web/event.js"); class Ambiguous extends Target {}`,
		"plugin/a/loadedone.js":     `const { Target } = core.load("ext:x/web/event.js"); class Loaded extends Target {}`,
		"plugin/a/wrapped.js":       `(function () { const { Target } = core.load("ext:x/web/event.js"); class Wrapped extends Target {} })()`,
		"ee/app/api.service.ts":     `import ApiService from '~/api.service'; export default class ApiServiceEE extends ApiService { go() { ApiService.make() } }`,
		"plugin/a/library.ts":       `import { Prompt } from '@vendor/prompt'; export class Library extends Prompt {}`,
		"plugin/a/libraryfile.ts":   `import { Button } from 'antd/prompt'; export class LibraryFile extends Button {}`,
		"plugin/a/builtin.ts":       `export class Builtin extends Error {}`,
		"plugin/a/primordial.js":    `const { Error } = primordials; class Primordial extends Error {}`,
		"plugin/a/fromlibrary.js":   `import React from 'react'; const { Component } = React; class FromLibrary extends Component {}`,
		"plugin/a/otherproperty.js": `const Prompt = Shop.Other; class Renamed extends Prompt {}`,
	}, false)
	if f := tsSym(t, ff, "ee/app.ApiServiceEE"); !f.HasRelation(facts.RelImplements, "app/core.ApiService") {
		t.Errorf("a file importing the one it overlays extends %v", f.Relations)
	}
	for name, want := range map[string]string{
		"Wrapped": "web.Target", "Aliased": "app/core/state.Store", "Tilde": "app/core.ApiService", "Taken": "app/core.ApiService",
		"Pattern": "app/core.ApiService", "Loaded": "web.Target", "Ambiguous": "", "Library": "", "LibraryFile": "",
		"Builtin": "", "Primordial": "", "FromLibrary": "", "Renamed": "",
	} {
		f := tsSym(t, ff, "plugin/a."+name)
		got := ""
		for _, r := range f.Relations {
			if r.Kind == facts.RelImplements {
				got += r.Target
			}
		}
		if got != want {
			t.Errorf("%s extends %q, want %q", name, got, want)
		}
		if f.PropString(propSuperFrom) != "" {
			t.Errorf("%s keeps the working prop", name)
		}
	}
}
