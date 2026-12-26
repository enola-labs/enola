package mixinowner

import (
	"context"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func symbol(name, kind string) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: name, File: "app/x.rb", Props: map[string]any{"symbol_kind": kind, "language": "ruby"}}
}

func mixin(includer, module, kind string) facts.Fact {
	return facts.Fact{Kind: facts.KindDependency, Name: includer + " -> " + module, File: "app/x.rb",
		Props: map[string]any{"language": "ruby", mixinKindProp: kind}, Relations: []facts.Relation{{Kind: facts.RelImplements, Target: module}}}
}

func hasMethods(store *facts.Store, name string) (map[string]bool, map[string]any) {
	for _, f := range store.ByKind(facts.KindSymbol) {
		if f.Name != name {
			continue
		}
		out := map[string]bool{}
		for _, r := range f.Relations {
			if r.Kind == facts.RelHasMethod {
				out[r.Target] = true
			}
		}
		members, _ := f.Props[MembersProp].(map[string]any)
		return out, members
	}
	return nil, nil
}

// A class that includes a module owns the module's methods, with the mixin kind
// recorded per member; the module keeps them too, and a nested module's members
// stay the nested module's.
func TestBind_IncluderOwnsTheModulesMembersWithProvenance(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		symbol("Chargeable", facts.SymbolInterface),
		symbol("Chargeable#charge", facts.SymbolMethod),
		symbol("Chargeable.fee_for", facts.SymbolMethod),
		symbol("Chargeable::Ledger", facts.SymbolInterface),
		symbol("Chargeable::Ledger#post", facts.SymbolMethod),
		symbol("Order", facts.SymbolClass),
		symbol("Order#total", facts.SymbolMethod),
		mixin("Order", "Chargeable", "include"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	owned, members := hasMethods(store, "Order")
	if !owned["Chargeable#charge"] || !owned["Chargeable.fee_for"] {
		t.Fatalf("Order does not own the mixed-in members: %v", owned)
	}
	if owned["Chargeable::Ledger#post"] {
		t.Fatal("a nested module's member was projected onto the includer")
	}
	if members["Chargeable#charge"] != "include" {
		t.Fatalf("provenance missing: %v", members)
	}
}

// A mixin naming no module fact projects nothing rather than guessing, and a
// second bind does not duplicate relations.
func TestBind_UnknownModuleProjectsNothingAndBindIsIdempotent(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		symbol("Billing", facts.SymbolInterface),
		symbol("Billing#invoice", facts.SymbolMethod),
		symbol("Order", facts.SymbolClass),
		mixin("Order", "Billing", "extend"),
		mixin("Order", "Vanished", "include"),
	)
	for i := 0; i < 2; i++ {
		if err := New().Bind(context.Background(), store); err != nil {
			t.Fatal(err)
		}
	}
	owned, members := hasMethods(store, "Order")
	if len(owned) != 1 || !owned["Billing#invoice"] {
		t.Fatalf("want exactly the Billing member owned once, got %v", owned)
	}
	if members["Billing#invoice"] != "extend" {
		t.Fatalf("provenance: %v", members)
	}
}

// A module named without its namespace resolves the way Ruby resolves a
// constant: inside the includer's namespace first, then outward.
func TestBind_ResolvesTheModuleLexicallyFromTheIncluder(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		symbol("Integration::Cronofy::TokenRefreshable", facts.SymbolInterface),
		symbol("Integration::Cronofy::TokenRefreshable#refresh_token!", facts.SymbolMethod),
		symbol("Integration::Cronofy::EmployeeItem", facts.SymbolClass),
		mixin("Integration::Cronofy::EmployeeItem", "TokenRefreshable", "include"),
		symbol("Onboarding::Stage", facts.SymbolClass),
		mixin("Onboarding::Stage", "Orderable", "prepend"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	owned, members := hasMethods(store, "Integration::Cronofy::EmployeeItem")
	if !owned["Integration::Cronofy::TokenRefreshable#refresh_token!"] || members["Integration::Cronofy::TokenRefreshable#refresh_token!"] != "include" {
		t.Fatalf("lexical resolution failed: %v %v", owned, members)
	}
	if owned, _ := hasMethods(store, "Onboarding::Stage"); len(owned) != 0 {
		t.Fatalf("Orderable names no module fact yet projected %v", owned)
	}
}

// The relation names the module the extractor found from the scopes the include is
// written in, which the includer's name does not carry: `class Shop::Cart` does not see
// Shop's constants.
func TestMixinBindsToTheModuleTheRelationNames(t *testing.T) {
	store := facts.NewStore()
	resolved := mixin("Shop::Order", "Traits::Priced", "include")
	resolved.Relations[0].Target = "Shared::Traits::Priced"
	store.Add(
		symbol("Priced", facts.SymbolInterface),
		symbol("Priced#price", facts.SymbolMethod),
		symbol("Shop::Priced", facts.SymbolInterface),
		symbol("Shop::Priced#shop_price", facts.SymbolMethod),
		symbol("Shared::Traits::Priced", facts.SymbolInterface),
		symbol("Shared::Traits::Priced#shared", facts.SymbolMethod),
		symbol("Shop::Cart", facts.SymbolClass),
		symbol("Shop::Order", facts.SymbolClass),
		mixin("Shop::Cart", "Priced", "include"),
		resolved,
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if owned, _ := hasMethods(store, "Shop::Cart"); !owned["Priced#price"] || owned["Shop::Priced#shop_price"] {
		t.Errorf("Shop::Cart owns %v", owned)
	}
	if owned, _ := hasMethods(store, "Shop::Order"); !owned["Shared::Traits::Priced#shared"] {
		t.Errorf("Shop::Order owns %v", owned)
	}
}

// A concern's class methods reach the class that includes it as class methods: those of
// its ClassMethods, and those of a module its `included do` block extends. The concern
// itself does not get the latter.
func TestBind_IncluderOwnsWhatAConcernHandsOn(t *testing.T) {
	hook := mixin("Finders", "Tools", "extend")
	hook.Props[facts.PropMixinHook] = true
	store := facts.NewStore()
	store.Add(
		symbol("Finders", facts.SymbolInterface),
		symbol("Finders#fill", facts.SymbolMethod),
		symbol("Finders::ClassMethods", facts.SymbolInterface),
		symbol("Finders::ClassMethods#build", facts.SymbolMethod),
		symbol("Tools", facts.SymbolInterface),
		symbol("Tools#make", facts.SymbolMethod),
		symbol("Post", facts.SymbolClass),
		hook,
		mixin("Post", "Finders", "include"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	_, members := hasMethods(store, "Post")
	for name, kind := range map[string]string{
		"Finders#fill": "include", "Finders::ClassMethods#build": "extend", "Tools#make": "extend",
	} {
		if members[name] != kind {
			t.Errorf("Post has %s as %v, want %s", name, members[name], kind)
		}
	}
	if owned, _ := hasMethods(store, "Finders"); owned["Tools#make"] {
		t.Error("the concern owns what its block gives the including class")
	}
}
