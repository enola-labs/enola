package tsextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const svelteUtil = `
import { writable } from 'svelte/store';
export function der() { return 1 }
export function derBy() { return 1 }
export function plain() {}
export function eff() {}
export function effPre() {}
export function stateInit() {}
export function moduleTop() {}
export function inModuleFn() {}
export function handed() {}
export function inHandler() {}
export function inMember() {}
export function inObject() {}
export function inLoop() {}
export function reactive() {}
export class Box { run() {} }
export const api = { get() {} };
export const COLUMNS = [1];
export const locale = writable('en');
export const save = () => {};
`

func svelteScriptFacts(t *testing.T, component string) (facts.Fact, []facts.Fact) {
	t.Helper()
	all := extractSvelte(t, map[string]string{
		"src/lib/util.ts":    svelteUtil,
		"src/ui/Card.svelte": component,
	}, true)
	for _, f := range all {
		if f.Kind == facts.KindSymbol && f.Name == "src/ui.Card" {
			return f, all
		}
	}
	t.Fatal("no component symbol")
	return facts.Fact{}, nil
}

func wantRel(t *testing.T, f facts.Fact, kind, target string, want bool) {
	t.Helper()
	n := 0
	for _, r := range f.Relations {
		if r.Kind == kind && r.Target == target {
			n++
		}
	}
	if want && n != 1 || !want && n != 0 {
		t.Errorf("%s %s %s: %d relations, want %v\nhave %v", f.Name, kind, target, n, want, f.Relations)
	}
}

func TestSvelteScript_TopLevelIsTheComponents(t *testing.T) {
	c, all := svelteScriptFacts(t, `<script lang="ts">
  import { der, derBy, plain, eff, effPre, stateInit, handed, inHandler, inMember, inObject, inLoop, reactive, Box, api, COLUMNS, locale, save } from '$lib/util';
  let x = $derived(der());
  let y = $derived.by(() => derBy());
  plain();
  plain();
  $effect(() => { eff(); });
  $effect.pre(() => { effPre(); });
  let z = $state(stateInit());
  setTimeout(handed, 10);
  const box = new Box();
  box.run();
  api.get();
  let cols = COLUMNS;
  let lang = $locale;
  for (const c of cols) { inLoop(c); }
  $: legacy = reactive();
  let timer = setInterval(onClick, x + later.length);
  use(handlers);
  function onClick() { inHandler(); }
  const handlers = { go() { inMember(); }, at: inObject() };
  const later = (save) => { save(); };
  $effect(() => { const run = (der) => der(); run(x); });
</script>
<button onclick={onClick}>{x}</button>
`)
	for _, name := range []string{"der", "derBy", "plain", "eff", "effPre", "stateInit", "inLoop", "inObject", "reactive", "api.get", "Box.run"} {
		wantRel(t, c, facts.RelCalls, "src/lib."+name, true)
	}
	wantRel(t, c, facts.RelInstantiates, "src/lib.Box", true)
	for _, name := range []string{"handed", "COLUMNS", "locale"} {
		wantRel(t, c, facts.RelNames, "src/lib."+name, true)
	}
	for _, name := range []string{"onClick", "handlers"} {
		wantRel(t, c, facts.RelNames, "src/ui."+name, true)
	}
	for _, name := range []string{"x", "cols"} {
		wantRel(t, c, facts.RelNames, "src/ui."+name, false)
	}
	// A function the script declares is a symbol with its own calls, and what a
	// function binds is not the import of that name.
	for _, name := range []string{"inHandler", "inMember", "save"} {
		wantRel(t, c, facts.RelCalls, "src/lib."+name, false)
	}
	// Runes are the compiler's, and a local is no symbol of the directory.
	for _, f := range all {
		for _, r := range f.Relations {
			if strings.HasPrefix(r.Target, "src/ui.$") || r.Target == "src/ui.run" {
				t.Errorf("%s %s %s", f.Name, r.Kind, r.Target)
			}
		}
	}
}

func TestSvelteScript_ModuleScript(t *testing.T) {
	for _, open := range []string{`<script module lang="ts">`, `<script context="module" lang="ts">`} {
		c, _ := svelteScriptFacts(t, open+`
  import { moduleTop, inModuleFn, plain } from '$lib/util';
  moduleTop();
  export function helper() { inModuleFn(); }
</script>
<script lang="ts">
  plain();
  helper();
  function plainer() { plain(); }
</script>
`)
		wantRel(t, c, facts.RelCalls, "src/lib.moduleTop", true)
		wantRel(t, c, facts.RelCalls, "src/lib.inModuleFn", false)
		// The instance script sees what the module script binds.
		wantRel(t, c, facts.RelCalls, "src/lib.plain", true)
		wantRel(t, c, facts.RelCalls, "src/ui.helper", true)
	}
}

func TestSvelteScript_FileRefIsOneFact(t *testing.T) {
	_, all := svelteScriptFacts(t, `<script module>
  import { moduleTop } from '$lib/util';
  moduleTop();
</script>
<script lang="ts">
  import type { Box } from '$lib/util';
  import { der } from '$lib/util';
  export let box: Box;
  function onClick() { der(); }
</script>
<button on:click={onClick}>{box}</button>
`)
	var refs []facts.Fact
	for _, f := range all {
		if f.Kind == facts.KindFileRef && f.File == "src/ui/Card.svelte" {
			refs = append(refs, f)
		}
	}
	if len(refs) != 1 {
		t.Fatalf("%d file refs, want 1", len(refs))
	}
	if refs[0].Line != 1 {
		t.Errorf("line %d, want 1", refs[0].Line)
	}
	for _, target := range []string{"src/lib.moduleTop", "src/lib.Box", "src/lib.der", "onClick"} {
		wantRel(t, refs[0], facts.RelCalls, target, true)
	}
}

// A bare name in a script is one it binds or a global, never another file's of the
// directory, and what it takes off its props is the caller's.
func TestSvelteScript_FileRefNamesOnlyWhatTheScriptBinds(t *testing.T) {
	all := extractSvelte(t, map[string]string{
		"src/ui/other.ts": "export function onClose() {}\nexport function parse() {}\nexport function load() {}\n",
		"src/ui/items.ts": "export function useItems() { return { load() {} } }\n",
		"src/ui/Card.svelte": `<script lang="ts">
  import { onMount } from 'svelte';
  import { useItems } from './items';
  let { onClose } = $props();
  const { load } = useItems();
  let open = $state(false);
  onMount(() => { onClose(); load(); parse(); });
</script>
`,
	}, false)
	for _, f := range all {
		if f.Kind != facts.KindFileRef || f.File != "src/ui/Card.svelte" {
			continue
		}
		wantRel(t, f, facts.RelCalls, "src/ui.useItems", true)
		wantRel(t, f, facts.RelCalls, "src/ui/Card.svelte.load", true)
		for _, name := range []string{"onClose", "parse", "$props", "$state", "onMount", "load"} {
			wantRel(t, f, facts.RelCalls, "src/ui."+name, false)
		}
		return
	}
	t.Fatal("no file ref")
}
