package jvmforeign

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func sym(repo, name, lang string, props map[string]any) facts.Fact {
	p := map[string]any{"symbol_kind": facts.SymbolMethod, "language": lang}
	for k, v := range props {
		p[k] = v
	}
	return facts.Fact{Kind: facts.KindSymbol, Name: name, File: name, Repo: repo, Props: p}
}

func callsOf(store *facts.Store, repo, name string) []string {
	var out []string
	for _, f := range store.FactsRef() {
		if f.Name != name || f.Repo != repo {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls {
				out = append(out, r.Target)
			}
		}
	}
	slices.Sort(out)
	return out
}

// TestJVMForeignCallBindsToTheDeclaredCandidate: a Java call on a Scala object binds
// to the one candidate the store declares in the caller's repository; a candidate
// nothing declares, one only another repository declares, and a call two
// directories of a split package both declare bind nothing. Binding twice adds
// nothing.
func TestJVMForeignCallBindsToTheDeclaredCandidate(t *testing.T) {
	const scala = "core/src/main/scala/org/x/util"
	store := facts.NewStore()
	store.Add(
		sym("app", scala+".StringTools.asciiStringBytes", "scala", nil),
		sym("app", "a/src/main/scala/org/x/split.Twice.run", "scala", nil),
		sym("app", "b/src/main/kotlin/org/x/split.Twice.run", "kotlin", nil),
		sym("other", "lib/src/main/scala/org/x/only.Elsewhere.go", "scala", nil),
		sym("app", "core/src/main/java/org/x/enc.Encoder.encode", "java", map[string]any{
			facts.PropJVMForeignCalls: []string{
				scala + ".StringTools.asciiStringBytes",
				"core/src/main/java/org/x/util.StringTools.asciiStringBytes",
				"core/src/main/scala/org/x/util.StringTools.inherited",
				"a/src/main/scala/org/x/split.Twice.run",
				"b/src/main/kotlin/org/x/split.Twice.run",
				"lib/src/main/scala/org/x/only.Elsewhere.go",
			},
		}),
	)
	b := New()
	for range 2 {
		if err := b.Bind(context.Background(), store); err != nil {
			t.Fatal(err)
		}
	}
	got := callsOf(store, "app", "core/src/main/java/org/x/enc.Encoder.encode")
	want := []string{scala + ".StringTools.asciiStringBytes"}
	if !slices.Equal(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
}
