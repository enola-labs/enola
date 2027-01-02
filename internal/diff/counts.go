package diff

import (
	"hash/fnv"
	"io"
	"sort"

	"github.com/enola-labs/enola/internal/facts"
)

// Counts is the delta expressed as counts, with no facts attached.
//
// It is what the architecture history's per-revision summary needs: five integers and
// two per-kind tallies. Compute produces the same numbers, but produces them by
// building the whole delta first — every added, removed and changed fact, and both
// sides' edge sets — which for a summary is the entire cost and none of the value.
//
// Measured on a warm dotnet/runtime snapshot before this existed: history recording held
// 647 MiB at the peak, 66% of the live heap, of which 386 MiB was loading the previous
// snapshot into a Store and 261 MiB was Compute's group indexes. On the kernel the same
// two steps account for most of a 3.9 GiB gap between the cold and warm peaks.
//
// The numbers are EXACT — this is a cheaper way to compute the same answer, not an
// estimate of it. TestCounts_MatchesCompute_* grade every field against Compute.
type Counts struct {
	FactsAdded   int
	FactsRemoved int
	FactsChanged int
	// FactsRewritten counts the facts Compute lists in FactsRewritten: code or comment
	// changed, nothing architectural did. Not in TouchedNames, as Compute leaves them
	// out of touchedNames.
	FactsRewritten int
	EdgesAdded     int
	EdgesRemoved   int

	AddedByKind   map[string]int
	RemovedByKind map[string]int

	// TouchedNames is the set of fact names this change added, removed or altered,
	// plus the endpoints of every added or removed edge — the same set Compute
	// derives from the materialised delta, and the input findings attribution needs
	// to tell a real regression from an incidental one.
	//
	// Bounded by the size of the CHANGE, not of the snapshot, which is what makes it
	// affordable here: a warm re-snapshot of an untouched tree produces an empty set
	// and skips the pass that fills it.
	TouchedNames map[string]struct{}

	// ImportsAdded are the added edges that are imports, which ClassifyFindings needs to
	// tell a cycle that only shrank from one a new import holds together. Bounded by the
	// change, like TouchedNames. An edge several facts carry is listed once per fact.
	ImportsAdded []Edge
}

// FactSource yields every fact of one snapshot, once per call to iterate. It is
// called TWICE (see collect), so a source reading a file must re-open it.
type FactSource func(fn func(facts.Fact) error) error

// JSONLSource reads facts from a JSONL stream, re-opening for each pass.
func JSONLSource(open func() (io.ReadCloser, error)) FactSource {
	return func(fn func(facts.Fact) error) error {
		r, err := open()
		if err != nil {
			return err
		}
		defer func() { _ = r.Close() }()
		return facts.ScanJSONL(r, fn)
	}
}

// SliceSource reads facts already in memory.
func SliceSource(ff []facts.Fact) FactSource {
	return func(fn func(facts.Fact) error) error {
		for _, f := range ff {
			if err := fn(f); err != nil {
				return err
			}
		}
		return nil
	}
}

// factRec is one fact reduced to what the counts need: no pointers and no strings, so
// a million of them are one allocation rather than a million.
type factRec struct {
	key   uint64 // hash of factKey — the fact's identity
	props uint64 // hash of the architectural props — what "changed" means
	// rewrite is the hash of rewriteKey, what "rewritten" means. 32 bits because they
	// fit in the padding after props, so a record stays 24 bytes: this array holds one
	// per fact of both snapshots. It is compared only where props are equal, and only
	// for a count.
	rewrite uint32
	kind    uint16 // index into the shared kind table
}

// member is a fact belonging to a group that shares a factKey. These keep the EXACT
// intraGroupOrder string rather than a hash of it, because members are paired
// positionally after sorting by it and a hash sorts in a different order — which
// changes which member pairs with which, and so changes the count of changed facts.
// Measured: on adversarial input, ordering groups by hash disagreed with Compute in
// 3.7% of rounds. Groups are rare, so keeping their strings costs almost nothing.
type member struct {
	ord     string
	props   uint64
	rewrite uint32
	kind    uint16
}

type kindTable struct {
	ids   map[string]uint16
	names []string
}

func newKindTable() *kindTable { return &kindTable{ids: make(map[string]uint16, 16)} }

func (t *kindTable) id(kind string) uint16 {
	if id, ok := t.ids[kind]; ok {
		return id
	}
	id := uint16(len(t.names))
	t.ids[kind] = id
	t.names = append(t.names, kind)
	return id
}

