package perf

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func ioStore(calleeKinds map[string][]string, callees ...string) *facts.Store {
	store := facts.NewStore()
	for name, kinds := range calleeKinds {
		props := map[string]any{"language": "typescript", "symbol_kind": "function", "performs_io": true}
		if kinds != nil {
			props["io_kinds"] = kinds
		}
		store.Add(facts.Fact{Kind: facts.KindSymbol, Name: name, Repo: "web", File: "src/lib/io.ts", Props: props})
	}
	rels := make([]facts.Relation, 0, len(callees))
	for _, c := range callees {
		rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: c})
	}
	store.Add(facts.Fact{Kind: facts.KindSymbol, Name: "src/svc.run", Repo: "web", File: "src/svc/run.ts", Line: 3,
		Props: map[string]any{"language": "typescript", "symbol_kind": "function", "loop_depth": 1, "loop_count": 1,
			"calls_in_loop": callees},
		Relations: rels})
	return store
}

// A request per element that reaches only the network (a webhook per subscriber, a
// calendar per attendee) has no batched form unless the service offers one: of 21
// hand-labelled TypeScript findings none of the correct ones was network-only, and 9
// of the 13 others were. It is reported at medium, and says what it is.
func TestCallInLoop_NetworkOnlyIsMedium(t *testing.T) {
	got := Analyze(ioStore(map[string][]string{"src/lib.sendWebhook": {"net"}}, "src/lib.sendWebhook"))
	f, ok := findFinding(got, "src/svc.run", "call-in-loop")
	if !ok {
		t.Fatalf("no call-in-loop on run; got %+v", got)
	}
	if f.Severity != "medium" {
		t.Errorf("severity %s, want medium for a network-only callee", f.Severity)
	}
	if !strings.Contains(f.Why, "one network request per item") || strings.Contains(f.Why, "N+1") {
		t.Errorf("why %q should name the per-item request, not an N+1", f.Why)
	}
	if len(f.Calls) != 1 || f.Calls[0].Basis != basisResolvedIO {
		t.Errorf("calls %+v: the callee is still confirmed I/O", f.Calls)
	}
}

// Anything the extractor could not show to be network-only keeps the high tier.
func TestCallInLoop_NotNetworkOnlyStaysHigh(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kinds   map[string][]string
		callees []string
	}{
		{"database", map[string][]string{"src/lib.findUser": {"db"}}, []string{"src/lib.findUser"}},
		{"database and network", map[string][]string{"src/lib.both": {"db", "net"}}, []string{"src/lib.both"}},
		{"network and unknown", map[string][]string{"src/lib.mixed": {"net", "unknown"}}, []string{"src/lib.mixed"}},
		{"no kinds recorded", map[string][]string{"src/lib.legacy": nil}, []string{"src/lib.legacy"}},
		{"one network, one database callee", map[string][]string{"src/lib.send": {"net"}, "src/lib.find": {"db"}},
			[]string{"src/lib.send", "src/lib.find"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Analyze(ioStore(tc.kinds, tc.callees...))
			f, ok := findFinding(got, "src/svc.run", "call-in-loop")
			if !ok {
				t.Fatalf("no call-in-loop on run; got %+v", got)
			}
			if f.Severity != "high" || !strings.Contains(f.Why, "N+1") {
				t.Errorf("%s %q, want high with the N+1 wording", f.Severity, f.Why)
			}
		})
	}
}
