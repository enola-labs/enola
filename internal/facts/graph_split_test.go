package facts

import (
	"slices"
	"testing"
)

// twoAppsGraph is two repositories that each declare a module "app/models" and a
// class "Order", with their own dependents, plus a third repository that declares
// neither and names "Order" anyway.
func twoAppsGraph() *Graph {
	s := NewStore()
	s.Add(
		Fact{Kind: KindModule, Name: "app/models", File: "shop/app/models", Repo: "shop", RepoPrefixed: true},
		Fact{Kind: KindModule, Name: "app/models", File: "ledger/app/models", Repo: "ledger", RepoPrefixed: true},
		Fact{Kind: KindSymbol, Name: "Order", File: "shop/app/models/order.rb", Repo: "shop", RepoPrefixed: true,
			Props: map[string]any{"symbol_kind": SymbolClass}},
		Fact{Kind: KindSymbol, Name: "Order", File: "ledger/app/models/order.rb", Repo: "ledger", RepoPrefixed: true,
			Props: map[string]any{"symbol_kind": SymbolClass}},
		Fact{Kind: KindSymbol, Name: "Order#total", File: "shop/app/models/order.rb", Repo: "shop", RepoPrefixed: true,
			Props: map[string]any{"symbol_kind": SymbolMethod}},
		Fact{Kind: KindSymbol, Name: "CheckoutController", File: "shop/app/controllers/checkout.rb", Repo: "shop", RepoPrefixed: true,
			Relations: []Relation{{Kind: RelCalls, Target: "Order#total"}, {Kind: RelNames, Target: "Order"}}},
		Fact{Kind: KindSymbol, Name: "PostingJob", File: "ledger/app/jobs/posting.rb", Repo: "ledger", RepoPrefixed: true,
			Relations: []Relation{{Kind: RelNames, Target: "Order"}}},
		Fact{Kind: KindDependency, Name: "app/controllers -> app/models", File: "shop/app/controllers/checkout.rb", Repo: "shop", RepoPrefixed: true,
			Relations: []Relation{{Kind: RelImports, Target: "app/models"}}},
		Fact{Kind: KindModule, Name: "app/controllers", File: "shop/app/controllers", Repo: "shop", RepoPrefixed: true},
		Fact{Kind: KindSymbol, Name: "Report", File: "tools/report.rb", Repo: "tools", RepoPrefixed: true,
			Relations: []Relation{{Kind: RelNames, Target: "Order"}}},
	)
	s.BuildGraph()
	return s.Graph()
}

func dependents(r ImpactResult) []string {
	var out []string
	for _, nodes := range r.ByDepth {
		for _, n := range nodes {
			out = append(out, n.Repo+":"+n.Name)
		}
	}
	slices.Sort(out)
	return out
}

func TestSplitName_ScopedImpactStaysInItsRepository(t *testing.T) {
	g := twoAppsGraph()
	got := dependents(g.ImpactSet(ScopedName("ledger", "Order"), 3, 100, false))
	// The ledger's Order is named by its own job and by the repository that declares
	// no Order; the shop's controller names the shop's Order and is not a dependent.
	want := []string{"ledger:PostingJob", "tools:Report"}
	if !slices.Equal(got, want) {
		t.Fatalf("ledger Order dependents = %v, want %v", got, want)
	}

	got = dependents(g.ImpactSet(ScopedName("shop", "Order"), 3, 100, false))
	want = []string{"shop:CheckoutController", "tools:Report"}
	if !slices.Equal(got, want) {
		t.Fatalf("shop Order dependents = %v, want %v (its method's caller included)", got, want)
	}
}

func TestSplitName_BareNameStillCoversEveryRepository(t *testing.T) {
	g := twoAppsGraph()
	got := dependents(g.ImpactSet("Order", 3, 100, false))
	want := []string{"ledger:PostingJob", "shop:CheckoutController", "tools:Report"}
	if !slices.Equal(got, want) {
		t.Fatalf("bare Order dependents = %v, want %v", got, want)
	}
}

func TestSplitName_ModuleImportsResolveInTheImportersRepository(t *testing.T) {
	g := twoAppsGraph()
	walk := g.TraverseFrom([]string{ScopedName("ledger", "app/models")}, "reverse",
		[]string{RelImports}, []string{KindModule}, 5, 100)
	for _, n := range walk.Nodes {
		if n.Depth > 0 {
			t.Fatalf("ledger app/models has no importer, got %s in %s", n.Name, n.Repo)
		}
	}
	walk = g.TraverseFrom([]string{ScopedName("shop", "app/models")}, "reverse",
		[]string{RelImports}, []string{KindModule}, 5, 100)
	var importers []string
	for _, n := range walk.Nodes {
		if n.Depth > 0 {
			importers = append(importers, n.Repo+":"+n.Name)
		}
	}
	if !slices.Equal(importers, []string{"shop:app/controllers"}) {
		t.Fatalf("shop app/models importers = %v", importers)
	}
}

