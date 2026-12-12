package uniffi

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func sym(repo, name, lang string, props map[string]any) facts.Fact {
	p := map[string]any{"symbol_kind": facts.SymbolFunc, "language": lang}
	for k, v := range props {
		p[k] = v
	}
	return facts.Fact{Kind: facts.KindSymbol, Name: name, File: name, Repo: repo, Props: p}
}

func callsOf(store *facts.Store, name string) []string {
	var out []string
	for _, f := range store.FactsRef() {
		if f.Name != name {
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

// TestKotlinCallToAUniFFIFunctionBindsToTheRustExport: a Kotlin call by the name
// UniFFI gives a Rust export binds to it, marked cross-language; a name only another
// repository exports, and one two crates export, bind nothing. Binding twice adds
// nothing.
func TestKotlinCallToAUniFFIFunctionBindsToTheRustExport(t *testing.T) {
	const rs = "composeApp/src/commonMain/rust"
	store := facts.NewStore()
	store.Add(
		sym("app", rs+".read_audio_metadata", "rust", map[string]any{facts.PropUniFFIName: "uniffi.compose_app.readAudioMetadata"}),
		sym("app", "a/src.twice", "rust", map[string]any{facts.PropUniFFIName: "uniffi.dup.twice"}),
		sym("app", "b/src.twice", "rust", map[string]any{facts.PropUniFFIName: "uniffi.dup.twice"}),
		sym("other", "lib/src.elsewhere", "rust", map[string]any{facts.PropUniFFIName: "uniffi.lib.elsewhere"}),
		sym("app", "composeApp/src/commonMain/kotlin/media.readTags", "kotlin", map[string]any{
			facts.PropUniFFICalls: []string{"uniffi.compose_app.readAudioMetadata", "uniffi.dup.twice", "uniffi.lib.elsewhere"},
		}),
	)
	b := New()
	for range 2 {
		if err := b.Bind(context.Background(), store); err != nil {
			t.Fatal(err)
		}
	}
	got := callsOf(store, "composeApp/src/commonMain/kotlin/media.readTags")
	want := []string{rs + ".read_audio_metadata"}
	if !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	for _, f := range store.FactsRef() {
		if f.Name == "composeApp/src/commonMain/kotlin/media.readTags" {
			if x := f.PropStrings(facts.PropCrossLanguage); !slices.Equal(x, want) {
				t.Fatalf("cross_language = %v, want %v", x, want)
			}
		}
	}
}
