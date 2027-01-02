package command

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	httpsignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/http"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/impact"
	"github.com/enola-labs/enola/pkg/check"
)

// Impact is the impact_analysis tool without a session, as endpoint is endpoint_impact.
func (r *Runner) Impact(ctx context.Context, args []string) {
	r.exit(r.runImpact(ctx, args, os.Stdout, os.Stderr))
}

func (r *Runner) runImpact(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usageError := check.StatusUsageError.ExitCode()
	lastSaid := ""
	say := func(format string, args ...any) {
		lastSaid = fmt.Sprintf(format, args...)
		_, _ = fmt.Fprintf(stderr, r.name()+" impact: "+format+"\n", args...)
	}

	fs := flag.NewFlagSet("impact", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		asJSON         = fs.Bool("json", false, "emit the raw graph as JSON: every dependent with its file, line and depth, and the edges between them")
		asList         = fs.Bool("list", false, "list the dependents by depth instead of summarising them")
		maxDepth       = fs.Int("max-depth", 3, "hops of impact to follow (1-10)")
		maxNodes       = fs.Int("max-nodes", 200, "cap on the nodes listed (1-500); the total reported stays exact")
		includeForward = fs.Bool("include-forward", false, "also report what the target itself depends on")
		factsPath      = fs.String("facts", "", factsFlagHelp)
		at             = fs.String("at", "", "answer against this recorded revision instead of the working tree (a snapshot id, git commit, HEAD~N, @<seq> or ref)")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr,
			"Usage: "+r.name()+" impact [flags] <target>... [repo_path|config_path]\n\n"+
				"Report the blast radius of changing a node: everything that transitively\n"+
				"depends on it, by hop depth. With no flags it prints a summary - the exact\n"+
				"dependent count, the breakdown by kind and depth, and the modules holding the\n"+
				"most dependents.\n\n"+
				"The target is matched as a substring of a fact name. Narrow it with a scope\n"+
				"prefix, quoted as one argument: 'kind:symbol Alpha', 'file:pkg/a Alpha',\n"+
				"'repo:backend Alpha'. A target\n"+
				"matching too many nodes to choose between is not guessed at: the candidates\n"+
				"are printed and nothing is traversed. A target matching a few is resolved to\n"+
				"the best of them, and the report says which.\n\n"+
				"Several targets are answered as one change: the union of their dependents,\n"+
				"each counted once. The last argument is the repository or config when it is a\n"+
				"directory or file that exists; end with '.' to ask about paths.\n\n"+
				"Use endpoint when what you have is a URL; use this when you have a symbol.\n\n"+
				"By default it answers against the working tree, taking a snapshot when the one\n"+
				"on disk is stale. --at answers against a recorded revision ('"+r.name()+" log --backfill'\n"+
				"records past commits), and --facts from a stored snapshot.\n\n"+
				"Exit codes:\n"+
				"  0  the report was produced\n"+
				"  2  the command could not run, or nothing was traversed because the target\n"+
				"     matched nothing, or too many nodes to pick from\n\nFlags:\n")
		fs.PrintDefaults()
		r.writeHelpFooter(fs.Output(), args, "impact")
	}
	if err := fs.Parse(args); err != nil {
		return usageError
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return usageError
	}
	if *asJSON && *asList {
		say("--json and --list are two renderings of one report; pass one")
		return usageError
	}
	// Refused, not clamped: a walk cut short would still report an "exact" total.
	if *maxDepth < 1 || *maxDepth > 10 {
		say("--max-depth %d is outside 1-10", *maxDepth)
		return usageError
	}
	if *maxNodes < 1 || *maxNodes > 500 {
		say("--max-nodes %d is outside 1-500", *maxNodes)
		return usageError
	}
	// Flag parsing stops at the target, so a later flag would be misread silently.
	for _, arg := range rest {
		if strings.HasPrefix(arg, "-") {
			say("flags go before the target; %q came after it", arg)
			return usageError
		}
	}
	targets, repoArg := splitImpactPositionals(rest)
	if len(targets) > 1 {
		for _, target := range targets {
			if isBareScope(target) {
				say("%q is a scope with no name after it; quote a target that contains a space", target)
				return usageError
			}
		}
	}
	query := strings.Join(targets, ", ")
	if *at != "" && *factsPath != "" {
		say("--facts names the snapshot to answer from; it takes no --at")
		return usageError
	}

	tgt, factsDir, ok := r.readOnlyTarget(*factsPath, repoArg, say)
	if !ok {
		if *asJSON {
			writeImpactJSONError(stdout, query, errors.New(lastSaid))
		}
		return usageError
	}
	say("%s", tgt.configNote)
	var recorded *facts.Snapshot
	var revision *impact.Revision
	if *at != "" {
		snap, e, err := r.recordedRevision("impact", repoArg, *at, say)
		if err != nil {
			say("%v", err)
			if *asJSON {
				writeImpactJSONError(stdout, query, err)
			}
			return usageError
		}
		recorded, revision = snap, impact.RevisionOf(e.ID, e.At, e.Git)
	} else {
		if err := r.loadGraph(ctx, tgt, factsDir, say); err != nil {
			say("%v", err)
			if *asJSON {
				writeImpactJSONError(stdout, query, err)
			}
			return usageError
		}
	}
	resolver := tgt.engine.Resolver()
	if recorded != nil {
		resolver = tgt.engine.ResolverFor(recorded)
	}

	// Callers of the endpoints reached come from the cross-repo linker's own matching,
	// as `enola endpoint`'s do.
	linkVocab, err := tgt.engine.Config().LinkingVocab()
	if err != nil {
		say("invalid linking vocabulary: %v", err)
		if *asJSON {
			writeImpactJSONError(stdout, query, err)
		}
		return usageError
	}
	report, err := impact.Analyze(resolver, impact.Request{
		Targets:        targets,
		MaxDepth:       *maxDepth,
		MaxNodes:       *maxNodes,
		IncludeForward: *includeForward,
		FindCallers:    httpsignal.StoreCallerFinder(resolver.Store, linkVocab),
	})
	if err != nil {
		say("%v", err)
		// A script asking for JSON reads stdout, and an empty stdout gave it nothing to
		// parse: it could not tell a target that matched nothing from a crash.
		if *asJSON {
			writeImpactJSONError(stdout, query, err)
		}
		return usageError
	}

	report.Revision = revision

	var out strings.Builder
	switch {
	case *asJSON:
		doc, err := report.JSON()
		if err != nil {
			say("encoding the report: %v", err)
			return usageError
		}
		out.Write(doc)
		out.WriteByte('\n')
	case *asList:
		writeImpactList(&out, report)
	default:
		writeImpactSummary(&out, report)
	}
	_, _ = io.WriteString(stdout, out.String())

	// An empty list that exits 0 would read as "nothing depends on this".
	res := report.Resolution
	if !report.Resolved() {
		say("%q matches too many nodes to pick one, so nothing was traversed; "+
			"pass an exact name or scope it with repo:, kind: or file:", report.Target)
		return usageError
	}
	if res != nil && res.Ambiguous {
		say("%q matched several nodes; this report is about %s. "+
			"Pass that name, or a scope, to ask without the guess", query, res.Matched)
	}
	for _, t := range report.Targets {
		if t.Resolution != nil && t.Resolution.Ambiguous {
			say("%q matched several nodes; this report counts it as %s. "+
				"Pass that name, or a scope, to ask without the guess", t.Query, t.Resolution.Matched)
		}
	}
	return 0
}

