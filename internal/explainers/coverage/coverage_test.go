package coverage

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestExplain_DistinguishesGapFromPartial(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		// No outbound edges but unresolved call sites -> coverage gap.
		facts.Fact{Kind: facts.KindService, Name: "svc-gap", Repo: "svc-gap",
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 5, "resolved": 0, "unresolved": 5},
			}}},
		// Has an outbound edge plus some unresolved -> partial coverage.
		facts.Fact{Kind: facts.KindService, Name: "svc-partial", Repo: "svc-partial",
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "svc-other"}},
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 4, "resolved": 3, "unresolved": 1},
			}}},
		// Fully resolved -> no insight.
		facts.Fact{Kind: facts.KindService, Name: "svc-clean", Repo: "svc-clean",
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "svc-other"}},
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 2, "resolved": 2, "unresolved": 0},
			}}},
		// Genuine leaf with no detected call sites -> no insight.
		facts.Fact{Kind: facts.KindService, Name: "svc-leaf", Repo: "svc-leaf"},
	)

	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}

	byService := map[string]string{}
	for _, in := range insights {
		switch {
		case strings.Contains(in.Title, "svc-gap"):
			byService["svc-gap"] = in.Title
		case strings.Contains(in.Title, "svc-partial"):
			byService["svc-partial"] = in.Title
		case strings.Contains(in.Title, "svc-clean"):
			byService["svc-clean"] = in.Title
		case strings.Contains(in.Title, "svc-leaf"):
			byService["svc-leaf"] = in.Title
		}
	}

	if !strings.HasPrefix(byService["svc-gap"], "Coverage gap") {
		t.Errorf("svc-gap insight = %q, want a 'Coverage gap' title", byService["svc-gap"])
	}
	if !strings.HasPrefix(byService["svc-partial"], "Partial coverage") {
		t.Errorf("svc-partial insight = %q, want a 'Partial coverage' title", byService["svc-partial"])
	}
	if _, ok := byService["svc-clean"]; ok {
		t.Errorf("svc-clean should produce no insight, got %q", byService["svc-clean"])
	}
	if _, ok := byService["svc-leaf"]; ok {
		t.Errorf("svc-leaf should produce no insight, got %q", byService["svc-leaf"])
	}
}

// TestExplain_JSONLRoundTripShape: a service reloaded from facts.jsonl carries
// edge_coverage as []any of map[string]any with float64 numbers. readCoverage
// must classify it identically to the in-memory []map[string]any/int form.
func TestExplain_JSONLRoundTripShape(t *testing.T) {
	store := facts.NewStore()
	store.Add(facts.Fact{Kind: facts.KindService, Name: "svc-gap", Repo: "svc-gap",
		Props: map[string]any{"edge_coverage": []any{
			map[string]any{"edge_type": "http_client", "detected": float64(5), "resolved": float64(0), "unresolved": float64(5)},
		}}})

	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if len(insights) != 1 {
		t.Fatalf("expected 1 insight from JSONL-shape coverage, got %d", len(insights))
	}
	if !strings.HasPrefix(insights[0].Title, "Coverage gap") {
		t.Errorf("JSONL-shape gap misclassified: %q", insights[0].Title)
	}
	if insights[0].Confidence != 0.9 {
		t.Errorf("gap confidence = %v, want 0.9", insights[0].Confidence)
	}
}

// TestExplain_MultipleEdgeTypes: counts across edge types are summed, and the
// service is a partial (not a gap) because it has a resolved outbound edge.
func TestExplain_MultipleEdgeTypes(t *testing.T) {
	store := facts.NewStore()
	store.Add(facts.Fact{Kind: facts.KindService, Name: "svc", Repo: "svc",
		Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "other"}},
		Props: map[string]any{"edge_coverage": []map[string]any{
			{"edge_type": "http_client", "detected": 4, "resolved": 3, "unresolved": 1},
			{"edge_type": "grpc_client", "detected": 3, "resolved": 1, "unresolved": 2},
		}}})

	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if len(insights) != 1 {
		t.Fatalf("expected 1 insight, got %d", len(insights))
	}
	in := insights[0]
	if !strings.HasPrefix(in.Title, "Partial coverage") {
		t.Errorf("want partial coverage (has a resolved edge), got %q", in.Title)
	}
	// 1 + 2 = 3 unresolved across the two edge types.
	if !strings.Contains(in.Title, "3 unresolved") {
		t.Errorf("summed unresolved should be 3, got %q", in.Title)
	}
	if in.Confidence != 0.75 {
		t.Errorf("partial confidence = %v, want 0.75", in.Confidence)
	}
	// Detail renders both edge types in stable insertion order.
	if !strings.Contains(in.Description, "http_client") || !strings.Contains(in.Description, "grpc_client") {
		t.Errorf("detail should mention both edge types: %q", in.Description)
	}
}

