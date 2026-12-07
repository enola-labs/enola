package endpoint

import (
	"fmt"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// manyRoutes serves n routes under /api/ with no controller behind them.
func manyRoutes(n int) *facts.Store {
	st := facts.NewStore()
	for i := range n {
		st.Add(facts.Fact{Kind: facts.KindRoute, Name: fmt.Sprintf("/api/r%04d", i), Props: map[string]any{
			"method": "GET", "handler": "handle"}})
	}
	st.BuildGraph()
	return st
}

// A capped answer says how many routes matched, not only how many were followed: the
// matched set is what the question was about, and "25 route(s) (capped)" alone cannot
// tell 30 matches from 3,000.
func TestAnalyzeCountsTheRoutesTheCapLeftOut(t *testing.T) {
	got := Analyze(manyRoutes(40), "/api/", 0, nil)
	if len(got.Routes) != 25 || got.MatchedTotal != 40 {
		t.Fatalf("followed %d of matched_total %d, want 25 of 40", len(got.Routes), got.MatchedTotal)
	}
	if !strings.HasPrefix(got.Summary, "25 of 40 route(s) (capped)") {
		t.Errorf("summary must lead with the followed and matched counts: %q", got.Summary)
	}

	uncapped := Analyze(manyRoutes(40), "/api/", 100, nil)
	if len(uncapped.Routes) != 40 || uncapped.MatchedTotal != 0 || !strings.HasPrefix(uncapped.Summary, "40 route(s) ->") {
		t.Errorf("no cap fired, so no total beside the count: %d routes, total %d, %q",
			len(uncapped.Routes), uncapped.MatchedTotal, uncapped.Summary)
	}
}

// max_routes is documented as 1-200. A larger value is clamped like every other bounded
// argument of the server, and the answer then says how many it left out.
func TestAnalyzeClampsMaxRoutes(t *testing.T) {
	got := Analyze(manyRoutes(250), "/api/", 5000, nil)
	if len(got.Routes) != MaxRoutesLimit || got.MatchedTotal != 250 {
		t.Fatalf("followed %d of matched_total %d, want %d of 250", len(got.Routes), got.MatchedTotal, MaxRoutesLimit)
	}
	if !strings.HasPrefix(got.Summary, fmt.Sprintf("%d of 250 route(s) (capped)", MaxRoutesLimit)) {
		t.Errorf("summary: %q", got.Summary)
	}
}