// archHash is the hash of what propsChanged compares: every prop when the fact holds
// none propsChanged sets aside, the architectural ones otherwise. Two facts have one
// archHash exactly when propsChanged says they did not change.
func archHash(f facts.Fact) uint64 {
	if !hasNonArchitectural(f) {
		return hash64(propsJSON(f.AllProps()))
	}
	return hash64(propsJSON(architecturalProps(f)))
}

// rewriteHash is FNV-1a over rewriteKey's fields, written out so it allocates nothing:
// it runs once per fact of both snapshots, and allocation count is what the memory
// ratchet grades.
func rewriteHash(f facts.Fact) uint32 {
	const offset32, prime32 = 2166136261, 16777619
	h := uint32(offset32)
	for _, k := range rewriteProps {
		v := f.PropString(k)
		for i := 0; i < len(v); i++ {
			h ^= uint32(v[i])
			h *= prime32
		}
		h *= prime32 // the separator rewriteKey writes as a NUL byte
	}
	return h
}

func hash64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

// side is one snapshot reduced to counting form.
type side struct {
	flat   []factRec           // one entry per fact, sorted by key after pass 1
	groups map[uint64][]member // only for keys with more than one member, filled in pass 2
	edges  []uint64            // edgeKey hashes, sorted and deduplicated
	kinds  *kindTable
}

// pass1 reduces every fact and collects the edge set. It cannot yet know which facts
// share a key, so it keeps no intraGroupOrder.
func (s *side) pass1(src FactSource) error {
	return src(func(f facts.Fact) error {
		s.flat = append(s.flat, factRec{
			key:     hash64(factKey(f)),
			props:   archHash(f),
			rewrite: rewriteHash(f),
			kind:    s.kinds.id(f.Kind),
		})
		if facts.IsDocument(f) {
			return nil // prose, not coupling: see edgeSet
		}
		for _, r := range f.Relations {
			s.edges = append(s.edges, hash64(edgeKey(Edge{
				Source: f.Name, Kind: r.Kind, Target: r.Target, Repo: f.Repo,
			})))
		}
		return nil
	})
}

// pass2 revisits the source and materialises ordered groups for the given keys only.
// It is skipped entirely when no key on either side has more than one member, which
// is the common case for a repository with no overloads or conditional declarations.
func (s *side) pass2(src FactSource, keys map[uint64]bool) error {
	if len(keys) == 0 {
		return nil
	}
	s.groups = make(map[uint64][]member, len(keys))
	err := src(func(f facts.Fact) error {
		k := hash64(factKey(f))
		if !keys[k] {
			return nil
		}
		s.groups[k] = append(s.groups[k], member{
			ord:     intraGroupOrder(f),
			props:   archHash(f),
			rewrite: rewriteHash(f),
			kind:    s.kinds.id(f.Kind),
		})
		return nil
	})
	if err != nil {
		return err
	}
	for _, g := range s.groups {
		sort.Slice(g, func(i, j int) bool { return g[i].ord < g[j].ord })
	}
	// The grouped keys are now accounted for twice; drop them from the flat run.
	kept := s.flat[:0]
	for _, r := range s.flat {
		if !keys[r.key] {
			kept = append(kept, r)
		}
	}
	s.flat = kept
	return nil
}

// dupKeys reports the keys held by more than one fact. flat must be sorted by key.
func (s *side) dupKeys() map[uint64]bool {
	out := map[uint64]bool{}
	for i := 1; i < len(s.flat); i++ {
		if s.flat[i].key == s.flat[i-1].key {
			out[s.flat[i].key] = true
		}
	}
	return out
}

func sortByKey(recs []factRec) {
	sort.Slice(recs, func(i, j int) bool { return recs[i].key < recs[j].key })
}

// sortDedup sorts hashes ascending and removes duplicates in place, turning a list of
// edge hashes into the SET that edgeSet builds with a map.
func sortDedup(hs []uint64) []uint64 {
	sort.Slice(hs, func(i, j int) bool { return hs[i] < hs[j] })
	out := hs[:0]
	for i, h := range hs {
		if i == 0 || h != hs[i-1] {
			out = append(out, h)
		}
	}
	return out
}

// CountFacts is the general form: any FactSource for the baseline against the current
// facts in memory.
func CountFacts(baseline FactSource, current []facts.Fact) (*Counts, error) {
	return count(baseline, SliceSource(current))
}

