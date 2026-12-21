package facts

import "testing"

// A requests relation joins a client call site to the server route it was matched
// to, and the two usually share a name. The name-keyed graph takes no edge for it,
// so neither a self-loop nor a link between two clients' same-named routes reaches
// traversal, impact or coupling; the service's depends_on stays the edge to follow.
func TestGraphTakesNoRequestsEdge(t *testing.T) {
	server := Fact{Kind: KindRoute, Name: "/api/v1/orders", File: "api/router.go", Repo: "api", RepoPrefixed: true}
	web := Fact{Kind: KindRoute, Name: "/api/v1/orders", File: "web/src/api.ts", Repo: "web", RepoPrefixed: true,
		Props: map[string]any{PropRole: RoleClient, PropMatchedRoutes: []any{map[string]any{
			"repo": "api", "name": "/api/v1/orders", "file": "api/router.go"}}},
		Relations: []Relation{{Kind: RelRequests, Target: "/api/v1/orders"}}}
	ios := Fact{Kind: KindRoute, Name: "api/v1/orders", File: "ios/App/Endpoints.swift", Repo: "ios", RepoPrefixed: true,
		Props: map[string]any{PropRole: RoleClient, PropMatchedRoutes: []any{map[string]any{
			"repo": "api", "name": "/api/v1/orders", "file": "api/router.go"}}},
		Relations: []Relation{{Kind: RelRequests, Target: "/api/v1/orders"}}}
	g := NewGraph([]Fact{server, web, ios})
	for _, name := range []string{"/api/v1/orders", "api/v1/orders"} {
		for _, e := range append(g.ForwardEdges(name), g.ReverseEdges(name)...) {
			if e.RelKind == RelRequests {
				t.Fatalf("graph holds a requests edge at %s: %+v", name, e)
			}
		}
	}

	// The relation's target is resolved by the writer from matched_routes, so the
	// written id is the server route's and never the caller's own same-named fact.
	refs := RequestedRoutes(&web)["/api/v1/orders"]
	if len(refs) != 1 || refs[0] != (RouteRef{Repo: "api", File: "api/router.go"}) {
		t.Fatalf("RequestedRoutes = %v, want the api route", refs)
	}
	own := web
	own.Props = map[string]any{PropMatchedRoutes: []any{map[string]any{"repo": "web", "name": "/api/v1/orders", "file": "web/server.ts"}}}
	if got := RequestedRoutes(&own); got != nil {
		t.Fatalf("a match in the caller's own repository is no request: %v", got)
	}
}
