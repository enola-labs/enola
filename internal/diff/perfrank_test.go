package diff

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// risky is caller marked as the performance analyzer marks a high-severity finding,
// with the calls its extractor saw inside a loop.
func risky(name, kind string, inLoop []string, targets ...string) facts.Fact {
	f := caller(name, targets...)
	f.Props[perfRiskProp] = kind
	if inLoop != nil {
		f.Props[callsInLoopProp] = inLoop
	}
	return f
}

func callInLoop(name string) facts.Insight {
	return facts.Insight{Source: performanceExplainerName, Title: "Performance risk (call-in-loop, O(n)): " + name, Confidence: 0.9,
		Evidence: []facts.Evidence{{Symbol: name, File: name + ".ts", Detail: "Calls db.find inside a loop"}}}
}

// A call-in-loop finding that enters the capped list because higher-ranked ones left it,
// on a function that already made the same calls in a loop, is a re-ranking even when
// the change edited that function. On a large pull request 12 of 19 such findings
// reported as new had been there before it, at ranks past the cap.
func TestPerformanceRankShiftIsIncidental(t *testing.T) {
	base := []facts.Fact{risky("f", "call-in-loop", []string{"db.find"}, "db.find"), sym("db.find", "db.ts", 1), sym("h", "h.ts", 1)}
	// The change edited f (a new call outside the loop) and nothing about its loop.
	cur := []facts.Fact{risky("f", "call-in-loop", []string{"db.find"}, "db.find", "h"), sym("db.find", "db.ts", 1), sym("h", "h.ts", 1)}

	d := Compute(snap(base, nil), snap(cur, []facts.Insight{callInLoop("f")}))
	if len(d.FindingsNew) != 0 || len(d.FindingsNewIncidental) != 1 {
		t.Errorf("already-flagged entrant: new %v, incidental %v; want it incidental", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}

	d = Compute(snap(base, []facts.Insight{callInLoop("f")}), snap(cur, nil))
	if len(d.FindingsResolved) != 0 || len(d.FindingsResolvedIncidental) != 1 {
		t.Errorf("still-flagged leaver: resolved %v, incidental %v; want it incidental", titles(d.FindingsResolved), titles(d.FindingsResolvedIncidental))
	}
}

// What the change did to the loop stays a regression.
func TestPerformanceRegressionsStayNew(t *testing.T) {
	syms := []facts.Fact{sym("db.find", "db.ts", 1), sym("api.send", "api.ts", 1)}
	for _, tc := range []struct {
		name string
		base facts.Fact
	}{
		// The change added api.send to a loop that already called db.find.
		{"new call in the loop", risky("f", "call-in-loop", []string{"db.find"}, "db.find")},
		// Not flagged before at all.
		{"newly flagged", caller("f", "db.find")},
		// Flagged before for something else.
		{"kind changed", risky("f", "recursion", []string{"db.find", "api.send"}, "db.find")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := append([]facts.Fact{tc.base}, syms...)
			cur := append([]facts.Fact{risky("f", "call-in-loop", []string{"db.find", "api.send"}, "db.find", "api.send")}, syms...)
			d := Compute(snap(base, nil), snap(cur, []facts.Insight{callInLoop("f")}))
			if len(d.FindingsNew) != 1 {
				t.Errorf("new %v, incidental %v; want it new", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
			}
		})
	}
}

// Props decoded from a stored snapshot are []any, not []string.
func TestPerformanceRankShiftReadsDecodedLists(t *testing.T) {
	b := risky("f", "call-in-loop", nil, "db.find")
	b.Props[callsInLoopProp] = []any{"db.find"}
	c := risky("f", "call-in-loop", nil, "db.find", "h")
	c.Props[callsInLoopProp] = []any{"db.find"}
	base := []facts.Fact{b, sym("db.find", "db.ts", 1), sym("h", "h.ts", 1)}
	cur := []facts.Fact{c, sym("db.find", "db.ts", 1), sym("h", "h.ts", 1)}
	d := Compute(snap(base, nil), snap(cur, []facts.Insight{callInLoop("f")}))
	if len(d.FindingsNewIncidental) != 1 {
		t.Errorf("new %v, incidental %v; want it incidental", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}
}

func nestedLoop(name string) facts.Insight {
	return facts.Insight{Source: performanceExplainerName, Title: "Performance risk (nested-loop, depth 3): " + name, Confidence: 0.8,
		Evidence: []facts.Evidence{{Symbol: name, File: name + ".ts", Detail: "loops nested 3 deep"}}}
}

func looped(name string, depth, scaling int, targets ...string) facts.Fact {
	f := caller(name, targets...)
	f.Props["loop_depth"] = depth
	f.Props["scaling_loop_depth"] = scaling
	return f
}

// A nested-loop finding that enters the window on a function whose loops nest as deeply
// as before is a re-ranking; one whose nesting the change deepened is new.
func TestPerformanceNestedLoopRankShift(t *testing.T) {
	base := []facts.Fact{looped("f", 3, 3, "h"), sym("h", "h.ts", 1)}
	same := []facts.Fact{looped("f", 3, 3), sym("h", "h.ts", 1)} // edited, loops untouched
	d := Compute(snap(base, nil), snap(same, []facts.Insight{nestedLoop("f")}))
	if len(d.FindingsNew) != 0 || len(d.FindingsNewIncidental) != 1 {
		t.Errorf("unchanged nesting: new %v, incidental %v; want it incidental", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}
	deeper := []facts.Fact{looped("f", 3, 3), sym("h", "h.ts", 1)}
	d = Compute(snap([]facts.Fact{looped("f", 2, 2, "h"), sym("h", "h.ts", 1)}, nil), snap(deeper, []facts.Insight{nestedLoop("f")}))
	if len(d.FindingsNew) != 1 {
		t.Errorf("deeper nesting: new %v, incidental %v; want it new", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}
	// Decoded from JSON the depths are float64 on one side, as a pinned baseline reads.
	jsonBase := []facts.Fact{looped("f", 3, 3, "h"), sym("h", "h.ts", 1)}
	jsonBase[0].Props["loop_depth"], jsonBase[0].Props["scaling_loop_depth"] = float64(3), float64(3)
	d = Compute(snap(jsonBase, nil), snap(same, []facts.Insight{nestedLoop("f")}))
	if len(d.FindingsNewIncidental) != 1 {
		t.Errorf("decoded depths: new %v, incidental %v; want it incidental", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}
}
