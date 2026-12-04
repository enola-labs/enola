package providers

import (
	"fmt"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// A framework calls some symbols itself: a handler it dispatches exceptions to, a
// listener it delivers events to, a bean it constructs. No code of the repository
// names them, so the dead-code check reports them unless something says how they
// are entered. A provider that knows says it with an entry_point prop on a symbol
// fact, naming the mechanism.
//
// The symbol is usually one an extractor declared already. A provider fact of the
// same kind and name would collide with it and be dropped, since the extractor's
// account of a name wins. A colliding symbol fact that carries entry_point is a
// mark instead: the seam does not merge it, and LinkEntryPoints writes its
// mechanism onto the extractor's symbol as the framework-root prop every consumer
// already reads (the dead-code check, flows, the entry-points explainer). Nothing
// else of the mark is read, and a root the extractor set itself is kept.

// PropEntryPointProvider names, on an extracted symbol, the providers whose mark
// made it an entry point.
const PropEntryPointProvider = "entry_point_provider"

// allowedEntryPoints is the framework-root mechanism vocabulary
// (frameworkroots.Mechanism*). It is closed because the explainers count roots by
// mechanism and the flows treat a callback differently from the rest.
var allowedEntryPoints = map[string]bool{
	"route": true, "job": true, "mailer": true, "hook": true,
	"task": true, "callback": true, "registry": true,
}

func validateEntryPoint(f facts.Fact) error {
	v, ok := f.Prop(PropEntryPoint)
	if !ok {
		return nil
	}
	if f.Kind != facts.KindSymbol {
		return fmt.Errorf("fact %q carries %s, which only a symbol may carry", f.Name, PropEntryPoint)
	}
	mechanism, _ := v.(string)
	if !allowedEntryPoints[mechanism] {
		return fmt.Errorf("fact %q carries %s %q, which is not in the vocabulary (allowed: %s)", f.Name, PropEntryPoint, v, joinSorted(allowedEntryPoints))
	}
	return nil
}

// isEntryPointMark reports whether a provider fact that collides with an extracted
// one marks it as an entry point.
func isEntryPointMark(f facts.Fact) bool {
	return f.Kind == facts.KindSymbol && f.PropString(PropEntryPoint) != ""
}

// rootFromEntryPoint gives a provider's own symbol the framework-root prop its
// entry_point names, unless the provider set one itself.
func rootFromEntryPoint(f *facts.Fact) {
	if m := f.PropString(PropEntryPoint); m != "" && f.PropString(facts.PropFrameworkRoot) == "" {
		f.SetProp(facts.PropFrameworkRoot, m)
	}
}

// LinkEntryPoints applies the entry-point marks to the symbols from startIdx on
// that the extractors declared, and returns how many it marked. Marks come in
// provider name order; the first mechanism for a name wins.
func LinkEntryPoints(store *facts.Store, startIdx int, marks []facts.Fact) int {
	if len(marks) == 0 {
		return 0
	}
	type mark struct {
		mechanism string
		providers []string
	}
	byName := map[string]*mark{}
	for _, f := range marks {
		m := byName[f.Name]
		if m == nil {
			m = &mark{mechanism: f.PropString(PropEntryPoint)}
			byName[f.Name] = m
		}
		if p := f.PropString(PropProvider); p != "" && !slices.Contains(m.providers, p) {
			m.providers = append(m.providers, p)
		}
	}
	marked := 0
	store.UpdateRange(startIdx, func(f *facts.Fact) {
		if f.Kind != facts.KindSymbol || f.PropString(PropProvider) != "" {
			return
		}
		m := byName[f.Name]
		if m == nil {
			return
		}
		if f.Props == nil {
			f.Props = map[string]any{}
		}
		if f.PropString(facts.PropFrameworkRoot) == "" {
			f.SetProp(facts.PropFrameworkRoot, m.mechanism)
		}
		if len(m.providers) > 0 {
			f.SetProp(PropEntryPointProvider, strings.Join(m.providers, " "))
		}
		marked++
	})
	return marked
}
