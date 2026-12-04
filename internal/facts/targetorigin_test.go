package facts

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// A relation whose target names no fact carries the source the repository's own
// dependency facts give where the name was imported from: an import its dependency's,
// a member of an imported package that package's. An internal target, one a fact
// names, and one under a name two dependencies classify differently carry none, and
// a read of what was written drops it.
func TestWriteJSONLTargetOrigin(t *testing.T) {
	s := NewStore()
	dep := func(name, src, target string) Fact {
		return Fact{Kind: KindDependency, Name: name, File: "app/use.py", Repo: "r", Props: map[string]any{PropSource: src}, Relations: []Relation{{Kind: RelImports, Target: target}}}
	}
	s.Add(
		dep("app/use -> typing", DepSourceStdlib, "typing"),
		dep("web -> react", DepSourceExternal, "react"),
		dep("web -> lodash/fp", DepSourceExternal, "lodash/fp"),
		dep("app/use -> app/models", DepSourceInternal, "app/models"),
		dep("a -> mixed", DepSourceExternal, "mixed"),
		dep("b -> mixed", DepSourceFramework, "mixed"),
		Fact{Kind: KindSymbol, Name: "web.f", File: "web/f.ts", Repo: "r", Relations: []Relation{
			{Kind: RelCalls, Target: "react.useState"},
			{Kind: RelCalls, Target: "reactive.thing"},
			{Kind: RelCalls, Target: "lodash/fp.map"},
			{Kind: RelCalls, Target: "mixed.x"},
			{Kind: RelCalls, Target: "web.g"},
			{Kind: RelCalls, Target: "app/models.User.id"},
		}},
		Fact{Kind: KindSymbol, Name: "web.g", File: "web/f.ts", Repo: "r"},
		// An internal import, and a call into a directory named like an imported
		// package, are the repository's own paths.
		dep("svelte -> asset", DepSourceInternal, "svelte/src/lib/assets/cargo.png"),
		dep("web -> svelte", DepSourceExternal, "svelte"),
		Fact{Kind: KindSymbol, Name: "svelte/src/lib.h", File: "svelte/src/lib/h.ts", Repo: "r", Relations: []Relation{
			{Kind: RelCalls, Target: "svelte/src/lib.gone"},
		}},
	)
	var buf bytes.Buffer
	if err := s.WriteJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var raw struct {
			Relations []map[string]string `json:"relations"`
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatal(err)
		}
		for _, r := range raw.Relations {
			got[r["target"]] = r["target_origin"]
		}
	}
	for target, want := range map[string]string{
		"typing":                          DepSourceStdlib,
		"react":                           DepSourceExternal,
		"react.useState":                  DepSourceExternal,
		"lodash/fp.map":                   DepSourceExternal,
		"reactive.thing":                  "",
		"mixed.x":                         "",
		"web.g":                           "",
		"app/models":                      "",
		"app/models.User.id":              "",
		"svelte":                          DepSourceExternal,
		"svelte/src/lib/assets/cargo.png": "",
		"svelte/src/lib.gone":             "",
	} {
		if got[target] != want {
			t.Errorf("target_origin of %s = %q, want %q", target, got[target], want)
		}
	}

	back := NewStore()
	if err := back.ReadJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	var again bytes.Buffer
	if err := back.WriteJSONL(&again); err != nil {
		t.Fatal(err)
	}
	var first bytes.Buffer
	_ = s.WriteJSONL(&first)
	if again.String() != first.String() {
		t.Error("a store read back from facts.jsonl writes it differently")
	}
}
