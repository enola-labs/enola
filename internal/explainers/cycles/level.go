package cycles

import (
	"fmt"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/explainers/common"
	"github.com/enola-labs/enola/internal/facts"
)

// Metric keys a cycle finding carries beside its members.
const (
	// MetricLevel is what a member of the cycle is: directories, packages, namespaces
	// or modules (see cycleLevel).
	MetricLevel = "level"
	// MetricFileCycle is true when files of the members import each other in a loop
	// across them, false when none do, and absent where imports do not resolve to
	// files, so the question was not measured.
	MetricFileCycle = "file_cycle"
	// MetricEdges lists, for the cycle the description prints, each direction's import
	// count and the first few imports.
	MetricEdges = "edges"
)

// edgeImport is one import that draws an edge of the module graph: the importing
// file and line, the target as written, and the file it resolved to when the
// extractor resolved one (import_file).
type edgeImport struct {
	File       string
	Line       int
	Target     string
	TargetFile string
}

// moduleEdge is an edge of the module graph.
type moduleEdge struct{ From, To string }

// moduleGraph is the module graph cycles reads, with the imports behind each edge.
func moduleGraph(store *facts.Store, excludeKinds ...string) (map[string][]string, map[moduleEdge][]edgeImport) {
	imports := map[moduleEdge][]edgeImport{}
	graph := common.BuildModuleGraphRecording(store, func(from, to string, dep facts.Fact, target string) {
		e := moduleEdge{from, to}
		imports[e] = append(imports[e], edgeImport{File: dep.File, Line: dep.Line, Target: target, TargetFile: dep.PropString(facts.PropImportFile)})
	}, excludeKinds...)
	return graph, imports
}

// maxEdgeSamples is how many imports each direction of the printed cycle names.
const maxEdgeSamples = 3

// maxDescribedEdges is how many directions of the printed cycle the description
// names; metrics.edges has them all.
const maxDescribedEdges = 4

// maxCrossingSearches caps how many cross-directory file imports are tried as the
// start of a file cycle, so a large tangle of files does not cost a search per import.
const maxCrossingSearches = 64

// levelOf is what a module is in each language: a directory of files where an import
// names a file, a package or a namespace where the language groups files into one.
var levelOf = map[string]string{
	"python": "directories", "typescript": "directories", "javascript": "directories",
	"vue": "directories", "svelte": "directories", "ruby": "directories", "php": "directories",
	"dart": "directories", "swift": "directories", "c": "directories", "cpp": "directories",
	"go": "packages", "java": "packages", "kotlin": "packages", "scala": "packages", "groovy": "packages",
	"csharp": "namespaces", "dotnet": "namespaces", "fsharp": "namespaces", "vb": "namespaces",
}

// singular is one member of each level.
var singular = map[string]string{"directories": "directory", "packages": "package", "namespaces": "namespace", "modules": "module"}

// cycleLevel names what the members of a cycle are, or "modules" when their
// languages disagree or none is known.
func cycleLevel(scc []string, langOf map[string]string) string {
	level := ""
	for _, m := range scc {
		l := levelOf[langOf[m]]
		if l == "" || level != "" && l != level {
			return "modules"
		}
		level = l
	}
	if level == "" {
		return "modules"
	}
	return level
}

// fileCheck is what the files behind a cycle say about it.
type fileCheck struct {
	measured   bool     // some import between members resolved to a file
	cycle      []string // a shortest file cycle across members, first file repeated; nil if none
	unresolved int      // imports between members that resolved to no file
}

// checkFiles looks for files of the members that import each other in a loop that
// crosses from one member to another. A loop inside one directory is that directory's
// own and does not make the cycle between directories one of files.
func checkFiles(scc []string, imports map[moduleEdge][]edgeImport) fileCheck {
	member := make(map[string]bool, len(scc))
	for _, m := range scc {
		member[m] = true
	}
	var fc fileCheck
	graph := map[string][]string{}
	modOf := map[string]string{}
	edges := make([]moduleEdge, 0)
	for e := range imports {
		if member[e.From] && member[e.To] {
			edges = append(edges, e)
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})
	for _, e := range edges {
		for _, imp := range imports[e] {
			if imp.TargetFile == "" {
				if e.From != e.To {
					fc.unresolved++
				}
				continue
			}
			if e.From != e.To {
				fc.measured = true
			}
			graph[imp.File] = append(graph[imp.File], imp.TargetFile)
			if modOf[imp.File] == "" {
				modOf[imp.File] = e.From
			}
			if modOf[imp.TargetFile] == "" {
				modOf[imp.TargetFile] = e.To
			}
		}
	}
	if !fc.measured {
		return fc
	}
	for _, comp := range common.StronglyConnectedComponents(graph) {
		if len(comp) < 2 {
			continue
		}
		if c := crossingCycle(comp, graph, modOf); c != nil && (fc.cycle == nil || len(c) < len(fc.cycle)) {
			fc.cycle = c
		}
	}
	return fc
}

