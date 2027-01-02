// Package impact computes the blast radius of one node or several, for impact_analysis and enola impact.
package impact

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/endpoint"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/resolve"
)

// Request is one impact query; a zero bound means its default.
type Request struct {
	Target string
	// Targets are asked about together with Target: the report is the union of their
	// radii, a dependent of several counted once.
	Targets        []string
	MaxDepth       int
	MaxNodes       int
	IncludeForward bool
	// FindCallers, when set, finds the client call sites of the served routes the
	// change reaches, in any repository of the snapshot: the cross-repo linker's
	// matching, which endpoint_impact answers with too. Without it Callers is empty.
	FindCallers endpoint.CallerFinder
}

// Report is the traversal, plus how the target was resolved when not by exact name.
type Report struct {
	Resolution *resolve.NameResolution `json:"resolution,omitempty"`
	// Revision is the recorded revision the report is about, nil when it is about
	// the current graph.
	Revision *Revision `json:"revision,omitempty"`
	// Seeds names what was walked back from when the target stands for several
	// nodes: the symbols a source file declares, the constants nested under a
	// namespace, or the symbols declared beneath a directory. SeedKind says which.
	Seeds    []string `json:"seeds,omitempty"`
	SeedKind string   `json:"seed_kind,omitempty"`
	// Targets says what each target of a report about several stands for; Resolution,
	// Seeds and SeedKind are then empty, and Target joins their names.
	Targets []TargetOrigin `json:"targets,omitempty"`
	// Packages counts the listed dependents per owning package, most first, when
	// the repository declares packages with a manifest per directory.
	Packages []PackageCount `json:"packages,omitempty"`
	// Modules lists the modules that import the target module, directly or through
	// others, nearest first, when the target is a module. It is its own walk, over
	// imports alone, so it is complete where the symbol walk is cut at max_nodes:
	// "which packages depend on this one" is the question, and three thousand
	// symbols are not its answer.
	Modules []ModuleDependent `json:"modules,omitempty"`
	// Endpoints are the served routes the change reaches; see endpoints.go.
	// EndpointsTruncated says their walk stopped at its cap, so the list is a floor.
	Endpoints          []Endpoint `json:"endpoints,omitempty"`
	EndpointsTruncated bool       `json:"endpoints_truncated,omitempty"`
	// ServedRoutes says the snapshot holds routes with handlers at all, so an empty
	// Endpoints means none reaches the target, not that none is known.
	ServedRoutes bool `json:"served_routes,omitempty"`
	// Callers are the client call sites of those endpoints, one per file. A caller
	// in another repository than the endpoint's is a dependent the symbol walk cannot
	// reach: the linker joins repositories by service, not call by call. Its
	// repository is counted in CrossRepoImpact.
	Callers []endpoint.Caller `json:"callers,omitempty"`
	facts.ImpactResult
}

// TargetOrigin is one target of a report about several, with what Report says of a
// single one.
type TargetOrigin struct {
	Query        string                  `json:"query"`
	Target       string                  `json:"target"`
	Resolution   *resolve.NameResolution `json:"resolution,omitempty"`
	Seeds        []string                `json:"seeds,omitempty"`
	SeedKind     string                  `json:"seed_kind,omitempty"`
	Declarations []facts.Declaration     `json:"target_declarations,omitempty"`
}

// Revision names a recorded revision.
type Revision struct {
	ID     string `json:"id"`
	Commit string `json:"commit,omitempty"`
	At     string `json:"at"`
}

// RevisionOf is the Revision recorded as id at the time at; git is nil outside a
// git repository.
func RevisionOf(id, at string, git *facts.GitInfo) *Revision {
	r := &Revision{ID: id, At: at}
	if git != nil {
		r.Commit = git.Commit
	}
	return r
}

// ModuleDependent is a module that depends on the target and how many hops away.
type ModuleDependent struct {
	Module string `json:"module"`
	Repo   string `json:"repo,omitempty"`
	Depth  int    `json:"depth"`
}

// PackageCount is how many listed dependents one declared package holds.
type PackageCount struct {
	Package    string `json:"package"`
	Dependents int    `json:"dependents"`
}

// What a report's Seeds stand for.
const (
	SeedsFile      = "file"
	SeedsNamespace = "namespace"
	SeedsDirectory = "directory"
	SeedsPackage   = "package"
	SeedsFamily    = "family"
)

