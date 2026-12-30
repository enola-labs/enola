package inheritedcalls

import (
	"context"
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A call whose member no type of the repository declares is listed with the imported
// bases it may come from. One the repository answers, and one with no imported base, is not.
func TestBind_ACallLeavingTheRepositoryIsListed(t *testing.T) {
	with := func(f facts.Fact, prop string, v ...string) facts.Fact { f.SetProp(prop, v); return f }
	ext := func(name string) facts.Relation { return facts.Relation{Kind: facts.RelImplements, Target: name} }
	s := facts.NewStore()
	order := with(symbol("app.Order", facts.SymbolClass, ext("Base"), ext("Mixin")), facts.PropOutsideRefs, "implements corelib.models.Base Base", "implements corelib.Mixin Mixin")
	order.SetProp(facts.PropBaseOrder, []string{"Mixin", "Base"})
	save := with(symbol("app.Order.save", facts.SymbolMethod), facts.PropMemberCalls, "audit", "own", "bus.send")
	save.SetProp(facts.PropSuperCalls, []string{"save"})
	s.Add(order, save,
		symbol("app.Order.own", facts.SymbolMethod),
		symbol("app.Sub", facts.SymbolClass, ext("app.Order")),
		with(symbol("app.Sub.save", facts.SymbolMethod), facts.PropSuperCalls, "save", "close"),
		symbol("app.Plain", facts.SymbolClass),
		with(symbol("app.Plain.go", facts.SymbolMethod), facts.PropMemberCalls, "gone"),
		symbol("app.main", facts.SymbolFunc, calls("app.Sub.audit"), calls("app.Sub.own"), calls("app.Plain.gone")),
	)
	for range 2 { // a second run changes nothing
		if err := New().Bind(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string][]string{
			"app.Order.save": {"self audit - corelib.Mixin corelib.models.Base", "super save - corelib.Mixin"},
			"app.Sub.save":   {"super close - corelib.Mixin"},
			"app.main":       {"self audit app.Sub.audit corelib.Mixin corelib.models.Base"},
			"app.Plain.go":   nil,
		} {
			if got := one(s, name).PropStrings(facts.PropOutsideMembers); !reflect.DeepEqual(got, want) {
				t.Errorf("%s outside members = %q, want %q", name, got, want)
			}
		}
	}
}

// A test's call is read to list what leaves the repository. It decides nothing about a
// symbol, whose in-loop names are the same with and without an imported base around.
func TestBind_ATestsCallRenamesNothing(t *testing.T) {
	for _, imported := range []bool{false, true} {
		s := facts.NewStore()
		loop := symbol("app.each", facts.SymbolFunc)
		loop.SetProp("calls_in_loop", []string{"app.Sub.run"})
		s.Add(loop,
			symbol("app.Base", facts.SymbolClass),
			symbol("app.Base.run", facts.SymbolMethod),
			symbol("app.Sub", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "app.Base"}),
			facts.Fact{Kind: facts.KindTestRef, Name: "app.test_sub", Relations: []facts.Relation{calls("app.Sub.run")}},
		)
		if imported {
			other := symbol("app.Other", facts.SymbolClass, facts.Relation{Kind: facts.RelImplements, Target: "Model"})
			other.SetProp(facts.PropOutsideRefs, []string{"implements lib.Model Model"})
			s.Add(other)
		}
		if err := New().Bind(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if got := one(s, "app.each").PropStrings("calls_in_loop"); !reflect.DeepEqual(got, []string{"app.Sub.run"}) {
			t.Errorf("imported base %v: calls_in_loop = %q", imported, got)
		}
	}
}