func TestExplain_NoServicesNoInsights(t *testing.T) {
	store := facts.NewStore()
	store.Add(facts.Fact{Kind: facts.KindModule, Name: "internal/foo"})
	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if len(insights) != 0 {
		t.Errorf("expected no insights for single-repo snapshot, got %d", len(insights))
	}
}

// TestExplain_UnresolvedCallersReadTheLinkerVerdict: the per-component breakdown is
// evidence for the count beside it, so it must count the same call sites. It used to
// re-match client calls against server routes with its own key, which collapsed only
// a bare "{}" or a ":"-prefixed segment, so a call the linker had matched through
// "{id}" against ":id", or through a ".json" suffix, was listed as unresolved. On a
// real cluster the breakdown said 799 where the count said 126.
func TestExplain_UnresolvedCallersReadTheLinkerVerdict(t *testing.T) {
	matched := []map[string]any{{"repo": "api", "name": "/orders/:id", "method": "GET"}}
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindService, Name: "web", Repo: "web",
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "api"}},
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 3, "resolved": 2, "unresolved": 1},
			}}},
		facts.Fact{Kind: facts.KindRoute, Name: "/orders/:id", File: "api/server.go", Repo: "api",
			Props: map[string]any{"method": "GET", "role": "server"}},
		// Resolved by the linker through a param dialect and a format suffix.
		facts.Fact{Kind: facts.KindRoute, Name: "/orders/{id}", File: "web/client/orders.go", Repo: "web",
			Props: map[string]any{"method": "GET", "role": "client", facts.PropMatchedRoutes: matched}},
		facts.Fact{Kind: facts.KindRoute, Name: "/orders/{id}.json", File: "web/client/orders.go", Repo: "web",
			Props: map[string]any{"method": "GET", "role": "client", facts.PropMatchedRoutes: matched}},
		// The one the linker could not place.
		facts.Fact{Kind: facts.KindRoute, Name: "/{}/orders", File: "web/client/tenant.go", Repo: "web",
			Props: map[string]any{"method": "GET", "role": "client",
				facts.PropUnmatchedByServer: true, "unmatched_reason": "path_unknown"}},
	)

	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if len(insights) != 1 {
		t.Fatalf("want one insight for web, got %d: %+v", len(insights), insights)
	}
	var breakdown []facts.Evidence
	for _, e := range insights[0].Evidence {
		if strings.Contains(e.Detail, "from here") {
			breakdown = append(breakdown, e)
		}
	}
	if len(breakdown) != 1 || breakdown[0].Fact != "web/client" ||
		breakdown[0].Detail != "1 unresolved outbound call site(s) from here" {
		t.Errorf("breakdown = %+v, want only web/client with the one call the linker left unresolved", breakdown)
	}
}

// reasonStore is a two-service cluster: web makes the calls, api is loaded. apiRoutes
// adds a server route to api; each reason adds one unresolved client call from web.
func reasonStore(apiRoutes bool, reasons ...string) *facts.Store {
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindService, Name: "web", Repo: "web",
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": len(reasons), "resolved": 0, "unresolved": len(reasons)},
			}}},
		facts.Fact{Kind: facts.KindService, Name: "api", Repo: "api"},
	)
	if apiRoutes {
		store.Add(facts.Fact{Kind: facts.KindRoute, Name: "/health", File: "api/server.go", Repo: "api",
			Props: map[string]any{"method": "GET", "role": "server"}})
	}
	for i, reason := range reasons {
		store.Add(facts.Fact{Kind: facts.KindRoute, Name: fmt.Sprintf("/api/v9/thing%d", i), File: "web/src/api.ts", Repo: "web",
			Props: map[string]any{"method": "GET", "role": "client",
				facts.PropUnmatchedByServer: true, "unmatched_reason": reason}})
	}
	return store
}

func actionsFor(t *testing.T, store *facts.Store) (facts.Insight, string) {
	t.Helper()
	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if len(insights) != 1 {
		t.Fatalf("want one insight, got %d: %+v", len(insights), insights)
	}
	return insights[0], strings.Join(insights[0].Actions, "\n")
}

