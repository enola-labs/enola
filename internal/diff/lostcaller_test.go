package diff

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/linkers/binders/unmatchedroutes"
)

func serverRoute(name string, line int, verdict string) facts.Fact {
	props := map[string]any{"method": "GET", facts.PropRole: facts.RoleServer}
	if verdict != "" {
		props[verdict] = true
	}
	return facts.Fact{Kind: facts.KindRoute, Name: name, File: "api/main.go", Line: line, Repo: "api", Props: props}
}

// clientCall builds a client route whose matched_routes entry names the server
// route, in the shape the binder writes and facts.jsonl reads back.
func clientCall(name, file, caller string, line int, target string) facts.Fact {
	props := map[string]any{"method": "GET", facts.PropRole: facts.RoleClient, facts.PropCaller: caller}
	if target != "" {
		props[facts.PropMatchedRoutes] = []any{map[string]any{
			"repo": "api", "method": "GET", "name": target, "file": "api/main.go", "confidence": "verified",
		}}
	}
	return facts.Fact{Kind: facts.KindRoute, Name: name, File: file, Line: line, Repo: "web", Props: props}
}

func lostCallers(d *SnapshotDiff) []facts.Insight {
	var out []facts.Insight
	for _, in := range d.FindingsNew {
		if isLostCaller(in) {
			out = append(out, in)
		}
	}
	return out
}

func TestLostCaller_PropNamesMatchBinder(t *testing.T) {
	if propUnmatchedByClients != unmatchedroutes.PropUnmatchedByClients || propMatchedByClients != unmatchedroutes.PropMatchedByClients {
		t.Fatalf("diff reads %q/%q, the binder writes %q/%q", propUnmatchedByClients, propMatchedByClients,
			unmatchedroutes.PropUnmatchedByClients, unmatchedroutes.PropMatchedByClients)
	}
}

// The repro of the report: a client call removed, the server route it reached now
// unmatched. The explainer only moves a count inside its per-repo finding, so the
// diff has to say it per route, as a new finding, with the caller it lost.
func TestLostCaller_MatchedToUnmatchedIsNew(t *testing.T) {
	base := snap([]facts.Fact{
		serverRoute("/api/v1/promotions", 15, propMatchedByClients),
		serverRoute("/api/v1/orders", 16, propMatchedByClients),
		clientCall("/api/v1/promotions", "web/src/api.ts", "src.loadPromotions", 4, "/api/v1/promotions"),
		clientCall("/api/v1/orders", "web/src/api.ts", "src.loadOrders", 8, "/api/v1/orders"),
	}, nil)
	cur := snap([]facts.Fact{
		serverRoute("/api/v1/promotions", 15, propUnmatchedByClients),
		serverRoute("/api/v1/orders", 16, propMatchedByClients),
		clientCall("/api/v1/orders", "web/src/api.ts", "src.loadOrders", 4, "/api/v1/orders"),
	}, nil)

	got := lostCallers(Compute(base, cur))
	if len(got) != 1 {
		t.Fatalf("lost-caller findings = %+v, want exactly one", got)
	}
	in := got[0]
	if in.Title != "Endpoint lost its last caller: GET /api/v1/promotions in api" {
		t.Errorf("title = %q", in.Title)
	}
	if in.Source != "unused-routes" || in.Confidence != 0.6 {
		t.Errorf("source/confidence = %q/%v, want unused-routes/0.6", in.Source, in.Confidence)
	}
	if len(in.Evidence) != 2 {
		t.Fatalf("evidence = %+v, want the route and its one former caller", in.Evidence)
	}
	if e := in.Evidence[0]; e.File != "api/main.go" || e.Line != 15 {
		t.Errorf("route evidence = %+v", e)
	}
	if e := in.Evidence[1]; e.File != "web/src/api.ts" || e.Line != 4 || e.Symbol != "src.loadPromotions" {
		t.Errorf("caller evidence = %+v", e)
	}
	if !strings.Contains(in.Description, "1 client call site(s)") {
		t.Errorf("description does not count the caller: %q", in.Description)
	}
}