// splitImpactPositionals reads the last of several arguments as the repository or
// config when it is a directory or file that exists, as resolveTarget tells the two
// apart; the others are targets.
func splitImpactPositionals(args []string) (targets []string, repoArg string) {
	last := len(args) - 1
	if last > 0 && pathExists(args[last]) {
		return args[:last], args[last]
	}
	return args, ""
}

// isBareScope reports whether arg is a scope prefix naming nothing to look for, as
// 'kind:symbol Alpha' leaves when it is not quoted.
func isBareScope(arg string) bool {
	if strings.Contains(arg, " ") {
		return false
	}
	// After a slash the prefix carries a name: kind:symbol/Alpha, file:pkg/a//Alpha.
	if strings.HasPrefix(arg, "file:") {
		return !strings.Contains(arg, "//")
	}
	return (strings.HasPrefix(arg, "repo:") || strings.HasPrefix(arg, "kind:")) && !strings.Contains(arg, "/")
}

// writeImpactHead reports false when nothing was traversed.
func writeImpactHead(w *strings.Builder, report impact.Report) bool {
	res := report.Resolution
	if res != nil && res.Matched == "" {
		fmt.Fprintf(w, "%q matches several nodes; none was picked. Candidates:\n", res.Query)
		for _, c := range res.Candidates {
			fmt.Fprintf(w, "  %s (%s)  %s\n", c.Name, c.Kind, c.File)
		}
		return false
	}
	if lines := report.TargetLines(); len(lines) > 0 {
		fmt.Fprintf(w, "the union of %d targets, a dependent of several counted once:\n", len(lines))
		for _, line := range lines {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
	n := len(report.Seeds)
	switch {
	case n > 0 && report.SeedKind == impact.SeedsNamespace:
		fmt.Fprintf(w, "%s is a namespace; this is the impact of it and the %d symbols nested under it\n", report.Target, n)
	case n > 0 && report.SeedKind == impact.SeedsDirectory:
		fmt.Fprintf(w, "%s is a directory; this is the impact of the %d symbols declared beneath it\n", report.Target, n)
	case n > 0 && report.SeedKind == impact.SeedsPackage:
		fmt.Fprintf(w, "%s is a package; its %d own symbols are walked from as part of it, not listed as its dependents\n", report.Target, n)
	case n > 0 && report.SeedKind == impact.SeedsFamily:
		fmt.Fprintf(w, "%s has %d owners (an interface's method and its implementations); this is the impact of all of them\n", report.Target, n)
	case n > 0 && res != nil:
		fmt.Fprintf(w, "%s is a file, not a node; this is the impact of the %d symbols it declares\n", res.Matched, n)
	case res != nil:
		fmt.Fprintf(w, "resolved %q to %s\n", res.Query, res.Matched)
	}
	if res != nil && len(res.Alternatives) > 0 {
		fmt.Fprintf(w, "  also matched: %s\n", strings.Join(res.Alternatives, ", "))
	}
	if note := impact.SharedNameNote(report.TargetDeclarations); note != "" {
		fmt.Fprintln(w, note)
	}
	if report.Summary == "" {
		fmt.Fprintln(w, "No dependents found.")
	} else {
		fmt.Fprintln(w, report.Summary)
	}
	writeImpactModules(w, report)
	if lines := report.EndpointLines(40); len(lines) > 0 {
		w.WriteString("\n" + strings.ToLower(lines[0][:1]) + lines[0][1:] + "\n")
		for _, l := range lines[1:] {
			w.WriteString("  " + l + "\n")
		}
	}
	if lines := report.CallerLines(40); len(lines) > 0 {
		w.WriteString("\n" + strings.ToLower(lines[0][:1]) + lines[0][1:] + "\n")
		for _, l := range lines[1:] {
			w.WriteString("  " + l + "\n")
		}
	}
	return true
}

// writeImpactModules lists the packages that depend on a package target, by hop.
// It comes before the symbol walk: for a package, that list is the answer.
func writeImpactModules(w *strings.Builder, report impact.Report) {
	if len(report.Modules) == 0 {
		return
	}
	byDepth := map[int][]string{}
	for _, m := range report.Modules {
		name := m.Module
		if m.Repo != "" {
			name = m.Repo + ":" + name
		}
		byDepth[m.Depth] = append(byDepth[m.Depth], name)
	}
	fmt.Fprintf(w, "\ndependent packages (%d; %d direct):\n", len(report.Modules), len(byDepth[1]))
	depths := make([]int, 0, len(byDepth))
	for d := range byDepth {
		depths = append(depths, d)
	}
	sort.Ints(depths)
	for _, d := range depths {
		fmt.Fprintf(w, "  %d: %s\n", d, strings.Join(byDepth[d], ", "))
	}
}

func writeImpactSummary(w *strings.Builder, report impact.Report) {
	if !writeImpactHead(w, report) {
		return
	}
	byKind, byModule := map[string]int{}, map[string]int{}
	depths := impactDepths(report.ByDepth)
	shown := 0
	for _, d := range depths {
		shown += len(report.ByDepth[d])
		for _, n := range report.ByDepth[d] {
			byKind[n.Kind]++
			byModule[impactModule(n)]++
		}
	}
	counts := func(title string, tally map[string]int, limit int) {
		if len(tally) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s:\n", title)
		for _, key := range topTally(tally, limit) {
			fmt.Fprintf(w, "  %-40s %d\n", key, tally[key])
		}
	}
	counts("by kind", byKind, len(byKind))
	if len(depths) > 0 {
		fmt.Fprint(w, "\nby depth:\n")
		for _, d := range depths {
			fmt.Fprintf(w, "  %-40d %d\n", d, len(report.ByDepth[d]))
		}
	}
	counts("modules with the most dependents", byModule, 5)
	writeImpactRiders(w, report)
	if report.Forward != nil {
		forward := map[string]int{}
		for _, n := range report.Forward.Nodes {
			if n.Depth > 0 {
				forward[n.Kind]++
			}
		}
		counts("what the target depends on, by kind", forward, len(forward))
	}
	if report.Stats.Truncated {
		// Not Stats.NodesVisited: that counts the walk, the target included, not what was kept.
		fmt.Fprintf(w, "\nThe counts above cover the %d dependents --max-nodes allowed; the total of %d is exact.\n",
			shown, report.TotalDependents)
	}
}

func writeImpactList(w *strings.Builder, report impact.Report) {
	if !writeImpactHead(w, report) {
		return
	}
	nodes := func(byDepth map[int][]facts.TraversalNode) {
		for _, d := range impactDepths(byDepth) {
			fmt.Fprintf(w, "\ndepth %d (%d):\n", d, len(byDepth[d]))
			for _, n := range byDepth[d] {
				where := n.File
				if n.Line > 0 {
					where = fmt.Sprintf("%s:%d", n.File, n.Line)
				}
				fmt.Fprintf(w, "  %s (%s)  %s\n", n.Name, n.Kind, where)
			}
		}
	}
	nodes(report.ByDepth)
	writeImpactRiders(w, report)
	if report.Forward != nil {
		forward := map[int][]facts.TraversalNode{}
		for _, n := range report.Forward.Nodes {
			if n.Depth > 0 {
				forward[n.Depth] = append(forward[n.Depth], n)
			}
		}
		if len(forward) > 0 {
			fmt.Fprint(w, "\nwhat the target depends on:\n")
			nodes(forward)
		}
	}
	if report.Stats.Truncated {
		fmt.Fprintf(w, "\nThe list stops at --max-nodes; the total of %d is exact.\n", report.TotalDependents)
	}
}

func writeImpactRiders(w *strings.Builder, report impact.Report) {
	if len(report.CrossRepoImpact) > 0 {
		fmt.Fprintf(w, "\nother repositories with a dependent:\n  %s\n", strings.Join(report.CrossRepoImpact, "\n  "))
	}
	if len(report.GoverningIntent) > 0 {
		fmt.Fprint(w, "\ngoverning pages:\n")
		for _, page := range report.GoverningIntent {
			line := page.Page
			if page.Type != "" || page.Status != "" {
				line += "  (" + strings.TrimSpace(page.Type+" "+page.Status) + ")"
			}
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}

func impactDepths(byDepth map[int][]facts.TraversalNode) []int {
	depths := make([]int, 0, len(byDepth))
	for d := range byDepth {
		depths = append(depths, d)
	}
	sort.Ints(depths)
	return depths
}

func impactModule(n facts.TraversalNode) string {
	if dir := path.Dir(n.File); n.File != "" && dir != "" {
		return dir
	}
	return n.Name
}

func topTally(tally map[string]int, limit int) []string {
	keys := make([]string, 0, len(tally))
	for key := range tally {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if tally[keys[i]] != tally[keys[j]] {
			return tally[keys[i]] > tally[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys
}

// writeImpactJSONError is the --json answer when nothing could be traversed: the
// query, the candidates (none) and why.
func writeImpactJSONError(w io.Writer, query string, err error) {
	doc, _ := json.MarshalIndent(struct {
		Resolution struct {
			Query      string   `json:"query"`
			Candidates []string `json:"candidates"`
		} `json:"resolution"`
		Error string `json:"error"`
	}{Resolution: struct {
		Query      string   `json:"query"`
		Candidates []string `json:"candidates"`
	}{Query: query, Candidates: []string{}}, Error: err.Error()}, "", "  ")
	_, _ = w.Write(append(doc, '\n'))
}