// TestExplain_ActionsFollowTheReasons: the advice used to be one fixed sentence,
// "append its repo if missing", which is wrong when the service is loaded and its
// routes were never extracted, and points away from a method mismatch, which is
// likely a real defect in the caller. The linker records why each call did not
// resolve, so the advice is chosen from that.
func TestExplain_ActionsFollowTheReasons(t *testing.T) {
	// api is loaded and serves nothing: it is the likely target, unextracted.
	in, actions := actionsFor(t, reasonStore(false, "path_unknown"))
	if !strings.Contains(actions, "api is loaded but serves no routes") {
		t.Errorf("a loaded service with no routes must be named, got:\n%s", actions)
	}
	if strings.Contains(actions, "append") {
		t.Errorf("must not say append while a loaded service could be the target, got:\n%s", actions)
	}
	found := false
	for _, e := range in.Evidence {
		found = found || (e.Fact == "web" && e.Detail == "path_unknown: 1 call site(s)")
	}
	if !found {
		t.Errorf("evidence must count the calls by reason, got %+v", in.Evidence)
	}

	// api serves routes, none of them these: nothing loaded is the target.
	_, actions = actionsFor(t, reasonStore(true, "path_unknown"))
	if !strings.Contains(actions, "append the repository that serves them") {
		t.Errorf("with every loaded service serving routes, the advice is to append, got:\n%s", actions)
	}

	// A method mismatch is about the caller, not about what is loaded.
	_, actions = actionsFor(t, reasonStore(true, "method_mismatch", "method_mismatch"))
	if !strings.Contains(actions, "2 call site(s) reach a path a loaded service serves") {
		t.Errorf("method_mismatch needs its own action, got:\n%s", actions)
	}
	if strings.Contains(actions, "append") {
		t.Errorf("a method mismatch is not a missing repository, got:\n%s", actions)
	}

	// Declined matches are enola's own limit.
	_, actions = actionsFor(t, reasonStore(true, "generic_path"))
	if !strings.Contains(actions, "not evidence of a missing service") {
		t.Errorf("a declined match must say so, got:\n%s", actions)
	}
}

// TestExplain_ClientAppIsNotACandidateServer: a mobile app serves no routes either,
// but it makes calls of its own, so it is a client and not a backend whose routes
// went unextracted. Naming it sent a reader to look for routes in an app.
func TestExplain_ClientAppIsNotACandidateServer(t *testing.T) {
	store := reasonStore(true, "path_unknown")
	store.Add(
		facts.Fact{Kind: facts.KindService, Name: "ios", Repo: "ios",
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 3, "resolved": 3, "unresolved": 0},
			}}},
	)
	_, actions := actionsFor(t, store)
	if strings.Contains(actions, "ios") {
		t.Errorf("a client app must not be named as a candidate server, got:\n%s", actions)
	}
}

// TestExplain_AllOutsideServiceIsAGap: every call names a service the snapshot does
// not hold, so the unresolved bucket is 0 and the outside bucket is 3. The class is
// coverage_gap on every surface, so the explainer must say so, and must name the
// calls as outside the snapshot rather than as unresolved.
func TestExplain_AllOutsideServiceIsAGap(t *testing.T) {
	store := facts.NewStore()
	store.Add(facts.Fact{Kind: facts.KindService, Name: "widget-client", Repo: "widget-client",
		Props: map[string]any{"edge_coverage": []any{map[string]any{
			"edge_type": "http_client", "detected": 3.0, "resolved": 0.0, "unresolved": 0.0,
			"external": 0.0, "declared": 0.0, "outside": 3.0,
		}}}})
	for _, path := range []string{"/legacy/statuses", "/legacy/queues", "/legacy/jobs"} {
		store.Add(facts.Fact{Kind: facts.KindRoute, Name: "GET " + path, Repo: "widget-client",
			File: "widget-client/src/api.ts",
			Props: map[string]any{"method": "GET", "role": "client",
				facts.PropUnmatchedByServer: true, "unmatched_reason": "outside_snapshot"}})
	}

	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	var gap *facts.Insight
	for i := range insights {
		if strings.Contains(insights[i].Title, "widget-client") {
			gap = &insights[i]
		}
	}
	if gap == nil {
		t.Fatalf("no insight for an all-outside service; got %d insight(s)", len(insights))
	}
	if !strings.HasPrefix(gap.Title, "Coverage gap") {
		t.Errorf("title = %q, want a 'Coverage gap' title", gap.Title)
	}
	if strings.Contains(gap.Title, "unresolved") {
		t.Errorf("title = %q calls outside-the-snapshot calls unresolved", gap.Title)
	}
	if !strings.Contains(gap.Title+gap.Description, "not loaded") {
		t.Errorf("insight does not say the target is not loaded:\n%s\n%s", gap.Title, gap.Description)
	}
	if !strings.Contains(gap.Description, "3 outside") {
		t.Errorf("description does not carry the outside bucket:\n%s", gap.Description)
	}
	for _, e := range gap.Evidence {
		if strings.Contains(e.Detail, "from here") && strings.Contains(e.Detail, "unresolved") {
			t.Errorf("per-directory evidence calls outside-the-snapshot calls unresolved: %s %s", e.Fact, e.Detail)
		}
	}
}

