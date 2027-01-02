package facts

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Graph provides adjacency-list indexes and traversal operations over a Store.
// It is a derived index rebuilt from the Store's facts after each snapshot generation.
//
// Node names are interned to dense uint32 IDs and the adjacency is held in CSR
// (compressed sparse row) form: one offset array indexed by node ID, plus flat target
// and relation-kind arrays shared by every node. Nothing here is per-node-allocated.
//
// The shape it replaced — two map[string][]Edge plus a map[string][]int fact index —
// cost 854 MiB on the Linux kernel's 1.89M facts: ~1.8M map keys times three,
// ~3.6M separately allocated edge slices, and 5.4M 32-byte Edge structs holding string
// headers. Those slices are also what made the graph ~21 live objects per fact, which
// for a long-running MCP server is a GC scan cost paid on every query, not just once.
type Graph struct {
	mu sync.RWMutex

	facts []Fact // reference to the store's facts (for metadata lookups)

	// Node ID space. Every name a fact declares AND every name an edge targets gets
	// an ID. IDs below declaredNodes were assigned while walking the facts, so they
	// are exactly the names some fact declares; anything at or above it is a dangling
	// edge target with no backing fact.
	ids           map[string]uint32
	names         []string
	declaredNodes uint32

	// A module or symbol name declared in more than one repository is one node per
	// repository: a Rails app's app/models and another app's app/models share a
	// relative path and nothing else. Each such node is keyed in ids by ScopedName,
	// while names keeps the bare name, which is what is displayed. split lists the
	// nodes of each such name, in repository order; scoped holds each node's key.
	split  map[string][]uint32
	scoped map[uint32]string

	// Relation-kind table. The vocabulary is closed and tiny (the RelXxx constants,
	// plus anything an extractor invents), so an ID indexes it instead of repeating
	// the string on all 5.4M edges.
	relKinds []string
	relIDs   map[string]uint16

	// CSR adjacency over node IDs. fwdOff has len(names)+1 entries; the edges of node
	// n are the half-open range [fwdOff[n], fwdOff[n+1]) in fwdTgt/fwdRel. Within a
	// node's range, edges are ordered by the neighbour's name, then the relation's —
	// traversal output, and so every golden file, depends on it. See sortAdjacency.
	fwdOff []uint32
	fwdTgt []uint32
	fwdRel []uint16

	// Reverse adjacency, same layout. revTgt holds the SOURCE of each incoming edge.
	revOff []uint32
	revTgt []uint32
	revRel []uint16

	// Node ID → the indices in facts of every fact declaring that name, also CSR.
	// Only covers IDs below declaredNodes.
	factOff  []uint32
	factIdxs []int32
}

// noNode marks "this fact declares no name" in the per-fact ID scratch array.
const noNode = ^uint32(0)

// graphBuilder accumulates edges as three parallel arrays of IDs during construction
// and lays them out as CSR at the end.
//
// Edges are appended in INSERTION ORDER and that order is preserved through to the
// final layout, because the old map-of-slices appended in the same order and
// traversal walks it. Dedup keeps the FIRST occurrence for the same reason.
type graphBuilder struct {
	g   *Graph
	src []uint32
	tgt []uint32
	rel []uint16

	// families holds, per declared node, the language families of the code that
	// declares it (see codeFamily), for the length of the build.
	families []uint16

	// targets is targetsIn's result buffer.
	targets []uint32

	// declKinds holds, per declared node, the declRoute/declStorage/declCode bits of
	// the facts declaring it, and nonCodeRepos, for a node only route and storage
	// facts declare, the repositories declaring it. Routes and tables are not split
	// per repository, so one node can stand for several.
	declKinds    []uint8
	nonCodeRepos map[uint32][]string
}

// idFor returns the node ID for name, assigning the next one if it is new.
func (b *graphBuilder) idFor(name string) uint32 {
	if id, ok := b.g.ids[name]; ok {
		return id
	}
	id := uint32(len(b.g.names))
	b.g.ids[name] = id
	b.g.names = append(b.g.names, name)
	return id
}

// idForIn returns the node ID name has in repo: its own node when the name is
// declared in several repositories, the shared node otherwise.
func (b *graphBuilder) idForIn(name, repo string, splitNames map[string]bool) uint32 {
	if repo == "" || !splitNames[name] {
		return b.idFor(name)
	}
	key := ScopedName(repo, name)
	if id, ok := b.g.ids[key]; ok {
		return id
	}
	id := uint32(len(b.g.names))
	b.g.ids[key] = id
	b.g.names = append(b.g.names, name)
	b.g.scoped[id] = key
	b.g.split[name] = append(b.g.split[name], id)
	return id
}

// relIDFor returns the ID for a relation kind, assigning the next one if it is new.
func (b *graphBuilder) relIDFor(kind string) uint16 {
	if id, ok := b.g.relIDs[kind]; ok {
		return id
	}
	id := uint16(len(b.g.relKinds))
	b.g.relIDs[kind] = id
	b.g.relKinds = append(b.g.relKinds, kind)
	return id
}

// Edge represents a directed relationship between two facts.
type Edge struct {
	RelKind string // "imports", "calls", "declares", "implements", "depends_on", "has_method", "handled_by"
	Target  string // target fact name (forward) or source fact name (reverse)
}

// TraversalResult holds the output of a graph traversal.
type TraversalResult struct {
	Nodes []TraversalNode `json:"nodes"`
	Edges []TraversalEdge `json:"edges"`
	Stats TraversalStats  `json:"stats"`
}

// TraversalNode is a node visited during traversal.
type TraversalNode struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	File  string `json:"file,omitempty"`
	Line  int    `json:"line,omitempty"`
	Repo  string `json:"repo,omitempty"` // owning repo (multi-repo mode); makes cross-repo dependents legible
	Depth int    `json:"depth"`
	// Unresolved marks a node whose name is the target of an edge but has no
	// backing fact in the store. This happens for inferred call targets that
	// could not be matched to a declared symbol (e.g. interface-method dispatch,
	// or calls into packages that weren't analyzed). The edge is real; the
	// destination symbol just isn't in the graph.
	Unresolved bool `json:"unresolved,omitempty"`
	// Conflated lists the distinct fact kinds sharing this node's name, when more
	// than one does. Graph nodes are keyed by name, so same-named facts merge into
	// one node and their edges are unioned. Kind/File/Repo above describe whichever
	// fact best fits the relation that reached the node; this field admits that the
	// node also stands for others, so a walk through it is not read as more precise
	// than it is.
	Conflated []string `json:"conflated,omitempty"`
	// Declarations lists every symbol declaring this node's name, when more than
	// one does: overloads, the variants of a function under different build tags,
	// a property and a method of the same name. Kind/File/Line above are one of
	// them; the node's edges are those of all of them. Capped at maxDeclarations,
	// with DeclarationsTotal giving the full count when the list is cut.
	Declarations      []Declaration `json:"declarations,omitempty"`
	DeclarationsTotal int           `json:"declarations_total,omitempty"`
	// ThroughInterface marks a node reached across an interface: from a method to
	// the interface method it implements, or back. A call on the interface method
	// may run another implementation, so the hop is possible, not certain.
	ThroughInterface bool `json:"through_interface,omitempty"`
	// ThroughTopic marks a subscriber reached from a topic something published to:
	// a message, not a call.
	ThroughTopic bool `json:"through_topic,omitempty"`
}