// ErrNoFacts and ErrNoGraph are values so each caller can word its own remedy.
var (
	ErrNoFacts = errors.New("no facts available")
	ErrNoGraph = errors.New("no graph available")
)

// Analyze resolves the targets and walks their dependents. An ambiguous target returns
// its candidates, not an error, and then nothing is walked for the others either: a
// radius missing one target would read as the whole.
func Analyze(r resolve.Resolver, req Request) (Report, error) {
	report, err := analyze(r, req)
	if err != nil || req.FindCallers == nil {
		return report, err
	}
	return withCallers(r.Store, report, req.FindCallers), nil
}

func analyze(r resolve.Resolver, req Request) (Report, error) {
	store := r.Store
	if store == nil || store.Count() == 0 {
		return Report{}, ErrNoFacts
	}
	graph := store.Graph()
	if graph == nil {
		return Report{}, ErrNoGraph
	}

	targets := requestedTargets(req)
	if len(targets) == 0 {
		return Report{}, errors.New("target is required")
	}
	origins := make([]origin, 0, len(targets))
	for _, target := range targets {
		o, err := originOf(r, graph, target)
		if err != nil {
			return Report{}, err
		}
		// Over threshold: refuse to guess; return resolution with empty results.
		if o.resolution != nil && o.resolution.Matched == "" {
			return Report{
				Resolution: o.resolution,
				ImpactResult: facts.ImpactResult{
					Target:  target,
					ByDepth: map[int][]facts.TraversalNode{},
					Edges:   []facts.TraversalEdge{},
				},
			}, nil
		}
		origins = append(origins, o)
	}

	// A call through an interface reaches an implementation the graph has no edge
	// to: impact crosses it as traverse does, so the callers of the interface method
	// are dependents of every implementation it may run.
	dispatch := InterfaceDispatch(store, graph)
	var report Report
	if len(origins) == 1 {
		report = reportOne(graph, req, origins[0], dispatch)
	} else {
		report = reportUnion(graph, req, origins, dispatch)
	}

	var endpointSeeds, modules []string
	var packages map[string]int
	for _, o := range origins {
		endpointSeeds = append(endpointSeeds, o.endpointSeeds...)
		if o.module != "" {
			modules = append(modules, o.target)
			if packages == nil {
				packages = map[string]int{}
			}
			packages[o.module] = 0
		}
	}
	if len(modules) > 0 {
		report.Modules = moduleDependents(graph, modules)
		for _, m := range report.Modules {
			if _, isTarget := packages[m.Module]; !isTarget {
				packages[m.Module] = m.Depth
			}
		}
	}
	return withEndpoints(store, withPackages(store, report), endpointSeeds, packages), nil
}

// requestedTargets is every target req names, in order, each once.
func requestedTargets(req Request) []string {
	var out []string
	for _, target := range append([]string{req.Target}, req.Targets...) {
		if target != "" && !slices.Contains(out, target) {
			out = append(out, target)
		}
	}
	return out
}

// reportOne walks back from one target.
func reportOne(graph *facts.Graph, req Request, o origin, dispatch map[string][]string) Report {
	report := Report{Resolution: o.resolution, Seeds: o.seeds, SeedKind: o.seedKind}
	if o.direct {
		dispatch = nil
	}
	if len(o.names) == 0 {
		report.ImpactResult = graph.ImpactSetDispatching(o.target, req.MaxDepth, req.MaxNodes, req.IncludeForward, dispatch)
	} else {
		report.ImpactResult = graph.ImpactSetOfDispatching(o.target, o.names, req.MaxDepth, req.MaxNodes, req.IncludeForward, dispatch)
	}
	return report
}

