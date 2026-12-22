// Package workflowsteps resolves, across the repositories of a multi-repo snapshot,
// the workflow steps each repository left unresolved.
package workflowsteps

import (
	"context"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// Binder records in cross_repo_steps how each step a repository left unresolved
// resolves against the contracts the other loaded repositories declare, and makes
// the workflow depend on the one contract a resolved step runs.
//
// A step resolves inside its own repository first, at extraction, and that record
// (workflow_steps) is never rewritten: a contract the repository declares itself
// wins, so only an unresolved step is looked up elsewhere. One declaration in the
// other repositories resolves it; several, in one repository or across several, are
// ambiguous and link nowhere, every one listed with its repository; none leaves it
// unresolved, which in a multi-repo snapshot says no loaded repository declares the
// name.
type Binder struct{}

// New returns the binder.
func New() *Binder { return &Binder{} }

// Name identifies the binder.
func (b *Binder) Name() string { return "workflow-steps" }

// Stage is pre-link: the workflow signal reads cross_repo_steps during linking.
func (b *Binder) Stage() plugin.BindStage { return plugin.StagePreLink }

// declaration is one node contract a repository declares.
type declaration struct {
	Repo string
	Path string // the contract's file_ref name, relative to its repository
}

// Bind sets cross_repo_steps and the depends_on of each resolved step.
func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	if len(store.RepoLabels()) < 2 {
		return nil
	}
	declarers := map[string][]declaration{}
	names := map[string]map[string]bool{} // repo -> fact names, to keep a link from landing at home
	for _, f := range store.FactsRef() {
		if names[f.Repo] == nil {
			names[f.Repo] = map[string]bool{}
		}
		names[f.Repo][f.Name] = true
		if f.Kind != facts.KindFileRef {
			continue
		}
		if name := f.PropString(facts.PropContractName); name != "" && f.Repo != "" {
			declarers[name] = append(declarers[name], declaration{Repo: f.Repo, Path: f.Name})
		}
	}
	for _, list := range declarers {
		slices.SortFunc(list, func(a, b declaration) int {
			if c := strings.Compare(a.Repo, b.Repo); c != 0 {
				return c
			}
			return strings.Compare(a.Path, b.Path)
		})
	}
	store.UpdateWhere(func(f *facts.Fact) {
		if f.Kind != facts.KindFileRef {
			return
		}
		var records []map[string]any
		placed := Steps(f.PropAny(facts.PropTargetRepos))
		for _, step := range Steps(f.PropAny(facts.PropWorkflowSteps)) {
			if str(step["resolution"]) != "unresolved" {
				continue
			}
			target := str(step["target"])
			var found []declaration
			for _, d := range declarers[target] {
				if d.Repo != f.Repo {
					found = append(found, d)
				}
			}
			resolution := "unresolved"
			switch {
			case len(found) == 1:
				resolution = "resolved"
			case len(found) > 1:
				resolution = "ambiguous"
			}
			candidates := make([]map[string]any, 0, len(found))
			for _, d := range found {
				candidates = append(candidates, map[string]any{"repo": d.Repo, "path": d.Path})
			}
			record := map[string]any{
				"index":      step["index"],
				"line":       step["line"],
				"target":     target,
				"resolution": resolution,
				"candidates": candidates,
			}
			if id := str(step["step_id"]); id != "" {
				record["step_id"] = id
			}
			records = append(records, record)
			// The relation names its target by path and target_repos names the
			// repository, so two repositories holding the same path keep two links
			// with two ids. A reader matching by name alone would still land on a
			// fact of that path in the workflow's own repository, so the step is
			// recorded and not linked then.
			if resolution == "resolved" && !names[f.Repo][found[0].Path] {
				placed = place(f, placed, found[0])
			}
		}
		if len(placed) > 0 {
			f.SetProp(facts.PropTargetRepos, placed)
		}
		if len(records) == 0 {
			delete(f.Props, facts.PropCrossRepoSteps)
			return
		}
		f.SetProp(facts.PropCrossRepoSteps, records)
	})
	return nil
}

// Steps reads a step list prop in either shape it takes: as the extractor built it,
// or decoded from JSON.
func Steps(v any) []map[string]any {
	switch list := v.(type) {
	case []map[string]any:
		return list
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// place links f to the contract d declares, once per repository and path: a
// depends_on naming the path, and a target_repos entry naming the repository.
// Binding again finds the entry and adds nothing.
func place(f *facts.Fact, placed []map[string]any, d declaration) []map[string]any {
	for _, e := range placed {
		if str(e["kind"]) == facts.RelDependsOn && str(e["target"]) == d.Path && str(e["repo"]) == d.Repo {
			return placed
		}
	}
	f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelDependsOn, Target: d.Path})
	placed = append(placed, map[string]any{"kind": facts.RelDependsOn, "target": d.Path, "repo": d.Repo})
	slices.SortFunc(placed, func(a, b map[string]any) int {
		if c := strings.Compare(str(a["target"]), str(b["target"])); c != 0 {
			return c
		}
		return strings.Compare(str(a["repo"]), str(b["repo"]))
	})
	return placed
}