// Declaration is one symbol among several sharing a graph node's name.
type Declaration struct {
	SymbolKind string `json:"symbol_kind,omitempty"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Repo       string `json:"repo,omitempty"`
}

// maxDeclarations caps Declarations on one node: a name overloaded thirty times
// says what it needs to in eight.
const maxDeclarations = 8

// TraversalEdge is an edge traversed during traversal.
type TraversalEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
}

// TraversalStats summarizes a traversal.
type TraversalStats struct {
	NodesVisited    int  `json:"nodes_visited"`
	EdgesTraversed  int  `json:"edges_traversed"`
	MaxDepthReached int  `json:"max_depth_reached"`
	Truncated       bool `json:"truncated"`
}

// ImpactResult holds depth-bucketed impact analysis results.
type ImpactResult struct {
	Target          string                  `json:"target"`
	ByDepth         map[int][]TraversalNode `json:"by_depth"`
	Edges           []TraversalEdge         `json:"edges"`
	TotalDependents int                     `json:"total_dependents"` // true count of transitive dependents within max_depth, independent of the max_nodes display cap
	Summary         string                  `json:"summary"`
	Stats           TraversalStats          `json:"stats"`
	Forward         *TraversalResult        `json:"forward_dependencies,omitempty"`
	CrossRepoImpact []string                `json:"cross_repo_impact,omitempty"` // other repos with a dependent on the target
	// Tally counts every dependent within max_depth, by depth, kind, repository and
	// area, whatever max_nodes kept for display: a walk reaching thousands is
	// described whole, not by its first page.
	Tally *ImpactTally `json:"tally,omitempty"`
	// TargetDeclarations lists the symbols sharing the target's name, when more than
	// one does: the dependents are those of all of them.
	TargetDeclarations []Declaration   `json:"target_declarations,omitempty"`
	GoverningIntent    []GoverningPage `json:"governing_intent,omitempty"` // knowledge pages anchored to the target's file
}

// ImpactTally is the whole of an impact walk counted, not listed. An area is a
// repository and the first directory in it: a dbt project, an app, a package root.
type ImpactTally struct {
	ByDepth     map[int]int            `json:"by_depth"`
	ByDepthKind map[int]map[string]int `json:"by_depth_kind"`
	ByKind      map[string]int         `json:"by_kind"`
	ByRepo      map[string]int         `json:"by_repo"`
	ByArea      map[string]int         `json:"by_area"`
	// ByType counts what each dependent is (see impactType); ByAreaType splits an
	// area's count the same way, and TypeNames keeps the first few names of each.
	ByType     map[string]int            `json:"by_type"`
	ByAreaType map[string]map[string]int `json:"by_area_type"`
	TypeNames  map[string][]string       `json:"type_names"`
}

// typeNamesKept bounds TypeNames per type: enough to list a small type whole.
const typeNamesKept = 15

// impactType names what a dependent is, finer than its kind: a dbt model or
// exposure, a Looker view, an Avro record, a notebook, a table and its engine.
func impactType(f *Fact) string {
	lang := f.PropString("language")
	switch f.Kind {
	case KindFileRef:
		if f.PropBool("notebook") {
			return "notebook"
		}
	case KindStorage:
		if e := f.PropString("engine"); e != "" {
			return "storage (" + e + ")"
		}
		if k := f.PropString("storage_kind"); k != "" {
			return "storage (" + k + ")"
		}
	case KindSymbol:
		for _, p := range []string{"dbt_resource", "lookml_kind", "avro_kind"} {
			if v := f.PropString(p); v != "" {
				return lang + " " + v
			}
		}
		if lang == "dbt" {
			return "dbt model"
		}
		if lang != "" {
			if k := f.PropString("symbol_kind"); k != "" {
				return lang + " " + k
			}
			return lang + " symbol"
		}
	}
	return f.Kind
}

// GoverningPage is a knowledge page whose declared anchors cover the file a
// fact lives in — the decision/spec trail governing the code under analysis.
// Relations carry the page's own outgoing edges, resolved against the
// compiled page set, so the trail continues past the first hop: the page
// that governs a file names what it is part of, depends on, or supersedes.
type GoverningPage struct {
	Page      string              `json:"page"`
	Type      string              `json:"type,omitempty"`
	Status    string              `json:"status,omitempty"`
	Relations []GoverningRelation `json:"relations,omitempty"`
}

// GoverningRelation is one outgoing typed edge of a governing page. Target
// type and status join from the target's own page declaration when the
// target compiles; a target outside the compiled set keeps only its path.
type GoverningRelation struct {
	Rel      string `json:"rel"`
	To       string `json:"to"`
	ToType   string `json:"to_type,omitempty"`
	ToStatus string `json:"to_status,omitempty"`
}

// PathResult holds a shortest-path result.
type PathResult struct {
	From  string          `json:"from"`
	To    string          `json:"to"`
	Found bool            `json:"found"`
	Path  []TraversalNode `json:"path,omitempty"`
	Edges []TraversalEdge `json:"edges,omitempty"`
}

// NewGraph builds a Graph from a slice of facts. The graph constructs both forward
// and reverse adjacency lists in a single O(F+R) pass.
//
// For dependency facts (kind="dependency") with "imports" relations, the graph also
// creates synthetic edges from the containing module (derived from the file's directory)
// to the import target. This bridges the structural gap where modules and their
// dependencies are separate facts: module "internal/server" ←→ dependency fact
// "internal/server -> internal/config" → target "internal/config".
//
// A cross-repo Go call target ("github.com/acme/go-auth/adapters.Handler.Login") needs
// no translation: Go facts are named by import path, so it names the library's own
// symbol when that repository is loaded, and stays unresolved when it is not.
func NewGraph(ff []Fact) *Graph { return NewGraphWithAliases(ff, nil) }

// NewGraphWithAliases is NewGraph over a store's target aliases (see
// Store.SetTargetAliases): an edge whose target names no fact but has an alias lands
// on the node of the fact the alias names, for every relation kind, including a
// dependency's import of another repository's package.
func NewGraphWithAliases(ff []Fact, aliases map[string]FactKey) *Graph {
	g := &Graph{
		facts:  ff,
		ids:    make(map[string]uint32, len(ff)),
		relIDs: make(map[string]uint16, 16),
		split:  map[string][]uint32{},
		scoped: map[uint32]string{},
	}
	b := &graphBuilder{g: g}
	splitNames := namesInSeveralRepos(ff)

	// First pass: assign a node ID to every name a fact declares, and collect module
	// names and Go module paths. Doing declared names first is what makes
	// declaredNodes a usable boundary: after this loop, an ID below it is a name some
	// fact declares and an ID at or above it is a dangling edge target.
	moduleNames := make(map[string]bool)
	nameID := make([]uint32, len(ff)) // per-fact node ID, so the next pass needn't re-hash
	for i, f := range ff {
		nameID[i] = noNode
		if f.Name != "" {
			nameID[i] = b.idForIn(f.Name, f.Repo, splitNames)
		}
		if f.Kind == KindModule {
			moduleNames[f.Name] = true
		}
	}
	g.declaredNodes = uint32(len(g.names))
	moduleDirs := NewModuleDirs(ff)
	b.families = nodeFamilies(ff, nameID, g.declaredNodes)
	b.declKinds, b.nonCodeRepos = declaredKinds(ff, nameID, g.declaredNodes)

	// Index which facts declare each node, as CSR. Every fact declaring the name is
	// recorded, not just the first: which one a node means depends on the edge that
	// reaches it, and that is not known until traversal time. Each node's list is then
	// put in the order sortDeclaringFacts defines.
	g.factOff = make([]uint32, g.declaredNodes+1)
	for _, id := range nameID {
		if id != noNode {
			g.factOff[id+1]++
		}
	}
	for i := uint32(0); i < g.declaredNodes; i++ {
		g.factOff[i+1] += g.factOff[i]
	}
	g.factIdxs = make([]int32, g.factOff[g.declaredNodes])
	fillPos := make([]uint32, g.declaredNodes)
	copy(fillPos, g.factOff[:g.declaredNodes])
	for i, id := range nameID {
		if id != noNode {
			g.factIdxs[fillPos[id]] = int32(i)
			fillPos[id]++
		}
	}
	sortDeclaringFacts(g.factOff, g.factIdxs, ff)

	// Second pass: build adjacency lists. A document stays a node, so it can still be
	// looked up, but takes no edge: its links and headings are prose about the code,
	// not dependencies of it (see IsDocument).
	for fi, f := range ff {
		if IsDocument(f) {
			continue
		}
		src := b.srcID(nameID[fi], f.Name)
		fam := codeFamily(&f)
		for _, rel := range f.Relations {
			if rel.Kind == RelRequests {
				// A call site and the route it requests usually share a name, so in a
				// name-keyed graph the edge is a self-loop, or one joining two clients'
				// same-named routes. Its target is the server route's fact, which only
				// target_id names; the service's depends_on is the edge to follow.
				continue
			}
			target, repo := rel.Target, f.Repo
			if !g.declares(target) {
				if k, ok := aliases[target]; ok && g.declares(k.Name) {
					target, repo = k.Name, k.Repo
				}
			}
			for _, tid := range b.targetsIn(target, repo) {
				if b.otherFamily(fam, tid) && !boundAcross(&f, rel.Target) || b.callToClientPath(&f, rel, tid) || b.callIntoOtherRepo(&f, rel, tid) {
					continue
				}
				b.addEdgeID(src, rel.Kind, tid)
			}
		}

		// For dependency facts with imports, also create module→target edges
		// so that traversing from a module follows through to its imports.
		// The target is resolved to the nearest ancestor that is a known module,
		// handling cases where import paths point to files within a module directory
		// (e.g., "src/types/tournament" resolves to module "src/types").
		if f.Kind == KindDependency && f.File != "" {
			modName := dependencyModule(f, moduleNames, moduleDirs)
			if moduleNames[modName] {
				for _, rel := range f.Relations {
					if rel.Kind == RelImports {
						target, repo := moduleOfImport(f, rel.Target, moduleNames), f.Repo
						if k, ok := aliases[rel.Target]; ok && target == "" && k.Kind == KindModule {
							target, repo = k.Name, k.Repo
						}
						if target != "" && (target != modName || repo != f.Repo) {
							src := b.idForIn(modName, f.Repo, splitNames)
							for _, tid := range b.targetsIn(target, repo) {
								if tid != src {
									b.addEdgeID(src, RelImports, tid)
								}
							}
						}
					}
				}
			}
		}
	}

	// Third pass: synthesize "has_method" edges linking an owner type symbol
	// (struct/interface/class/type) to its method symbols. Extractors emit a
	// method as a sibling fact named "<owner>.<method>" or, for a Ruby instance
	// method, "<owner>#<method>", with no edge back to the owner, so forward
	// traversal from a type would otherwise surface none of its methods (and
	// transitively none of their calls). This is language-agnostic: any fact named
	// "<knownType>#<member>" or "<knownType>.<member>" gets wired to its owner, and
	// methodOwner tries both because a "#" is not always the separator.
	for _, f := range ff {
		if f.Kind != KindSymbol {
			continue
		}
		sk, _ := f.PropAny("symbol_kind").(string)
		if sk != SymbolMethod && sk != SymbolFunc && sk != SymbolGetter {
			continue
		}
		if owner := g.methodOwner(f.Name); owner != "" {
			b.addEdgeID(b.idForIn(owner, f.Repo, splitNames), RelHasMethod, b.idForIn(f.Name, f.Repo, splitNames))
		}
	}

	b.finish()
	return g
}

// srcID resolves the source node of a fact's edges. A fact with no name still gets a
// node — the map-based graph created a forward[""] bucket for it, and silently dropping
// those edges would change the graph rather than tidy it.
func (b *graphBuilder) srcID(id uint32, name string) uint32 {
	if id != noNode {
		return id
	}
	return b.idFor(name)
}

// addEdgeID records one directed edge to a resolved target. Duplicates are tolerated
// here and removed in finish, which is cheaper than the map of concatenated
// "source\x00kind\x00target" keys this replaced: on the Linux kernel that map held
// 5.4M freshly built strings, all of them garbage the moment construction ended.
func (b *graphBuilder) addEdgeID(src uint32, relKind string, tgt uint32) {
	b.src = append(b.src, src)
	b.tgt = append(b.tgt, tgt)
	b.rel = append(b.rel, b.relIDFor(relKind))
}

// targetsIn resolves an edge target named from repo. A name declared in several
// repositories is that repository's own node when repo declares it. Named from a
// repository that does not, it could be any of them, so the edge reaches each.
//
// The result is the builder's scratch buffer, valid until the next call: it is read
// once per edge, and a fresh slice per edge was an allocation per relation.
func (b *graphBuilder) targetsIn(target, repo string) []uint32 {
	nodes := b.g.split[target]
	if len(nodes) == 0 {
		b.targets = append(b.targets[:0], b.idFor(target))
		return b.targets
	}
	if repo != "" {
		if id, ok := b.g.ids[ScopedName(repo, target)]; ok {
			b.targets = append(b.targets[:0], id)
			return b.targets
		}
	}
	if id, ok := b.g.ids[target]; ok {
		b.targets = append(append(b.targets[:0], id), nodes...)
		return b.targets
	}
	return nodes
}

// declares reports whether some fact declares this name — the CSR equivalent of the
// old `_, exists := g.factIdx[name]` test. Only IDs below declaredNodes qualify:
// anything above was minted for an edge target that nothing declares.
func (g *Graph) declares(name string) bool {
	id, ok := g.lookup(name)
	return ok && id < g.declaredNodes
}

// finish deduplicates the accumulated edges and lays them out as CSR.
func (b *graphBuilder) finish() {
	g := b.g
	n := uint32(len(g.names))

	keep := b.dedup(n)
	if keep < len(b.src) {
		// Compact in place, preserving insertion order.
		w := 0
		for i := range b.src {
			if b.src[i] == noNode {
				continue // marked as a duplicate by dedup
			}
			b.src[w], b.tgt[w], b.rel[w] = b.src[i], b.tgt[i], b.rel[i]
			w++
		}
		b.src, b.tgt, b.rel = b.src[:w], b.tgt[:w], b.rel[:w]
	}

	g.fwdOff, g.fwdTgt, g.fwdRel = buildCSR(b.src, b.tgt, b.rel, n)
	g.revOff, g.revTgt, g.revRel = buildCSR(b.tgt, b.src, b.rel, n)
	sortAdjacency(g.fwdOff, g.fwdTgt, g.fwdRel, g.names, g.relKinds)
	sortAdjacency(g.revOff, g.revTgt, g.revRel, g.names, g.relKinds)
}

// dedup marks duplicate (source, relation, target) triples by setting their source to
// noNode, and returns how many edges survive. The FIRST occurrence of a triple is the
// one kept, matching the old edgeSeen map.
//
// Duplicates can only occur within one source's edges, so grouping by source bounds
// every comparison to a single node's fan-out — which is 2.9 on average even on the
// Linux kernel, where a global structure would need 5.4M entries.
func (b *graphBuilder) dedup(n uint32) int {
	e := len(b.src)
	if e == 0 {
		return 0
	}

	off, order := groupBy(b.src, n)
	dropped := 0
	var seen map[uint64]struct{}
	for s := uint32(0); s < n; s++ {
		run := order[off[s]:off[s+1]]
		if len(run) < 2 {
			continue
		}
		if len(run) <= dedupScanLimit {
			// Pairwise for small fan-outs: no allocation, and the run is short
			// enough that the quadratic term is smaller than a map's constant.
			for i := 1; i < len(run); i++ {
				for j := 0; j < i; j++ {
					if b.src[run[j]] == noNode {
						continue // already dropped; not a valid comparison partner
					}
					if b.tgt[run[i]] == b.tgt[run[j]] && b.rel[run[i]] == b.rel[run[j]] {
						b.src[run[i]] = noNode
						dropped++
						break
					}
				}
			}
			continue
		}
		if seen == nil {
			seen = make(map[uint64]struct{}, len(run))
		} else {
			clear(seen)
		}
		for _, ei := range run {
			k := uint64(b.tgt[ei])<<16 | uint64(b.rel[ei])
			if _, dup := seen[k]; dup {
				b.src[ei] = noNode
				dropped++
				continue
			}
			seen[k] = struct{}{}
		}
	}
	return e - dropped
}

// dedupScanLimit is the fan-out below which pairwise comparison beats a hash set.
const dedupScanLimit = 16

// groupBy counting-sorts edge indices by key, returning CSR offsets and the indices
// grouped under them. It is STABLE — within a group, indices stay in ascending order,
// which is what preserves insertion order in the final adjacency.
func groupBy(key []uint32, n uint32) (off, order []uint32) {
	off = make([]uint32, n+1)
	for _, k := range key {
		if k != noNode {
			off[k+1]++
		}
	}
	for i := uint32(0); i < n; i++ {
		off[i+1] += off[i]
	}
	order = make([]uint32, off[n])
	pos := make([]uint32, n)
	copy(pos, off[:n])
	for i, k := range key {
		if k == noNode {
			continue
		}
		order[pos[k]] = uint32(i)
		pos[k]++
	}
	return off, order
}

// buildCSR lays out edges keyed by `from`, storing `to` and `rel` in the flat arrays.
// Forward and reverse adjacency are the same call with the two ends swapped.
func buildCSR(from, to []uint32, rel []uint16, n uint32) (off, tgt []uint32, kinds []uint16) {
	off, order := groupBy(from, n)
	tgt = make([]uint32, len(order))
	kinds = make([]uint16, len(order))
	for i, ei := range order {
		tgt[i] = to[ei]
		kinds[i] = rel[ei]
	}
	return off, tgt, kinds
}

// remapFacts follows the store's facts to new positions: inv[old] is where the fact
// at old now sits in ff. The declaring facts of a node are sorted again, as their last
// tiebreak is the index.
func (g *Graph) remapFacts(ff []Fact, inv []int32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.facts = ff
	for i, x := range g.factIdxs {
		g.factIdxs[i] = inv[x]
	}
	sortDeclaringFacts(g.factOff, g.factIdxs, ff)
}

// sortDeclaringFacts orders the facts declaring each node by repo, file, line and
// kind. Where several facts of one kind share a name (a Ruby module reopened in
// forty files) the first of them is the one a traversal reports the node as, and in
// fact-index order that was whichever the store held first, so a node's file and
// line changed with how the graph was loaded.
func sortDeclaringFacts(off []uint32, idxs []int32, ff []Fact) {
	for n := 0; n+1 < len(off); n++ {
		own := idxs[off[n]:off[n+1]]
		if len(own) < 2 {
			continue
		}
		slices.SortFunc(own, func(a, b int32) int {
			fa, fb := &ff[a], &ff[b]
			return cmp.Or(
				cmp.Compare(fa.Repo, fb.Repo),
				cmp.Compare(fa.File, fb.File),
				cmp.Compare(fa.Line, fb.Line),
				cmp.Compare(fa.Kind, fb.Kind),
				cmp.Compare(a, b),
			)
		})
	}
}

// sortAdjacency orders every node's edges by neighbour name, then relation name.
//
// Left as built, a node's edges sit in the order its facts sit in the store, and
// that is not one order: extractors emit in map-iteration order, and a store read
// back from facts.jsonl is in file order. A walk visits neighbours in this order
// and stops at a node cap, so the same question listed different dependents after
// a generate, after a restore, and from one generate to the next. IDs and relation
// IDs are handed out in store order too, which is why the names are compared.
//
// A (neighbour, relation) pair is unique within a node once dedup has run, so the
// order is total.
func sortAdjacency(off, tgt []uint32, kinds []uint16, names, relKinds []string) {
	s := adjacencySorter{names: names, relKinds: relKinds}
	for n := 0; n+1 < len(off); n++ {
		lo, hi := off[n], off[n+1]
		if hi-lo < 2 {
			continue
		}
		s.tgt, s.kinds = tgt[lo:hi], kinds[lo:hi]
		sort.Sort(&s)
	}
}

// adjacencySorter sorts one node's slice of the two parallel CSR arrays in place.
type adjacencySorter struct {
	tgt             []uint32
	kinds           []uint16
	names, relKinds []string
}

func (s *adjacencySorter) Len() int { return len(s.tgt) }

func (s *adjacencySorter) Swap(i, j int) {
	s.tgt[i], s.tgt[j] = s.tgt[j], s.tgt[i]
	s.kinds[i], s.kinds[j] = s.kinds[j], s.kinds[i]
}

func (s *adjacencySorter) Less(i, j int) bool {
	if s.tgt[i] != s.tgt[j] {
		return s.names[s.tgt[i]] < s.names[s.tgt[j]]
	}
	return s.relKinds[s.kinds[i]] < s.relKinds[s.kinds[j]]
}

// lookup resolves a node name to its ID. A name with no node is not in the graph at
// all — neither declared by a fact nor targeted by an edge.
func (g *Graph) lookup(name string) (uint32, bool) {
	if id, ok := g.ids[name]; ok {
		return id, true
	}
	if nodes := g.split[name]; len(nodes) > 0 {
		return nodes[0], true
	}
	return 0, false
}

// lookupAll returns every node name stands for: the one node of a name, or each
// repository's node of a name declared in several, which a walk seeded from the bare
// name starts at all of.
func (g *Graph) lookupAll(name string) []uint32 {
	nodes := g.split[name]
	id, ok := g.ids[name]
	switch {
	case len(nodes) == 0 && ok:
		return []uint32{id}
	case ok:
		return append([]uint32{id}, nodes...)
	}
	return nodes
}

// keyOf is the name that looks node id up again: its scoped name when it is one
// repository's node of a shared name, its name otherwise.
func (g *Graph) keyOf(id uint32) string {
	if k, ok := g.scoped[id]; ok {
		return k
	}
	return g.names[id]
}

// adjOf returns node id's edges as parallel target/relation-ID slices, sub-slices of
// the flat CSR arrays. They alias the graph's storage and must not be modified.
func (g *Graph) adjOf(id uint32, reverse bool) ([]uint32, []uint16) {
	off, tgt, rel := g.fwdOff, g.fwdTgt, g.fwdRel
	if reverse {
		off, tgt, rel = g.revOff, g.revTgt, g.revRel
	}
	if id >= uint32(len(off)-1) {
		return nil, nil
	}
	lo, hi := off[id], off[id+1]
	return tgt[lo:hi], rel[lo:hi]
}

// degreeOf returns how many edges node id has in the given direction, without
// materializing them.
func (g *Graph) degreeOf(id uint32, reverse bool) int {
	off := g.fwdOff
	if reverse {
		off = g.revOff
	}
	if id >= uint32(len(off)-1) {
		return 0
	}
	return int(off[id+1] - off[id])
}

// relName maps a relation-kind ID back to its string.
func (g *Graph) relName(id uint16) string {
	if int(id) >= len(g.relKinds) {
		return ""
	}
	return g.relKinds[id]
}

// factIdxsOf returns the indices in g.facts of every fact declaring node id.
func (g *Graph) factIdxsOf(id uint32) []int32 {
	if id >= g.declaredNodes {
		return nil
	}
	return g.factIdxs[g.factOff[id]:g.factOff[id+1]]
}

// MethodOwner returns the type that declares the method name, by the rule the graph
// uses to wire has_method edges (methodOwner below), or "" when no declared type
// owns it. A reader that needs a method's class asks here rather than splitting the
// name on one language's separator.
func (g *Graph) MethodOwner(name string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.methodOwner(name)
}

// methodOwner returns the owner type name for a method fact name of the form
// "<owner>.<method>", "<owner>#<method>" or "<owner>::<method>", but only when <owner> is itself a
// known symbol fact whose symbol_kind is a type (struct/interface/class/type).
// Returns "" otherwise.
//
// Ruby names an instance method "Analytics::GoogleTagManager#render?" and a
// singleton method "Analytics::GoogleTagManager.configure", so "#" is tried
// first: where it does separate a method from its owner, a "." after it could
// only be part of the method's own name.
//
// It falls back to the last "." because "#" is not always a separator, and the
// two languages that put one elsewhere both reach this function. Rust escapes a
// keyword identifier as "r#async", so a method fact is named "src.Reader.r#async"
// and the "#"-split owner is "src.Reader.r". Every directory-prefixed name —
// TypeScript, Python, Kotlin, Swift, Java — carries a "#" in a directory name
// down into every symbol beneath it, so one directory named "v1#legacy" would
// otherwise unwire that whole subtree. In both the "#"-derived owner names
// nothing the graph declares, and the last "." is the real separator; the type
// guard below is what makes trying the second candidate safe, since an owner no
// fact declares as a type yields no edge either way.
func (g *Graph) methodOwner(name string) string {
	if hash := strings.LastIndex(name, "#"); hash > 0 {
		if owner := g.declaredTypeNamed(name[:hash]); owner != "" {
			return owner
		}
	}
	if dot := strings.LastIndex(name, "."); dot > 0 {
		if owner := g.declaredTypeNamed(name[:dot]); owner != "" {
			return owner
		}
	}
	// PHP and C++ name a method "Namespace\\Class::method". "::" also separates
	// the segments of a Ruby or Rust path, where what precedes the last one is a
	// module, so it is tried last and under the same guard: an owner no fact
	// declares as a type yields no edge.
	if scope := strings.LastIndex(name, "::"); scope > 0 {
		return g.declaredTypeNamed(name[:scope])
	}
	return ""
}

// declaredTypeNamed returns name when a symbol fact declares it with a type
// symbol_kind (struct/interface/class/type), and "" otherwise.
func (g *Graph) declaredTypeNamed(name string) string {
	// A method's owner is a symbol, so resolve with that context rather than the
	// bare name — a type sharing a name with a module must still find the type.
	idx, ok := g.factIndexFor(name, RelHasMethod)
	if !ok {
		return ""
	}
	of := g.facts[idx]
	if of.Kind != KindSymbol {
		return ""
	}
	switch sk, _ := of.PropAny("symbol_kind").(string); sk {
	case SymbolStruct, SymbolInterface, SymbolClass, SymbolType:
		return name
	}
	return ""
}

// Traverse performs a BFS traversal from the given start node.
// direction is "forward" or "reverse".
// relKinds filters to specific relation types (nil = all).
// nodeKinds filters result nodes to specific fact kinds (nil = all).
// maxDepth limits traversal depth (0 = use default 5).
// maxNodes limits total returned nodes (0 = use default 100).
func (g *Graph) Traverse(start, direction string, relKinds, nodeKinds []string, maxDepth, maxNodes int) TraversalResult {
	return g.traverseFrom([]string{start}, direction, relKinds, nodeKinds, maxDepth, maxNodes, nil, false, nil, nil)
}

// TraverseFrom performs a BFS traversal seeded at every name in starts (see
// Traverse for the parameters). Use with RollupSeeds so a reverse traversal of a
// type also covers its methods and constructor — otherwise callers that reference
// the type only through its methods are missed (the bug impact_analysis avoids).
func (g *Graph) TraverseFrom(starts []string, direction string, relKinds, nodeKinds []string, maxDepth, maxNodes int) TraversalResult {
	return g.traverseFrom(starts, direction, relKinds, nodeKinds, maxDepth, maxNodes, nil, false, nil, nil)
}

// TraverseDispatching is TraverseFrom that also crosses interfaces. dispatch maps
// a method to the methods a call may move it to: for a reverse walk, an
// implementing method to the interface methods it implements, so the callers of
// the interface are reached; for a forward walk, an interface method to its
// implementations. Each such hop is an implements edge, oriented from the
// implementation to the interface, and the node it reaches is marked
// ThroughInterface. It is taken only when relKinds is empty or admits calls or
// implements. A forward walk also crosses topics (see topicwalk.go).
func (g *Graph) TraverseDispatching(starts []string, direction string, relKinds, nodeKinds []string, maxDepth, maxNodes int, dispatch map[string][]string) TraversalResult {
	return g.traverseFrom(starts, direction, relKinds, nodeKinds, maxDepth, maxNodes, dispatch, true, nil, nil)
}

// dispatchOf is the dispatch entry of node id: the one under its name, and, when it
// is one repository's node of a name several declare, the one under its scoped key,
// which holds the hops of that repository alone.
func (g *Graph) dispatchOf(dispatch map[string][]string, id uint32) []string {
	out := dispatch[g.names[id]]
	if k, ok := g.scoped[id]; ok {
		if own := dispatch[k]; len(own) > 0 {
			out = append(out[:len(out):len(out)], own...)
		}
	}
	return out
}

// RollupSeeds returns name plus, when name is a type symbol
// (struct/class/interface/type), its methods (via has_method edges) and its
// constructor (New<Type> in the same package). For any other node it returns just
// name. This is the seed set reverse traversal needs to find everything that
// references the entity through any of its members.
func (g *Graph) RollupSeeds(name string) []string {
	return g.impactSeeds(name)
}

// traverseFrom is the multi-source BFS underlying Traverse. Every name in starts
// is seeded at depth 0 (deduplicated), so a logical entity spread across several
// fact nodes — e.g. a type plus its methods and constructor — can be traversed as
// one origin. Single-source callers pass a one-element slice. A start in reached is
// walked from like the others and listed at the depth given there. The walk from a start
// that direct holds true for crosses no interface.
func (g *Graph) traverseFrom(starts []string, direction string, relKinds, nodeKinds []string, maxDepth, maxNodes int, dispatch map[string][]string, crossTopics bool, reached map[uint32]seedReach, direct map[uint32]bool) TraversalResult {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if maxDepth <= 0 {
		maxDepth = 5
	}
	if maxDepth > 20 {
		maxDepth = 20
	}
	if maxNodes <= 0 {
		maxNodes = 100
	}
	if maxNodes > 500 {
		maxNodes = 500
	}

	reverse := direction == "reverse"

	relSet := g.relIDSet(relKinds)
	kindSet := toSet(nodeKinds)
	if !dispatchAllowed(relKinds) {
		dispatch = nil
	}

	var result TraversalResult
	// Keyed by node ID rather than name: same asymptotics, but hashing a uint32
	// instead of a string, and no key strings retained for the walk's duration.
	// True while only direct walks have reached the node.
	visited := make(map[uint32]bool)

	type queueItem struct {
		id     uint32
		depth  int
		direct bool
		again  bool // a direct walk reached it before, and records its edges
	}

	// Seed every start node at depth 0. A start name with no node at all still
	// produces a node in the result — an unresolved one — because callers ask about
	// names that may not be in the graph and an empty answer would not say so.
	var queue []queueItem
	var startIDs []uint32
	for _, start := range starts {
		startIDs = append(startIDs, g.lookupAll(start)...)
	}
	lineage := !reverse && g.lineageStart(startIDs)
	dependsOn, hasDependsOn := g.relIDs[RelDependsOn]
	if !hasDependsOn {
		dependsOn = noRel
	}
	publishes, crosses := noRel, false
	if crossTopics && !reverse {
		publishes, crosses = g.topicCrossing(relSet)
	}
	crossed := make(map[uint32]struct{}) // topics the walk went on from
	cross := func(topic uint32, depth int) {
		if _, done := crossed[topic]; !done {
			crossed[topic] = struct{}{}
			queue = append(queue, queueItem{id: topic | pastTopic, depth: depth})
		}
	}
	truncated := false
	maxDepthReached := 0
	for _, start := range starts {
		ids := g.lookupAll(start)
		if len(ids) == 0 {
			result.Nodes = append(result.Nodes, TraversalNode{Name: start, Depth: 0, Unresolved: true})
			continue
		}
		for _, id := range ids {
			if _, seen := visited[id]; seen {
				continue
			}
			visited[id] = direct[id]
			queue = append(queue, queueItem{id: id, depth: 0, direct: direct[id]})
			at, isDependent := reached[id]
			maxDepthReached = max(maxDepthReached, at.depth)
			if isDependent && len(result.Nodes) >= maxNodes {
				truncated = true
			} else {
				node := g.nodeForID(id, at.depth, "")
				node.ThroughInterface = at.throughInterface
				result.Nodes = append(result.Nodes, node)
			}
			if crosses && len(g.topicSubscribers(id)) > 0 {
				cross(id, 0)
			}
		}
	}

	// subscription records one subscribes edge, which the walk may meet from both ends:
	// going past the topic, and leaving the subscriber.
	recorded := make(map[[2]uint32]struct{})
	subscription := func(subscriber, topic uint32) {
		edge := [2]uint32{subscriber, topic}
		if _, done := recorded[edge]; done {
			return
		}
		recorded[edge] = struct{}{}
		result.Stats.EdgesTraversed++
		result.Edges = append(result.Edges, TraversalEdge{Source: g.names[subscriber], Target: g.names[topic], Kind: RelSubscribes})
	}

	// ended holds the node contracts a topic led to. The walk stops at each, and one it
	// also reaches by an edge is walked on from without being listed twice.
	ended := make(map[uint32]struct{})

	var item queueItem // the one the walk is going on from

	// visit enqueues a node reached over one edge, unless already seen, and
	// records it in the result.
	visit := func(state uint32, newDepth int, relKind string, throughInterface, throughTopic bool) {
		tid := nodeOf(state)
		if onlyDirect, seen := visited[tid]; seen {
			if onlyDirect && !item.direct {
				visited[tid] = false
				queue = append(queue, queueItem{id: tid, depth: newDepth, again: true})
			}
			return
		}
		_, listed := ended[tid]
		if state != tid {
			if listed {
				return
			}
			ended[tid] = struct{}{}
		} else {
			visited[tid] = item.direct
			if listed {
				queue = append(queue, queueItem{id: tid, depth: newDepth})
				return
			}
		}
		if newDepth > maxDepthReached {
			maxDepthReached = newDepth
		}

		node := g.nodeForID(tid, newDepth, relKind)
		node.ThroughInterface = throughInterface
		node.ThroughTopic = throughTopic

		// Apply node kind filter
		if kindSet != nil {
			if _, ok := kindSet[node.Kind]; !ok {
				// Still traverse through this node but don't include it in results
				queue = append(queue, queueItem{id: state, depth: newDepth, direct: item.direct})
				return
			}
		}

		if len(result.Nodes) >= maxNodes {
			// Still traverse through this node but don't include it in
			// results — same contract as the node-kind filter above.
			// maxNodes bounds the returned set, not the walk: dropping the
			// node from the queue would hide everything reachable only
			// through it and make NodesVisited/MaxDepthReached describe the
			// truncated walk rather than the graph. Nodes already appended
			// are unaffected, so the returned set stays the BFS-order prefix
			// of an uncapped traversal.
			truncated = true
			queue = append(queue, queueItem{id: state, depth: newDepth, direct: item.direct})
			return
		}

		result.Nodes = append(result.Nodes, node)
		queue = append(queue, queueItem{id: state, depth: newDepth, direct: item.direct})
	}

	// Use an index pointer instead of re-slicing to avoid keeping the full
	// backing array alive for the duration of traversal.
	for qi := 0; qi < len(queue); qi++ {
		item = queue[qi]

		if item.depth >= maxDepth {
			continue
		}
		if topic := nodeOf(item.id); topic != item.id {
			if _, isTopic := crossed[topic]; !isTopic {
				continue // a node contract: the walk ends there
			}
			for _, sub := range g.topicSubscribers(topic) {
				subscription(nodeOf(sub), topic)
				visit(sub, item.depth+1, "", false, true)
			}
			continue
		}
		throughStorage := !reverse && item.depth > 0 && g.storageOnly(item.id)
		if throughStorage && !lineage {
			continue
		}

		tgts, rels := g.adjOf(item.id, reverse)
		for i, tid := range tgts {
			relID := rels[i]
			if throughStorage && relID != dependsOn {
				continue
			}
			if relSet != nil {
				if _, ok := relSet[relID]; !ok {
					continue
				}
			}
			relKind := g.relName(relID)
			if item.again {
				visit(tid, item.depth+1, relKind, false, false)
				continue
			}

			// Record the edge
			if crosses && relKind == RelSubscribes {
				subscription(item.id, tid)
				visit(tid, item.depth+1, relKind, false, false)
				continue
			}
			result.Stats.EdgesTraversed++
			if reverse {
				result.Edges = append(result.Edges, TraversalEdge{
					Source: g.names[tid],
					Target: g.names[item.id],
					Kind:   relKind,
				})
			} else {
				result.Edges = append(result.Edges, TraversalEdge{
					Source: g.names[item.id],
					Target: g.names[tid],
					Kind:   relKind,
				})
			}

			visit(tid, item.depth+1, relKind, false, false)
			if crosses && relID == publishes {
				cross(tid, item.depth+1)
			}
		}

		if item.direct {
			continue
		}
		for _, other := range g.dispatchOf(dispatch, item.id) {
			tid, ok := g.lookup(other)
			if !ok {
				continue
			}
			impl, iface := g.names[item.id], g.names[tid]
			if !reverse {
				impl, iface = other, g.names[item.id]
			}
			result.Stats.EdgesTraversed++
			result.Edges = append(result.Edges, TraversalEdge{Source: impl, Target: iface, Kind: RelImplements})
			visit(tid, item.depth+1, RelImplements, true, false)
		}
	}

	result.Stats.NodesVisited = len(visited)
	for id := range ended {
		if _, also := visited[id]; !also {
			result.Stats.NodesVisited++
		}
	}
	result.Stats.MaxDepthReached = maxDepthReached
	result.Stats.Truncated = truncated

	// Edges are recorded for every relation walked, but the max_nodes cap and the
	// node-kind filter can exclude some destinations from result.Nodes. Drop edges
	// that reference an excluded node so the returned graph is self-consistent
	// (every edge endpoint appears in Nodes). Only needed when something was
	// excluded; otherwise every visited node is already in Nodes.
	if truncated || kindSet != nil {
		inSet := make(map[string]bool, len(result.Nodes))
		for _, n := range result.Nodes {
			inSet[n.Name] = true
		}
		kept := result.Edges[:0]
		for _, e := range result.Edges {
			if inSet[e.Source] && inSet[e.Target] {
				kept = append(kept, e)
			}
		}
		result.Edges = kept
	}

	return result
}

// FindPath finds the shortest path between two nodes using BFS. It crosses a topic
// from what publishes it to what subscribes (see topicwalk.go); the subscriber is
// marked ThroughTopic and the edge written as it is, subscriber to topic.
// relKinds filters to specific relation types (nil = all).
// maxDepth limits search depth (0 = use default 10).
func (g *Graph) FindPath(from, to string, relKinds []string, maxDepth int) PathResult {
	return g.findPath(from, to, relKinds, maxDepth, nil)
}

// FindPathDispatching is FindPath that also crosses interfaces: dispatch maps an
// interface method to the implementations a call on it may run, and the walk goes
// on from the interface method to each. Such a hop is an implemented_by edge, and
// the node it reaches is marked ThroughInterface. It is taken only when relKinds is
// empty or admits calls or implemented_by.
func (g *Graph) FindPathDispatching(from, to string, relKinds []string, maxDepth int, dispatch map[string][]string) PathResult {
	return g.findPath(from, to, relKinds, maxDepth, dispatch)
}

// dispatchAllowed reports whether a relation filter admits an interface hop.
func dispatchAllowed(relKinds []string) bool {
	return len(relKinds) == 0 || slices.Contains(relKinds, RelCalls) ||
		slices.Contains(relKinds, RelImplements) || slices.Contains(relKinds, RelImplementedBy)
}

func (g *Graph) findPath(from, to string, relKinds []string, maxDepth int, dispatch map[string][]string) PathResult {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if maxDepth <= 0 {
		maxDepth = 10
	}
	if maxDepth > 20 {
		maxDepth = 20
	}

	// Trivial case: same node
	if from == to {
		return PathResult{
			From:  from,
			To:    to,
			Found: true,
			Path:  []TraversalNode{g.nodeFor(from, 0, "")},
		}
	}

	relSet := g.relIDSet(relKinds)
	if !dispatchAllowed(relKinds) {
		dispatch = nil
	}

	// A name declared in several repositories is a node in each: the path may start,
	// or end, at any of them.
	fromIDs, toIDs := g.lookupAll(from), g.lookupAll(to)
	if len(fromIDs) == 0 || len(toIDs) == 0 {
		// One of the endpoints is not in the graph at all, so no path can exist.
		return PathResult{From: from, To: to, Found: false}
	}

	type queueItem struct {
		id    uint32
		depth int
	}

	visited := make(map[uint32]struct{})
	parent := make(map[uint32]uint32)    // child → parent
	parentRel := make(map[uint32]uint16) // child → relation kind of the edge from parent
	viaIface := make(map[uint32]bool)    // child reached across an interface, not an edge

	isTo := make(map[uint32]bool, len(toIDs))
	for _, id := range toIDs {
		isTo[id] = true
	}
	var queue []queueItem
	publishes, crosses := g.topicCrossing(relSet)
	for _, id := range fromIDs {
		visited[id] = struct{}{}
		queue = append(queue, queueItem{id: id, depth: 0})
		if crosses && len(g.topicSubscribers(id)) > 0 {
			visited[id|pastTopic] = struct{}{}
			queue = append(queue, queueItem{id: id | pastTopic, depth: 0})
		}
	}
	lineage := g.lineageStart(fromIDs)
	dependsOn, hasDependsOn := g.relIDs[RelDependsOn]
	if !hasDependsOn {
		dependsOn = noRel
	}
	toID := uint32(0)

	found := false
	// Use an index pointer to avoid keeping the full backing array alive.
	for qi := 0; qi < len(queue) && !found; qi++ {
		item := queue[qi]

		if item.depth >= maxDepth {
			continue
		}
		if topic := nodeOf(item.id); topic != item.id {
			for _, sub := range g.topicSubscribers(topic) {
				if _, seen := visited[sub]; seen {
					continue
				}
				visited[sub] = struct{}{}
				parent[sub] = item.id
				if isTo[nodeOf(sub)] {
					found, toID = true, sub
					break
				}
				if sub == nodeOf(sub) {
					queue = append(queue, queueItem{id: sub, depth: item.depth + 1})
				}
			}
			continue
		}
		throughStorage := item.depth > 0 && g.storageOnly(item.id)
		if throughStorage && !lineage {
			continue // see storageOnly
		}

		tgts, rels := g.adjOf(item.id, false)
		for i, tid := range tgts {
			if throughStorage && rels[i] != dependsOn {
				continue
			}
			if relSet != nil {
				if _, ok := relSet[rels[i]]; !ok {
					continue
				}
			}
			if past := tid | pastTopic; crosses && rels[i] == publishes {
				if _, seen := visited[past]; !seen {
					visited[past] = struct{}{}
					parent[past] = item.id
					parentRel[past] = publishes
					queue = append(queue, queueItem{id: past, depth: item.depth + 1})
				}
			}
			if _, seen := visited[tid]; seen {
				continue
			}
			visited[tid] = struct{}{}
			parent[tid] = item.id
			parentRel[tid] = rels[i]

			if isTo[tid] {
				found, toID = true, tid
				break
			}
			queue = append(queue, queueItem{id: tid, depth: item.depth + 1})
		}
		for _, impl := range g.dispatchOf(dispatch, item.id) {
			if found {
				break
			}
			tid, ok := g.lookup(impl)
			if !ok {
				continue
			}
			if _, seen := visited[tid]; seen {
				continue
			}
			visited[tid] = struct{}{}
			parent[tid] = item.id
			viaIface[tid] = true
			if isTo[tid] {
				found, toID = true, tid
				break
			}
			queue = append(queue, queueItem{id: tid, depth: item.depth + 1})
		}
	}

	result := PathResult{From: from, To: to, Found: found}
	if !found {
		return result
	}

	// Reconstruct path
	var path []uint32
	cur := toID
	for {
		path = append(path, cur)
		p, ok := parent[cur]
		if !ok {
			break
		}
		cur = p
	}

	// Reverse to get from → to order
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}

	g.writePath(&result, path, parentRel, viaIface)
	return result
}

// writePath fills a found result's nodes and edges from the path's walk states, each
// later hop identified by the relation that reached it, as an implemented_by hop
// across an interface, or as the subscription that took it past a topic.
func (g *Graph) writePath(result *PathResult, path []uint32, parentRel map[uint32]uint16, viaIface map[uint32]bool) {
	for i, state := range path {
		id := nodeOf(state)
		if i == 0 {
			// The origin has no incoming edge.
			result.Path = append(result.Path, g.nodeForID(id, i, ""))
			continue
		}
		prev := nodeOf(path[i-1])
		edge := TraversalEdge{Source: g.names[prev], Target: g.names[id], Kind: g.relName(parentRel[state])}
		reachedBy := edge.Kind
		switch {
		case path[i-1] != prev:
			edge = TraversalEdge{Source: g.names[id], Target: g.names[prev], Kind: RelSubscribes}
			reachedBy = ""
		case viaIface[state]:
			edge.Kind, reachedBy = RelImplementedBy, RelImplementedBy
		}
		node := g.nodeForID(id, i, reachedBy)
		node.ThroughInterface = viaIface[state]
		node.ThroughTopic = path[i-1] != prev
		result.Path = append(result.Path, node)
		result.Edges = append(result.Edges, edge)
	}
}

// SetPathResult is the shortest path between two sets of nodes. From and To
// name the nodes the path actually joins; a name asked for that the graph
// does not hold is listed rather than dropped, since a set that silently lost
// a member answers a smaller question than the one asked.
type SetPathResult struct {
	PathResult
	UnresolvedFrom []string `json:"unresolved_from,omitempty"`
	UnresolvedTo   []string `json:"unresolved_to,omitempty"`
}

// FindPathBetween finds the shortest path from any node in froms to any node in
// tos with one breadth-first search seeded at every source, over the same
// relation filter and depth clamp as FindPath. Each target is expanded by
// RollupSeeds, as find_path expands a single target, so a path ending at one of
// a type's methods reaches the type. Sources are seeded in name order and each
// node's neighbours are visited in name order, so among equally short paths the
// first one in that order is returned and a rerun returns the same one. Names
// are exact node names; nothing is resolved by substring.
func (g *Graph) FindPathBetween(froms, tos []string, relKinds []string, maxDepth int) SetPathResult {
	return g.findPathBetween(froms, tos, relKinds, maxDepth, nil)
}

// FindPathBetweenDispatching is FindPathBetween crossing interfaces, as
// FindPathDispatching does.
func (g *Graph) FindPathBetweenDispatching(froms, tos []string, relKinds []string, maxDepth int, dispatch map[string][]string) SetPathResult {
	return g.findPathBetween(froms, tos, relKinds, maxDepth, dispatch)
}

func (g *Graph) findPathBetween(froms, tos []string, relKinds []string, maxDepth int, dispatch map[string][]string) SetPathResult {
	if !dispatchAllowed(relKinds) {
		dispatch = nil
	}
	// RollupSeeds takes the read lock itself, so the targets are expanded before
	// this walk takes it.
	var held, unresolvedTo []string
	g.mu.RLock()
	for _, to := range sortedUnique(tos) {
		if _, ok := g.lookup(to); ok {
			held = append(held, to)
		} else {
			unresolvedTo = append(unresolvedTo, to)
		}
	}
	g.mu.RUnlock()
	targets := map[string]bool{}
	for _, to := range held {
		for _, seed := range g.RollupSeeds(to) {
			targets[seed] = true
		}
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	if maxDepth <= 0 {
		maxDepth = 10
	}
	if maxDepth > 20 {
		maxDepth = 20
	}

	result := SetPathResult{UnresolvedTo: unresolvedTo}
	var sources []uint32
	seeded := map[uint32]bool{}
	var unresolvedFrom []string
	for _, from := range sortedUnique(froms) {
		ids := g.lookupAll(from)
		if len(ids) == 0 {
			unresolvedFrom = append(unresolvedFrom, from)
			continue
		}
		for _, id := range ids {
			if !seeded[id] {
				seeded[id] = true
				sources = append(sources, id)
			}
		}
	}
	result.UnresolvedFrom = unresolvedFrom
	targetIDs := map[uint32]bool{}
	for name := range targets {
		for _, id := range g.lookupAll(name) {
			targetIDs[id] = true
		}
	}
	if len(sources) == 0 || len(targetIDs) == 0 {
		return result
	}

	for _, id := range sources {
		if targetIDs[id] {
			result.From, result.To, result.Found = g.names[id], g.names[id], true
			result.Path = []TraversalNode{g.nodeForID(id, 0, "")}
			return result
		}
	}

	type queueItem struct {
		id    uint32
		depth int
	}
	visited := make(map[uint32]struct{}, len(sources))
	parent := make(map[uint32]uint32)
	parentRel := make(map[uint32]uint16)
	viaIface := make(map[uint32]bool)
	lineage := g.lineageStart(sources)
	dependsOn, hasDependsOn := g.relIDs[RelDependsOn]
	if !hasDependsOn {
		dependsOn = noRel
	}
	queue := make([]queueItem, 0, len(sources))
	relSet := g.relIDSet(relKinds)
	publishes, crosses := g.topicCrossing(relSet)
	for _, id := range sources {
		visited[id] = struct{}{}
		queue = append(queue, queueItem{id: id})
		if crosses && len(g.topicSubscribers(id)) > 0 {
			past := id | pastTopic
			visited[past], seeded[past] = struct{}{}, true
			queue = append(queue, queueItem{id: past})
		}
	}
	reached, found := uint32(0), false
	for qi := 0; qi < len(queue) && !found; qi++ {
		item := queue[qi]
		if item.depth >= maxDepth {
			continue
		}
		if topic := nodeOf(item.id); topic != item.id {
			for _, sub := range g.topicSubscribers(topic) {
				if _, seen := visited[sub]; seen {
					continue
				}
				visited[sub] = struct{}{}
				parent[sub] = item.id
				if targetIDs[nodeOf(sub)] {
					reached, found = sub, true
					break
				}
				if sub == nodeOf(sub) {
					queue = append(queue, queueItem{id: sub, depth: item.depth + 1})
				}
			}
			continue
		}
		throughStorage := item.depth > 0 && g.storageOnly(item.id)
		if throughStorage && !lineage {
			continue // see storageOnly
		}
		tgts, rels := g.adjOf(item.id, false)
		// The adjacency is already in neighbour-name order (sortAdjacency), so
		// walking it as stored is the order the breadth-first tie-break needs.
		for i, tid := range tgts {
			if throughStorage && rels[i] != dependsOn {
				continue
			}
			if relSet != nil {
				if _, ok := relSet[rels[i]]; !ok {
					continue
				}
			}
			if past := tid | pastTopic; crosses && rels[i] == publishes {
				if _, seen := visited[past]; !seen {
					visited[past] = struct{}{}
					parent[past] = item.id
					parentRel[past] = publishes
					queue = append(queue, queueItem{id: past, depth: item.depth + 1})
				}
			}
			if _, seen := visited[tid]; seen {
				continue
			}
			visited[tid] = struct{}{}
			parent[tid] = item.id
			parentRel[tid] = rels[i]
			if targetIDs[tid] {
				reached, found = tid, true
				break
			}
			queue = append(queue, queueItem{id: tid, depth: item.depth + 1})
		}
		for _, impl := range g.dispatchOf(dispatch, item.id) {
			if found {
				break
			}
			tid, ok := g.lookup(impl)
			if !ok {
				continue
			}
			if _, seen := visited[tid]; seen {
				continue
			}
			visited[tid] = struct{}{}
			parent[tid] = item.id
			viaIface[tid] = true
			if targetIDs[tid] {
				reached, found = tid, true
				break
			}
			queue = append(queue, queueItem{id: tid, depth: item.depth + 1})
		}
	}
	if !found {
		return result
	}

	path := []uint32{reached}
	for cur := reached; !seeded[cur]; cur = parent[cur] {
		path = append(path, parent[cur])
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	result.From, result.To, result.Found = g.names[nodeOf(path[0])], g.names[nodeOf(reached)], true
	g.writePath(&result.PathResult, path, parentRel, viaIface)
	return result
}

// sortedUnique returns names sorted with repeats removed, a fresh slice.
func sortedUnique(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := append([]string(nil), names...)
	sort.Strings(out)
	kept := out[:1]
	for _, n := range out[1:] {
		if n != kept[len(kept)-1] {
			kept = append(kept, n)
		}
	}
	return kept
}

// ImpactSet computes the transitive set of nodes affected by changing the target.
// It performs a reverse BFS and groups results by depth.
// If includeForward is true, it also includes what the target depends on.
func (g *Graph) ImpactSet(target string, maxDepth, maxNodes int, includeForward bool) ImpactResult {
	return g.ImpactSetDispatching(target, maxDepth, maxNodes, includeForward, nil)
}

// ImpactSetDispatching is ImpactSet that also crosses interfaces: dispatch maps an
// implementing method to the interface methods it implements, so a call made
// through the interface counts as a dependent of the implementation it may run.
func (g *Graph) ImpactSetDispatching(target string, maxDepth, maxNodes int, includeForward bool, dispatch map[string][]string) ImpactResult {
	// Reverse traversal: who depends on target? When the target is a type, seed
	// from its methods (via has_method) and constructor too, so callers that
	// reference the type through those — not the bare type node — are included.
	return g.impactFrom(target, g.impactSeeds(target), []string{target}, nil, nil, maxDepth, maxNodes, includeForward, dispatch)
}

// ImpactSetOf is ImpactSet for a target that is several nodes at once and no node
// itself: a source file, given as the names it declares. Each is expanded as a
// target of its own would be, so a type declared there brings its methods along.
// Dependents among the names themselves are not dependents of the file.
func (g *Graph) ImpactSetOf(target string, names []string, maxDepth, maxNodes int, includeForward bool) ImpactResult {
	return g.ImpactSetOfDispatching(target, names, maxDepth, maxNodes, includeForward, nil)
}

// ImpactSetOfDispatching is ImpactSetOf that also crosses interfaces, as
// ImpactSetDispatching does.
func (g *Graph) ImpactSetOfDispatching(target string, names []string, maxDepth, maxNodes int, includeForward bool, dispatch map[string][]string) ImpactResult {
	seeds := g.impactSeedsOf(names)
	if len(seeds) == 0 {
		seeds = []string{target}
	}
	return g.impactFrom(target, seeds, seeds, nil, nil, maxDepth, maxNodes, includeForward, dispatch)
}

// ImpactUnionDispatching is the union of what ImpactSetOfDispatching finds for each
// group of names, a dependent of several counted once. A name of one group that
// depends on another group is a dependent of that one, so it is counted too. direct says,
// per group, that its walk crosses no interface.
func (g *Graph) ImpactUnionDispatching(target string, groups [][]string, direct []bool, maxDepth, maxNodes int, includeForward bool, dispatch map[string][]string) ImpactResult {
	seedGroups := make([][]string, len(groups))
	for i, names := range groups {
		seedGroups[i] = g.impactSeedsOf(names)
	}
	seeds := g.impactSeedsOf(slices.Concat(groups...))
	return g.impactFrom(target, seeds, seeds, seedGroups, direct, maxDepth, maxNodes, includeForward, dispatch)
}

// impactSeedsOf is the impactSeeds of every name, each seed once.
func (g *Graph) impactSeedsOf(names []string) []string {
	seen := make(map[string]struct{}, len(names))
	var seeds []string
	for _, name := range names {
		for _, seed := range g.impactSeeds(name) {
			if _, dup := seen[seed]; !dup {
				seen[seed] = struct{}{}
				seeds = append(seeds, seed)
			}
		}
	}
	return seeds
}

// seedReach is how another group's walk reached a seed.
type seedReach struct {
	depth            int
	throughInterface bool
}

// reachAcross walks back from each group of seeds alone. reached holds the seeds of one
// group that depend on another, at the least depth they do; repos the repositories with
// a dependent of a seed in another repository; directSeeds every seed, true for one that
// only direct groups have.
func (g *Graph) reachAcross(groups [][]string, direct []bool, maxDepth int, dispatch map[string][]string) (reached map[uint32]seedReach, repos map[string]bool, directSeeds map[uint32]bool) {
	homes := make([]string, len(groups))
	for i, group := range groups {
		homes[i] = g.repoOf(group[0])
	}

	g.mu.RLock()
	defer g.mu.RUnlock()
	reached, repos, directSeeds = map[uint32]seedReach{}, map[string]bool{}, map[uint32]bool{}
	for i, group := range groups {
		for _, seed := range group {
			for _, id := range g.lookupAll(seed) {
				onlyDirect, seen := directSeeds[id]
				directSeeds[id] = direct[i] && (onlyDirect || !seen)
			}
		}
	}

	for i, group := range groups {
		hops := dispatch
		if direct[i] {
			hops = nil
		}
		own := map[uint32]bool{}
		byRepo := map[string][]uint32{}
		for _, seed := range group {
			for _, id := range g.lookupAll(seed) {
				if own[id] {
					continue
				}
				own[id] = true
				home := homes[i]
				if idx, ok := g.factIndexForID(id, ""); ok {
					home = g.facts[idx].Repo
				}
				byRepo[home] = append(byRepo[home], id)
			}
		}
		// One walk per repository the group has seeds in: a dependent is in another
		// repository or not by the seed it depends on.
		for home, queue := range byRepo {
			depth := map[uint32]int{}
			for _, id := range queue {
				depth[id] = 0
			}
			visit := func(id uint32, d int, throughInterface bool) {
				if _, seen := depth[id]; seen {
					return
				}
				depth[id] = d
				queue = append(queue, id)
				if own[id] {
					return
				}
				_, isSeed := directSeeds[id]
				if prev, ok := reached[id]; isSeed && (!ok || d < prev.depth || d == prev.depth && !throughInterface) {
					reached[id] = seedReach{depth: d, throughInterface: throughInterface}
				}
				if idx, ok := g.factIndexForID(id, ""); ok {
					if repo := g.facts[idx].Repo; repo != "" && repo != home {
						repos[repo] = true
					}
				}
			}
			for qi := 0; qi < len(queue); qi++ {
				id := queue[qi]
				d := depth[id] + 1
				if d > maxDepth {
					break
				}
				tgts, _ := g.adjOf(id, true)
				for _, tid := range tgts {
					visit(tid, d, false)
				}
				for _, other := range g.dispatchOf(hops, id) {
					if tid, ok := g.lookup(other); ok {
						visit(tid, d, true)
					}
				}
			}
		}
	}
	return reached, repos, directSeeds
}

// impactFrom walks back from seeds, and forward from forwardFrom when asked to. groups
// splits the seeds by target when there are several, and is nil for one, as direct is.
func (g *Graph) impactFrom(target string, seeds, forwardFrom []string, groups [][]string, direct []bool, maxDepth, maxNodes int, includeForward bool, dispatch map[string][]string) ImpactResult {
	if maxDepth <= 0 {
		maxDepth = 3
	}
	if maxDepth > 10 {
		maxDepth = 10
	}
	if maxNodes <= 0 {
		maxNodes = 200
	}
	if maxNodes > 500 {
		maxNodes = 500
	}

	reached, repoSet, directSeeds := g.reachAcross(groups, direct, maxDepth, dispatch)
	rev := g.traverseFrom(seeds, "reverse", nil, nil, maxDepth, maxNodes, dispatch, false, reached, directSeeds)

	// max_nodes caps rev.Nodes, so len(rev.Nodes) is not the dependent count.
	// (The cap bounds the returned set only — the BFS itself walks the full
	// reachable set, so rev.Stats.NodesVisited/MaxDepthReached do describe the
	// graph.) Count with a cheap count-only pass that excludes the seeds
	// themselves, so the summary is accurate even when the display is truncated.
	totalDependents, tally := g.reachableTally(seeds, reached, directSeeds, maxDepth, dispatch)

	result := ImpactResult{
		Target:          target,
		ByDepth:         make(map[int][]TraversalNode),
		Edges:           rev.Edges,
		TotalDependents: totalDependents,
		Stats:           rev.Stats,
		Tally:           tally,
	}
	if id, ok := g.lookup(target); ok {
		result.TargetDeclarations, _ = g.declarationsOf(id)
	}

	// Bucket nodes by depth (skip depth 0, which holds the target entity's own
	// seed nodes) and roll up which other repos contain a dependent.
	for _, n := range rev.Nodes {
		if n.Depth > 0 {
			result.ByDepth[n.Depth] = append(result.ByDepth[n.Depth], n)
		}
	}
	// Every repository with a dependent, not only those among the nodes listed. For
	// several targets reachAcross has them: each target has a repository of its own.
	if len(groups) == 0 {
		targetRepo := g.repoOf(seeds[0])
		for repo := range tally.ByRepo {
			if repo != "" && repo != targetRepo {
				repoSet[repo] = true
			}
		}
	}
	if len(repoSet) > 0 {
		repos := make([]string, 0, len(repoSet))
		for r := range repoSet {
			repos = append(repos, r)
		}
		sort.Strings(repos)
		result.CrossRepoImpact = repos
	}

	// Build summary
	result.Summary = g.buildImpactSummary(result.ByDepth, tally, totalDependents)
	if len(result.CrossRepoImpact) > 0 {
		result.Summary += " — spans repos: " + strings.Join(result.CrossRepoImpact, ", ")
	}

	result.GoverningIntent = g.GoverningIntent(target)
	if n := len(result.GoverningIntent); n > 0 {
		result.Summary += fmt.Sprintf(" — governed by %d intent page(s)", n)
	}

	// Optionally include forward dependencies
	if includeForward {
		fwd := g.TraverseFrom(forwardFrom, "forward", nil, nil, maxDepth, maxNodes)
		result.Forward = &fwd
	}

	return result
}

// GoverningIntent reports the knowledge pages whose declared anchors cover
// the file the named fact lives in — exactly (a file anchor) or as a
// directory prefix. This is the reverse of the anchor declaration: the page
// pins itself to code, and the traversal answers "which decisions govern
// this code?" for any node under analysis. Page type and status join from
// the page's own declaration when it carries one.
func (g *Graph) GoverningIntent(target string) []GoverningPage {
	g.mu.RLock()
	defer g.mu.RUnlock()
	idx, ok := g.factIndexFor(target, "")
	if !ok {
		return nil
	}
	f := g.facts[idx]
	if f.File == "" || f.Repo == "" {
		return nil
	}
	return g.governingForFile(f.Repo, f.File)
}

// GoverningIntentForFile answers the same reverse query for a file named
// directly — repo label plus the file in either the label-prefixed or
// repo-relative form — without resolving a fact first.
func (g *Graph) GoverningIntentForFile(repo, file string) []GoverningPage {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if repo == "" || file == "" {
		return nil
	}
	return g.governingForFile(repo, file)
}

// governingForFile joins the file against every declared anchor of its repo
// and resolves the matching pages with their declarations and outgoing
// relations. Caller holds g.mu.
func (g *Graph) governingForFile(repo, file string) []GoverningPage {
	// Join in both the label-prefixed and repo-relative file forms, same as
	// every intent join — a single trimmed form mis-fires when a real path
	// starts with the repo's own name.
	forms := []string{file}
	if trimmed := strings.TrimPrefix(file, repo+"/"); trimmed != file {
		forms = append(forms, trimmed)
	}
	pages := map[string]bool{}
	pageInfo := map[string]*Fact{}
	pageByForm := map[string]*Fact{}
	relations := map[string][]*Fact{}
	for i := range g.facts {
		af := &g.facts[i]
		if af.Kind != KindIntent {
			continue
		}
		switch af.PropString("intent_kind") {
		case "anchor":
			if af.PropString("intent_owner") != repo {
				continue
			}
			path := af.PropString("path")
			if path == "" {
				continue
			}
			for _, form := range forms {
				if path == form || strings.HasPrefix(form, path+"/") {
					pages[af.File] = true
					break
				}
			}
		case "page":
			pageInfo[af.File] = af
			pageByForm[af.Repo+"\x00"+af.File] = af
			pageByForm[af.Repo+"\x00"+af.IdentityFile()] = af
		case "relation":
			relations[af.Repo+"\x00"+af.File] = append(relations[af.Repo+"\x00"+af.File], af)
		}
	}
	if len(pages) == 0 {
		return nil
	}
	out := make([]GoverningPage, 0, len(pages))
	for page := range pages {
		gp := GoverningPage{Page: page}
		var pageRepo string
		if pf, ok := pageInfo[page]; ok {
			gp.Type = pf.PropString("page_type")
			gp.Status = pf.PropString("status")
			pageRepo = pf.Repo
		}
		for _, rf := range relations[pageRepo+"\x00"+page] {
			gr := GoverningRelation{Rel: rf.PropString("rel"), To: rf.PropString("to")}
			if tf, ok := pageByForm[rf.Repo+"\x00"+gr.To]; ok {
				gr.ToType = tf.PropString("page_type")
				gr.ToStatus = tf.PropString("status")
			}
			gp.Relations = append(gp.Relations, gr)
		}
		sort.Slice(gp.Relations, func(i, j int) bool {
			if gp.Relations[i].Rel != gp.Relations[j].Rel {
				return gp.Relations[i].Rel < gp.Relations[j].Rel
			}
			return gp.Relations[i].To < gp.Relations[j].To
		})
		out = append(out, gp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Page < out[j].Page })
	return out
}

// AnchorCoverage is one declared anchor of a page joined against the
// measured graph — the forward half of the reverse query: what code does
// this page govern, and does the graph actually measure it.
type AnchorCoverage struct {
	Repo          string `json:"repo"`
	Path          string `json:"path"`
	MeasuredFiles int    `json:"measured_files"`
	MeasuredFacts int    `json:"measured_facts"`
}

// GovernedByPage resolves a compiled page — by label-prefixed or
// repo-relative path — and reports every anchor it declares with the
// measured coverage under it. The bool reports whether the page compiles at
// all, so a caller can keep "no such page" and "a page anchored to nothing"
// apart.
func (g *Graph) GovernedByPage(page string) ([]AnchorCoverage, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var pageFile string
	for i := range g.facts {
		pf := &g.facts[i]
		if pf.Kind != KindIntent || pf.PropString("intent_kind") != "page" {
			continue
		}
		if pf.File == page || pf.IdentityFile() == page {
			pageFile = pf.File
			break
		}
	}
	if pageFile == "" {
		return nil, false
	}
	var anchors []*Fact
	for i := range g.facts {
		af := &g.facts[i]
		if af.Kind == KindIntent && af.PropString("intent_kind") == "anchor" && af.File == pageFile {
			anchors = append(anchors, af)
		}
	}
	out := make([]AnchorCoverage, len(anchors))
	files := make([]map[string]bool, len(anchors))
	for i, af := range anchors {
		out[i] = AnchorCoverage{Repo: af.PropString("intent_owner"), Path: af.PropString("path")}
		files[i] = map[string]bool{}
	}
	for i := range g.facts {
		mf := &g.facts[i]
		if mf.Kind == KindIntent || mf.Repo == "" || mf.File == "" {
			continue
		}
		forms := []string{mf.File}
		if mf.RepoPrefixed {
			forms = append(forms, mf.IdentityFile())
		}
		for a := range out {
			if out[a].Repo != mf.Repo {
				continue
			}
			for _, form := range forms {
				if out[a].Path == form || strings.HasPrefix(form, out[a].Path+"/") {
					out[a].MeasuredFacts++
					files[a][mf.File] = true
					break
				}
			}
		}
	}
	for a := range out {
		out[a].MeasuredFiles = len(files[a])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Path < out[j].Path
	})
	return out, true
}

// HasCompiledPages reports whether any knowledge page compiles into this
// graph at all — the counterparty question a reverse-query surface must
// answer before rendering an empty result, so "no knowledge layer loaded"
// and "asked, nothing governs this file" never look the same.
func (g *Graph) HasCompiledPages() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for i := range g.facts {
		if g.facts[i].Kind == KindIntent && g.facts[i].PropString("intent_kind") == "page" {
			return true
		}
	}
	return false
}

// repoOf returns the repo label of the fact named name, or "" if absent.
func (g *Graph) repoOf(name string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if idx, ok := g.factIndexFor(name, ""); ok {
		return g.facts[idx].Repo
	}
	return ""
}

// impactSeeds returns the set of fact names that together represent the target
// entity for impact analysis. For a type symbol (struct/class/interface/type)
// this is the type plus its methods (via has_method edges) and its constructor
// (the New<Type> function in the same package, when present), so reverse
// traversal finds callers that reference the type through any of them. For any
// other target it is just the target itself.
func (g *Graph) impactSeeds(target string) []string {
	g.mu.RLock()
	defer g.mu.RUnlock()

	seeds := []string{target}
	// A name declared in several repositories is a type in each that declares it: each
	// node brings its own methods.
	for _, id := range g.lookupAll(target) {
		seeds = append(seeds, g.memberSeeds(id)...)
	}
	// Constructor: "<pkg>.New<Type>" in the same package, when it exists.
	repo, name := SplitScoped(target)
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		ctor := name[:dot+1] + "New" + name[dot+1:]
		if repo != "" {
			ctor = ScopedName(repo, ctor)
		}
		if g.declares(ctor) {
			seeds = append(seeds, ctor)
		}
	}
	return seeds
}

// memberSeeds returns the methods of node id when it is a type symbol, by the keys
// that look them up again.
func (g *Graph) memberSeeds(id uint32) []string {
	// Seed expansion only applies to type symbols, so resolve with symbol context:
	// a type sharing a name with a module or service must still expand its methods.
	idx, ok := g.factIndexForID(id, RelHasMethod)
	if !ok || g.facts[idx].Kind != KindSymbol {
		return nil
	}
	switch sk, _ := g.facts[idx].PropAny("symbol_kind").(string); sk {
	case SymbolStruct, SymbolClass, SymbolInterface, SymbolType:
	default:
		return nil
	}
	// Methods: has_method edges point from the type to each of its methods. A member
	// projected from a mixin is the mixin's node, shared by every includer, so its
	// callers are not this type's: seeding from it would report every other includer.
	projected, _ := g.facts[idx].PropAny(PropMixinMembers).(map[string]any)
	var seeds []string
	tgts, rels := g.adjOf(id, false)
	for i, tid := range tgts {
		if g.relName(rels[i]) != RelHasMethod {
			continue
		}
		if _, mixedIn := projected[g.names[tid]]; mixedIn {
			continue
		}
		seeds = append(seeds, g.keyOf(tid))
	}
	return seeds
}

// moduleOfImport is the module an import of target by dependency fact f lands in. A
// Go import names one package exactly: an import of a package the snapshot does not
// hold (one under a directory named vendor, which is not indexed) is no import of its
// parent directory, and climbing to it drew a cycle Go would not compile. Other
// languages import files and directories within a module, so they climb.
func moduleOfImport(f Fact, target string, moduleNames map[string]bool) string {
	if f.PropString("language") == "go" {
		if moduleNames[target] {
			return target
		}
		return ""
	}
	return resolveToModule(target, moduleNames)
}

// resolveToModule finds the closest matching module for a target by trying
// the target itself, then walking up parent directories until a match is found.
func resolveToModule(target string, moduleNames map[string]bool) string {
	cur := target
	for {
		if moduleNames[cur] {
			return cur
		}
		parent := fileDirectory(cur)
		if parent == cur || parent == "." {
			break
		}
		cur = parent
	}
	return ""
}

// dependencyModule is the module a dependency fact is declared in: its file's
// directory. In a multi-repo snapshot a file carries its repository's label
// ("app/data/api/X.kt") and a module name does not ("data/api"), so a directory that
// names no module is tried again without the label. A single repository's files carry
// no label, so a top directory sharing the repository's name is never stripped.
func dependencyModule(f Fact, moduleNames map[string]bool, dirs ModuleDirs) string {
	dir := fileDirectory(f.File)
	if n := dirs.Name(f.Repo, dir); n != "" {
		return n
	}
	if moduleNames[dir] || f.Repo == "" {
		return dir
	}
	if f.RepoPrefixed {
		d := fileDirectory(f.IdentityFile())
		if n := dirs.Name(f.Repo, d); n != "" {
			return n
		}
		if moduleNames[d] {
			return d
		}
	}
	return dir
}

func fileDirectory(file string) string {
	if i := strings.LastIndex(file, "/"); i >= 0 {
		return file[:i]
	}
	return "."
}

// ReverseFacts returns all facts that have a relation targeting targetName.
// When relKind is non-empty only edges of that kind are considered.
// It uses the reverse adjacency index (O(1) lookup) instead of scanning all facts.
//
// Several facts can share a source node: a route path a service serves and the same
// path it calls on another service are one node. The facts returned are those whose
// own relations carry the edge, so a handler's route is the served one and not the
// call beside it; only where none of them records it is one chosen by kind.
func (g *Graph) ReverseFacts(targetName, relKind string) []Fact {
	g.mu.RLock()
	defer g.mu.RUnlock()

	var result []Fact
	// A bare name declared in several repositories answers for each node of it.
	for _, id := range g.lookupAll(targetName) {
		srcs, rels := g.adjOf(id, true)
		seen := make(map[uint32]struct{}, len(srcs))
		for i, sid := range srcs {
			rk := g.relName(rels[i])
			if relKind != "" && rk != relKind {
				continue
			}
			if _, already := seen[sid]; already {
				continue
			}
			seen[sid] = struct{}{}
			if carriers := g.factsCarrying(sid, rk, id); len(carriers) > 0 {
				for _, idx := range carriers {
					result = append(result, g.facts[idx])
				}
				continue
			}
			if idx, ok := g.factIndexForID(sid, rk); ok {
				result = append(result, g.facts[idx])
			}
		}
	}
	return result
}

// resolvesTo reports whether a relation target named from repo lands on node id, by
// the rule the build resolved it with (see graphBuilder.targetsIn).
func (g *Graph) resolvesTo(target, repo string, id uint32) bool {
	nodes := g.split[target]
	if len(nodes) == 0 {
		tid, ok := g.ids[target]
		return ok && tid == id
	}
	if repo != "" {
		if tid, ok := g.ids[ScopedName(repo, target)]; ok {
			return tid == id
		}
	}
	if slices.Contains(nodes, id) {
		return true
	}
	tid, ok := g.ids[target]
	return ok && tid == id
}

// factsCarrying returns, when several facts declare node src, the indices of those
// whose own relations include one of kind relKind to node target. nil when src has
// one fact, or none of its facts records the edge (it came from elsewhere).
func (g *Graph) factsCarrying(src uint32, relKind string, target uint32) []int {
	idxs := g.factIdxsOf(src)
	if len(idxs) < 2 {
		return nil
	}
	var out []int
	for _, i32 := range idxs {
		idx := int(i32)
		if idx >= len(g.facts) {
			continue
		}
		for _, r := range g.facts[idx].Relations {
			if r.Kind != relKind {
				continue
			}
			if g.resolvesTo(r.Target, g.facts[idx].Repo, target) {
				out = append(out, idx)
				break
			}
		}
	}
	return out
}

// ForwardEdges returns the outgoing edges of name as a fresh slice, or nil when the
// name has no node. Materializing one node's edges on demand is what replaced
// Forward(), which handed out the whole adjacency map — a shape that cannot exist
// once the adjacency is CSR, and that callers only ever indexed by name anyway.
func (g *Graph) ForwardEdges(name string) []Edge {
	g.mu.RLock()
	defer g.mu.RUnlock()
	// A bare name declared in several repositories answers for each node of it.
	var out []Edge
	for _, id := range g.lookupAll(name) {
		out = append(out, g.edgesOf(id, false)...)
	}
	return out
}

// ReverseEdges returns the incoming edges of name as a fresh slice — each Edge's
// Target holds the SOURCE of that edge, matching the reverse index's convention.
// Unlike ArchitecturalReverseEdges it applies no coupling filter, so it is what
// traversal-style questions want: every reference, including from tests and routes.
func (g *Graph) ReverseEdges(name string) []Edge {
	g.mu.RLock()
	defer g.mu.RUnlock()
	// A bare name declared in several repositories answers for each node of it.
	var out []Edge
	for _, id := range g.lookupAll(name) {
		out = append(out, g.edgesOf(id, true)...)
	}
	return out
}

// FanOut returns the number of outgoing edges of name, without materializing them.
func (g *Graph) FanOut(name string) int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	n := 0
	for _, id := range g.lookupAll(name) {
		n += g.degreeOf(id, false)
	}
	return n
}

// edgesOf materializes node id's edges in the given direction. Callers hold the lock.
func (g *Graph) edgesOf(id uint32, reverse bool) []Edge {
	tgts, rels := g.adjOf(id, reverse)
	if len(tgts) == 0 {
		return nil
	}
	out := make([]Edge, len(tgts))
	for i, tid := range tgts {
		out[i] = Edge{RelKind: g.relName(rels[i]), Target: g.keyOf(tid)}
	}
	return out
}

// isReferenceOnlyKind reports whether a fact kind carries only reference
// (RelCalls) edges into production code — test_ref and file_ref. They exist so
// the dead-code detector can see a production symbol is used from a test/spec or
// a file-scope block; by contract "no other explainer is affected"
// (pkg/plugin/plugin.go). They are not part of the architectural coupling graph,
// so counting them as dependents inflates god-class fan-in and hotspots
// centrality and drifts the outlier threshold (GAP-XL-15).
// A route joins them at v111. bindHTTPHandlers gives every HTTP route a handled_by
// edge into the symbol that serves it — which is exactly what impact_analysis, orphans
// and the performance analyzer need — but it also made a route a SOURCE of fan-in. On
// fairwayhub/golf that added an edge to each of 1254 handlers at once, and 13 were
// immediately reported as new "call-graph hotspots" whose fan-in was nothing but routes
// and a test file. A handler ranked as a change-risk concentrator purely for being a
// handler is a fabricated finding, and the uniform +1 also drifts the outlier threshold.
//
// A route is an entry-point declaration, not a symbol, so it is not architectural
// coupling — the same reasoning that excludes test_ref and file_ref.
func isReferenceOnlyKind(kind string) bool {
	return kind == KindTestRef || kind == KindFileRef || kind == KindRoute
}

// ArchitecturalReverse returns a reverse adjacency map restricted to edges that
// represent architectural coupling — excluding reference-only SOURCE kinds
// (test_ref/file_ref/route), RelInstantiates edges (struct construction /
// field-type usage) and the structural kinds (isStructuralRel: a method's owner
// declares it, it does not depend on it). The outlier explainers (god-class, hotspots) use this
// instead of Reverse() so their fan-in/centrality and the distribution they
// threshold over count only real symbol coupling. orphans, impact_analysis,
// traverse and find_path keep using the unfiltered Reverse() index — they
// intentionally surface those references. (GAP-XL-15)
// It is answered per node rather than as a whole map. The map form built a filtered
// copy of the ENTIRE reverse index on every call — two full copies per snapshot, since
// both outlier explainers ask — to read the length of a few thousand buckets.
func (g *Graph) ArchitecturalReverseEdges(name string) []Edge {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var out []Edge
	for _, id := range g.lookupAll(name) {
		srcs, rels := g.adjOf(id, true)
		for i, sid := range srcs {
			if !g.isArchitecturalEdge(sid, rels[i]) {
				continue
			}
			out = append(out, Edge{RelKind: g.relName(rels[i]), Target: g.keyOf(sid)})
		}
	}
	return out
}

// ArchitecturalFanIn counts the incoming architectural-coupling edges of name — the
// same filter as ArchitecturalReverseEdges, without building the slice.
func (g *Graph) ArchitecturalFanIn(name string) int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	n := 0
	for _, id := range g.lookupAll(name) {
		srcs, rels := g.adjOf(id, true)
		for i, sid := range srcs {
			if g.isArchitecturalEdge(sid, rels[i]) {
				n++
			}
		}
	}
	return n
}

// ArchitecturalForwardEdges returns the outgoing edges of name restricted to what
// the symbol reaches OUT to — the forward counterpart of ArchitecturalReverseEdges,
// and what an explainer wants when it means "the things this symbol depends on".
//
// It drops the structural kinds (isStructuralRel). A declares edge is the symbol's
// package, not something it reaches out to. RelHasMethod is containment, and
// containment in either direction is not outgoing coupling: a type does not depend on its methods, it contains them, and their
// outgoing calls are already counted as the methods' own fan-out. Orientation is
// not something this filter may assume. NewGraph synthesizes the edge owner -> method,
// but grpcextractor emits it the other way, from an RPC method OUT to its service
// (grpc.go), and providers.go admits the kind in whichever orientation a provider
// sends. Counting containment as outgoing coupling makes raw out-degree a size
// measure, which is the god-class signal rather than the pinch-point one — on a large
// Rails monolith it puts an importer base class (449 lines, 102 one-line delegations,
// exactly ONE call out) at out-degree 104.
//
// Named references are also excluded: reading a symbol as data is not a call.
// The reverse filter's other two arms cannot fire here:
// a symbol never points at a reference-only fact (test_ref/file_ref/route), and
// RelInstantiates in this direction is the symbol really constructing another type.
func (g *Graph) ArchitecturalForwardEdges(name string) []Edge {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var out []Edge
	for _, id := range g.lookupAll(name) {
		tgts, rels := g.adjOf(id, false)
		for i, tid := range tgts {
			if !g.isArchitecturalForwardEdge(rels[i]) {
				continue
			}
			out = append(out, Edge{RelKind: g.relName(rels[i]), Target: g.keyOf(tid)})
		}
	}
	return out
}

// ArchitecturalFanOut counts the outgoing architectural-coupling edges of name — the
// same filter as ArchitecturalForwardEdges, without building the slice.
func (g *Graph) ArchitecturalFanOut(name string) int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	n := 0
	for _, id := range g.lookupAll(name) {
		_, rels := g.adjOf(id, false)
		for _, rel := range rels {
			if g.isArchitecturalForwardEdge(rel) {
				n++
			}
		}
	}
	return n
}

// isStructuralRel reports whether a relation kind records where a symbol lives rather
// than what it uses: declares (a symbol to its package, a document to its sections)
// and has_method (an owner and its method, in either orientation). Both coupling
// filters drop these in both directions. A symbol does not depend on its package, and
// a type is not a caller of the method it declares, so counting them adds one edge of
// size to every fan-in and fan-out and names the package as something the symbol calls.
func isStructuralRel(rk string) bool {
	return rk == RelDeclares || rk == RelHasMethod
}

// isArchitecturalForwardEdge applies the coupling filter to one outgoing edge, given
// its relation kind. Callers hold the lock.
func (g *Graph) isArchitecturalForwardEdge(relID uint16) bool {
	rk := g.relName(relID)
	if isStructuralRel(rk) {
		return false
	}
	return rk != RelNames && rk != RelExercises && rk != RelPublishes && rk != RelSubscribes
}

// isArchitecturalEdge applies the coupling filter to one incoming edge, given its
// SOURCE node and relation kind. Callers hold the lock.
func (g *Graph) isArchitecturalEdge(srcID uint32, relID uint16) bool {
	rk := g.relName(relID)
	if isStructuralRel(rk) {
		return false
	}
	// RelNames describes a read, not an invocation; it belongs in traversal and
	// dead-code evidence, not call coupling.
	// RelInstantiates keeps ubiquitous DATA structs out of the dead-code report, but
	// it is not change-risk coupling: a data struct built at many sites is not a god
	// class or a call-graph hotspot. Exclude it from fan-in / centrality (and the
	// outlier distribution). Traversal, impact_analysis, find_path and orphans read
	// the unfiltered index and still see it.
	// An event or job queue couples its two sides through a name, not a call; impact
	// and traversal follow publishes/subscribes, coupling metrics do not.
	if rk == RelInstantiates || rk == RelImplementedBy || rk == RelNames || rk == RelPublishes || rk == RelSubscribes {
		return false
	}
	if idx, ok := g.factIndexForID(srcID, rk); ok && isReferenceOnlyKind(g.facts[idx].Kind) {
		return false
	}
	return true
}

// NodeCount returns the number of unique nodes in the graph.
//
// "Unique nodes" means names some fact DECLARES, which is what the fact-index map it
// used to measure contained. Dangling edge targets have IDs too, but they are not
// nodes the graph knows anything about.
func (g *Graph) NodeCount() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return int(g.declaredNodes)
}

// EdgeCount returns the total number of edges in the graph.
func (g *Graph) EdgeCount() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return len(g.fwdTgt)
}

// kindForRel maps the relation that reached a node to the fact kind that relation
// naturally targets. A node's name alone cannot identify it when several facts share
// that name — module names are repo-root-relative, so any top-level directory whose
// name matches a repo label collides with that repo's service node — but the edge used
// to arrive says which one was meant: only a service is the target of depends_on, only
// a module of imports.
var kindForRel = map[string]string{
	RelDependsOn:     KindService,
	RelImports:       KindModule,
	RelCalls:         KindSymbol,
	RelImplements:    KindSymbol,
	RelHasMethod:     KindSymbol,
	RelInstantiates:  KindSymbol,
	RelInjects:       KindSymbol,
	RelDeclares:      KindSymbol,
	RelHandledBy:     KindRoute,
	RelImplementedBy: KindSymbol,
	RelExercises:     KindRoute,
	RelPublishes:     KindStorage,
	RelSubscribes:    KindStorage,
}

// kindRank orders fact kinds for picking among same-named facts when there is no edge
// context — a traversal origin, or a relation whose natural kind is absent. Lower wins.
// Services rank first because they are synthetic whole-repo nodes: if a name is both a
// repo label and something else, the repo is the more meaningful node in the graph
// queries (traverse/find_path/impact) that reach it.
var kindRank = map[string]int{
	KindService:    0,
	KindModule:     1,
	KindSymbol:     2,
	KindRoute:      3,
	KindStorage:    4,
	KindDependency: 5,
}

func rankOf(kind string) int {
	if r, ok := kindRank[kind]; ok {
		return r
	}
	return len(kindRank) // unknown kinds sort last, deterministically
}

// factIndexFor picks which of the facts named name represents the node, preferring the
// kind natural for viaRel (the relation that reached the node; "" when there is none)
// and otherwise falling back to kindRank. Returns false when no fact backs the name.
func (g *Graph) factIndexFor(name, viaRel string) (int, bool) {
	id, ok := g.lookup(name)
	if !ok {
		return 0, false
	}
	return g.factIndexForID(id, viaRel)
}

// factIndexForID is factIndexFor for a node whose ID is already known — every caller
// on a traversal path, which reaches nodes by edge rather than by name.
func (g *Graph) factIndexForID(id uint32, viaRel string) (int, bool) {
	idxs := g.factIdxsOf(id)
	if len(idxs) == 0 {
		return 0, false
	}
	if len(idxs) == 1 {
		if int(idxs[0]) >= len(g.facts) {
			return 0, false
		}
		return int(idxs[0]), true
	}

	want := kindForRel[viaRel]
	// Several symbols under one name (a property and a method, overloads): the
	// relation says which kind of symbol it reached, a call a function or method.
	if want == KindSymbol {
		if idx, ok := g.symbolForRel(idxs, viaRel); ok {
			return idx, true
		}
	}
	best, found := 0, false
	for _, i32 := range idxs {
		idx := int(i32)
		if idx >= len(g.facts) {
			continue
		}
		if want != "" && g.facts[idx].Kind == want {
			return idx, true // exact edge-context match: nothing can beat it
		}
		if !found || rankOf(g.facts[idx].Kind) < rankOf(g.facts[best].Kind) {
			best, found = idx, true
		}
	}
	return best, found
}

// symbolKindsForRel are the symbol kinds a relation reaches first when several
// symbols share a name.
var symbolKindsForRel = map[string][]string{
	RelCalls:        {SymbolMethod, SymbolFunc, SymbolGetter},
	RelInstantiates: {SymbolClass, SymbolStruct},
	RelImplements:   {SymbolInterface, SymbolClass},
	RelNames:        {SymbolVariable, SymbolConstant, SymbolClass, SymbolStruct, SymbolEnum, SymbolInterface},
}

// symbolForRel picks, among the facts sharing a name, the first symbol whose kind the
// relation reaches, in that kind order, or reports none.
func (g *Graph) symbolForRel(idxs []int32, viaRel string) (int, bool) {
	for _, kind := range symbolKindsForRel[viaRel] {
		for _, i32 := range idxs {
			idx := int(i32)
			if idx < len(g.facts) && g.facts[idx].Kind == KindSymbol && g.facts[idx].PropString("symbol_kind") == kind {
				return idx, true
			}
		}
	}
	return 0, false
}

// conflatedKinds returns the distinct kinds sharing name, sorted, when more than one
// fact declares it — the honest signal that this graph node merges several facts and
// their edges. Returns nil for the common single-fact case.
// storageOnly reports a node every fact of which is storage: a table, a topic, a
// bucket. A forward walk stops there. Storage depends on nothing; its only outgoing
// edges say which packages name it, and a table of the same name in another
// repository is the same node, so walking on led from one service's query into the
// other service's packages.
func (g *Graph) storageOnly(id uint32) bool {
	idxs := g.factIdxsOf(id)
	if len(idxs) == 0 {
		return false
	}
	for _, idx := range idxs {
		if int(idx) >= len(g.facts) || g.facts[idx].Kind != KindStorage {
			return false
		}
	}
	return true
}

// lineageStart reports a walk starting from a data definition: a dbt model or
// table, a BI view or explore, a schema record, a notebook. Such a walk asks where
// the data comes from, and the storage it meets on the way is a table something
// else fills: a forward walk passes through it, along depends_on edges only (the
// lineage the warehouse facts declare), instead of stopping there as a walk from
// code does.
func (g *Graph) lineageStart(ids []uint32) bool {
	for _, id := range ids {
		for _, idx := range g.factIdxsOf(id) {
			if int(idx) >= len(g.facts) {
				continue
			}
			f := &g.facts[idx]
			switch {
			case lineageLanguages[f.PropString("language")]:
				return true
			case f.Kind == KindFileRef && f.PropBool("notebook"):
				return true
			case f.Kind == KindStorage && strings.HasPrefix(f.PropString("engine"), "dbt_"):
				return true
			}
		}
	}
	return false
}

// noRel is a relation ID no edge carries.
const noRel = ^uint16(0)

// lineageLanguages are the data definitions a lineage walk starts from.
var lineageLanguages = map[string]bool{"dbt": true, "lookml": true, "avro": true}

func (g *Graph) conflatedKindsOf(id uint32) []string {
	idxs := g.factIdxsOf(id)
	if len(idxs) < 2 {
		return nil
	}
	seen := map[string]bool{}
	for _, idx := range idxs {
		if int(idx) < len(g.facts) {
			seen[g.facts[idx].Kind] = true
		}
	}
	if len(seen) < 2 {
		return nil // several facts, but all the same kind — not a cross-kind conflation
	}
	kinds := make([]string, 0, len(seen))
	for k := range seen {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return kinds
}

// declarationsOf returns the symbol declarations sharing node id's name, in fact
// order, when there are two or more distinct ones (by kind, file and line), and the
// total when the list is capped. Two facts at the same place are one declaration.
func (g *Graph) declarationsOf(id uint32) ([]Declaration, int) {
	idxs := g.factIdxsOf(id)
	if len(idxs) < 2 {
		return nil, 0
	}
	var out []Declaration
	seen := map[Declaration]bool{}
	for _, i32 := range idxs {
		idx := int(i32)
		if idx >= len(g.facts) || g.facts[idx].Kind != KindSymbol {
			continue
		}
		f := &g.facts[idx]
		d := Declaration{SymbolKind: f.PropString("symbol_kind"), File: f.File, Line: f.Line, Repo: f.Repo}
		if seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	if len(out) < 2 {
		return nil, 0
	}
	if total := len(out); total > maxDeclarations {
		return out[:maxDeclarations], total
	}
	return out, 0
}

// DeclarationsOf lists the symbols declared under name when more than one is, as
// ImpactResult.TargetDeclarations does for its target.
func (g *Graph) DeclarationsOf(name string) []Declaration {
	g.mu.RLock()
	defer g.mu.RUnlock()
	id, ok := g.lookup(name)
	if !ok {
		return nil
	}
	out, _ := g.declarationsOf(id)
	return out
}

// nodeFor builds the traversal node for name. viaRel is the relation kind that reached
// it, or "" for a traversal/path origin; it disambiguates which fact the node means
// when a name is shared.
func (g *Graph) nodeFor(name string, depth int, viaRel string) TraversalNode {
	if id, ok := g.lookup(name); ok {
		return g.nodeForID(id, depth, viaRel)
	}
	return TraversalNode{Name: name, Depth: depth, Unresolved: true}
}

// nodeForID is nodeFor for a node reached by edge, where the ID is already in hand.
func (g *Graph) nodeForID(id uint32, depth int, viaRel string) TraversalNode {
	node := TraversalNode{Name: g.names[id], Depth: depth}
	if idx, ok := g.factIndexForID(id, viaRel); ok {
		f := g.facts[idx]
		node.Kind = f.Kind
		node.File = f.File
		node.Line = f.Line
		node.Repo = f.Repo
		node.Conflated = g.conflatedKindsOf(id)
		node.Declarations, node.DeclarationsTotal = g.declarationsOf(id)
	} else {
		// No backing fact: this is a dangling edge target (e.g. an inferred call
		// into an unanalyzed package or an interface method). Mark it honestly
		// rather than emitting a silent kind-less node.
		node.Unresolved = true
	}
	return node
}

// buildImpactSummary renders the per-depth breakdown of the displayed dependents.
// total is the true dependent count within max_depth; when it exceeds the shown
// count (because the max_nodes cap truncated the display), the summary notes how
// many are shown.
func (g *Graph) buildImpactSummary(byDepth map[int][]TraversalNode, tally *ImpactTally, total int) string {
	if total == 0 {
		return "No dependents found."
	}

	shown := 0
	for _, nodes := range byDepth {
		shown += len(nodes)
	}

	summary := ""
	for d := 1; d <= 10; d++ {
		// Count by kind: every dependent at this depth when the walk was
		// tallied, else the ones listed.
		kindCount := make(map[string]int)
		if tally != nil {
			for k, n := range tally.ByDepthKind[d] {
				kindCount[k] = n
			}
		} else {
			for _, n := range byDepth[d] {
				k := n.Kind
				if k == "" {
					k = "unknown"
				}
				kindCount[k]++
			}
		}
		if len(kindCount) == 0 {
			continue
		}
		if summary != "" {
			summary += "; "
		}
		summary += "depth " + itoa(d) + ": "
		// Sorted: a map's own order differs from one call to the next.
		kinds := make([]string, 0, len(kindCount))
		for kind := range kindCount {
			kinds = append(kinds, kind)
		}
		sort.Strings(kinds)
		first := true
		for _, kind := range kinds {
			count := kindCount[kind]
			if !first {
				summary += ", "
			}
			if count > 1 {
				kind = PluralKind(kind)
			}
			summary += itoa(count) + " " + kind
			first = false
		}
	}

	prefix := itoa(total) + " total dependents"
	if shown < total {
		prefix += " (showing " + itoa(shown) + ")"
	}
	// The node cap can leave nothing to break down.
	if summary == "" {
		return prefix
	}
	return prefix + " — " + summary
}

// reachableCount counts the distinct nodes reachable from seeds within maxDepth
// (following all relation kinds), excluding the seeds themselves. Unlike
// traverseFrom it materializes nothing and applies no node cap, so it yields the
// true dependent/dependency count even when the displayed set is truncated. It
// terminates because the graph is finite and the BFS is depth-bounded.
// ReverseReach returns every node that reaches seeds over relKinds, with its
// distance, walking back at most maxDepth hops and visiting at most maxNodes nodes;
// truncated reports a walk cut at maxNodes. Unlike TraverseFrom it records no edges
// and has no display cap, for a caller that needs the whole reach of a node rather
// than a page of it: the endpoints a change reaches, several calls up.
func (g *Graph) ReverseReach(seeds, relKinds []string, maxDepth, maxNodes int) (reach map[string]int, truncated bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	relSet := g.relIDSet(relKinds)
	depth := make(map[uint32]int)
	var queue []uint32
	for _, s := range seeds {
		for _, id := range g.lookupAll(s) {
			if _, seen := depth[id]; !seen {
				depth[id] = 0
				queue = append(queue, id)
			}
		}
	}
	for qi := 0; qi < len(queue); qi++ {
		id := queue[qi]
		d := depth[id]
		if d >= maxDepth {
			continue
		}
		tgts, rels := g.adjOf(id, true)
		for i, tid := range tgts {
			if relSet != nil {
				if _, ok := relSet[rels[i]]; !ok {
					continue
				}
			}
			if _, seen := depth[tid]; seen {
				continue
			}
			if len(depth) >= maxNodes {
				truncated = true
				break
			}
			depth[tid] = d + 1
			queue = append(queue, tid)
		}
	}
	reach = make(map[string]int, len(depth))
	for id, d := range depth {
		// One repository's node of a shared name reports under its scoped key, so a
		// walk continued from it stays in that repository.
		reach[g.keyOf(id)] = d
	}
	return reach, truncated
}

// reachableTally walks back from seeds as reachableCount does and counts each
// dependent by depth, kind, repository and area. A seed in reached is a dependent too,
// and direct is as traverseFrom takes it.
func (g *Graph) reachableTally(seeds []string, reached map[uint32]seedReach, direct map[uint32]bool, maxDepth int, dispatch map[string][]string) (int, *ImpactTally) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if maxDepth <= 0 {
		maxDepth = 3
	}
	t := &ImpactTally{ByDepth: map[int]int{}, ByDepthKind: map[int]map[string]int{}, ByKind: map[string]int{}, ByRepo: map[string]int{}, ByArea: map[string]int{},
		ByType: map[string]int{}, ByAreaType: map[string]map[string]int{}, TypeNames: map[string][]string{}}
	visited := make(map[uint32]bool) // true while only direct walks have reached the node
	type queueItem struct {
		id     uint32
		depth  int
		direct bool
	}
	var queue []queueItem
	total := 0
	count := func(id uint32, d int) {
		total++
		kind, typ, name, repo, file := "unresolved", "unresolved", "", "", ""
		if idx, ok := g.factIndexForID(id, ""); ok {
			f := &g.facts[idx]
			kind, typ, name, repo, file = f.Kind, impactType(f), f.Name, f.Repo, f.File
		}
		t.ByType[typ]++
		if name != "" && len(t.TypeNames[typ]) < typeNamesKept {
			t.TypeNames[typ] = append(t.TypeNames[typ], name)
		}
		t.ByDepth[d]++
		if t.ByDepthKind[d] == nil {
			t.ByDepthKind[d] = map[string]int{}
		}
		t.ByDepthKind[d][kind]++
		t.ByKind[kind]++
		if repo != "" {
			t.ByRepo[repo]++
			area := areaOf(repo, file)
			t.ByArea[area]++
			if t.ByAreaType[area] == nil {
				t.ByAreaType[area] = map[string]int{}
			}
			t.ByAreaType[area][typ]++
		}
	}
	for _, s := range seeds {
		for _, id := range g.lookupAll(s) {
			if _, seen := visited[id]; !seen {
				visited[id] = direct[id]
				queue = append(queue, queueItem{id: id, direct: direct[id]})
				if at, ok := reached[id]; ok {
					count(id, at.depth)
				}
			}
		}
	}
	for qi := 0; qi < len(queue); qi++ {
		item := queue[qi]
		if item.depth >= maxDepth {
			continue
		}
		tgts, _ := g.adjOf(item.id, true)
		// A call through an interface reaches an implementation from the interface
		// method, as the walk above crosses it.
		if !item.direct {
			for _, other := range g.dispatchOf(dispatch, item.id) {
				if tid, ok := g.lookup(other); ok {
					tgts = append(tgts[:len(tgts):len(tgts)], tid)
				}
			}
		}
		for _, tid := range tgts {
			onlyDirect, seen := visited[tid]
			if seen && (!onlyDirect || item.direct) {
				continue
			}
			visited[tid] = item.direct
			d := item.depth + 1
			queue = append(queue, queueItem{id: tid, depth: d, direct: item.direct})
			if !seen {
				count(tid, d)
			}
		}
	}
	return total, t
}

// areaOf is a repository and the first directory of a file in it.
func areaOf(repo, file string) string {
	rest := strings.TrimPrefix(file, repo+"/")
	if i := strings.IndexByte(rest, '/'); i > 0 {
		return repo + "/" + rest[:i]
	}
	return repo
}

func (g *Graph) reachableCount(seeds []string, direction string, maxDepth int) int {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if maxDepth <= 0 {
		maxDepth = 3
	}
	reverse := direction == "reverse"

	visited := make(map[uint32]struct{})
	type queueItem struct {
		id    uint32
		depth int
	}
	var queue []queueItem
	for _, s := range seeds {
		for _, id := range g.lookupAll(s) {
			if _, seen := visited[id]; !seen {
				visited[id] = struct{}{}
				queue = append(queue, queueItem{id: id, depth: 0})
			}
		}
	}
	seedCount := len(visited)

	for qi := 0; qi < len(queue); qi++ {
		item := queue[qi]
		if item.depth >= maxDepth {
			continue
		}
		tgts, _ := g.adjOf(item.id, reverse)
		for _, tid := range tgts {
			if _, seen := visited[tid]; seen {
				continue
			}
			visited[tid] = struct{}{}
			queue = append(queue, queueItem{id: tid, depth: item.depth + 1})
		}
	}

	return len(visited) - seedCount
}

// relIDSet maps a relation-kind filter to the IDs the adjacency arrays actually hold,
// so the hot loop compares uint16s instead of strings. A kind the graph never saw has
// no ID and is simply absent, which correctly matches nothing. Returns nil for "no
// filter", matching toSet.
func (g *Graph) relIDSet(kinds []string) map[uint16]struct{} {
	if len(kinds) == 0 {
		return nil
	}
	set := make(map[uint16]struct{}, len(kinds))
	for _, k := range kinds {
		if k == "" {
			continue
		}
		if id, ok := g.relIDs[k]; ok {
			set[id] = struct{}{}
		}
	}
	if len(set) == 0 {
		// Every requested kind is absent from this graph. Returning nil would mean
		// "no filter" and match everything, which is the opposite of what was asked.
		return map[uint16]struct{}{}
	}
	return set
}

func toSet(ss []string) map[string]struct{} {
	if len(ss) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(ss))
	for _, s := range ss {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ScopedName is how the graph keys one repository's node of a name declared in
// several repositories, and how a caller names that node. It is spelled the way a
// query scopes a name to a repository, so a key handed back by an edge reads, and
// resolves, as the query would.
func ScopedName(repo, name string) string { return "repo:" + repo + " " + name }

// SplitScoped reads a ScopedName back into its repository and name. A name that is
// not scoped is returned whole, with no repository.
func SplitScoped(key string) (repo, name string) {
	rest, ok := strings.CutPrefix(key, "repo:")
	if !ok {
		return "", key
	}
	repo, name, ok = strings.Cut(rest, " ")
	if !ok {
		return "", key
	}
	return repo, name
}

// namesInSeveralRepos returns the module and symbol names declared in more than
// one repository. Within a repository a name is one thing; across repositories a
// relative path (app/models, src/utils) or a short constant (App, String) is a
// coincidence, and a node shared between them gave each repository the other's
// dependents. Go names its symbols by import path, so a Go name only lands here when
// two repositories hold the same module.
func namesInSeveralRepos(ff []Fact) map[string]bool {
	if !severalRepos(ff) {
		return nil
	}
	first := map[string]string{}
	out := map[string]bool{}
	for i := range ff {
		f := &ff[i]
		if f.Name == "" || f.Repo == "" || (f.Kind != KindModule && f.Kind != KindSymbol) {
			continue
		}
		switch repo, seen := first[f.Name]; {
		case !seen:
			first[f.Name] = f.Repo
		case repo != f.Repo:
			out[f.Name] = true
		}
	}
	return out
}

// severalRepos reports whether facts of more than one repository are in ff. A
// single repository's graph has no name to split, and needs no map of every name
// to find that out.
func severalRepos(ff []Fact) bool {
	repo := ""
	for i := range ff {
		switch r := ff[i].Repo; {
		case r == "" || r == repo:
		case repo == "":
			repo = r
		default:
			return true
		}
	}
	return false
}

// KeyOf is the name that looks a fact's node up: its scoped name when its name is
// declared in several repositories, the name itself otherwise. A caller that walks
// from a fact it holds passes this, so the walk starts at that fact's repository.
func (g *Graph) KeyOf(f *Fact) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if f.Repo != "" && len(g.split[f.Name]) > 0 {
		if _, ok := g.ids[ScopedName(f.Repo, f.Name)]; ok {
			return ScopedName(f.Repo, f.Name)
		}
	}
	return f.Name
}

// Language families whose code can name each other's declarations. A name written in
// one family and declared only in another is not a reference to it: Swift code
// naming String does not mean a Ruby class String a build script reopens, and a
// Python class Order is not the Ruby one. Within a family names do cross languages
// (Kotlin calls Java, TypeScript imports JavaScript, Swift calls Objective-C).
var languageFamily = map[string]uint16{
	"ruby":   1 << 0,
	"python": 1 << 1,
	"php":    1 << 2,
	"dart":   1 << 3,
	"csharp": 1 << 4, "dotnet": 1 << 4, "fsharp": 1 << 4, "vb": 1 << 4,
	"java": 1 << 5, "kotlin": 1 << 5, "scala": 1 << 5, "groovy": 1 << 5,
	"typescript": 1 << 6, "javascript": 1 << 6, "vue": 1 << 6, "svelte": 1 << 6,
	"swift": 1 << 7, "objc": 1 << 7, "objective-c": 1 << 7,
	"elixir": 1 << 8,
	"rust":   1 << 9,
	// A shader is loaded by a string, never called by the host's code. C and C++
	// have no family, so a header both include is in reach of either.
	"metal": 1 << 10,
}

// LanguageFamily is the family bit of a language (languageFamily), or 0 when it has
// none this rule knows.
func LanguageFamily(lang string) uint16 { return languageFamily[lang] }

// LanguageFamilyBits lists each family bit once, in ascending order.
func LanguageFamilyBits() []uint16 {
	var all uint16
	for _, b := range languageFamily {
		all |= b
	}
	var out []uint16
	for b := uint16(1); b != 0; b <<= 1 {
		if all&b != 0 {
			out = append(out, b)
		}
	}
	return out
}

// codeFamily is the language family of a module, symbol or dependency fact, or 0
// when it has none this rule knows: such a fact is never kept from an edge.
func codeFamily(f *Fact) uint16 {
	switch f.Kind {
	case KindModule, KindSymbol, KindDependency:
		return languageFamily[f.PropString("language")]
	}
	return 0
}

// nodeFamilies is, per declared node, the union of the families of the code
// declaring it. A node declared by anything without a known family gets 0, which
// lets every edge through.
func nodeFamilies(ff []Fact, nameID []uint32, declared uint32) []uint16 {
	fam := make([]uint16, declared)
	open := make([]bool, declared)
	for i := range ff {
		id := nameID[i]
		if id == noNode || id >= declared {
			continue
		}
		c := codeFamily(&ff[i])
		if c == 0 {
			open[id] = true
			continue
		}
		fam[id] |= c
	}
	for id, o := range open {
		if o {
			fam[id] = 0
		}
	}
	return fam
}

// The kinds of fact declaring a node, as declKinds bits.
const (
	declRoute uint8 = 1 << iota
	declStorage
	declCode
	// declGraphQL is a GraphQL operation or field, a route named Root.field.
	declGraphQL
)

// declaredKinds records, per declared node, which kinds of fact declare it, and for
// the nodes only route and storage facts declare, the repositories declaring them.
// One byte per node and a map over the few non-code nodes: a slice per node would
// cost a slice header for every symbol, held for the whole graph build.
func declaredKinds(ff []Fact, nameID []uint32, declared uint32) ([]uint8, map[uint32][]string) {
	kinds := make([]uint8, declared)
	for i := range ff {
		id := nameID[i]
		if id == noNode || id >= declared {
			continue
		}
		switch ff[i].Kind {
		case KindRoute:
			if ff[i].PropString(PropRouteType) == RouteTypeGraphQL {
				kinds[id] |= declGraphQL
			} else {
				kinds[id] |= declRoute
			}
		case KindStorage:
			kinds[id] |= declStorage
		default:
			kinds[id] |= declCode
		}
	}
	repos := map[uint32][]string{}
	for i := range ff {
		id := nameID[i]
		if id == noNode || id >= declared || kinds[id]&declCode != 0 {
			continue
		}
		if k := ff[i].Kind; k != KindRoute && k != KindStorage {
			continue
		}
		if r := ff[i].Repo; !slices.Contains(repos[id], r) {
			repos[id] = append(repos[id], r)
		}
	}
	return kinds, repos
}

// routeOnly reports whether node tid is declared by route facts and nothing else, none
// of them a GraphQL one.
func (b *graphBuilder) routeOnly(tid uint32) bool {
	return int(tid) < len(b.declKinds) && b.declKinds[tid] == declRoute
}

// nonCode reports whether node tid is declared only by route and storage facts.
func (b *graphBuilder) nonCode(tid uint32) bool {
	return int(tid) < len(b.declKinds) && b.declKinds[tid] != 0 && b.declKinds[tid]&declCode == 0
}

// callIntoOtherRepo reports whether a call, construction or injection written in one
// repository would land on a route or table only another repository declares. Code
// does not call another repository's route or table by name: what reaches them is
// linked by the cross-repository linkers through their props. Such an edge is a bare
// word that happens to match (`.items`, `.countries`), and it would join every
// repository using the word to every repository declaring it.
func (b *graphBuilder) callIntoOtherRepo(f *Fact, rel Relation, tid uint32) bool {
	if f.Repo == "" || !b.nonCode(tid) {
		return false
	}
	if f.Kind != KindSymbol && f.Kind != KindModule {
		return false
	}
	switch rel.Kind {
	case RelCalls, RelInstantiates, RelInjects:
	default:
		return false
	}
	repos := b.nonCodeRepos[tid]
	return !slices.Contains(repos, f.Repo) && !slices.Contains(repos, "")
}

// callToClientPath reports whether a call, construction or injection written in code
// would land on a route only because the route's name is a bare word. A client's path
// relative to its base URL (`@GET("items")`) is declared as a route named `items`, and
// every `.items` property read or call with no resolved receiver, in any repository,
// would otherwise reach it. Code never calls a route by name: a client route is tied to
// its code by its caller prop, and a server route to its handler by handled_by. A name
// with a slash is left alone, since that shape is a path and not something code calls. So
// is a GraphQL operation (`Query.user`): the extractor calls it from the code that sends
// it, on purpose, and a resolver's dependents reach that code through the edge.
func (b *graphBuilder) callToClientPath(f *Fact, rel Relation, tid uint32) bool {
	if !b.routeOnly(tid) {
		return false
	}
	if f.Kind != KindSymbol && f.Kind != KindModule {
		return false
	}
	switch rel.Kind {
	case RelCalls, RelInstantiates, RelInjects:
	default:
		return false
	}
	return !strings.ContainsRune(rel.Target, '/')
}

// boundAcross reports whether a binder resolved a fact's relation into another
// language (PropCrossLanguage).
func boundAcross(f *Fact, target string) bool {
	return slices.Contains(f.PropStrings(PropCrossLanguage), target)
}

// otherFamily reports whether an edge from code of family fam to node tid joins two
// languages that cannot name each other.
func (b *graphBuilder) otherFamily(fam uint16, tid uint32) bool {
	if fam == 0 || int(tid) >= len(b.families) {
		return false
	}
	t := b.families[tid]
	return t != 0 && t&fam == 0
}
