package diff

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func rewriteSym(line int, props map[string]any) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Repo: "r", Name: "pkg.F", File: "pkg/f.py", Line: line, Props: props}
}

// Compute lists what it leaves out of FactsChanged when the code or the comment moved,
// with the same signature/body split locate gives a rewritten stamp.
func TestCompute_ListsRewrites(t *testing.T) {
	for name, tc := range map[string]struct {
		before, after map[string]any
		want          []string // nil: no rewrite
	}{
		"body":            {map[string]any{"body_hash": "b1", "inner_hash": "i1"}, map[string]any{"body_hash": "b2", "inner_hash": "i2"}, []string{RewriteBody}},
		"signature":       {map[string]any{"body_hash": "b1", "inner_hash": "i1"}, map[string]any{"body_hash": "b2", "inner_hash": "i1"}, []string{RewriteSignature}},
		"no inner_hash":   {map[string]any{"body_hash": "b1"}, map[string]any{"body_hash": "b2"}, []string{RewriteCode}},
		"doc":             {map[string]any{"body_hash": "b1", "doc": "A."}, map[string]any{"body_hash": "b1", "doc": "B."}, []string{RewriteDoc}},
		"body and doc":    {map[string]any{"body_hash": "b1", "inner_hash": "i1", "doc": "A."}, map[string]any{"body_hash": "b2", "inner_hash": "i2", "doc": "B."}, []string{RewriteBody, RewriteDoc}},
		"span_start only": {map[string]any{"body_hash": "b1", "span_start": 3}, map[string]any{"body_hash": "b1", "span_start": 7}, nil},
		"unchanged":       {map[string]any{"body_hash": "b1"}, map[string]any{"body_hash": "b1"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			d := Compute(factsOnly([]facts.Fact{rewriteSym(4, tc.before)}), factsOnly([]facts.Fact{rewriteSym(8, tc.after)}))
			if len(d.FactsChanged) != 0 {
				t.Fatalf("FactsChanged = %d, want 0: nothing architectural moved", len(d.FactsChanged))
			}
			if tc.want == nil {
				if len(d.FactsRewritten) != 0 {
					t.Fatalf("FactsRewritten = %+v, want none", d.FactsRewritten)
				}
				return
			}
			if len(d.FactsRewritten) != 1 {
				t.Fatalf("FactsRewritten = %d entries, want 1", len(d.FactsRewritten))
			}
			r := d.FactsRewritten[0]
			if !reflect.DeepEqual(r.Changes, tc.want) {
				t.Errorf("Changes = %v, want %v", r.Changes, tc.want)
			}
			if want := rewriteSym(8, tc.after).Identity(); r.ID != want || r.Line != 8 {
				t.Errorf("rewrite names %s line %d, want %s line 8", r.ID, r.Line, want)
			}
			if !d.Empty() {
				t.Error("a rewrite alone made the delta non-empty; it is not a structural change")
			}
		})
	}
}

// A rewrite is not a structural change, so no finding is attributed to it.
func TestCompute_RewriteTouchesNoFinding(t *testing.T) {
	d := Compute(
		factsOnly([]facts.Fact{rewriteSym(1, map[string]any{"body_hash": "b1"})}),
		factsOnly([]facts.Fact{rewriteSym(1, map[string]any{"body_hash": "b2"})}),
	)
	if _, ok := d.touchedNames()["pkg.F"]; ok {
		t.Error("touchedNames holds a symbol that was only rewritten")
	}
}

// Every fact in the delta's JSON carries the id facts.jsonl gives it, so a reader can
// join the delta back to a snapshot without repeating the identity rule.
func TestSnapshotDiffJSON_CarriesFactIDs(t *testing.T) {
	added := facts.Fact{Kind: facts.KindSymbol, Repo: "r", Name: "pkg.New", File: "pkg/n.py", Line: 1}
	gone := facts.Fact{Kind: facts.KindSymbol, Repo: "r", Name: "pkg.Old", File: "pkg/o.py", Line: 1}
	before := rewriteSym(1, map[string]any{"cyclomatic": 1})
	after := rewriteSym(1, map[string]any{"cyclomatic": 2})
	d := Compute(factsOnly([]facts.Fact{gone, before}), factsOnly([]facts.Fact{added, after}))

	for _, v := range []any{d, *d} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Added   []map[string]any `json:"facts_added"`
			Removed []map[string]any `json:"facts_removed"`
			Changed []struct {
				Before map[string]any `json:"before"`
				After  map[string]any `json:"after"`
			} `json:"facts_changed"`
			Comparability map[string]any `json:"comparability"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		check := func(where string, m map[string]any, f facts.Fact) {
			t.Helper()
			if m["id"] != f.Identity() || m["name"] != f.Name {
				t.Errorf("%s: id %v name %v, want %s %s", where, m["id"], m["name"], f.Identity(), f.Name)
			}
		}
		if len(got.Added) != 1 || len(got.Removed) != 1 || len(got.Changed) != 1 {
			t.Fatalf("added %d removed %d changed %d, want 1 each: %s", len(got.Added), len(got.Removed), len(got.Changed), raw)
		}
		check("facts_added", got.Added[0], added)
		check("facts_removed", got.Removed[0], gone)
		check("facts_changed.before", got.Changed[0].Before, before)
		check("facts_changed.after", got.Changed[0].After, after)
		if got.Comparability == nil {
			t.Error("the fields beside the facts were lost")
		}
	}
}
