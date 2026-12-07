package diff

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// orphan is caller marked as the dead-code analyzer marks a high-confidence orphan.
func orphan(name, class string, targets ...string) facts.Fact {
	f := caller(name, targets...)
	f.Props[orphanClassProp] = class
	return f
}

func deadCode(name string) facts.Insight {
	return facts.Insight{Source: deadCodeExplainerName, Title: "Dead code candidate: function " + name, Confidence: 0.8,
		Evidence: []facts.Evidence{{Symbol: name, File: name + ".go", Detail: "function · unreferenced"}}}
}

// A dead-code finding that enters the capped list because others left it, on a symbol
// that was already dead, is a re-ranking even when the change touched that symbol (here
// it lost its outgoing call, which cannot make anything dead).
func TestDeadCodeRankShiftIsIncidental(t *testing.T) {
	base := []facts.Fact{caller("main", "h"), sym("h", "h.go", 1), orphan("fby", "unreferenced", "h")}
	cur := []facts.Fact{caller("main", "h"), sym("h", "h.go", 1), orphan("fby", "isolated")}

	d := Compute(snap(base, nil), snap(cur, []facts.Insight{deadCode("fby")}))
	if len(d.FindingsNew) != 0 || len(d.FindingsNewIncidental) != 1 {
		t.Errorf("already-dead entrant: new %v, incidental %v; want it incidental", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}

	// The same on the way out: still dead, pushed out of the list, incidental.
	d = Compute(snap(base, []facts.Insight{deadCode("fby")}), snap(cur, nil))
	if len(d.FindingsResolved) != 0 || len(d.FindingsResolvedIncidental) != 1 {
		t.Errorf("still-dead leaver: resolved %v, incidental %v; want it incidental", titles(d.FindingsResolved), titles(d.FindingsResolvedIncidental))
	}
}

// A symbol the change made dead is a regression, whether it lost its last caller or was
// only ever reached through a fact the change removed.
func TestDeadCodeNewlyDeadIsRegression(t *testing.T) {
	base := []facts.Fact{caller("main", "h", "f"), sym("h", "h.go", 1), caller("f", "h")}
	cur := []facts.Fact{caller("main", "h"), sym("h", "h.go", 1), orphan("f", "unreferenced", "h")}
	d := Compute(snap(base, nil), snap(cur, []facts.Insight{deadCode("f")}))
	if len(d.FindingsNew) != 1 {
		t.Errorf("newly dead symbol: new %v, incidental %v; want it new", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}

	// Kept alive in the baseline by tests only: now dead outright is a different finding.
	base = []facts.Fact{caller("main", "h"), sym("h", "h.go", 1), orphan("f", "test-only", "h")}
	d = Compute(snap(base, nil), snap(cur, []facts.Insight{deadCode("f")}))
	if len(d.FindingsNew) != 1 {
		t.Errorf("test-only turned dead: new %v, incidental %v; want it new", titles(d.FindingsNew), titles(d.FindingsNewIncidental))
	}

	// A dead symbol the change deleted left the list for a reason of its own: resolved.
	d = Compute(snap(cur, []facts.Insight{deadCode("f")}), snap(base[:2], nil))
	if len(d.FindingsResolved) != 1 {
		t.Errorf("removed dead symbol: resolved %v, incidental %v; want it resolved", titles(d.FindingsResolved), titles(d.FindingsResolvedIncidental))
	}
}
