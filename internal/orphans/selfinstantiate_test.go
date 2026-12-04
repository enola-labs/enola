package orphans

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A class whose own member constructs it (a factory behind a private constructor)
// is used by whoever calls that member, not by the member: constructing itself is
// internal use, as naming itself is.
func TestOwnMemberConstructingItsTypeIsNoUse(t *testing.T) {
	rel := func(kind, target string) facts.Relation { return facts.Relation{Kind: kind, Target: target} }
	sym := func(name, kind string, rels ...facts.Relation) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: "src/main/kotlin/app/Money.kt",
			Props:     map[string]any{"symbol_kind": kind, "language": "kotlin", "exported": true},
			Relations: append([]facts.Relation{rel(facts.RelDeclares, "src/main/kotlin/app")}, rels...)}
	}
	st := facts.NewStore()
	st.Add(
		sym("src/main/kotlin/app.Money", facts.SymbolClass),
		sym("src/main/kotlin/app.Money.of", facts.SymbolMethod, rel(facts.RelInstantiates, "src/main/kotlin/app.Money")),
		sym("src/main/kotlin/app.Lonely", facts.SymbolClass),
		sym("src/main/kotlin/app.Lonely.make", facts.SymbolMethod, rel(facts.RelInstantiates, "src/main/kotlin/app.Lonely")),
		sym("src/main/kotlin/app.Wallet", facts.SymbolClass),
		sym("src/main/kotlin/app.Wallet.total", facts.SymbolMethod, rel(facts.RelCalls, "src/main/kotlin/app.Money.of")),
		sym("src/main/kotlin/app.Main", facts.SymbolClass, rel(facts.RelInstantiates, "src/main/kotlin/app.Wallet")),
	)
	st.BuildGraph()
	reported := map[string]bool{}
	for _, o := range Detect(st) {
		reported[o.Name] = true
	}
	if !reported["src/main/kotlin/app.Lonely"] {
		t.Errorf("Lonely is not reported, but only its own factory constructs it")
	}
	if reported["src/main/kotlin/app.Money"] {
		t.Errorf("Money is reported, but Wallet calls its factory")
	}
}
