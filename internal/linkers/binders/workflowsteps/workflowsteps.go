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
// wins, so only an unresolved step is looked up elsewhere. One other repository's
// declaration resolves it; several are ambiguous and link nowhere, every one listed
// with its repository; none leaves it unresolved, which in a multi-repo snapshot
// says no loaded repository declares the name.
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
			// The relation names its target; a fact of that name in the workflow's own
			// repository would take it, so the step is recorded and not linked then.
			if resolution == "resolved" && !names[f.Repo][found[0].Path] && !hasRelation(f, found[0].Path) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelDependsOn, Target: found[0].Path})
			}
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

func hasRelation(f *facts.Fact, target string) bool {
	for _, r := range f.Relations {
		if r.Kind == facts.RelDependsOn && r.Target == target {
			return true
		}
	}
	return false
}