func TestSplitName_NodesKeepTheBareNameAndEdgesRoundTrip(t *testing.T) {
	g := twoAppsGraph()
	walk := g.Traverse(ScopedName("shop", "Order"), "forward", []string{RelHasMethod}, nil, 1, 10)
	if walk.Nodes[0].Name != "Order" || walk.Nodes[0].Repo != "shop" {
		t.Fatalf("origin node = %+v, want bare name in shop", walk.Nodes[0])
	}
	var keys []string
	for _, e := range g.ReverseEdges("Order#total") {
		keys = append(keys, e.Target)
	}
	slices.Sort(keys)
	// A name declared once keeps its plain key; the owner, declared in two
	// repositories, is reached by its scoped one.
	if want := []string{"CheckoutController", ScopedName("shop", "Order")}; !slices.Equal(keys, want) {
		t.Fatalf("callers of Order#total = %v, want %v", keys, want)
	}
	for _, e := range g.ReverseEdges(ScopedName("ledger", "Order")) {
		if e.Target != "PostingJob" && e.Target != "Report" {
			t.Fatalf("unexpected dependent %q of the ledger's Order", e.Target)
		}
	}
	if got := g.KeyOf(&Fact{Name: "Order", Repo: "ledger"}); got != ScopedName("ledger", "Order") {
		t.Fatalf("KeyOf = %q", got)
	}
	if got := g.KeyOf(&Fact{Name: "Report", Repo: "tools"}); got != "Report" {
		t.Fatalf("KeyOf of an unshared name = %q", got)
	}
}

func TestSplitName_SingleRepositoryGraphIsUnchanged(t *testing.T) {
	g, _ := buildTestGraph()
	if len(g.split) != 0 {
		t.Fatalf("a single-repository graph splits nothing, got %v", g.split)
	}
}

func TestLanguageFamily_NameDoesNotCrossToAnotherFamily(t *testing.T) {
	s := NewStore()
	s.Add(
		Fact{Kind: KindSymbol, Name: "String", File: "tools/ext.rb", Repo: "app",
			Props: map[string]any{"symbol_kind": SymbolClass, "language": "ruby"}},
		Fact{Kind: KindSymbol, Name: "Label.render", File: "Sources/Label.swift", Repo: "app",
			Props:     map[string]any{"symbol_kind": SymbolMethod, "language": "swift"},
			Relations: []Relation{{Kind: RelNames, Target: "String"}}},
		Fact{Kind: KindSymbol, Name: "Formatter", File: "lib/formatter.rb", Repo: "app",
			Props:     map[string]any{"symbol_kind": SymbolClass, "language": "ruby"},
			Relations: []Relation{{Kind: RelNames, Target: "String"}}},
		Fact{Kind: KindSymbol, Name: "Money", File: "src/Money.java", Repo: "app",
			Props: map[string]any{"symbol_kind": SymbolClass, "language": "java"}},
		Fact{Kind: KindSymbol, Name: "Price", File: "src/Price.kt", Repo: "app",
			Props:     map[string]any{"symbol_kind": SymbolClass, "language": "kotlin"},
			Relations: []Relation{{Kind: RelNames, Target: "Money"}}},
	)
	s.BuildGraph()
	g := s.Graph()
	var callers []string
	for _, e := range g.ReverseEdges("String") {
		callers = append(callers, e.Target)
	}
	if !slices.Equal(callers, []string{"Formatter"}) {
		t.Fatalf("String's dependents = %v, want only the Ruby one", callers)
	}
	if got := g.ReverseEdges("Money"); len(got) != 1 || got[0].Target != "Price" {
		t.Fatalf("Kotlin naming a Java class lost its edge: %v", got)
	}
}

