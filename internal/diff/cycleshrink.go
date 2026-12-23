package diff

import (
	"sort"

	"github.com/enola-labs/enola/internal/explainers/cycles"
	"github.com/enola-labs/enola/internal/facts"
)

// findingRef names one member of a finding-identity group: its findingKey and its
// index in that group.
type findingRef struct {
	key string
	i   int
}

// shrunkCycles pairs cycles whose identity changed only because they lost members.
//
// findingKey identifies a cycle by its exact member set, so deleting one module from
// a four-module cycle leaves a three-module cycle with a new key: graded new, with the
// old one resolved, and a change that only removed code failed a gate on cycles. A
// current cycle is the old one, smaller, when its members are a strict subset of an
// unpaired baseline cycle's and every edge of the cycle graph between them was already
// there: no edge the change added holds it together. A cycle that gained a member is
// no subset, and one closed by an added edge fails the edge test; both stay new.
//
// One baseline cycle may pair with several current ones: deleting the module that
// joined two cycles leaves both, and neither was introduced.
type shrunkCycles struct {
	before   map[findingRef]facts.Insight // current cycle -> the baseline cycle it shrank from
	consumed map[findingRef]bool          // baseline cycles some current cycle shrank from
}

func pairShrunkCycles(baseline, current *facts.Snapshot, baseFind, curFind map[string][]facts.Insight, pairings map[string]groupPairing) shrunkCycles {
	out := shrunkCycles{}
	type cand struct {
		ref     findingRef
		in      facts.Insight
		members []string
	}
	var curC, baseC []cand
	for k, g := range curFind {
		p := pairings[k]
		for i, in := range g {
			if in.Source != "cycles" || p.curToBase[i] >= 0 {
				continue
			}
			if m := cycleMembers(in); len(m) > 1 {
				curC = append(curC, cand{findingRef{k, i}, in, m})
			}
		}
	}
	if len(curC) == 0 {
		return out
	}
	for k, g := range baseFind {
		unpaired := pairings[k].unpairedBase
		if _, ok := pairings[k]; !ok {
			unpaired = make([]int, len(g))
			for i := range g {
				unpaired[i] = i
			}
		}
		for _, i := range unpaired {
			if in := g[i]; in.Source == "cycles" {
				if m := cycleMembers(in); len(m) > 1 {
					baseC = append(baseC, cand{findingRef{k, i}, in, m})
				}
			}
		}
	}
	if len(baseC) == 0 {
		return out
	}
	// Smallest superset first, then by identity, so the pairing is deterministic.
	sort.Slice(baseC, func(a, b int) bool {
		if len(baseC[a].members) != len(baseC[b].members) {
			return len(baseC[a].members) < len(baseC[b].members)
		}
		return findingSortKey(baseC[a].in) < findingSortKey(baseC[b].in)
	})

	var baseGraph, curGraph map[string]map[string]bool
	for _, c := range curC {
		for _, b := range baseC {
			if !strictSubset(c.members, b.members) {
				continue
			}
			if baseGraph == nil {
				baseGraph, curGraph = cycleGraph(baseline), cycleGraph(current)
			}
			if addedEdgeAmong(c.members, baseGraph, curGraph) {
				break // the edge test reads the whole graph, so no other superset can pass it
			}
			if out.before == nil {
				out.before = map[findingRef]facts.Insight{}
				out.consumed = map[findingRef]bool{}
			}
			out.before[c.ref] = b.in
			out.consumed[b.ref] = true
			break
		}
	}
	return out
}

// cycleMembers is a cycle finding's whole membership: metrics.members where the
// explainer capped the evidence, else the modules the evidence cites.
func cycleMembers(in facts.Insight) []string {
	var out []string
	switch m := in.Metrics[cycles.MetricMembers].(type) {
	case []string:
		out = append(out, m...)
	case []any:
		for _, v := range m {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	}
	if len(out) == 0 {
		for _, ev := range in.Evidence {
			if e := firstNonEmpty(ev.Fact, ev.Symbol, ev.File); e != "" {
				out = append(out, e)
			}
		}
	}
	return out
}

// strictSubset reports whether every member of small is in big and big has more.
func strictSubset(small, big []string) bool {
	if len(small) >= len(big) {
		return false
	}
	in := make(map[string]bool, len(big))
	for _, m := range big {
		in[m] = true
	}
	for _, m := range small {
		if !in[m] {
			return false
		}
	}
	return true
}

// cycleGraph is the snapshot's cycle graph as an edge set.
func cycleGraph(s *facts.Snapshot) map[string]map[string]bool {
	store := facts.NewStore()
	store.Add(snapFacts(s)...)
	g := cycles.Graph(store)
	out := make(map[string]map[string]bool, len(g))
	for from, tos := range g {
		set := make(map[string]bool, len(tos))
		for _, to := range tos {
			set[to] = true
		}
		out[from] = set
	}
	return out
}

// addedEdgeAmong reports whether the current cycle graph has an edge between two of
// members that the baseline graph did not.
func addedEdgeAmong(members []string, base, cur map[string]map[string]bool) bool {
	in := make(map[string]bool, len(members))
	for _, m := range members {
		in[m] = true
	}
	for _, from := range members {
		for to := range cur[from] {
			if to != from && in[to] && !base[from][to] {
				return true
			}
		}
	}
	return false
}