// crossingCycle is a shortest cycle in the component that uses at least one import
// from one member to another, or nil.
func crossingCycle(comp []string, graph map[string][]string, modOf map[string]string) []string {
	in := make(map[string]bool, len(comp))
	for _, f := range comp {
		in[f] = true
	}
	var best []string
	tries := 0
	for _, u := range comp {
		targets := append([]string(nil), graph[u]...)
		sort.Strings(targets)
		for _, v := range targets {
			if !in[v] || modOf[u] == modOf[v] {
				continue
			}
			if tries++; tries > maxCrossingSearches {
				return best
			}
			// u imports v across members; the shortest path back from v to u closes it.
			if path := shortestPath(v, u, graph, in); path != nil && (best == nil || len(path)+1 < len(best)) {
				best = append([]string{u}, path...)
			}
		}
	}
	return best
}

// shortestPath is a shortest import path from a to b inside the component, a and b
// included, or nil.
func shortestPath(a, b string, graph map[string][]string, in map[string]bool) []string {
	parent := map[string]string{a: ""}
	queue := []string{a}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if f == b {
			var path []string
			for at := b; at != ""; at = parent[at] {
				path = append(path, at)
			}
			for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
				path[i], path[j] = path[j], path[i]
			}
			return path
		}
		next := append([]string(nil), graph[f]...)
		sort.Strings(next)
		for _, n := range next {
			if _, seen := parent[n]; !seen && in[n] {
				parent[n] = f
				queue = append(queue, n)
			}
		}
	}
	return nil
}

// edgeImports describes each direction of the printed cycle by the imports behind
// it: a sentence for the description and a list for the metrics.
func edgeImports(cycle []string, imports map[moduleEdge][]edgeImport) (string, []map[string]any) {
	var parts []string
	var metric []map[string]any
	for i := 0; i+1 < len(cycle); i++ {
		e := moduleEdge{From: cycle[i], To: cycle[i+1]}
		imps := uniqueImports(imports[e])
		samples := make([]string, 0, maxEdgeSamples)
		for _, imp := range imps[:min(len(imps), maxEdgeSamples)] {
			samples = append(samples, importLine(imp))
		}
		noun := "imports"
		if len(imps) == 1 {
			noun = "import"
		}
		more := ""
		if len(imps) > len(samples) {
			more = fmt.Sprintf(" and %d more", len(imps)-len(samples))
		}
		parts = append(parts, fmt.Sprintf("%s -> %s, %d %s (%s%s)", e.From, e.To, len(imps), noun, strings.Join(samples, "; "), more))
		metric = append(metric, map[string]any{"from": e.From, "to": e.To, "imports": len(imps), "sample": samples})
	}
	if len(parts) > maxDescribedEdges {
		parts = append(parts[:maxDescribedEdges], fmt.Sprintf("%d more in metrics.edges", len(parts)-maxDescribedEdges))
	}
	return "The imports behind each direction: " + strings.Join(parts, "; ") + ".", metric
}

// uniqueImports drops the repeats a file's two imports of one target leave, keeping
// the first.
func uniqueImports(imps []edgeImport) []edgeImport {
	seen := map[string]bool{}
	var out []edgeImport
	for _, imp := range imps {
		k := importLine(imp)
		if !seen[k] {
			seen[k] = true
			out = append(out, imp)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out
}

func importLine(imp edgeImport) string {
	at := imp.File
	if imp.Line > 0 {
		at = fmt.Sprintf("%s:%d", imp.File, imp.Line)
	}
	target := imp.Target
	if imp.TargetFile != "" {
		target = imp.TargetFile
	}
	return at + " imports " + target
}

// titleSuffix is what the title adds about files: whether a file cycle is behind the
// cycle, where that was measured.
func (fc fileCheck) titleSuffix() string {
	switch {
	case !fc.measured:
		return ""
	case fc.cycle != nil:
		return ", file cycle"
	}
	return ", no file cycle"
}

// fileFindings is the sentence the description says about the files behind a cycle,
// and the actions that fit it. Only a loop of files can leave a module half loaded
// when another imports it; directories whose files import each other one way each
// load fine, and what they have is coupling.
func fileFindings(level string, fc fileCheck) (string, []string) {
	unchecked := ""
	if fc.unresolved > 0 {
		unchecked = fmt.Sprintf(" %d imports between them resolved to no file and could not be checked.", fc.unresolved)
		if fc.unresolved == 1 {
			unchecked = " 1 import between them resolved to no file and could not be checked."
		}
	}
	switch {
	case !fc.measured:
		return "This can cause initialization issues, make refactoring harder, and indicates tight coupling.", []string{
			"Introduce an interface to break the cycle",
			"Extract shared types to a separate package",
			"Consider merging tightly coupled modules",
		}
	case fc.cycle != nil:
		return fmt.Sprintf("Files import each other in a loop across them, which can leave a module half loaded "+
			"when another imports it: %s.%s", strings.Join(fc.cycle, " -> "), unchecked), []string{
			"Break the file loop first: move what one of its files imports from the other side into a file that imports neither",
			"Extract shared types to a separate module",
			"Consider merging tightly coupled modules",
		}
	}
	return fmt.Sprintf("No file imports back a file that imports it, so nothing loads in a loop: this is "+
		"coupling between the %s, not an import cycle of files.%s", level, unchecked), []string{
		"Read the imports behind each direction in the description; the direction with fewer is usually the one to move",
		fmt.Sprintf("Move the files that direction imports to the side that imports them, or into a %s both sides can import", singular[level]),
		fmt.Sprintf("Decide which of the %s may depend on the other and keep imports one way", level),
	}
}
