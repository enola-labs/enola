package facts

// Reached is one node a reverse walk reached: how many hops from a seed, and the node
// it was reached from (empty for a seed), over which relation. Following Via from a
// node back to a seed is one shortest path, which is how a caller says why the node
// depends on the seeds.
type Reached struct {
	Depth int
	Via   string
	Rel   string
	// ThroughInterface marks a hop from an implementing method to the interface
	// method a caller names: another implementation may be what runs.
	ThroughInterface bool
}

// ReverseReachPaths is the whole reverse reach of seeds, as impact walks it (every
// relation kind, crossing interfaces through dispatch) but with no depth limit and,
// when maxNodes is 0, no node limit, and with one shortest path to every node. It is
// for a caller that must not miss a dependent however far away it is, such as test
// selection: a page of the reach, as impact_analysis shows, would drop the tests
// beyond it. truncated reports a walk cut at maxNodes.
func (g *Graph) ReverseReachPaths(seeds []string, maxNodes int, dispatch map[string][]string) (reach map[string]Reached, truncated bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	type state struct {
		depth            int
		via              uint32
		rel              string
		throughInterface bool
		seed             bool
	}
	seen := make(map[uint32]state)
	var queue []uint32
	for _, s := range seeds {
		for _, id := range g.lookupAll(s) {
			if _, ok := seen[id]; !ok {
				seen[id] = state{seed: true}
				queue = append(queue, id)
			}
		}
	}
	visit := func(from, to uint32, rel string, through bool) bool {
		if _, ok := seen[to]; ok {
			return true
		}
		if maxNodes > 0 && len(seen) >= maxNodes {
			truncated = true
			return false
		}
		seen[to] = state{depth: seen[from].depth + 1, via: from, rel: rel, throughInterface: through}
		queue = append(queue, to)
		return true
	}
	for qi := 0; qi < len(queue) && !truncated; qi++ {
		id := queue[qi]
		tgts, rels := g.adjOf(id, true)
		for i, tid := range tgts {
			if !visit(id, tid, g.relName(rels[i]), false) {
				break
			}
		}
		for _, other := range g.dispatchOf(dispatch, id) {
			if tid, ok := g.lookup(other); ok {
				if !visit(id, tid, RelImplements, true) {
					break
				}
			}
		}
	}
	reach = make(map[string]Reached, len(seen))
	for id, st := range seen {
		r := Reached{Depth: st.depth, Rel: st.rel, ThroughInterface: st.throughInterface}
		if !st.seed {
			r.Via = g.keyOf(st.via)
		}
		reach[g.keyOf(id)] = r
	}
	return reach, truncated
}

// NearestReverse walks the graph in reverse from seeds, as ReverseReachPaths does,
// and stops at the first node match accepts: the nearest, since the walk goes depth
// by depth. It returns that node's key and depth, or false when nothing reachable
// matches. Seeds themselves are not matched. match runs under the graph's read lock,
// so it must not call back into the graph.
func (g *Graph) NearestReverse(seeds []string, dispatch map[string][]string, match func(key string) bool) (string, int, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	depth := make(map[uint32]int)
	var queue []uint32
	for _, s := range seeds {
		for _, id := range g.lookupAll(s) {
			if _, ok := depth[id]; !ok {
				depth[id] = 0
				queue = append(queue, id)
			}
		}
	}
	for qi := 0; qi < len(queue); qi++ {
		id := queue[qi]
		if depth[id] > 0 && match(g.keyOf(id)) {
			return g.keyOf(id), depth[id], true
		}
		next := func(tid uint32) {
			if _, ok := depth[tid]; !ok {
				depth[tid] = depth[id] + 1
				queue = append(queue, tid)
			}
		}
		tgts, _ := g.adjOf(id, true)
		for _, tid := range tgts {
			next(tid)
		}
		for _, other := range g.dispatchOf(dispatch, id) {
			if tid, ok := g.lookup(other); ok {
				next(tid)
			}
		}
	}
	return "", 0, false
}