// reportUnion walks back from several targets at once. One walk, not one per target
// merged: that is what counts a shared dependent once and applies max_nodes to the union.
// A target that depends on another is a dependent like any other.
func reportUnion(graph *facts.Graph, req Request, origins []origin, dispatch map[string][]string) Report {
	var report Report
	var labels []string
	var groups [][]string
	var direct []bool
	var governing []facts.GoverningPage
	governed := map[string]bool{}
	for _, o := range origins {
		report.Targets = append(report.Targets, TargetOrigin{
			Query:        o.query,
			Target:       o.target,
			Resolution:   o.resolution,
			Seeds:        o.seeds,
			SeedKind:     o.seedKind,
			Declarations: graph.DeclarationsOf(o.target),
		})
		labels = append(labels, o.target)
		direct = append(direct, o.direct)
		if len(o.names) == 0 {
			groups = append(groups, []string{o.target})
		} else {
			groups = append(groups, o.names)
		}
		for _, page := range graph.GoverningIntent(o.target) {
			if !governed[page.Page] {
				governed[page.Page] = true
				governing = append(governing, page)
			}
		}
	}
	report.ImpactResult = graph.ImpactUnionDispatching(strings.Join(labels, ", "), groups, direct, req.MaxDepth, req.MaxNodes, req.IncludeForward, dispatch)
	// The joined name is no node, so the walk found no page governing it.
	if len(governing) > 0 {
		slices.SortFunc(governing, func(a, b facts.GoverningPage) int { return strings.Compare(a.Page, b.Page) })
		report.GoverningIntent = governing
		report.Summary += fmt.Sprintf(" — governed by %d intent page(s)", len(governing))
	}
	return report
}

// origin is what one target stands for: how it was resolved, and the nodes its
// dependents are walked back from.
type origin struct {
	query string
	// target is the name the report is under.
	target     string
	resolution *resolve.NameResolution
	// names are walked back from together; empty when target is the one node.
	names []string
	// seeds are the names reported, as Report.Seeds.
	seeds         []string
	seedKind      string
	endpointSeeds []string
	// module is the module's name when target is the key of one with code of its own,
	// whose importers are listed.
	module string
	// direct leaves interfaces uncrossed, as a Python file's walk does.
	direct bool
}

// originOf resolves target. A target too ambiguous to pick comes back with the
// candidates in its resolution and nothing to walk.
func originOf(r resolve.Resolver, graph *facts.Graph, target string) (origin, error) {
	store := r.Store
	o := origin{query: target}
	targetName, res, err := r.NodeName(target)
	if err != nil {
		// Nothing is named that. A path to a source file or a directory still says what was meant.
		if file, seeds := declaredIn(r, target); len(seeds) > 0 {
			o.target, o.resolution = file, &resolve.NameResolution{Query: target, Matched: file}
			o.names = seeds
			o.seeds, o.seedKind, o.endpointSeeds = seeds, SeedsFile, seeds
			return o, nil
		}
		if dir, seeds, beside := declaredUnder(r, target, "", false); len(seeds) > 0 {
			o.target, o.resolution = dir, &resolve.NameResolution{Query: target, Matched: dir}
			o.names = append(seeds, beside...)
			o.seeds, o.seedKind, o.endpointSeeds = seeds, SeedsDirectory, seeds
			return o, nil
		}
		return origin{}, err
	}
	if targetName != "" {
		canonical, normalization := canonicalTarget(store, targetName)
		if canonical != targetName {
			targetName = canonical
			// An exact file_ref normally has no resolution note. Surface this
			// normalization because it materially changes what was traversed.
			if res == nil {
				res = normalization
			}
		}
	}

	o.resolution = res
	if res != nil && res.Matched == "" {
		return o, nil
	}

	// The node the query asked for: a name declared in several repositories is one
	// node per repository, and a target scoped to one walks that one alone.
	key := r.GraphKey(target, targetName, res)
	keyRepo, _ := facts.SplitScoped(key)

	// One method under several owners, an interface's and its implementations':
	// the impact of any of them is the impact of the call that may reach each.
	if res != nil && len(res.Family) > 1 {
		o.target, o.names = targetName, res.Family
		o.seeds, o.seedKind, o.endpointSeeds = res.Family, SeedsFamily, res.Family
		return o, nil
	}

	// Python import endpoints name the file itself. Keep its declarations in the
	// seed set too: otherwise adding a physical import node hides callers that
	// reach a symbol directly, such as a configured entry point.
	if f, ok := pythonFileReference(store, targetName, keyRepo); ok {
		names := []string{key}
		for _, symbol := range store.ByFile(f.File) {
			if symbol.Kind == facts.KindSymbol && symbol.Repo == f.Repo {
				names = append(names, graph.KeyOf(&symbol))
			}
		}
		slices.Sort(names)
		names = slices.Compact(names)
		o.target, o.names, o.direct = key, names, true
		o.seeds, o.seedKind, o.endpointSeeds = names, SeedsFile, names
		return o, nil
	}

	// A namespace is its nested constants, and a directory holding no code of its
	// own is the code beneath it: walked as one node, either answers "nothing".
	if seeds := nestedUnder(store, targetName); len(seeds) > 0 {
		names := append([]string{targetName}, seeds...)
		o.target, o.names = targetName, names
		o.seeds, o.seedKind, o.endpointSeeds = seeds, SeedsNamespace, names
		return o, nil
	}
	repo, isModule := directoryModule(store, targetName, keyRepo)
	if isModule {
		if _, seeds, beside := declaredUnder(r, targetName, repo, true); len(seeds) > 0 {
			o.target, o.names = key, append(append([]string{key}, seeds...), beside...)
			o.seeds, o.seedKind, o.endpointSeeds = seeds, SeedsDirectory, append([]string{key}, seeds...)
			return o, nil
		}
	}

	// A module with code of its own. Its symbols are the module, not its
	// dependents: walked from the module alone they came back at depth 1, so a Go
	// package answered "who depends on me" with its own functions, and its importers
	// were lost among their symbols. They are seeds instead, and the importing
	// modules are listed by a walk of their own.
	if isModule {
		if keyRepo == "" {
			// The module's own repository, when its name is shared with others.
			key = graph.KeyOf(&facts.Fact{Name: targetName, Repo: repo})
		}
		own, beside := ownSymbols(store, graph, targetName, repo)
		o.target, o.module = key, targetName
		o.names = append(append([]string{key}, own...), beside...)
		if len(own) > 0 {
			o.seeds, o.seedKind = own, SeedsPackage
		}
		o.endpointSeeds = append([]string{key}, own...)
		return o, nil
	}

	o.target, o.endpointSeeds = key, graph.RollupSeeds(key)
	return o, nil
}