// TestExplain_NamesEachUnresolvedCall: a gate failing on this finding used to say only
// which service and directory had an unresolved call, so a reviewer ran a second
// command to learn which call and which route. The finding now names each call, where
// it is written and why it did not resolve, after the summary rows, which stay first.
func TestExplain_NamesEachUnresolvedCall(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindService, Name: "web", Repo: "web",
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "api"}},
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 3, "resolved": 1, "unresolved": 1, "declared": 1},
			}}},
		facts.Fact{Kind: facts.KindRoute, Name: "/api/v1/products", File: "web/src/api/catalog.ts", Line: 4, Repo: "web",
			Props: map[string]any{"method": "GET", "role": "client",
				facts.PropMatchedRoutes: []map[string]any{{"repo": "api", "name": "/api/v1/products", "method": "GET"}}}},
		facts.Fact{Kind: facts.KindRoute, Name: "/api/v1/promotions", File: "web/src/api/catalog.ts", Line: 9, Column: 21, Repo: "web",
			Props: map[string]any{"method": "GET", "role": "client",
				facts.PropUnmatchedByServer: true, "unmatched_reason": "path_unknown"}},
		// Attributed to a declared target: not open, so not listed.
		facts.Fact{Kind: facts.KindRoute, Name: "/internal/sync", File: "web/src/api/sync.ts", Line: 3, Repo: "web",
			Props: map[string]any{"method": "POST", "role": "client",
				facts.PropUnmatchedByServer: true, "unmatched_reason": "attributed_by_intent"}},
	)

	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if len(insights) != 1 {
		t.Fatalf("want one insight for web, got %d: %+v", len(insights), insights)
	}
	ev := insights[0].Evidence
	if len(ev) == 0 || ev[0].Detail != "http_client 1/3 resolved (1 unresolved, 1 declared)" {
		t.Fatalf("the per-edge-type summary must stay the first row, got %+v", ev)
	}
	var sites []facts.Evidence
	for _, e := range ev {
		if e.Line > 0 {
			sites = append(sites, e)
		}
	}
	want := facts.Evidence{File: "web/src/api/catalog.ts", Symbol: "/api/v1/promotions",
		Detail: "GET /api/v1/promotions (path_unknown)", Line: 9, Column: 21}
	if len(sites) != 1 || sites[0] != want {
		t.Errorf("call-site rows = %+v, want only %+v", sites, want)
	}
	if last := ev[len(ev)-1]; last != want {
		t.Errorf("call-site rows must follow the summary rows, last row = %+v", last)
	}
}

// TestExplain_CallSiteRowsAreCapped: a client with many open calls lists the first
// few by file and line and says how many more there are.
func TestExplain_CallSiteRowsAreCapped(t *testing.T) {
	reasons := make([]string, maxUnresolvedSites+3)
	for i := range reasons {
		reasons[i] = "path_unknown"
	}
	in, _ := actionsFor(t, reasonStore(true, reasons...))
	var calls int
	for _, e := range in.Evidence {
		if strings.HasSuffix(e.Detail, "(path_unknown)") {
			calls++
		}
	}
	if calls != maxUnresolvedSites {
		t.Errorf("listed %d call sites, want the cap of %d", calls, maxUnresolvedSites)
	}
	last := in.Evidence[len(in.Evidence)-1]
	if last.Detail != "and 3 more open call site(s), listed by enola coverage --unresolved" {
		t.Errorf("last row = %+v, want the count of calls not listed", last)
	}
}
