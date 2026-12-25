package engine

import (
	"maps"
	"os"
	"path/filepath"
	"sort"

	"github.com/enola-labs/enola/internal/facts"
)

// Graph is one published graph, shareable between engines: the immutable bundle a
// generate or a restore published. Nothing reachable from it is ever mutated (append
// builds a fresh store), so any number of engines can serve it at once. A served
// instance keeps one engine per session and shares graphs between them through
// this handle instead of loading the same repositories twice.
type Graph struct {
	b *snapshotBundle
}

// Graph returns the graph this engine currently serves, or nil when none is loaded.
func (e *Engine) Graph() *Graph {
	b := e.current.Load()
	if b == nil || b.snapshot == nil {
		return nil
	}
	return &Graph{b: b}
}

// Adopt makes this engine serve g, published by this engine or another. A nil g
// drops whatever the engine held, so the memory it pinned can be reclaimed once no
// other engine serves it either.
//
// The published bundle is not the only reference an engine keeps: after a build its
// scratch store IS the published store. Both are let go here, or unloading a graph
// would free nothing.
func (e *Engine) Adopt(g *Graph) {
	e.mu.Lock()
	e.store = facts.NewStore()
	e.mu.Unlock()
	if g == nil {
		e.current.Store(&snapshotBundle{store: facts.NewStore()})
		return
	}
	e.current.Store(g.b)
}

func (g *Graph) identity() *snapshotBundle {
	if g.b.reuseOf != nil {
		return g.b.reuseOf
	}
	return g.b
}

// Key identifies the shared graph, independent of a session's Git baseline.
func (g *Graph) Key() any { return g.identity() }

// Same reports whether g and other are one published graph.
func (g *Graph) Same(other *Graph) bool {
	return g != nil && other != nil && g.identity() == other.identity()
}

// RepoPaths returns the absolute paths of the repositories in g, sorted.
func (g *Graph) RepoPaths() []string {
	if g == nil {
		return nil
	}
	out := g.b.memberPaths()
	if len(out) == 0 && g.b.snapshot != nil && g.b.snapshot.Meta.RepoPath != "" {
		out = append(out, g.b.snapshot.Meta.RepoPath)
	}
	sort.Strings(out)
	return out
}

// ExtractorVersion is the extraction behaviour g was built by. A graph built by
// another one is never adopted for a request: its facts follow other rules.
func (g *Graph) ExtractorVersion() string {
	if g == nil || g.b.snapshot == nil {
		return ""
	}
	return g.b.snapshot.Meta.ExtractorVersion
}

// SnapshotID is the content fingerprint of g's snapshot, as its snapshot.meta.json
// records it: two graphs with one ID hold the same facts.
func (g *Graph) SnapshotID() string {
	if g == nil || g.b.snapshot == nil {
		return ""
	}
	return g.b.snapshot.Meta.SnapshotID
}

// FactCount is how many facts g holds.
func (g *Graph) FactCount() int {
	if g == nil || g.b.store == nil {
		return 0
	}
	return g.b.store.Count()
}

// EstimatedBytes is a rough measure of the memory g holds, for a budget that has to
// choose which graph to drop: the size of its facts.jsonl in the graph's directory,
// times bytesPerJSONLByte. It is an estimate by design: measuring the heap a store
// holds would mean walking it, on every publish.
func (g *Graph) EstimatedBytes(graphDirFor func([]string) string) int64 {
	paths := g.RepoPaths()
	if len(paths) == 0 {
		return 0
	}
	info, err := os.Stat(filepath.Join(graphDirFor(paths), "facts.jsonl"))
	if err != nil {
		return 0
	}
	return info.Size() * bytesPerJSONLByte
}

// bytesPerJSONLByte is the heap a loaded graph holds per byte of its facts.jsonl,
// rounded up. Measured as the heap retained after a restore, on nine repositories
// from 0.5 MB to 1.2 GB of JSONL: 2.5 on the smallest, 1.1 to 1.6 on everything past
// 100 MB (the Linux kernel holds 1.4 GB for 1.16 GB). Rounding up makes a budget
// unload early, never late. The table is in docs/SERVING.md.
const bytesPerJSONLByte = 2

