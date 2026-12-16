package workflow

import (
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

type fakeInput struct {
	plugin.SignalInput
	facts []facts.Fact
}

func (f fakeInput) Facts() []facts.Fact { return f.facts }

type fakeEdge struct {
	via, samples []string
}

func (e *fakeEdge) Via(v string)                     { e.via = append(e.via, v) }
func (e *fakeEdge) Confidence(string)                {}
func (e *fakeEdge) Sample(_ plugin.Bucket, v string) { e.samples = append(e.samples, v) }
func (e *fakeEdge) Unverified(plugin.Bucket, int)    {}

type fakeSink struct {
	plugin.EvidenceSink
	edges map[[2]string]*fakeEdge
}

func (s *fakeSink) Edge(c, p string) plugin.EdgeEvidence {
	k := [2]string{c, p}
	if s.edges[k] == nil {
		s.edges[k] = &fakeEdge{}
	}
	return s.edges[k]
}

// A resolved step links the workflow's repository to the contract's; an ambiguous
// or unresolved one links nothing.
func TestAResolvedStepLinksTheRepositories(t *testing.T) {
	cand := func(repo string) map[string]any { return map[string]any{"repo": repo, "path": "nodes/x/contract.yaml"} }
	flow := facts.Fact{Kind: facts.KindFileRef, Repo: "acme", Name: "nodes/flow/contract.yaml", Props: map[string]any{
		facts.PropCrossRepoSteps: []map[string]any{
			{"index": 1, "target": "remote", "resolution": "resolved", "candidates": []map[string]any{cand("market")}},
			{"index": 2, "target": "twice", "resolution": "ambiguous", "candidates": []map[string]any{cand("market"), cand("other")}},
			{"index": 3, "target": "missing", "resolution": "unresolved", "candidates": []map[string]any{}},
		},
	}}
	sink := &fakeSink{edges: map[[2]string]*fakeEdge{}}
	New().Contribute(fakeInput{facts: []facts.Fact{flow}}, sink)
	if len(sink.edges) != 1 {
		t.Fatalf("edges = %v, want one", sink.edges)
	}
	e := sink.edges[[2]string{"acme", "market"}]
	if e == nil || !reflect.DeepEqual(e.via, []string{facts.ViaWorkflow}) || !reflect.DeepEqual(e.samples, []string{"nodes/flow/contract.yaml#1 -> remote"}) {
		t.Errorf("edge acme -> market = %+v", e)
	}
}