func TestCallDoesNotLandOnABareClientPath(t *testing.T) {
	s := NewStore()
	s.Add(
		// A client path relative to its base URL is a route named by a bare word.
		Fact{Kind: KindRoute, Name: "orders", File: "app/api/ShopApi.kt", Repo: "mobile",
			Props: map[string]any{"role": "client", "language": "kotlin"}},
		Fact{Kind: KindRoute, Name: "carts", File: "app/api/ShopApi.kt", Repo: "mobile",
			Props: map[string]any{"role": "client", "language": "kotlin"}},
		Fact{Kind: KindStorage, Name: "carts", File: "db/schema.sql", Repo: "mobile"},
		Fact{Kind: KindRoute, Name: "/v1/orders", File: "server/routes.rb", Repo: "mobile"},
		Fact{Kind: KindSymbol, Name: "ui.OrderList.render", File: "app/ui/OrderList.kt", Repo: "mobile",
			Props: map[string]any{"symbol_kind": SymbolMethod, "language": "kotlin"},
			Relations: []Relation{
				{Kind: RelCalls, Target: "orders"},
				{Kind: RelCalls, Target: "carts"},
				{Kind: RelCalls, Target: "/v1/orders"},
			}},
	)
	s.BuildGraph()
	g := s.Graph()
	if got := g.ReverseEdges("orders"); len(got) != 0 {
		t.Errorf("a property read reached the client path `orders`: %v", got)
	}
	if got := g.ReverseEdges("carts"); len(got) != 1 {
		t.Errorf("a name also declared as a table lost its edge: %v", got)
	}
	if got := g.ReverseEdges("/v1/orders"); len(got) != 1 {
		t.Errorf("a path-shaped target lost its edge: %v", got)
	}
}

// The code that sends a GraphQL operation calls it, and the field the server serves has
// the operation's name, so the resolver's dependents include the sender.
func TestCallLandsOnAGraphQLOperation(t *testing.T) {
	s := NewStore()
	s.Add(
		Fact{Kind: KindRoute, Name: "Query.listOrders", File: "server/schema.graphql", Repo: "shop",
			Props:     map[string]any{"role": "server", "type": RouteTypeGraphQL},
			Relations: []Relation{{Kind: RelHandledBy, Target: "server/resolvers.Query.listOrders"}}},
		Fact{Kind: KindSymbol, Name: "server/resolvers.Query.listOrders", File: "server/resolvers/Query.ts", Repo: "shop",
			Props: map[string]any{"symbol_kind": SymbolMethod, "language": "typescript"}},
		Fact{Kind: KindRoute, Name: "Query.listOrders", File: "web/orders.graphql", Repo: "shop",
			Props: map[string]any{"role": "client", "type": RouteTypeGraphQL}},
		Fact{Kind: KindSymbol, Name: "web.OrderList", File: "web/OrderList.vue", Repo: "shop",
			Props:     map[string]any{"symbol_kind": SymbolFunc, "language": "typescript"},
			Relations: []Relation{{Kind: RelCalls, Target: "Query.listOrders"}}},
	)
	s.BuildGraph()
	reach := s.Graph().Traverse("server/resolvers.Query.listOrders", "reverse", nil, nil, 5, 50)
	if !slices.ContainsFunc(reach.Nodes, func(n TraversalNode) bool { return n.Name == "web.OrderList" }) {
		t.Errorf("the resolver's dependents miss the component that sends the operation: %v", reach.Nodes)
	}
}

func TestCallDoesNotLandOnAnotherRepositorysTable(t *testing.T) {
	s := NewStore()
	s.Add(
		Fact{Kind: KindStorage, Name: "parcels", File: "db/schema.sql", Repo: "depot"},
		Fact{Kind: KindStorage, Name: "parcels", File: "db/structure.sql", Repo: "hub"},
		Fact{Kind: KindStorage, Name: "labels", File: "db/schema.sql", Repo: "depot"},
		Fact{Kind: KindSymbol, Name: "store.Parcels.list", File: "store/parcels.go", Repo: "depot",
			Props:     map[string]any{"symbol_kind": SymbolMethod},
			Relations: []Relation{{Kind: RelCalls, Target: "parcels"}, {Kind: RelCalls, Target: "labels"}}},
		Fact{Kind: KindSymbol, Name: "ui.Tracking.render", File: "app/ui/Tracking.kt", Repo: "phone",
			Props:     map[string]any{"symbol_kind": SymbolMethod, "language": "kotlin"},
			Relations: []Relation{{Kind: RelCalls, Target: "parcels"}, {Kind: RelCalls, Target: "labels"}}},
	)
	s.BuildGraph()
	g := s.Graph()
	var from []string
	for _, name := range []string{"parcels", "labels"} {
		for _, e := range g.ReverseEdges(name) {
			from = append(from, e.Target)
		}
	}
	for _, f := range from {
		if f == "ui.Tracking.render" {
			t.Errorf("code in a repository declaring no such table reached another's: %v", from)
		}
	}
	if !slices.Contains(from, "store.Parcels.list") {
		t.Errorf("a query in the repository declaring the table lost its edge: %v", from)
	}
}
