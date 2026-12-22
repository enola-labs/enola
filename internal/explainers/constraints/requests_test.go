package constraints

import (
	"context"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// clientCall is a client route as the unmatched-routes binder leaves it after the
// cross-repo linker matched it: matched_routes naming the server route, and a
// requests relation to it by name.
func clientCall(repo, name, file string, server facts.Fact) facts.Fact {
	return facts.Fact{Kind: facts.KindRoute, Name: name, File: file, Repo: repo, RepoPrefixed: true,
		Props: map[string]any{
			facts.PropRole: facts.RoleClient, "method": "GET",
			facts.PropMatchedRoutes: []any{map[string]any{
				"repo": server.Repo, "name": server.Name, "file": server.File, "method": "GET", "confidence": "verified",
			}},
		},
		Relations: []facts.Relation{{Kind: facts.RelRequests, Target: server.Name}}}
}

// requestsUnion is three repositories: an API serving admin and public order
// routes, and a web and an iOS client. Web's call sites share the server routes'
// names, as a client calling the absolute path does; iOS's do not.
func requestsUnion() *facts.Store {
	admin := facts.Fact{Kind: facts.KindRoute, Name: "/api/v1/admin/orders", File: "api/internal/httpapi/admin.go", Repo: "api", RepoPrefixed: true,
		Props: map[string]any{"method": "GET"}}
	orders := facts.Fact{Kind: facts.KindRoute, Name: "/api/v1/orders", File: "api/internal/httpapi/router.go", Repo: "api", RepoPrefixed: true,
		Props: map[string]any{"method": "GET"}}
	store := facts.NewStore()
	store.Add(
		admin, orders,
		clientCall("web", "/api/v1/admin/orders", "web/src/api.ts", admin),
		clientCall("web", "/api/v1/orders", "web/src/api.ts", orders),
		clientCall("ios", "api/v1/admin/orders", "ios/App/Endpoints.swift", admin),
		clientCall("ios", "api/v1/orders", "ios/App/Endpoints.swift", orders),
		facts.Fact{Kind: facts.KindService, Name: "api", Repo: "api", Props: map[string]any{"synthetic": "crossrepo"}},
		facts.Fact{Kind: facts.KindService, Name: "web", Repo: "web", Props: map[string]any{"synthetic": "crossrepo"},
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "api"}}},
		facts.Fact{Kind: facts.KindService, Name: "ios", Repo: "ios", Props: map[string]any{"synthetic": "crossrepo"},
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "api"}}},
		serviceComponentIntent("ios-app", "ios", ""),
		serviceComponentIntent("web-app", "web", ""),
		serviceComponentIntent("admin-api", "api", "internal/httpapi/admin.go"),
	)
	return store
}

// A rule forbidding one client from part of another repository's API breaches on
// that client's call to it, and only there: web's call to the same route is
// outside the forbidden component.
func TestExplain_ForbidRequestsBreachesOnTheForbiddenClientOnly(t *testing.T) {
	store := requestsUnion()
	store.Add(ruleIntent("admin-is-web-only", "ios-app", "admin-api", "requests", "the admin endpoints are for the web back office"))
	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	got := withTitlePrefix(insights, "Constraint admin-is-web-only violated")
	if len(got) != 1 {
		t.Fatalf("breaches = %+v, want only the iOS call to the admin route", insights)
	}
	want := "Constraint admin-is-web-only violated: api/v1/admin/orders -> /api/v1/admin/orders via requests"
	if got[0].Title != want {
		t.Errorf("title = %q, want %q", got[0].Title, want)
	}
	if ev := got[0].Evidence; len(ev) != 1 || ev[0].File != "ios/App/Endpoints.swift" {
		t.Errorf("evidence = %+v, want the iOS call site", ev)
	}
	// The first action is about the call: the code-move cuts written for calls
	// name no change an HTTP call can make.
	want = "Stop calling /api/v1/admin/orders from ios/App/Endpoints.swift, or move the route out of admin-api if this client is meant to call it"
	if acts := got[0].Actions; len(acts) == 0 || acts[0] != want {
		t.Errorf("actions = %q, want first %q", acts, want)
	}
	for _, a := range got[0].Actions {
		if strings.Contains(a, "No cut the graph can see") {
			t.Errorf("actions = %q, want no code-move advice for a requests edge", got[0].Actions)
		}
	}
}