// ReuseCheck pairs a shared content check with the Git state observed before
// its walk. It contains no session-specific defaults for unavailable Git data.
type ReuseCheck struct {
	graph   *Graph
	git     map[string]*facts.GitInfo
	current bool
}

// CheckReuse captures Git for every repository before Current walks any of
// them. A later HEAD or dirty state may include edits the walk already passed.
func (e *Engine) CheckReuse(g *Graph) ReuseCheck {
	if g == nil || g.b == nil || g.b.snapshot == nil {
		return ReuseCheck{}
	}
	paths := g.RepoPaths()
	check := ReuseCheck{graph: g, git: make(map[string]*facts.GitInfo, len(paths))}
	for _, path := range paths {
		if git := gitInfo(path, e.cfg.Output.Dir); git != nil {
			check.git[path] = git
		}
	}
	check.current = e.Current(g)
	return check
}

// PrepareReuse returns a session view of the checked graph, or nil if the
// check failed. Where Git was unavailable, keep this session's known baseline.
func (e *Engine) PrepareReuse(check ReuseCheck) *Graph {
	if !check.current {
		return nil
	}
	g := check.graph
	basis := g
	if current := e.Graph(); current.Same(g) {
		basis = current
	}
	return basis.withGit(check.git)
}

// withGit returns a view of g with the Git state of the repositories byRepo names.
// Published bundles are shared, so g itself is left as it is.
func (g *Graph) withGit(byRepo map[string]*facts.GitInfo) *Graph {
	view := *g.b
	snap := *view.snapshot
	view.snapshot = &snap
	view.reuseOf = g.identity()
	view.members = maps.Clone(view.members)
	for path, git := range byRepo {
		if path == snap.Meta.RepoPath {
			snap.Meta.Git = git
		}
		if meta, ok := view.members[path]; ok {
			meta.Git = git
			view.members[path] = meta
		}
	}
	return &Graph{b: &view}
}

// GitBaseline is the Git state a session verified a reused graph at, apart from the
// graph: kept while the graph is unloaded, it holds none of the graph's memory.
type GitBaseline struct {
	snapshotID, generatedAt string
	git                     map[string]*facts.GitInfo
}

// GitBaseline returns the state g was verified at, or the zero value when g is not a
// reused view: its artifacts on disk then record the same commits it does.
func (g *Graph) GitBaseline() GitBaseline {
	if g == nil || g.b.reuseOf == nil {
		return GitBaseline{}
	}
	meta := g.b.snapshot.Meta
	base := GitBaseline{snapshotID: meta.SnapshotID, generatedAt: meta.GeneratedAt, git: map[string]*facts.GitInfo{}}
	if meta.Git != nil {
		base.git[meta.RepoPath] = meta.Git
	}
	for path, m := range g.b.members {
		if m.Git != nil {
			base.git[path] = m.Git
		}
	}
	return base
}

// WithGitBaseline returns a view of g at base, or g itself when base was not taken
// from this build. A snapshot ID covers the facts, not the commit, so a later build
// can share it; that build's own Git state is then the right one.
func (g *Graph) WithGitBaseline(base GitBaseline) *Graph {
	meta := g.b.snapshot.Meta
	if len(base.git) == 0 || meta.SnapshotID != base.snapshotID || meta.GeneratedAt != base.generatedAt {
		return g
	}
	return g.withGit(base.git)
}

// Current reports whether every repository in g still has the tree g was built from,
// as this engine walks it. A comparison it cannot make (no recorded hashes, another
// ignore set) counts as not current: adopting a graph is only ever a shortcut for
// building one, and a wrong shortcut serves stale facts.
func (e *Engine) Current(g *Graph) bool {
	if g == nil || g.b.snapshot == nil || g.ExtractorVersion() != cacheVersion {
		return false
	}
	paths := g.RepoPaths()
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		meta, ok := g.b.members[p]
		if !ok {
			if len(paths) > 1 {
				return false
			}
			meta = g.b.snapshot.Meta
		}
		d, err := e.DriftFromMeta(p, meta)
		if err != nil || d.Unknown || d.Any() {
			return false
		}
	}
	return true
}
