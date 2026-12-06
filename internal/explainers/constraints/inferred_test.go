package constraints

import (
	"context"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// inferredStore holds one module edge the module-edges binder inferred, from
// Sources/SaveCore to Sources/DiskCore, and one an extractor read, from
// Sources/AppCore to Sources/DiskCore.
func inferredStore(rule facts.Fact) *facts.Store {
	store := facts.NewStore()
	store.Add(
		componentIntent("cores", "Sources/SaveCore/** Sources/DiskCore/** Sources/AppCore/**"),
		rule,
		facts.Fact{Kind: facts.KindModule, Name: "Sources/SaveCore", File: "Sources/SaveCore"},
		facts.Fact{Kind: facts.KindModule, Name: "Sources/DiskCore", File: "Sources/DiskCore"},
		facts.Fact{Kind: facts.KindModule, Name: "Sources/AppCore", File: "Sources/AppCore"},
		facts.Fact{Kind: facts.KindDependency, Name: "module-edge: Sources/SaveCore -> Sources/DiskCore",
			File: "Sources/SaveCore/Save.swift", Line: 3,
			Props:     map[string]any{facts.PropDerived: facts.DerivedSymbolRollup, facts.PropSymbolEdges: 1},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "Sources/DiskCore"}}},
		facts.Fact{Kind: facts.KindDependency, Name: "Sources/AppCore -> DiskCore",
			File: "Sources/AppCore/App.swift", Line: 1,
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "Sources/DiskCore"}}},
	)
	return store
}

func verdictsBy(t *testing.T, store *facts.Store, id string) map[string]facts.Insight {
	t.Helper()
	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]facts.Insight{}
	for _, in := range insights {
		if strings.Contains(in.Title, id+" violated") {
			out[in.Title] = in
		}
	}
	return out
}

// A breach on an inferred module edge is a candidate below check's 1.0 floor and
// says the edge is inferred; a breach on an import the extractor read stays a
// decided one at 1.0.
func TestExplain_BreachOnAnInferredEdgeIsACandidate(t *testing.T) {
	got := verdictsBy(t, inferredStore(ruleIntent("cores-stay-apart", "cores", "cores", "imports", "contracts only")), "cores-stay-apart")
	var inferred, read *facts.Insight
	for title, in := range got {
		in := in
		switch {
		case strings.Contains(title, "module-edge: Sources/SaveCore"):
			inferred = &in
		case strings.Contains(title, "Sources/AppCore -> DiskCore"):
			read = &in
		}
	}
	if inferred == nil || read == nil {
		t.Fatalf("verdicts = %v, want one on each edge", got)
	}
	if inferred.Confidence != inferredEdgeConfidence {
		t.Errorf("inferred edge confidence = %v, want %v", inferred.Confidence, inferredEdgeConfidence)
	}
	if !strings.Contains(inferred.Description, "inferred from 1 resolved symbol edge") || strings.Contains(inferred.Description, "decided-rule breach, not a heuristic") {
		t.Errorf("inferred edge description = %q", inferred.Description)
	}
	if read.Confidence != 1.0 || !strings.Contains(read.Description, "measures exactly this edge") {
		t.Errorf("read edge = %v %q, want a decided breach", read.Confidence, read.Description)
	}
}

// A forbid_reach path with an inferred hop is a candidate too.
func TestExplain_ReachThroughAnInferredHopIsACandidate(t *testing.T) {
	store := inferredStore(formRuleIntent("save-never-reaches-disk", map[string]any{"forbid_reach": "save", "to": "disk", "via": "imports"}))
	store.Add(componentIntent("save", "Sources/SaveCore/**"), componentIntent("disk", "Sources/DiskCore/**"))
	got := verdictsBy(t, store, "save-never-reaches-disk")
	if len(got) == 0 {
		t.Fatal("no reach verdict")
	}
	for _, in := range got {
		if in.Confidence != inferredEdgeConfidence || !strings.Contains(in.Description, "inferred from resolved symbol edges") {
			t.Errorf("reach verdict = %v %q", in.Confidence, in.Description)
		}
	}
}

// A breach on an import read inside #if names the condition, so a reader can tell
// a breach in every build from one in the builds the condition selects; a call
// made only inside a block does the same.
func TestExplain_BreachOnAConditionalEdgeNamesTheCondition(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		componentIntent("app", "Sources/App/**"),
		componentIntent("faults", "Sources/Faults/**"),
		ruleIntent("app-ships-without-faults", "app", "faults", "imports", "test builds only"),
		ruleIntent("app-never-calls-faults", "app", "faults", "calls", "test builds only"),
		facts.Fact{Kind: facts.KindModule, Name: "Sources/App", File: "Sources/App"},
		facts.Fact{Kind: facts.KindModule, Name: "Sources/Faults", File: "Sources/Faults"},
		facts.Fact{Kind: facts.KindSymbol, Name: "Sources/Faults.inject", File: "Sources/Faults/Faults.swift"},
		facts.Fact{Kind: facts.KindDependency, Name: "Sources/App -> Sources/Faults", File: "Sources/App/App.swift", Line: 2,
			Props:     map[string]any{facts.PropConditional: true, facts.PropCondition: "WITH_FAULTS"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "Sources/Faults"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "Sources/App.run", File: "Sources/App/App.swift", Line: 5,
			Props: map[string]any{
				facts.PropConditionalCalls:          []string{"Sources/Faults.inject"},
				facts.PropConditionalCallConditions: []string{"WITH_FAULTS"},
			},
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "Sources/Faults.inject"}}},
	)
	for _, id := range []string{"app-ships-without-faults", "app-never-calls-faults"} {
		got := verdictsBy(t, store, id)
		if len(got) != 1 {
			t.Fatalf("%s verdicts = %v, want 1", id, got)
		}
		for _, in := range got {
			if !strings.Contains(in.Description, "compiled only when WITH_FAULTS holds") || in.Confidence != 1.0 {
				t.Errorf("%s = %v %q, want the condition named at 1.0", id, in.Confidence, in.Description)
			}
			if len(in.Evidence) == 0 || !strings.Contains(in.Evidence[0].Detail, "#if WITH_FAULTS") {
				t.Errorf("%s evidence = %+v", id, in.Evidence)
			}
		}
	}
}