func count(baseSrc, curSrc FactSource) (*Counts, error) {
	kinds := newKindTable() // shared, so a kind id means the same on both sides
	base := &side{kinds: kinds}
	cur := &side{kinds: kinds}

	if err := base.pass1(baseSrc); err != nil {
		return nil, err
	}
	if err := cur.pass1(curSrc); err != nil {
		return nil, err
	}
	sortByKey(base.flat)
	sortByKey(cur.flat)

	// A key needs exact ordering if it is shared on EITHER side: a key that is a
	// singleton in the baseline still pairs against member 0 of a current group, and
	// which fact that is depends on the group's order.
	shared := base.dupKeys()
	for k := range cur.dupKeys() {
		shared[k] = true
	}
	if err := base.pass2(baseSrc, shared); err != nil {
		return nil, err
	}
	if err := cur.pass2(curSrc, shared); err != nil {
		return nil, err
	}

	c, d := countSides(base, cur)
	if err := resolveNames(c, d, baseSrc, curSrc); err != nil {
		return nil, err
	}
	return c, nil
}

// movedSet records which identities and edges moved, so the names behind them can be
// resolved in one further pass without keeping a name for every fact. (Named for what
// it holds rather than "delta", which receipt.go already uses for something else.)
type movedSet struct {
	keys  map[uint64]bool
	edges map[uint64]bool
}

func (d *movedSet) empty() bool { return len(d.keys) == 0 && len(d.edges) == 0 }

func countSides(base, cur *side) (*Counts, *movedSet) {
	c := &Counts{AddedByKind: map[string]int{}, RemovedByKind: map[string]int{}}
	d := &movedSet{keys: map[uint64]bool{}, edges: map[uint64]bool{}}

	// Unshared keys: at most one member per side, so a merge-join over the sorted
	// runs settles added, removed and changed without materialising anything.
	i, j := 0, 0
	for i < len(base.flat) && j < len(cur.flat) {
		switch {
		case base.flat[i].key == cur.flat[j].key:
			switch {
			case base.flat[i].props != cur.flat[j].props:
				c.FactsChanged++
				d.keys[cur.flat[j].key] = true
			case base.flat[i].rewrite != cur.flat[j].rewrite:
				c.FactsRewritten++
			}
			i++
			j++
		case base.flat[i].key < cur.flat[j].key:
			c.removed(base, base.flat[i].kind)
			d.keys[base.flat[i].key] = true
			i++
		default:
			c.added(cur, cur.flat[j].kind)
			d.keys[cur.flat[j].key] = true
			j++
		}
	}
	for ; i < len(base.flat); i++ {
		c.removed(base, base.flat[i].kind)
		d.keys[base.flat[i].key] = true
	}
	for ; j < len(cur.flat); j++ {
		c.added(cur, cur.flat[j].kind)
		d.keys[cur.flat[j].key] = true
	}

	// Shared keys: pair positionally in intraGroupOrder, exactly as Compute does.
	for k, cGroup := range cur.groups {
		bGroup := base.groups[k]
		for n, m := range cGroup {
			if n >= len(bGroup) {
				c.added(cur, m.kind)
				d.keys[k] = true
				continue
			}
			switch {
			case bGroup[n].props != m.props:
				c.FactsChanged++
				d.keys[k] = true
			case bGroup[n].rewrite != m.rewrite:
				c.FactsRewritten++
			}
		}
	}
	for k, bGroup := range base.groups {
		for n := len(cur.groups[k]); n < len(bGroup); n++ {
			c.removed(base, bGroup[n].kind)
			d.keys[k] = true
		}
	}

	baseEdges, curEdges := sortDedup(base.edges), sortDedup(cur.edges)
	c.EdgesAdded, c.EdgesRemoved = countSetDelta(baseEdges, curEdges)
	collectSetDelta(baseEdges, curEdges, d.edges)
	return c, d
}

// collectSetDelta records the symmetric difference of two sorted, deduplicated hash
// sets into out.
func collectSetDelta(base, cur []uint64, out map[uint64]bool) {
	i, j := 0, 0
	for i < len(base) && j < len(cur) {
		switch {
		case base[i] == cur[j]:
			i++
			j++
		case base[i] < cur[j]:
			out[base[i]] = true
			i++
		default:
			out[cur[j]] = true
			j++
		}
	}
	for ; i < len(base); i++ {
		out[base[i]] = true
	}
	for ; j < len(cur); j++ {
		out[cur[j]] = true
	}
}

