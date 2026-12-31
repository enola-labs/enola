package topiccalls

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func symbol(repo, name, kind string, line, end int) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: name, Repo: repo, File: "a.x", Line: line, EndLine: end,
		Props: map[string]any{"symbol_kind": kind}}
}

func topic(repo, name, operation, codeSymbol string, line int) facts.Fact {
	return facts.Fact{Kind: facts.KindStorage, Name: name, Repo: repo, File: "a.x", Line: line, Props: map[string]any{
		"storage_kind": facts.StorageKindTopic, facts.PropSource: facts.MessagingSourceGoKafkaCall,
		facts.PropMessagingOperation: operation, "code_symbol": codeSymbol}}
}

func TestBind(t *testing.T) {
	const pub, sub = facts.MessagingOperationPublish, facts.MessagingOperationSubscribe
	declared := topic("a", "declared", pub, "a.Outer", 5)
	declared.SetProp(facts.PropSource, "asyncapi")
	store := facts.NewStore()
	store.Add(
		symbol("a", "a.Outer", facts.SymbolFunc, 1, 40), symbol("a", "a.Inner", facts.SymbolFunc, 10, 20),
		symbol("a", "a.Class", facts.SymbolClass, 50, 90), symbol("a", "a.field", facts.SymbolVariable, 60, 60),
		symbol("b", "b.Same", facts.SymbolFunc, 1, 40),
		facts.Fact{Kind: facts.KindFileRef, Name: "a.x", Repo: "a", File: "a.x"},
		facts.Fact{Kind: facts.KindModule, Name: "orders", Repo: "b", File: "orders"},
		topic("a", "created", pub, "", 5), topic("a", "created", pub, "", 6), topic("a", "created", sub, "", 12),
		topic("a", "in-field", sub, "a.field", 60), topic("a", "at-top", pub, "", 45), topic("a", "orders", pub, "", 5),
		topic("a", "undirected", "", "", 5), declared,
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range store.FactsRef() {
		for _, r := range f.Relations {
			got = append(got, f.Name+" "+r.Kind+" "+r.Target)
		}
	}
	slices.Sort(got)
	want := []string{
		"a.Inner subscribes created",
		"a.Outer publishes created",
		"a.field subscribes in-field",
		"a.x publishes at-top",
	}
	if !slices.Equal(got, want) {
		t.Errorf("relations:\n got %q\nwant %q", got, want)
	}
}
