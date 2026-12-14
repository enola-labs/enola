package server

// The tools that answer from declared intent: governing_intent, constraints_for
// and plan_check.

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/explainers/constraints"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plan"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// registerGoverningIntentTool registers the governing_intent tool.
func (s *Server) registerGoverningIntentTool() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name: "governing_intent",
		Description: "Knowledge to code and back. For a fact or file: the knowledge pages whose anchors cover its file, each with type, status and outgoing relations, so the trail continues past the first hop. " +
			"For a compiled page path: its anchors with measured coverage (files and facts under each). " +
			"Cheaper than impact_analysis when the question is governance, not blast radius.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args governingIntentArgs) (*mcp.CallToolResult, any, error) {
		store := s.eng.Store()
		if store.Count() == 0 {
			return errorResult("No facts available. Run generate_snapshot first."), nil, nil
		}
		graph := store.Graph()
		if graph == nil {
			return errorResult("No graph available. Run generate_snapshot first."), nil, nil
		}
		if args.Target == "" {
			return errorResult("target is required"), nil, nil
		}
		if !graph.HasCompiledPages() {
			return textResult("No knowledge pages are compiled into this snapshot — the reverse query was not asked. " +
				"Pages opt in with an enola_intent page declaration and compile at snapshot time; see docs/INTENT.md."), nil, nil
		}

		if cov, found := graph.GovernedByPage(args.Target); found {
			return textResult(capTokens(renderGovernedCode(args.Target, cov), args.MaxTokens, false)), nil, nil
		}

		type site struct{ repo, file string }
		var sites []site
		seen := map[site]bool{}
		add := func(repo, file string) {
			st := site{repo, file}
			if repo != "" && file != "" && !seen[st] {
				seen[st] = true
				sites = append(sites, st)
			}
		}
		for _, m := range store.LookupByExactName(args.Target) {
			if m.Kind == facts.KindIntent || (args.Repo != "" && m.Repo != args.Repo) {
				continue
			}
			add(m.Repo, m.File)
		}
		if len(sites) == 0 {
			for _, f := range store.All() {
				if f.Kind == facts.KindIntent || f.File == "" || f.Repo == "" ||
					(args.Repo != "" && f.Repo != args.Repo) {
					continue
				}
				if f.File == args.Target || f.IdentityFile() == args.Target {
					add(f.Repo, f.File)
				}
			}
		}
		if len(sites) == 0 {
			return textResult(fmt.Sprintf("Nothing measured matches %q — not a compiled page, an exact fact name, or a measured file path. "+
				"File paths join in the label-prefixed and repo-relative forms; pass repo= to scope one.", args.Target)), nil, nil
		}
		var sb strings.Builder
		if len(sites) > maxGoverningSites {
			// Said first, so a token cap on the sections below cannot cut it off.
			var rest []string
			for i, st := range sites[maxGoverningSites:] {
				if i == maxGoverningRestNamed {
					rest = append(rest, fmt.Sprintf("and %d more", len(sites)-maxGoverningSites-i))
					break
				}
				rest = append(rest, fmt.Sprintf("%s (%s)", st.file, st.repo))
			}
			fmt.Fprintf(&sb, "%d files match %q; the first %d are shown. Not shown: %s. "+
				"Ask for one of those files as the target, or pass repo= to scope.\n\n",
				len(sites), args.Target, maxGoverningSites, strings.Join(rest, ", "))
			sites = sites[:maxGoverningSites]
		}
		for i, st := range sites {
			if i > 0 {
				sb.WriteString("\n---\n\n")
			}
			fmt.Fprintf(&sb, "### %s (%s)\n\n", st.file, st.repo)
			pages := graph.GoverningIntentForFile(st.repo, st.file)
			if len(pages) == 0 {
				sb.WriteString("No knowledge page anchors this file — asked, none governs.\n")
				continue
			}
			writeGoverningIntent(&sb, pages)
		}
		return textResult(capTokens(sb.String(), args.MaxTokens, false)), nil, nil
	})
}

