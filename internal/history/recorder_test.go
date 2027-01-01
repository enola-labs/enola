package history

import (
	"io"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/diff"
	"github.com/enola-labs/enola/internal/facts"
)

// A cluster rerun hands the recorder the same previous/ side once per repository
// dir; the delta is streamed from the previous facts file once and reused after.
func TestSummarizeOnce_ReusesTheDeltaForAnIdenticalPair(t *testing.T) {
	opens := 0
	previous := &previousSide{
		facts: diff.JSONLSource(func() (io.ReadCloser, error) {
			opens++
			return io.NopCloser(strings.NewReader("")), nil
		}),
		meta: facts.SnapshotMeta{OutputHashes: map[string]string{"facts.jsonl": "sha256:p", "insights.json": "sha256:q"}},
	}
	current := &facts.Snapshot{Meta: facts.SnapshotMeta{
		SnapshotID:   "snap",
		OutputHashes: map[string]string{"facts.jsonl": "sha256:a", "insights.json": "sha256:b"},
	}}

	e := NewRecorder(RecorderOptions{})
	first := e.summarizeOnce(current, previous)
	if opens == 0 {
		t.Fatal("first summary did not read the previous side")
	}
	after := opens
	second := e.summarizeOnce(current, previous)
	if opens != after {
		t.Fatalf("second summary re-read the previous side (%d opens, was %d)", opens, after)
	}
	if first.Headline() != second.Headline() {
		t.Fatalf("cached summary differs: %+v vs %+v", first, second)
	}

	unhashed := &previousSide{facts: previous.facts}
	e.summarizeOnce(current, unhashed)
	if opens == after {
		t.Fatal("a previous side without receipt hashes was served from the cache")
	}
}

// A rerun whose facts.jsonl is byte-identical to previous/ has nothing to count: the
// delta is zero without the previous facts being read, and it is still a delta, not
// an initial revision. A changed facts.jsonl is counted as before.
func TestSummarize_IdenticalFactsAreNotStreamed(t *testing.T) {
	opens := 0
	previous := &previousSide{
		facts: diff.JSONLSource(func() (io.ReadCloser, error) {
			opens++
			return io.NopCloser(strings.NewReader("")), nil
		}),
		meta: facts.SnapshotMeta{OutputHashes: map[string]string{"facts.jsonl": "sha256:same", "insights.json": "sha256:q"}},
	}
	current := &facts.Snapshot{
		Facts: []facts.Fact{{Kind: facts.KindSymbol, Name: "a", File: "a.go"}},
		Meta:  facts.SnapshotMeta{OutputHashes: map[string]string{"facts.jsonl": "sha256:same", "insights.json": "sha256:q"}},
	}
	s := summarize(current, previous)
	if opens != 0 {
		t.Fatalf("identical facts were streamed (%d opens)", opens)
	}
	if s.Initial || s.FactsAdded != 0 || s.FactsRemoved != 0 || s.FactsChanged != 0 || s.EdgesAdded != 0 || s.EdgesRemoved != 0 || s.ByKind != nil {
		t.Fatalf("identical facts gave a non-zero or initial summary: %+v", s)
	}

	current.Meta.OutputHashes["facts.jsonl"] = "sha256:other"
	s = summarize(current, previous)
	if opens == 0 {
		t.Fatal("changed facts were not read")
	}
	if s.FactsAdded != 1 {
		t.Fatalf("changed facts: added = %d, want 1", s.FactsAdded)
	}
}

// A cycle that only lost a member is a changed finding in the log, neither new nor
// resolved, as it is in `enola check`.
func TestSummarize_ShrunkCycleIsNeitherNewNorResolved(t *testing.T) {
	module := func(name string, imports ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindModule, Name: name, File: name + "/x.go"}
		for _, target := range imports {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImports, Target: target})
		}
		return f
	}
	cycle := func(members ...string) []facts.Insight {
		in := facts.Insight{Source: "cycles", Title: "Cyclic dependency detected"}
		for _, m := range members {
			in.Evidence = append(in.Evidence, facts.Evidence{Fact: m})
		}
		return []facts.Insight{in}
	}
	previous := &previousSide{
		facts:    diff.SliceSource([]facts.Fact{module("a", "b"), module("b", "c"), module("c", "a", "d"), module("d", "a")}),
		insights: cycle("a", "b", "c", "d"),
	}
	current := &facts.Snapshot{
		Facts:    []facts.Fact{module("a", "b"), module("b", "c"), module("c", "a")},
		Insights: cycle("a", "b", "c"),
	}

	s := summarize(current, previous)
	if s.FindingsNew != 0 || s.FindingsResolved != 0 {
		t.Fatalf("new = %d, resolved = %d, want 0 and 0", s.FindingsNew, s.FindingsResolved)
	}
	if s.FindingsChanged != 1 {
		t.Fatalf("changed = %d, want the shrunken cycle", s.FindingsChanged)
	}
	if s.FactsRemoved != 1 {
		t.Fatalf("facts removed = %d, want module d", s.FactsRemoved)
	}
}
