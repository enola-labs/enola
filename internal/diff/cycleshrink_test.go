package diff

import (
	"context"
	"testing"

	"github.com/enola-labs/enola/internal/explainers/cycles"
	"github.com/enola-labs/enola/internal/facts"
)

// cycleSnap builds a snapshot of directory modules and their imports, with the
// cycle findings the cycles explainer derives from them, as the engine would.
func cycleSnap(t *testing.T, deps map[string][]string) *facts.Snapshot {
	t.Helper()
	var fs []facts.Fact
	for m, targets := range deps {
		fs = append(fs, facts.Fact{Kind: facts.KindModule, Name: m, File: m, Repo: "r"})
		for _, tgt := range targets {
			fs = append(fs, facts.Fact{
				Kind: facts.KindDependency, Name: m + " -> " + tgt, File: m + "/index.ts", Repo: "r",
				Relations: []facts.Relation{{Kind: facts.RelImports, Target: tgt}},
			})
		}
	}
	store := facts.NewStore()
	store.Add(fs...)
	ins, err := cycles.New().Explain(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	for i := range ins {
		ins[i].Source = "cycles"
	}
	return snap(fs, ins)
}

// A change that only deletes a module from a cycle leaves a smaller cycle whose
// every edge was already there. It is the same cycle, smaller: altered, not new.
func TestCompute_CycleThatLostAMemberIsAltered(t *testing.T) {
	base := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/c"}, "src/c": {"src/d", "src/a"}, "src/d": {"src/a"},
	})
	cur := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/c"}, "src/c": {"src/a"},
	})
	d := Compute(base, cur)
	if len(d.FindingsNew) != 0 || len(d.FindingsNewIncidental) != 0 {
		t.Errorf("a cycle that only lost a member was graded new: %+v %+v", d.FindingsNew, d.FindingsNewIncidental)
	}
	if len(d.FindingsResolved) != 0 || len(d.FindingsResolvedIncidental) != 0 {
		t.Errorf("the larger cycle was graded resolved: %+v %+v", d.FindingsResolved, d.FindingsResolvedIncidental)
	}
	if len(d.FindingsChanged) != 1 {
		t.Fatalf("want the cycle reported altered once, got %+v", d.FindingsChanged)
	}
	c := d.FindingsChanged[0]
	if len(c.Before.Evidence) != 4 || len(c.After.Evidence) != 3 {
		t.Errorf("altered pair = %q -> %q, want the 4-member cycle paired with the 3-member one", c.Before.Title, c.After.Title)
	}
}

// The smaller cycle is closed by an edge the change added: it did not exist
// before, so it is new even though its members were all in the old cycle.
func TestCompute_CycleHeldByAnAddedEdgeIsNew(t *testing.T) {
	base := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/c"}, "src/c": {"src/d"}, "src/d": {"src/a"},
	})
	cur := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/c"}, "src/c": {"src/a"},
	})
	d := Compute(base, cur)
	if len(d.FindingsNew) != 1 || len(d.FindingsResolved) != 1 {
		t.Errorf("want new 1 and resolved 1, got new %+v resolved %+v", d.FindingsNew, d.FindingsResolved)
	}
	if len(d.FindingsChanged) != 0 {
		t.Errorf("a cycle closed by an added edge was paired as altered: %+v", d.FindingsChanged)
	}
}

// A cycle that gained a member is no subset of the old one: still new.
func TestCompute_CycleThatGainedAMemberIsNew(t *testing.T) {
	base := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/c"}, "src/c": {"src/a"},
	})
	cur := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/c"}, "src/c": {"src/a", "src/d"}, "src/d": {"src/a"},
	})
	d := Compute(base, cur)
	if len(d.FindingsNew) != 1 || len(d.FindingsChanged) != 0 {
		t.Errorf("want the grown cycle new, got new %+v altered %+v", d.FindingsNew, d.FindingsChanged)
	}
}

// Deleting the module that joined two cycles leaves both, each a subset of the
// old one and each held only by edges that were already there.
func TestCompute_CycleSplitByADeletionIsAltered(t *testing.T) {
	base := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/a", "src/x"}, "src/x": {"src/c", "src/a"},
		"src/c": {"src/d"}, "src/d": {"src/c", "src/x"},
	})
	cur := cycleSnap(t, map[string][]string{
		"src/a": {"src/b"}, "src/b": {"src/a"}, "src/c": {"src/d"}, "src/d": {"src/c"},
	})
	if len(base.Insights) != 1 || len(cur.Insights) != 2 {
		t.Fatalf("fixture: want 1 cycle before and 2 after, got %d and %d", len(base.Insights), len(cur.Insights))
	}
	d := Compute(base, cur)
	if len(d.FindingsNew) != 0 || len(d.FindingsResolved) != 0 {
		t.Errorf("a split by deletion was graded new %+v / resolved %+v", d.FindingsNew, d.FindingsResolved)
	}
	if len(d.FindingsChanged) != 2 {
		t.Errorf("want both halves altered from the old cycle, got %+v", d.FindingsChanged)
	}
}