// maxGoverningSites is how many files governing_intent answers for at once, when a
// target name is declared in several. maxGoverningRestNamed is how many of the rest the
// answer names before it only counts them.
const (
	maxGoverningSites     = 5
	maxGoverningRestNamed = 20
)

// registerConstraintsForTool registers the constraints_for tool.
func (s *Server) registerConstraintsForTool() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name: "constraints_for",
		Description: "The pre-edit contract for a file or fact; ask BEFORE editing. Returns the constraint components containing it (each naming its declaring repo), every rule binding them (words, because:, mode), and violations naming it: " +
			"the snapshot's law, with generated_at and drift. Guidance rules carry advice, mode, and exemplar presence. " +
			"The file may not exist yet. Matching is exact and fail-closed. Repo/prefixed target locates the file; serviceless components declared elsewhere still apply, labelled.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args constraintsForArgs) (*mcp.CallToolResult, any, error) {
		store := s.eng.Store()
		if store.Count() == 0 {
			return errorResult("No facts available. Run generate_snapshot first."), nil, nil
		}
		if args.Target == "" {
			return errorResult("target is required"), nil, nil
		}
		target := filepath.ToSlash(s.normalizeToRelative(args.Target))
		repo, target, err := s.constraintsScope(target, args.Repo)
		if err != nil {
			return errorResult(err.Error()), nil, nil
		}
		bindings, declared := constraints.ContractForRepo(store, target, repo)
		if !declared {
			return textResult("No constraint components are compiled into this snapshot — the contract was not asked. " +
				"Components and rules are declared in enola-intent.yaml or under enola/constraints/ (or a cluster config's intent: entry), never on a page, and compile at snapshot time; see docs/CONSTRAINTS.md."), nil, nil
		}
		resp := constraintsForResponse{Target: target, Repo: repo, Snapshot: s.constraintsProvenance(), Components: bindings}
		if snap := s.eng.Snapshot(); snap != nil {
			resp.Violations = constraints.ViolationsReferencing(snap.Insights, target)
		}
		return jsonResultCapped(resp, args.MaxTokens)
	})
}

