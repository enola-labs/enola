package explain

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A repository that declares its architecture as components and rules, with no
// layer order, is reported as declaring them, with the rules' breaches, not as
// "(none detected)" with no violations (bughunt 427).
func TestDeclaredRulesAreReported(t *testing.T) {
	eng := newTestEngine(t)
	eng.Store().Add(
		facts.Fact{Kind: facts.KindModule, Name: "storage", File: "storage"},
		facts.Fact{Kind: facts.KindIntent, Name: "component:storage", File: "enola-intent.yaml", Props: map[string]any{"intent_kind": "component"}},
		facts.Fact{Kind: facts.KindIntent, Name: "component:notify", File: "enola-intent.yaml", Props: map[string]any{"intent_kind": "component"}},
		facts.Fact{Kind: facts.KindIntent, Name: "rule:storage-sends-nothing", File: "enola-intent.yaml", Props: map[string]any{"intent_kind": "rule"}},
		facts.Fact{Kind: facts.KindIntent, Name: "rule:quiet", File: "enola/constraints/more.yaml", Props: map[string]any{"intent_kind": "rule"}},
	)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{Insights: []facts.Insight{
		{Title: "Constraint storage-sends-nothing violated: storage.Save -> notify.Send via imports", Confidence: 1},
		{Title: "Strict constraint quiet violated: a -> b via calls", Confidence: 1},
		{Title: "Constraint component notify matches nothing", Confidence: 1},
		{Title: "Exempted from constraint quiet: x", Confidence: 1},
	}})
	r := Compute(eng)
	if r.DeclaredRules != 2 || r.DeclaredComponents != 2 || r.RuleBreaches != 2 {
		t.Fatalf("rules %d components %d breaches %d, want 2 2 2", r.DeclaredRules, r.DeclaredComponents, r.RuleBreaches)
	}
	if got := strings.Join(r.RuleFiles, ","); got != "enola-intent.yaml,enola/constraints/more.yaml" {
		t.Errorf("rule files %q", got)
	}
	out := r.Render()
	if strings.Contains(out, "(none detected)") {
		t.Errorf("render says none detected with rules declared:\n%s", out)
	}
	for _, want := range []string{"2 rules over 2 components", "rule breaches"} {
		if !strings.Contains(out, want) {
			t.Errorf("render lacks %q:\n%s", want, out)
		}
	}
	var text []string
	for _, it := range Summarize(eng, r).About {
		text = append(text, it.Text)
	}
	if s := strings.Join(text, " "); !strings.Contains(s, "2 rules") {
		t.Errorf("summary %q does not state the declared rules", s)
	}
	var health []string
	for _, it := range Summarize(eng, r).Health.Items {
		health = append(health, it.Text)
	}
	if s := strings.Join(health, " "); !strings.Contains(s, "2 places") {
		t.Errorf("health %q does not state the rule breaches", s)
	}
}