// withEndpoints fills in Endpoints, the served routes whose handlers the change
// reaches from seeds; see endpoints.go.
func withEndpoints(store *facts.Store, report Report, seeds []string, packages map[string]int) Report {
	graph := store.Graph()
	if graph == nil || len(seeds) == 0 {
		return report
	}
	if report.ServedRoutes = hasServedRoutes(store); !report.ServedRoutes {
		return report
	}
	report.Endpoints, report.EndpointsTruncated = endpointsOf(store, graph, seeds, packages)
	return report
}

// maxModuleDependents bounds the module walk; it is far above any package's real
// importer count, so the list is complete in practice.
const maxModuleDependents = 2000

// maxModuleDepth is the module walk's depth, the traversal's own ceiling. It does
// not follow the request's max_depth: that bounds the symbol walk, whose size
// grows with it, while "which packages depend on this one" is transitive and
// cheap. Bounded by the symbol walk's default of 3, a package four imports away
// was silently missing from a list that read as complete.
const maxModuleDepth = 20

// moduleDependents lists the modules that import any of modules, directly or transitively,
// each at its least depth. One of modules that imports another is listed.
func moduleDependents(graph *facts.Graph, modules []string) []ModuleDependent {
	var out []ModuleDependent
	for _, module := range modules {
		walk := graph.TraverseFrom([]string{module}, "reverse",
			[]string{facts.RelImports, facts.RelDependsOn}, []string{facts.KindModule}, maxModuleDepth, maxModuleDependents)
		for _, n := range walk.Nodes {
			if n.Depth == 0 || n.Name == module {
				continue
			}
			i := slices.IndexFunc(out, func(m ModuleDependent) bool { return m.Module == n.Name && m.Repo == n.Repo })
			if i < 0 {
				out = append(out, ModuleDependent{Module: n.Name, Repo: n.Repo, Depth: n.Depth})
			} else {
				out[i].Depth = min(out[i].Depth, n.Depth)
			}
		}
	}
	slices.SortFunc(out, func(a, b ModuleDependent) int {
		if a.Depth != b.Depth {
			return a.Depth - b.Depth
		}
		return strings.Compare(a.Module, b.Module)
	})
	return out
}

// ownSymbols returns the non-test symbols a module declares in its own directory,
// not in directories beneath it (in Go those are other packages), and the test
// facts there, which are walked from but not reported.
func ownSymbols(store *facts.Store, graph *facts.Graph, module, repo string) ([]string, []string) {
	var own, beside []string
	for _, m := range store.LookupByExactName(module) {
		if m.Kind != facts.KindModule || m.Repo != repo {
			continue
		}
		dir := strings.TrimSuffix(m.File, "/")
		store.QueryEach(facts.QueryOpts{FilePrefix: dir + "/"}, func(f *facts.Fact) {
			if path.Dir(f.File) != dir || f.Repo != repo {
				return
			}
			switch {
			case f.Kind == facts.KindTestRef || facts.IsTestPath(f.File):
				beside = append(beside, graph.KeyOf(f))
			case f.Kind == facts.KindSymbol && !f.PropBool(propGenerated) && !facts.IsDocument(*f):
				own = append(own, graph.KeyOf(f))
			}
		})
	}
	slices.Sort(own)
	slices.Sort(beside)
	return slices.Compact(own), slices.Compact(beside)
}

