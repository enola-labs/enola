package impact

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/resolve"
)

// callerStore is a server repository whose handler serves one route, a second route
// with an inline handler, and a client in another repository calling both.
func callerStore() (*facts.Store, facts.Fact) {
	s := facts.NewStore()
	handler := facts.Fact{Kind: facts.KindSymbol, Repo: "api", Name: "api.getThing", File: "api/server.go", Line: 10, EndLine: 12,
		Props: map[string]any{"symbol_kind": facts.SymbolFunc}}
	served := facts.Fact{Kind: facts.KindRoute, Repo: "api", Name: "/v1/things", File: "api/server.go", Line: 5,
		Props:     map[string]any{"method": "GET", facts.PropRole: "server"},
		Relations: []facts.Relation{{Kind: facts.RelHandledBy, Target: "api.getThing"}}}
	inline := facts.Fact{Kind: facts.KindRoute, Repo: "api", Name: "/v1/inline", File: "api/server.go", Line: 6,
		Props: map[string]any{"method": "POST", facts.PropRole: "server"}}
	caller := facts.Fact{Kind: facts.KindSymbol, Repo: "consumer", Name: "consumer.Client.run", File: "consumer/client.go", Line: 3, EndLine: 9,
		Props: map[string]any{"symbol_kind": facts.SymbolMethod}}
	client := facts.Fact{Kind: facts.KindRoute, Repo: "consumer", Name: "/v1/things", File: "consumer/client.go", Line: 5,
		Props: map[string]any{"method": "GET", facts.PropRole: facts.RoleClient}}
	s.Add(handler, served, inline, caller, client)
	s.BuildGraph()
	return s, client
}

// finderFor answers every question with the one client call.
func finderFor(client facts.Fact, asked *[]facts.Fact) func([]facts.Fact) []facts.Fact {
	return func(servers []facts.Fact) []facts.Fact {
		*asked = append(*asked, servers...)
		return []facts.Fact{client}
	}
}

// A handler's endpoint is called from another repository: the caller is listed, and
// its repository is cross-repo impact, which the symbol walk alone cannot reach.
func TestAnalyze_ListsTheClientCallersOfAReachedEndpoint(t *testing.T) {
	s, client := callerStore()
	var asked []facts.Fact
	r, err := Analyze(resolve.Resolver{Store: s}, Request{Target: "api.getThing", FindCallers: finderFor(client, &asked)})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0].Name != "/v1/things" {
		t.Fatalf("the finder was asked about %v, want the one reached route", asked)
	}
	if len(r.Callers) != 1 || r.Callers[0].File != "consumer/client.go" || !slices.Equal(r.Callers[0].Symbols, []string{"consumer.Client.run"}) {
		t.Fatalf("Callers = %+v", r.Callers)
	}
	if !slices.Equal(r.CrossRepoImpact, []string{"consumer"}) {
		t.Errorf("CrossRepoImpact = %v", r.CrossRepoImpact)
	}
	if !strings.HasSuffix(r.Summary, " — spans repos: consumer") {
		t.Errorf("Summary = %q", r.Summary)
	}
	lines := r.CallerLines(10)
	if len(lines) != 2 || lines[0] != "Called by clients (1 file)" || !strings.Contains(lines[1], "consumer.Client.run") {
		t.Errorf("CallerLines = %q", lines)
	}
}

// Without a finder nothing changes: no callers and no cross-repo impact.
func TestAnalyze_WithoutAFinderListsNoCallers(t *testing.T) {
	s, _ := callerStore()
	r, err := Analyze(resolve.Resolver{Store: s}, Request{Target: "api.getThing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Callers) != 0 || len(r.CrossRepoImpact) != 0 {
		t.Fatalf("Callers = %+v, CrossRepoImpact = %v", r.Callers, r.CrossRepoImpact)
	}
}

// A served route named as the target is the endpoint affected, even with an inline
// handler no symbol stands for, and its callers are listed though the walk finds
// no dependent.
func TestAnalyze_ARouteTargetIsItsOwnEndpoint(t *testing.T) {
	s, client := callerStore()
	var asked []facts.Fact
	r, err := Analyze(resolve.Resolver{Store: s}, Request{Target: "kind:route /v1/inline", FindCallers: finderFor(client, &asked)})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Endpoints) != 1 || !r.Endpoints[0].RouteIsTarget || r.Endpoints[0].Path != "/v1/inline" || r.Endpoints[0].Depth != 0 {
		t.Fatalf("Endpoints = %+v", r.Endpoints)
	}
	if got := r.EndpointLines(10); len(got) != 2 || got[1] != "POST /v1/inline (the target)" {
		t.Errorf("EndpointLines = %q", got)
	}
	if len(r.Callers) != 1 || !strings.HasPrefix(r.Summary, "No dependents in the code graph; called from other repos: consumer") {
		t.Errorf("Callers = %+v, Summary = %q", r.Callers, r.Summary)
	}
}