// constraintsScope resolves which repository a constraints_for target file
// is in, as planTarget does for plan_check: repo names it outright, a
// label-prefixed target names it by prefix, and the two disagreeing is
// refused rather than guessed. The attribution only locates the file — a
// serviceless component another repository declared still applies to it, as
// the explainer enforces it, and stays in the answer under its repo label.
// With neither, the answer is per declaring repository — never an unlabelled
// union, and a prefixed target never reads as "no rule governs this file".
func (s *Server) constraintsScope(target, repo string) (string, string, error) {
	repos := s.eng.RepoPaths()
	if len(repos) <= 1 {
		if repo != "" {
			for label := range repos {
				if repo != label {
					return "", "", fmt.Errorf("repo %q is not in this snapshot; its repository is %s", repo, label)
				}
			}
		}
		return repo, strings.TrimPrefix(target, repo+"/"), nil
	}
	labels := make([]string, 0, len(repos))
	for l := range repos {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	if repo != "" {
		if _, ok := repos[repo]; !ok {
			return "", "", fmt.Errorf("repo %q is not in this snapshot; its repositories are %s", repo, strings.Join(labels, ", "))
		}
	}
	byLength := append([]string(nil), labels...)
	sort.Slice(byLength, func(i, j int) bool { return len(byLength[i]) > len(byLength[j]) })
	for _, l := range byLength {
		if strings.HasPrefix(target, l+"/") {
			if repo != "" && repo != l {
				return "", "", fmt.Errorf("target %q is in %s but repo is %q; pass one or the other", target, l, repo)
			}
			return l, strings.TrimPrefix(target, l+"/"), nil
		}
	}
	return repo, target, nil
}

// registerPlanCheckTool registers the plan_check tool.
func (s *Server) registerPlanCheckTool() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name: "plan_check",
		Description: "Plan a change BEFORE editing. For each target (paths that may not exist yet, or exact fact names): the constraint components and rules governing it, with mode and declared because:, plus its blast radius (fan-in and fan-out, capped samples with exact counts). " +
			"With patch, the counterfactual: the diff is applied to a scratch copy (the working tree is never touched) and the constraint verdicts that WOULD appear are reported as new, resolved or unchanged. " +
			"Rules are read from the working tree, so an edit to them counts without regenerating. A report, not a gate. Returns JSON.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args planCheckArgs) (*mcp.CallToolResult, any, error) {
		store := s.eng.Store()
		if store.Count() == 0 {
			return errorResult("No facts available. Run generate_snapshot first."), nil, nil
		}
		if len(args.Paths) == 0 && len(args.Symbols) == 0 && args.Patch == "" {
			return errorResult("nothing to plan: give paths, symbols, or patch"), nil, nil
		}
		target, err := s.planTarget(store, args)
		if err != nil {
			return errorResult(err.Error()), nil, nil
		}
		repoPath, label, paths := target.repoPath, target.label, target.paths
		measured := store.All()
		if target.multi {
			// Only this repository's facts: a repo-relative target would otherwise match
			// the same relative path in every other member.
			own := measured[:0:0]
			for _, f := range measured {
				if f.Repo == label {
					own = append(own, f)
				}
			}
			measured = own
		}
		contractStore, err := plan.ContractStore(repoPath, measured, s.eng.Config().Intent[label])
		if err != nil {
			return errorResult(err.Error()), nil, nil
		}
		info := plan.SnapshotInfo{GeneratedAt: s.snapshotGeneratedAt(), Staleness: s.stalenessOf(repoPath)}
		deps := plan.Deps{
			RepoPath:      repoPath,
			RepoLabel:     label,
			Store:         contractStore,
			Snapshot:      info,
			OutputDirName: s.eng.Config().Output.Dir,
			NewEngine:     s.planFactory,
		}
		report, err := plan.Compute(ctx, plan.Request{Paths: paths, Symbols: args.Symbols, Patch: []byte(args.Patch)}, deps)
		if err != nil {
			return errorResult(err.Error()), nil, nil
		}
		return jsonResultCapped(report, args.MaxTokens)
	})
}

// snapshotGeneratedAt is when the loaded snapshot was generated, or "" with none.
func (s *Server) snapshotGeneratedAt() string {
	if snap := s.eng.Snapshot(); snap != nil {
		return snap.Meta.GeneratedAt
	}
	return ""
}

// stalenessOf summarizes how a repository's working tree has moved since its
// snapshot, or "" when it has not or the check failed.
func (s *Server) stalenessOf(repoPath string) string {
	if d, err := s.driftOf(repoPath); err == nil && (d.Unknown || d.Any()) {
		return d.Summary(5)
	}
	return ""
}

// constraintsSnapshotNote is what a drifted constraints_for answer says about its law.
const constraintsSnapshotNote = "The rules and violations are this snapshot's compiled law, the one the constraints explainer verdicts, " +
	"not the working tree's: a declaration edited since generated_at is not in this answer until generate_snapshot. " +
	"plan_check reads the rules from the working tree."

// constraintsProvenance says which state of the law a constraints_for answer comes
// from. The answer reads the snapshot's compiled declarations on purpose, so that the
// contract is exactly the one the explainer verdicts; the working tree may have moved
// on since, and only the payload can tell the reader so. In a multi-repo snapshot each
// drifted member is named, because the target carries no repository of its own.
func (s *Server) constraintsProvenance() plan.SnapshotInfo {
	info := plan.SnapshotInfo{GeneratedAt: s.snapshotGeneratedAt()}
	repos := s.eng.RepoPaths()
	if len(repos) <= 1 {
		if repoPath := s.currentRepoPath(); repoPath != "" {
			info.Staleness = s.stalenessOf(repoPath)
		}
	} else {
		labels := make([]string, 0, len(repos))
		for l := range repos {
			labels = append(labels, l)
		}
		sort.Strings(labels)
		var parts []string
		for _, l := range labels {
			if st := s.stalenessOf(repos[l]); st != "" {
				parts = append(parts, l+": "+st)
			}
		}
		info.Staleness = strings.Join(parts, "; ")
	}
	if info.Staleness != "" {
		info.Note = constraintsSnapshotNote
	}
	return info
}