// Resolved reports whether a traversal ran; when false, no dependents means "not asked", not "none".
func (r Report) Resolved() bool {
	return r.Resolution == nil || r.Resolution.Matched != ""
}

// JSON encodes the report as impact_analysis does for output_mode=full.
func (r Report) JSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

// declaredIn reads target as a path to a source file, absolute or relative, and
// returns the file as the facts name it with the symbols it declares, sorted. A
// file holding no symbol returns none: there is nothing to walk back from.
func declaredIn(r resolve.Resolver, target string) (string, []string) {
	rel := r.NormalizeToRelative(target)
	// In a multi-repo graph the facts name the file under its repo label.
	for _, file := range append([]string{rel}, r.ExpandFilePrefix(rel)...) {
		var names []string
		for _, f := range r.Store.ByFile(file) {
			if f.Kind == facts.KindSymbol {
				names = append(names, f.Name)
			}
		}
		if len(names) > 0 {
			slices.Sort(names)
			return file, slices.Compact(names)
		}
	}
	return "", nil
}

func pythonFileReference(store *facts.Store, target, repo string) (facts.Fact, bool) {
	var reference facts.Fact
	for _, f := range store.LookupByExactName(target) {
		if repo != "" && f.Repo != repo {
			continue
		}
		if f.Kind != facts.KindFileRef || f.PropString("language") != "python" {
			return facts.Fact{}, false
		}
		if reference.Kind != "" && (reference.Repo != f.Repo || reference.File != f.File) {
			return facts.Fact{}, false
		}
		reference = f
	}
	return reference, reference.Kind != ""
}

// canonicalTarget maps reference-only TypeScript/JavaScript file nodes to the
// extensionless module target imports actually point at. A file_ref records top-level
// calls for dead-code analysis; it is not the dependency node, so reverse traversal from
// it can truthfully see no edges while the corresponding module has many callers.
func canonicalTarget(store *facts.Store, target string) (string, *resolve.NameResolution) {
	exact := store.LookupByExactName(target)
	referenceOnly := false
	for _, f := range exact {
		switch f.Kind {
		case facts.KindFileRef, facts.KindTestRef:
			referenceOnly = true
		default:
			return target, nil
		}
	}
	if !referenceOnly {
		return target, nil
	}

	ext := strings.ToLower(filepath.Ext(target))
	switch ext {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
	default:
		return target, nil
	}
	candidate := strings.TrimSuffix(target, filepath.Ext(target))
	// A module target may be an implicit graph node (relations name it even when no
	// standalone fact does), so confirm it through either a fact or a relation.
	confirmed := len(store.LookupByExactName(candidate)) > 0
	if !confirmed {
		for _, f := range store.All() {
			for _, rel := range f.Relations {
				if rel.Target == candidate {
					confirmed = true
					break
				}
			}
			if confirmed {
				break
			}
		}
	}
	if !confirmed {
		return target, nil
	}
	return candidate, &resolve.NameResolution{Query: target, Matched: candidate, AutoPicked: true}
}

// namespaceSeparator joins a namespace to the constants nested in it.
const namespaceSeparator = "::"

// nestedUnder returns the symbols nested under name when name is a namespace:
// every symbol it resolves to is a module or a generated stub, and other symbols
// are named "<name>::…". A compactly nested declaration (`module A::B::C`) never
// declares A on its own, so the only node named A may be a stub, and A's
// dependents are its constants' dependents. Generated stubs and test code are not
// seeds: they declare nothing anyone calls.
func nestedUnder(store *facts.Store, name string) []string {
	exact := store.LookupByExactName(name)
	if len(exact) == 0 {
		return nil
	}
	repo := ""
	for _, f := range exact {
		if f.Kind != facts.KindSymbol {
			return nil
		}
		if f.PropString("symbol_kind") != facts.SymbolInterface && !f.PropBool(propGenerated) {
			return nil
		}
		repo = f.Repo
	}
	prefix := name + namespaceSeparator
	var names []string
	store.QueryEach(facts.QueryOpts{Kind: facts.KindSymbol, Name: prefix, Repo: repo}, func(f *facts.Fact) {
		if strings.HasPrefix(f.Name, prefix) && !f.PropBool(propGenerated) && !facts.IsTestPath(f.File) {
			names = append(names, f.Name)
		}
	})
	slices.Sort(names)
	return slices.Compact(names)
}

