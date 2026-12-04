package orphans

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A route bound by handled_by to a method credits the method under its full name.
// The class that declares the method is used by that route as well: the framework
// instantiates it to serve the request. Without a handler prop, the full name is the
// only form the credit arrives in.
func TestRouteHandledByCreditsTheMethodsClass(t *testing.T) {
	sym := func(name, kind string) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: "src/main/kotlin/web/HealthController.kt",
			Props:     map[string]any{"symbol_kind": kind, "language": "kotlin", "exported": true},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "src/main/kotlin/web"}}}
	}
	st := facts.NewStore()
	st.Add(
		facts.Fact{Kind: facts.KindRoute, Name: "GET /health", File: "src/main/kotlin/web/HealthController.kt",
			Props:     map[string]any{"method": "GET", "path": "/health"},
			Relations: []facts.Relation{{Kind: facts.RelHandledBy, Target: "src/main/kotlin/web.HealthController.health"}}},
		sym("src/main/kotlin/web.HealthController", facts.SymbolClass),
		sym("src/main/kotlin/web.HealthController.health", facts.SymbolMethod),
		sym("src/main/kotlin/web.Unused", facts.SymbolClass),
	)
	st.BuildGraph()
	reported := map[string]bool{}
	for _, o := range Detect(st) {
		reported[o.Name] = true
	}
	for _, name := range []string{"src/main/kotlin/web.HealthController", "src/main/kotlin/web.HealthController.health"} {
		if reported[name] {
			t.Errorf("%s is reported as an orphan, but a route is handled by it", name)
		}
	}
	if !reported["src/main/kotlin/web.Unused"] {
		t.Errorf("src/main/kotlin/web.Unused is not reported; the test no longer detects orphans")
	}
}
