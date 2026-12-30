package orphans

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A read of a Java field uses the field. It does not use the method that shares its name,
// nor another type's member of the same last name.
func TestJavaFieldReadIsNoUseOfAMethodOfItsName(t *testing.T) {
	java := func(name, kind string, line int, rels ...facts.Relation) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: "app/Box.java", Line: line, Relations: rels,
			Props: map[string]any{"symbol_kind": kind, "language": "java"}}
	}
	names := func(target string) facts.Relation { return facts.Relation{Kind: facts.RelNames, Target: target} }
	store := facts.NewStore()
	store.Add(
		java("app.Box.depth", facts.SymbolMethod, 1),
		java("app.Box.depth", facts.SymbolVariable, 2),
		java("app.Box.limit", facts.SymbolVariable, 3),
		java("app.Box.unread", facts.SymbolVariable, 4),
		java("app.Other.limit", facts.SymbolMethod, 5),
		java("app.Box.read", facts.SymbolMethod, 6, names("app.Box.depth"), names("app.Box.limit")),
	)
	syms, refs := collect(store)
	got := map[string]bool{}
	for _, kind := range []string{"", facts.SymbolVariable} {
		for _, o := range classify(syms, refs, options{Mode: "both", Visibility: "all", Kind: kind}) {
			got[o.Name] = true
		}
	}
	for name, orphan := range map[string]bool{
		"app.Box.depth": true, "app.Box.limit": false, "app.Box.unread": true, "app.Other.limit": true,
	} {
		if got[name] != orphan {
			t.Errorf("%s orphan = %v, want %v", name, got[name], orphan)
		}
	}
}
