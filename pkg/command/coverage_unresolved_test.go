package command

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/coverage"
)

// resolvedCluster is two services where web's calls all resolve to api.
func resolvedCluster(extra ...facts.Fact) *facts.Store {
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindService, Name: "api", Repo: "api"},
		facts.Fact{Kind: facts.KindService, Name: "web", Repo: "web",
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "api"}},
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 2, "resolved": 2, "unresolved": 0},
			}}},
	)
	store.Add(extra...)
	return store
}

// TestUnresolvedView_EveryCallResolved: --unresolved narrows the report to services
// with unresolved calls. On a cluster where every call resolved that left nothing,
// and the empty report was rendered as a graph with no services, telling the reader
// to index a cluster they had indexed.
func TestUnresolvedView_EveryCallResolved(t *testing.T) {
	store := resolvedCluster()
	for _, service := range []string{"", "web"} {
		full := coverage.Build(store, service)
		narrowed := onlyUnresolved(full)
		narrowed.AttachUnresolvedSites(store)
		got := unresolvedText(full, narrowed)
		if strings.Contains(got, "No services in this graph") || strings.Contains(got, "Index a cluster") {
			t.Errorf("repo %q: a cluster with services reads as an empty graph:\n%s", service, got)
		}
		if !strings.Contains(got, "resolved to a loaded service") {
			t.Errorf("repo %q: want the view to say every call resolved, got:\n%s", service, got)
		}
		out, err := json.Marshal(narrowed)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != "[]" {
			t.Errorf("repo %q: --json = %s, want [] so a script can tell it from an empty graph", service, out)
		}
	}
	if got := unresolvedText(coverage.Build(store, ""), nil); !strings.Contains(got, "across 2 services") ||
		!strings.Contains(got, "(2 call site(s))") {
		t.Errorf("want the service and call counts, got:\n%s", got)
	}
}

// TestUnresolvedView_EmptyGraphStillSaysSo: a graph with no services keeps the
// advice to index a cluster, which is right there.
func TestUnresolvedView_EmptyGraphStillSaysSo(t *testing.T) {
	full := coverage.Build(facts.NewStore(), "")
	if got := unresolvedText(full, onlyUnresolved(full)); !strings.Contains(got, "No services in this graph") {
		t.Errorf("an empty graph must still say it has no services, got:\n%s", got)
	}
}

// TestUnresolvedView_OutsideCallsAreNotResolved: a call naming a service the snapshot
// does not hold is not unresolved, so the narrowing drops its service, but it did not
// resolve either, and the view must not say every call did.
func TestUnresolvedView_OutsideCallsAreNotResolved(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindService, Name: "api", Repo: "api"},
		facts.Fact{Kind: facts.KindService, Name: "web", Repo: "web",
			Relations: []facts.Relation{{Kind: facts.RelDependsOn, Target: "api"}},
			Props: map[string]any{"edge_coverage": []map[string]any{
				{"edge_type": "http_client", "detected": 3, "resolved": 2, "unresolved": 0, "outside": 1},
			}}},
	)
	full := coverage.Build(store, "")
	got := unresolvedText(full, onlyUnresolved(full))
	if strings.Contains(got, "Every detected") || !strings.Contains(got, "1 call site(s) name a service that is not loaded") {
		t.Errorf("want the outside call named, not every call resolved, got:\n%s", got)
	}
}
