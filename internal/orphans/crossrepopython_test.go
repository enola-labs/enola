package orphans

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A Python call another repository's function answers uses that function, and no
// function of the same name in the caller's own repository.
func TestPythonCallAcrossRepositoriesUsesOnlyItsTarget(t *testing.T) {
	sym := func(repo, module, name string, rels ...facts.Relation) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: module + "." + name, File: module + ".py", Repo: repo,
			Props:     map[string]any{"symbol_kind": facts.SymbolFunc, "language": "python", "exported": true},
			Relations: append(rels, facts.Relation{Kind: facts.RelDeclares, Target: "src"})}
	}
	st := facts.NewStore()
	st.Add(
		sym("app", "src/shop/pay", "pay", facts.Relation{Kind: facts.RelCalls, Target: "money.round_up"}),
		sym("app", "src/shop/local", "round_up"),
		sym("lib", "src/money/amounts", "round_up"),
	)
	st.SetTargetAliases(map[string]facts.FactKey{
		"money.round_up": {Repo: "lib", Kind: facts.KindSymbol, Name: "src/money/amounts.round_up", File: "src/money/amounts.py"},
	})
	st.BuildGraph()
	reported := map[string]bool{}
	for _, o := range Detect(st) {
		reported[o.Name] = true
	}
	if reported["src/money/amounts.round_up"] || !reported["src/shop/local.round_up"] {
		t.Errorf("reported = %v, want the caller's own round_up only", reported)
	}
}