// propGenerated marks a fact read from generated code.
const propGenerated = "generated"

// directoryModule reports whether name is a module fact, with the repo that holds
// it. Whether it stands for the code beneath it is declaredUnder's call: a package
// with code of its own already has edges, while a directory that holds packages
// (or a package root whose code sits in subdirectories) has none but its
// manifest's.
func directoryModule(store *facts.Store, name, repo string) (string, bool) {
	for _, f := range store.LookupByExactName(name) {
		if f.Kind == facts.KindModule && (repo == "" || f.Repo == repo) {
			return f.Repo, true
		}
	}
	return "", false
}

// declaredUnder reads target as a directory and returns the directory as the
// facts name it, the non-test symbols declared beneath it, and the test facts
// beneath it. The test facts are walked from but not reported: a directory's own
// tests are not its dependents. With onlyNested, a directory with code directly in
// it returns nothing: that module is already a node with edges of its own.
func declaredUnder(r resolve.Resolver, target, repo string, onlyNested bool) (string, []string, []string) {
	rel := strings.TrimSuffix(r.NormalizeToRelative(target), "/")
	if rel == "" || rel == "." {
		return "", nil, nil
	}
	dirs := r.ExpandFilePrefix(rel)
	if repo != "" && !strings.HasPrefix(rel, repo+"/") {
		dirs = []string{repo + "/" + rel}
	}
	for _, dir := range dirs {
		var names, beside []string
		direct := false
		r.Store.QueryEach(facts.QueryOpts{FilePrefix: dir + "/"}, func(f *facts.Fact) {
			switch {
			case f.Kind == facts.KindTestRef || facts.IsTestPath(f.File):
				beside = append(beside, f.Name)
			case f.Kind != facts.KindSymbol || f.PropBool(propGenerated) || facts.IsDocument(*f):
				// A README beside a package's subdirectories is prose, not code of its
				// own: counting it would stop the directory standing for its code.
			default:
				names = append(names, f.Name)
				if path.Dir(f.File) == dir {
					direct = true
				}
			}
		})
		if onlyNested && direct {
			return "", nil, nil
		}
		if len(names) > 0 {
			slices.Sort(names)
			slices.Sort(beside)
			return dir, slices.Compact(names), slices.Compact(beside)
		}
	}
	return "", nil, nil
}

// withPackages fills in Packages: the listed dependents per owning package, when
// the store declares packages (module facts marked as package manifests).
func withPackages(store *facts.Store, report Report) Report {
	var roots []string
	for _, f := range store.ByKind(facts.KindModule) {
		if f.PropBool(propPackageManifest) && f.File != "" {
			roots = append(roots, path.Dir(f.File))
		}
	}
	if len(roots) == 0 {
		return report
	}
	counts := map[string]int{}
	for depth, nodes := range report.ByDepth {
		if depth == 0 {
			continue
		}
		for _, n := range nodes {
			if pkg := owningRoot(roots, n.File); pkg != "" {
				counts[pkg]++
			}
		}
	}
	for pkg, n := range counts {
		report.Packages = append(report.Packages, PackageCount{Package: pkg, Dependents: n})
	}
	slices.SortFunc(report.Packages, func(a, b PackageCount) int {
		if a.Dependents != b.Dependents {
			return b.Dependents - a.Dependents
		}
		return strings.Compare(a.Package, b.Package)
	})
	return report
}

// propPackageManifest marks a module fact read from a per-directory package manifest.
const propPackageManifest = "packwerk"

// owningRoot returns the longest root that file sits under, or "" for none.
func owningRoot(roots []string, file string) string {
	best := ""
	for _, root := range roots {
		if (root == "." || strings.HasPrefix(file, root+"/")) && len(root) > len(best) {
			best = root
		}
	}
	return best
}

