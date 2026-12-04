package providers

import (
	"context"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/linkers/binders/frameworkroots"
)

const (
	advice   = "src/main/kotlin/web.ApiErrors.onState"
	listener = "src/main/kotlin/web.Startup.onReady"
)

// The seam's vocabulary is the framework-root mechanisms, all of them.
func TestEntryPointVocabularyIsTheRootMechanisms(t *testing.T) {
	want := []string{frameworkroots.MechanismRoute, frameworkroots.MechanismJob, frameworkroots.MechanismMailer,
		frameworkroots.MechanismHook, frameworkroots.MechanismTask, frameworkroots.MechanismCallback, frameworkroots.MechanismRegistry}
	if len(want) != len(allowedEntryPoints) {
		t.Fatalf("allowedEntryPoints %v, want %v", allowedEntryPoints, want)
	}
	for _, m := range want {
		if !allowedEntryPoints[m] {
			t.Errorf("mechanism %q is not an allowed entry point", m)
		}
	}
}

func TestParseFactLine_EntryPoint(t *testing.T) {
	if _, err := parseFactLine(`{"kind":"symbol","name":"x","props":{"resolution_level":"resolved","entry_point":"callback"}}`); err != nil {
		t.Errorf("a symbol with a known mechanism must validate, got %v", err)
	}
	for _, line := range []string{
		`{"kind":"symbol","name":"x","props":{"resolution_level":"resolved","entry_point":"magic"}}`,
		`{"kind":"symbol","name":"x","props":{"resolution_level":"resolved","entry_point":true}}`,
		`{"kind":"file_ref","name":"x","props":{"resolution_level":"resolved","entry_point":"hook"}}`,
	} {
		if _, err := parseFactLine(line); err == nil || !strings.Contains(err.Error(), "entry_point") {
			t.Errorf("%s: err = %v, want an entry_point rejection", line, err)
		}
	}
}

// A provider symbol that collides with an extracted one is still dropped, unless it
// carries entry_point: then it is a mark, counted on the record, and not merged. A
// provider's own symbol with entry_point is merged with the framework-root prop.
func TestRunAll_CollidingEntryPointIsAMark(t *testing.T) {
	script := writeProvider(t, "1.0.0",
		`{"kind":"symbol","name":"`+advice+`","props":{"resolution_level":"resolved","entry_point":"callback"}}`+"\n"+
			`{"kind":"symbol","name":"`+listener+`","props":{"resolution_level":"resolved"}}`+"\n"+
			`{"kind":"symbol","name":"generated.Hook","file":"gen/Hook.kt","props":{"resolution_level":"resolved","entry_point":"hook"}}`+"\n")
	taken := func(kind, name string) bool { return kind == facts.KindSymbol && (name == advice || name == listener) }
	out := RunAll(context.Background(), Input{
		Providers: []Provider{{Name: "spring", Command: []string{script}}},
		RepoPath:  t.TempDir(),
		Taken:     taken,
	})
	if len(out.EntryPoints) != 1 || out.EntryPoints[0].Name != advice {
		t.Fatalf("marks = %+v, want the advice only", out.EntryPoints)
	}
	if len(out.Facts) != 1 || out.Facts[0].Name != "generated.Hook" || out.Facts[0].PropString(facts.PropFrameworkRoot) != "hook" {
		t.Fatalf("merged = %+v, want the provider's own symbol, rooted", out.Facts)
	}
	if r := out.Records[0]; r.EntryPoints != 1 || r.FactCount != 1 {
		t.Errorf("record = %+v, want 1 entry point and 1 fact", r)
	}
}

// A mark roots the extracted symbol of its name, records the provider, and keeps a
// root the extractor set.
func TestLinkEntryPoints(t *testing.T) {
	st := facts.NewStore()
	st.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: advice, Props: map[string]any{"symbol_kind": facts.SymbolMethod}},
		facts.Fact{Kind: facts.KindSymbol, Name: listener, Props: map[string]any{"symbol_kind": facts.SymbolMethod, facts.PropFrameworkRoot: "hook"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "src/main/kotlin/web.Other", Props: map[string]any{"symbol_kind": facts.SymbolClass}},
	)
	mark := func(name, mechanism string) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, Props: map[string]any{PropEntryPoint: mechanism, PropProvider: "spring"}}
	}
	if n := LinkEntryPoints(st, 0, []facts.Fact{mark(advice, "callback"), mark(listener, "task")}); n != 2 {
		t.Fatalf("marked %d, want 2", n)
	}
	got := map[string]facts.Fact{}
	for _, f := range st.FactsRef() {
		got[f.Name] = f
	}
	if f := got[advice]; f.PropString(facts.PropFrameworkRoot) != "callback" || f.PropString(PropEntryPointProvider) != "spring" {
		t.Errorf("advice props = %+v", f.Props)
	}
	if f := got[listener]; f.PropString(facts.PropFrameworkRoot) != "hook" {
		t.Errorf("listener root = %q, want the extractor's hook kept", f.PropString(facts.PropFrameworkRoot))
	}
	if f := got["src/main/kotlin/web.Other"]; f.PropString(facts.PropFrameworkRoot) != "" {
		t.Errorf("an unmarked symbol was rooted: %+v", f.Props)
	}
}
