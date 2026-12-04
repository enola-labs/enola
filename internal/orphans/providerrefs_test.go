package orphans

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A provider records that code names a type (a request body's parameter type the
// extractor could not resolve) with a file_ref's names relation: the type is used.
func TestProviderNamesRelationIsAUse(t *testing.T) {
	sym := func(name string) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: "src/main/kotlin/models/Requests.kt",
			Props:     map[string]any{"symbol_kind": facts.SymbolClass, "language": "kotlin", "exported": true},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "src/main/kotlin/models"}}}
	}
	st := facts.NewStore()
	st.Add(
		facts.Fact{Kind: facts.KindFileRef, Name: "src/main/kotlin/web/Api.kt", File: "src/main/kotlin/web/Api.kt",
			Props:     map[string]any{"resolution_level": "resolved", "provider": "types"},
			Relations: []facts.Relation{{Kind: facts.RelNames, Target: "src/main/kotlin/models.Request"}}},
		sym("src/main/kotlin/models.Request"),
		sym("src/main/kotlin/models.Unused"),
	)
	st.BuildGraph()
	reported := map[string]bool{}
	for _, o := range Detect(st) {
		reported[o.Name] = true
	}
	if reported["src/main/kotlin/models.Request"] {
		t.Errorf("Request is reported, but a provider records that a file names it")
	}
	if !reported["src/main/kotlin/models.Unused"] {
		t.Errorf("Unused is not reported; the test no longer detects orphans")
	}
}