// TargetLines says what each target of a report about several was resolved to, one line
// each; nil for a report about one. Shared by impact_analysis and enola impact.
func (r Report) TargetLines() []string {
	var out []string
	for _, t := range r.Targets {
		line := t.Target
		if t.Query != t.Target {
			line = fmt.Sprintf("%q → %s", t.Query, t.Target)
		}
		if len(t.Seeds) > 0 {
			line += fmt.Sprintf(" (%s, %d symbols)", t.SeedKind, len(t.Seeds))
		}
		if t.Resolution != nil && len(t.Resolution.Alternatives) > 0 {
			line += "; also matched: " + strings.Join(t.Resolution.Alternatives, ", ")
		}
		if note := SharedNameNote(t.Declarations); note != "" {
			line += "; " + note
		}
		out = append(out, line)
	}
	return out
}

// EndpointLines renders a report's endpoints for a text answer: a heading line, then
// one line per endpoint, call-level ones first, at most max per precision. Empty when
// the snapshot serves no routes. Shared by impact_analysis and enola impact.
func (r Report) EndpointLines(max int) []string {
	if !r.ServedRoutes {
		return nil
	}
	var calls, ifaces, pkgs []Endpoint
	for _, e := range r.Endpoints {
		switch e.Precision {
		case PrecisionCall:
			calls = append(calls, e)
		case PrecisionInterface:
			ifaces = append(ifaces, e)
		default:
			pkgs = append(pkgs, e)
		}
	}
	total := len(calls) + len(ifaces) + len(pkgs)
	if total == 0 {
		return []string{"Endpoints affected: none. No served route's handler reaches this."}
	}
	head := fmt.Sprintf("Endpoints affected (%d", total)
	if len(ifaces)+len(pkgs) > 0 {
		var parts []string
		for _, p := range []struct {
			n    int
			what string
		}{{len(calls), "through calls"}, {len(ifaces), "through an interface"}, {len(pkgs), "by package"}} {
			if p.n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
			}
		}
		head += ": " + strings.Join(parts, ", ")
	}
	head += ")"
	if r.EndpointsTruncated {
		head += ", at least: the walk stopped at its cap"
	}
	out := []string{head}
	route := func(e Endpoint) string {
		if e.Method != "" && e.Method != "ALL" {
			return e.Method + " " + e.Path
		}
		return e.Path
	}
	for i, e := range calls {
		if i == max {
			out = append(out, fmt.Sprintf("… %d more through calls (output_mode=compact or full lists more)", len(calls)-max))
			break
		}
		if e.RouteIsTarget {
			line := route(e) + " (the target)"
			if e.Handler != "" {
				line = fmt.Sprintf("%s → %s (the target route)", route(e), e.Handler)
			}
			out = append(out, line)
			continue
		}
		hops := "is the target"
		if e.Depth > 0 {
			hops = fmt.Sprintf("%d call%s away", e.Depth, map[bool]string{true: "", false: "s"}[e.Depth == 1])
		}
		out = append(out, fmt.Sprintf("%s → %s (handler %s)", route(e), e.Handler, hops))
	}
	if len(ifaces) > 0 {
		out = append(out, "Through an interface: the handler calls an interface method whose implementation reaches this; another implementation could be the one called:")
		for i, e := range ifaces {
			if i == max {
				out = append(out, fmt.Sprintf("… %d more through an interface (output_mode=compact or full lists more)", len(ifaces)-max))
				break
			}
			out = append(out, fmt.Sprintf("%s → %s (handler %d call%s away)", route(e), e.Handler, e.Depth, map[bool]string{true: "", false: "s"}[e.Depth == 1]))
		}
	}
	if len(pkgs) > 0 {
		out = append(out, "By package only: the handler's package depends on the target's, and no path from this handler was found, so it may not be affected:")
		for i, e := range pkgs {
			if i == max {
				out = append(out, fmt.Sprintf("… %d more by package (output_mode=compact or full lists more)", len(pkgs)-max))
				break
			}
			where := "the target package"
			if e.Depth > 0 {
				where = fmt.Sprintf("%s, %d import%s away", e.Package, e.Depth, map[bool]string{true: "", false: "s"}[e.Depth == 1])
			}
			if e.HandlerUnresolved {
				where = "handler not resolved to a symbol; registered in " + where
			} else if e.Depth == 0 {
				where = "in " + where
			}
			out = append(out, fmt.Sprintf("%s → %s (%s)", route(e), e.Handler, where))
		}
	}
	return out
}
