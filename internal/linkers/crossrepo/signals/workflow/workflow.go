// Package workflow links a repository whose workflow runs a contract to the
// repository declaring it.
package workflow

import (
	"fmt"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/linkers/binders/workflowsteps"
	"github.com/enola-labs/enola/pkg/plugin"
)

// Signal turns each step the workflow-steps binder resolved into another repository
// into a cross-repo edge from the workflow's repository to the contract's, sampled
// with the steps that say so. An ambiguous step names several repositories and
// links none of them.
//
// It reports no coverage: a step no loaded repository declares is already recorded
// on the workflow, step by step.
type Signal struct{}

// New returns the signal.
func New() *Signal { return &Signal{} }

func (s *Signal) Name() string { return "workflow" }

func (s *Signal) Phase() plugin.SignalPhase { return plugin.PhaseDirectional }

func (s *Signal) Contribute(in plugin.SignalInput, out plugin.EvidenceSink) {
	for _, f := range in.Facts() {
		if f.Kind != facts.KindFileRef || f.Repo == "" {
			continue
		}
		for _, step := range workflowsteps.Steps(f.PropAny(facts.PropCrossRepoSteps)) {
			if step["resolution"] != "resolved" {
				continue
			}
			candidates := workflowsteps.Steps(step["candidates"])
			if len(candidates) != 1 {
				continue
			}
			repo, _ := candidates[0]["repo"].(string)
			if repo == "" || repo == f.Repo {
				continue
			}
			e := out.Edge(f.Repo, repo)
			e.Via(facts.ViaWorkflow)
			e.Sample(plugin.BucketWorkflowSteps, fmt.Sprintf("%s#%v -> %v", f.Name, step["index"], step["target"]))
		}
	}
}