// Web's client routes carry the names iOS's calls request, so a rule landing by
// name would put iOS's calls on web. A requests edge lands only on the route the
// linker matched, and that route is the API's.
func TestExplain_RequestsNeverLandOnAnotherClientsSameNamedRoute(t *testing.T) {
	store := requestsUnion()
	store.Add(ruleIntent("ios-off-web", "ios-app", "web-app", "requests", "clients do not call each other"))
	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	if got := withTitlePrefix(insights, "Constraint ios-off-web violated"); len(got) != 0 {
		t.Fatalf("breaches = %+v, want none: iOS requests the API's routes, not web's call sites", got)
	}
}

// Requests are not calls: a rule over calls between the same components sees
// nothing, as before the relation existed.
func TestExplain_ForbidCallsDoesNotReadRequests(t *testing.T) {
	store := requestsUnion()
	store.Add(ruleIntent("admin-is-web-only", "ios-app", "admin-api", "calls", "the admin endpoints are for the web back office"))
	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	if got := withTitlePrefix(insights, "Constraint admin-is-web-only violated"); len(got) != 0 {
		t.Fatalf("breaches = %+v, want none over calls", got)
	}
}

// handlerUnion is an API whose router file registers every route, with the admin
// handler in its own file, and an iOS client calling the admin route.
func handlerUnion(handler string) *facts.Store {
	admin := facts.Fact{Kind: facts.KindRoute, Name: "/api/v1/admin/orders", File: "api/internal/httpapi/router.go", Repo: "api", RepoPrefixed: true,
		Props:     map[string]any{"method": "GET"},
		Relations: []facts.Relation{{Kind: facts.RelHandledBy, Target: handler}}}
	store := facts.NewStore()
	store.Add(
		admin,
		facts.Fact{Kind: facts.KindSymbol, Name: "example.com/api/internal/httpapi.adminOrders", File: "api/internal/httpapi/admin.go", Repo: "api", RepoPrefixed: true,
			Props: map[string]any{"symbol_kind": "function"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "example.com/api/internal/httpapi.listOrders", File: "api/internal/httpapi/router.go", Repo: "api", RepoPrefixed: true,
			Props: map[string]any{"symbol_kind": "function"}},
		clientCall("ios", "api/v1/admin/orders", "ios/App/Admin.swift", admin),
		facts.Fact{Kind: facts.KindService, Name: "api", Repo: "api", Props: map[string]any{"synthetic": "crossrepo"}},
		facts.Fact{Kind: facts.KindService, Name: "ios", Repo: "ios", Props: map[string]any{"synthetic": "crossrepo"},
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "api"}}},
		serviceComponentIntent("ios-app", "ios", ""),
		serviceComponentIntent("admin-api", "api", "internal/httpapi/admin.go"),
		ruleIntent("ios-no-admin", "ios-app", "admin-api", "requests", "the admin API is for the back office"),
	)
	return store
}

// A component drawn around the handlers' file owns the routes they serve, wherever
// the router registers them.
func TestExplain_RequestsLandOnTheComponentOwningTheRoutesHandler(t *testing.T) {
	insights, err := New().Explain(context.Background(), handlerUnion("example.com/api/internal/httpapi.adminOrders"))
	if err != nil {
		t.Fatal(err)
	}
	if got := withTitlePrefix(insights, "Constraint ios-no-admin violated"); len(got) != 1 {
		t.Fatalf("breaches = %+v, want the iOS call to the route adminOrders serves", insights)
	}
}

// A route registered beside the component, served by a handler outside it, stays
// outside it.
func TestExplain_RequestsMissAComponentThatServesNoneOfTheRoute(t *testing.T) {
	insights, err := New().Explain(context.Background(), handlerUnion("example.com/api/internal/httpapi.listOrders"))
	if err != nil {
		t.Fatal(err)
	}
	if got := withTitlePrefix(insights, "Constraint ios-no-admin violated"); len(got) != 0 {
		t.Fatalf("breaches = %+v, want none: router.go's own handler is not in admin.go", got)
	}
}