// planScope is the one repository a plan_check call is about, and its targets
// relative to that repository's root.
type planScope struct {
	repoPath, label string
	paths           []string
	multi           bool
}

// planTarget resolves which repository a plan_check call is about. A plan is one
// repository's: its declarations govern it and a patch applies to its tree. In a
// multi-repo snapshot that repository used to be the primary one, whichever was
// indexed last, whatever the targets named, so a golf/ path was planned against another
// member's rules and drift. Now label-prefixed paths and fact names select it, repo
// names it outright, and targets in two repositories are refused rather than guessed.
func (s *Server) planTarget(store *facts.Store, args planCheckArgs) (planScope, error) {
	repos := s.eng.RepoPaths()
	if len(repos) <= 1 {
		repoPath := s.currentRepoPath()
		if repoPath == "" {
			return planScope{}, fmt.Errorf("no snapshot available; run generate_snapshot first")
		}
		paths := make([]string, 0, len(args.Paths))
		for _, p := range args.Paths {
			paths = append(paths, s.normalizeToRelative(p))
		}
		return planScope{repoPath: repoPath, label: filepath.Base(repoPath), paths: paths}, nil
	}

	labels := make([]string, 0, len(repos))
	for l := range repos {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	if args.Repo != "" {
		if _, ok := repos[args.Repo]; !ok {
			return planScope{}, fmt.Errorf("repo %q is not in this snapshot; its repositories are %s", args.Repo, strings.Join(labels, ", "))
		}
	}
	named := map[string]bool{}
	if args.Repo != "" {
		named[args.Repo] = true
	}
	// A path's repository is its label prefix, longest first so golf-ui/ is not read as golf.
	byLength := append([]string(nil), labels...)
	sort.Slice(byLength, func(i, j int) bool { return len(byLength[i]) > len(byLength[j]) })
	type split struct{ label, rel string }
	splits := make([]split, 0, len(args.Paths))
	for _, p := range args.Paths {
		p = filepath.ToSlash(s.normalizeToRelative(p))
		sp := split{rel: p}
		for _, l := range byLength {
			if strings.HasPrefix(p, l+"/") {
				sp = split{label: l, rel: strings.TrimPrefix(p, l+"/")}
				break
			}
		}
		if sp.label == "" && args.Repo == "" {
			return planScope{}, fmt.Errorf("path %q names no repository: prefix it with its repo label (%s) or pass repo", p, strings.Join(labels, ", "))
		}
		if sp.label != "" {
			named[sp.label] = true
		}
		splits = append(splits, sp)
	}
	// A fact name selects its repository only when repo does not: the same name can be
	// declared in several members, and an explicit repo is the caller settling that.
	if args.Repo == "" {
		for _, sym := range args.Symbols {
			for _, f := range store.LookupByExactName(sym) {
				if f.Repo != "" {
					named[f.Repo] = true
				}
			}
		}
	}
	if len(named) == 0 {
		return planScope{}, fmt.Errorf("cannot tell which repository this plan is for: pass repo (%s)", strings.Join(labels, ", "))
	}
	if len(named) > 1 {
		got := make([]string, 0, len(named))
		for l := range named {
			got = append(got, l)
		}
		sort.Strings(got)
		return planScope{}, fmt.Errorf("the targets are in %s; a plan covers one repository's declarations, so plan each separately", strings.Join(got, " and "))
	}
	var label string
	for l := range named {
		label = l
	}
	paths := make([]string, 0, len(splits))
	for _, sp := range splits {
		paths = append(paths, sp.rel)
	}
	return planScope{repoPath: repos[label], label: label, paths: paths, multi: true}, nil
}

// governingIntentArgs are the arguments for the governing_intent tool.
type governingIntentArgs struct {
	Target    string `json:"target" jsonschema:"An exact fact name, a file path (repo-relative or label-prefixed), or a compiled page path."`
	Repo      string `json:"repo,omitempty" jsonschema:"Repo label, when the file path is measured in more than one repo."`
	MaxTokens int    `json:"max_tokens,omitempty" jsonschema:"Approximate token cap on the output. Default: none."`
}

// constraintsForArgs are the arguments for the constraints_for tool.
type constraintsForArgs struct {
	Target    string `json:"target" jsonschema:"Repo-relative or label-prefixed file path (may not exist yet) or exact fact name."`
	Repo      string `json:"repo,omitempty" jsonschema:"Repo label of the file's repository."`
	MaxTokens int    `json:"max_tokens,omitempty" jsonschema:"Approximate token cap on the output. Default: none."`
}

type planCheckArgs struct {
	Paths     []string `json:"paths,omitempty" jsonschema:"Repo-relative file paths the change touches; they may not exist yet."`
	Symbols   []string `json:"symbols,omitempty" jsonschema:"Exact fact names the change touches."`
	Patch     string   `json:"patch,omitempty" jsonschema:"A unified diff to evaluate on a scratch copy; the working tree is never touched."`
	Repo      string   `json:"repo,omitempty" jsonschema:"Repo label, in a multi-repo snapshot. Inferred from label-prefixed paths and fact names when omitted; needed for a patch, whose paths are relative to one repository."`
	MaxTokens int      `json:"max_tokens,omitempty" jsonschema:"Approximate token cap on the output. Default: none."`
}

// constraintsForResponse is the constraints_for tool's JSON shape: the
// components containing the target, each with the rules binding it, plus the
// constraint violations the snapshot measured whose evidence names the target.
// Snapshot says which state of the law that is, as plan_check's does; it comes
// before the components so a capped answer still carries it.
type constraintsForResponse struct {
	Target     string                         `json:"target"`
	Repo       string                         `json:"repo,omitempty"`
	Snapshot   plan.SnapshotInfo              `json:"snapshot"`
	Components []constraints.ComponentBinding `json:"components"`
	Violations []facts.Insight                `json:"violations,omitempty"`
}

// renderImpactCompact renders an impact analysis as a compact markdown summary.
// writeGoverningIntent renders the knowledge pages anchored to the target's
// file — the decision trail governing the code whose blast radius is being
// analyzed. Silence when nothing anchors.
func writeGoverningIntent(sb *strings.Builder, pages []facts.GoverningPage) {
	if len(pages) == 0 {
		return
	}
	sb.WriteString("## Governing intent\n\nKnowledge pages anchored to the target's file:\n\n")
	for _, p := range pages {
		sb.WriteString("- " + p.Page + pageMeta(p.Type, p.Status) + "\n")
		for _, r := range p.Relations {
			sb.WriteString("  - " + r.Rel + " " + r.To + pageMeta(r.ToType, r.ToStatus) + "\n")
		}
	}
	sb.WriteString("\n")
}

// pageMeta renders a page's type/status suffix, empty when neither is set.
func pageMeta(pageType, status string) string {
	var meta []string
	if pageType != "" {
		meta = append(meta, pageType)
	}
	if status != "" {
		meta = append(meta, status)
	}
	if len(meta) == 0 {
		return ""
	}
	return " (" + strings.Join(meta, ", ") + ")"
}

// renderGovernedCode renders the forward half of the reverse query: the
// anchors a page declares and the measured coverage under each — a zero is
// visible rather than silent, since an anchor nothing measures is exactly
// what the caller is looking for.
func renderGovernedCode(page string, cov []facts.AnchorCoverage) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "### %s\n\n", page)
	if len(cov) == 0 {
		sb.WriteString("The page compiles but declares no anchors — it governs no code directly.\n")
		return sb.String()
	}
	sb.WriteString("Declared anchors and measured coverage:\n\n")
	for _, c := range cov {
		fmt.Fprintf(&sb, "- %s %s — %d measured fact(s) in %d file(s)\n", c.Repo, c.Path, c.MeasuredFacts, c.MeasuredFiles)
	}
	return sb.String()
}