// resolveNames fills TouchedNames and ImportsAdded by revisiting both sources for just
// the identities and edges that moved. factKey embeds the fact's Name, so whichever side
// holds a changed key yields the same name Compute would have taken from the delta. A
// moved edge the current side holds is an added one.
func resolveNames(c *Counts, d *movedSet, baseSrc, curSrc FactSource) error {
	c.TouchedNames = map[string]struct{}{}
	if d.empty() {
		return nil
	}
	add := func(n string) {
		if n != "" {
			c.TouchedNames[n] = struct{}{}
		}
	}
	for i, src := range []FactSource{baseSrc, curSrc} {
		isCurrent := i == 1
		err := src(func(f facts.Fact) error {
			if d.keys[hash64(factKey(f))] {
				add(f.Name)
			}
			if facts.IsDocument(f) {
				return nil
			}
			for _, r := range f.Relations {
				e := Edge{Source: f.Name, Kind: r.Kind, Target: r.Target, Repo: f.Repo}
				if d.edges[hash64(edgeKey(e))] {
					add(f.Name)
					add(r.Target)
					if isCurrent && e.Kind == facts.RelImports {
						c.ImportsAdded = append(c.ImportsAdded, e)
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *Counts) added(s *side, kind uint16) {
	c.FactsAdded++
	c.AddedByKind[s.kinds.names[kind]]++
}

func (c *Counts) removed(s *side, kind uint16) {
	c.FactsRemoved++
	c.RemovedByKind[s.kinds.names[kind]]++
}

// countSetDelta returns |cur \ base| and |base \ cur| over two sorted, deduplicated
// hash sets.
func countSetDelta(base, cur []uint64) (added, removed int) {
	i, j := 0, 0
	for i < len(base) && j < len(cur) {
		switch {
		case base[i] == cur[j]:
			i++
			j++
		case base[i] < cur[j]:
			removed++
			i++
		default:
			added++
			j++
		}
	}
	return added + len(cur) - j, removed + len(base) - i
}

// FindingCounts is the findings half of a summary: how many findings appeared,
// cleared, or moved between two snapshots.
type FindingCounts struct {
	New      int
	Resolved int
	Changed  int
}

// ClassifyFindings counts appeared/cleared/altered findings, given the current facts and
// the counts of the change, which hold the names it touched and the imports it added.
//
// It is the same grouping and the same attribution Compute applies — findings collide
// under one identity and are paired by pairInsightGroup, an appearance only counts as a
// regression if the change touched something the finding cites, and a cycle that only
// lost members is altered. It is separated out so the history summary can reuse it
// without materialising the fact delta that Compute derives those inputs from;
// CountFacts produces them directly.
//
// Changed is narrower than Compute's FindingsChanged: a finding whose display reads the
// same on both sides is left out. CountDisplayedChanges takes the same count from a diff.
func ClassifyFindings(baseline, current []facts.Insight, curFacts []facts.Fact, counts *Counts) FindingCounts {
	var fc FindingCounts
	var appeared, cleared []facts.Insight
	baseFind := groupInsightsByKey(baseline)
	curFind := groupInsightsByKey(current)

	pairings := make(map[string]groupPairing, len(curFind))
	for k, curGroup := range curFind {
		baseGroup := baseFind[k]
		p := pairInsightGroup(baseGroup, curGroup)
		pairings[k] = p
		for i, in := range curGroup {
			if p.curToBase[i] < 0 {
				if findingHasStructuralCause(in, counts.TouchedNames) {
					appeared = append(appeared, in)
				}
				continue
			}
			if (InsightChange{Before: baseGroup[p.curToBase[i]], After: in}).DisplayDiffers() {
				fc.Changed++
			}
		}
	}
	for k, baseGroup := range baseFind {
		p, ok := pairings[k]
		if !ok {
			p = pairInsightGroup(baseGroup, nil)
		}
		for _, i := range p.unpairedBase {
			if findingHasStructuralCause(baseGroup[i], counts.TouchedNames) {
				cleared = append(cleared, baseGroup[i])
			}
		}
	}
	appeared, cleared, shrunk := reconcileShrunkenCycles(appeared, cleared, curFacts, counts.ImportsAdded)
	fc.New = len(appeared)
	fc.Resolved = len(cleared)
	fc.Changed += len(shrunk)
	return fc
}