// Every quiet case in one table: none of them is a route losing a caller.
func TestLostCaller_Quiet(t *testing.T) {
	cases := []struct {
		name      string
		base, cur []facts.Fact
	}{
		{"new route unmatched (backend first)",
			nil,
			[]facts.Fact{serverRoute("/api/v1/new", 20, propUnmatchedByClients)}},
		{"already unmatched in the baseline",
			[]facts.Fact{serverRoute("/api/v1/old", 20, propUnmatchedByClients)},
			[]facts.Fact{serverRoute("/api/v1/old", 21, propUnmatchedByClients)}},
		{"never judged in the baseline",
			[]facts.Fact{serverRoute("/api/v1/x", 20, "")},
			[]facts.Fact{serverRoute("/api/v1/x", 20, propUnmatchedByClients)}},
		{"route removed",
			[]facts.Fact{serverRoute("/api/v1/gone", 20, propMatchedByClients)},
			nil},
		{"still matched",
			[]facts.Fact{serverRoute("/api/v1/kept", 20, propMatchedByClients)},
			[]facts.Fact{serverRoute("/api/v1/kept", 20, propMatchedByClients), {Kind: facts.KindModule, Name: "m", Repo: "api"}}},
		{"client route carrying the marker is ignored",
			[]facts.Fact{withProp(clientCall("/api/v1/c", "web/a.ts", "f", 1, ""), propMatchedByClients)},
			[]facts.Fact{withProp(clientCall("/api/v1/c", "web/a.ts", "f", 1, ""), propUnmatchedByClients)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := lostCallers(Compute(snap(tc.base, nil), snap(tc.cur, nil))); len(got) != 0 {
				t.Errorf("lost-caller findings = %+v, want none", got)
			}
		})
	}
}

func withProp(f facts.Fact, prop string) facts.Fact {
	f.Props[prop] = true
	return f
}

// A client repository dropped from the cluster takes its calls out of the
// measurement, which is not the same as the calls going away. The pair is already
// incomparable; it must not also report every route that client reached as lost.
func TestLostCaller_DroppedRepoIsQuiet(t *testing.T) {
	base := snap([]facts.Fact{
		serverRoute("/api/v1/promotions", 15, propMatchedByClients),
		clientCall("/api/v1/promotions", "web/src/api.ts", "src.loadPromotions", 4, "/api/v1/promotions"),
	}, nil)
	cur := snap([]facts.Fact{serverRoute("/api/v1/promotions", 15, propUnmatchedByClients)}, nil)

	d := Compute(base, cur)
	if got := lostCallers(d); len(got) != 0 {
		t.Errorf("lost-caller findings = %+v, want none when a measured repo left", got)
	}
	if d.Comparability.Comparable {
		t.Error("dropping a repo should already make the pair incomparable")
	}
}

// Without matched_routes entries in the baseline (an older snapshot) the finding
// still fires and names no callers rather than guessing a count.
func TestLostCaller_NoRecordedCallers(t *testing.T) {
	base := snap([]facts.Fact{
		serverRoute("/api/v1/promotions", 15, propMatchedByClients),
		clientCall("/api/v1/promotions", "web/src/api.ts", "src.loadPromotions", 4, ""),
	}, nil)
	cur := snap([]facts.Fact{
		serverRoute("/api/v1/promotions", 15, propUnmatchedByClients),
		clientCall("/other", "web/src/api.ts", "src.other", 4, ""),
	}, nil)
	got := lostCallers(Compute(base, cur))
	if len(got) != 1 {
		t.Fatalf("lost-caller findings = %+v, want one", got)
	}
	if len(got[0].Evidence) != 1 || strings.Contains(got[0].Description, "call site(s)") {
		t.Errorf("finding guessed callers it cannot name: %+v", got[0])
	}
}

// Two routes that differ only in a version segment are two findings: the
// number-stripped title the other explainers are keyed on would merge them.
func TestLostCaller_IdentityKeepsVersions(t *testing.T) {
	a := lostCallerInsight(serverRoute("/api/v1/promotions", 15, propUnmatchedByClients), nil)
	b := lostCallerInsight(serverRoute("/api/v2/promotions", 30, propUnmatchedByClients), nil)
	if FindingIdentity(a) == FindingIdentity(b) {
		t.Fatalf("v1 and v2 share identity %s", FindingIdentity(a))
	}
	moved := lostCallerInsight(serverRoute("/api/v1/promotions", 40, propUnmatchedByClients), nil)
	if FindingIdentity(a) != FindingIdentity(moved) {
		t.Errorf("identity moved with the line: %s vs %s", FindingIdentity(a), FindingIdentity(moved))
	}
}
