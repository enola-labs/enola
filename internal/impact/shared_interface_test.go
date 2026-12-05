package impact

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/resolve"
)

// sharedSym is a symbol of one repository of a two-repository graph.
func sharedSym(repo, name, kind string, props map[string]any, rels ...facts.Relation) facts.Fact {
	p := map[string]any{"symbol_kind": kind}
	for k, v := range props {
		p[k] = v
	}
	return facts.Fact{Kind: facts.KindSymbol, Name: name, Repo: repo, File: repo + "/svc.go", Line: 1, Props: p, Relations: rels}
}

// servedHandler is a handler in repo calling target, and the route it serves.
func servedHandler(repo, target string) []facts.Fact {
	return []facts.Fact{
		sharedSym(repo, "svc.handler", facts.SymbolFunc, nil, facts.Relation{Kind: facts.RelCalls, Target: target}),
		{Kind: facts.KindRoute, Name: "/things", Repo: repo, File: repo + "/main.go",
			Props:     map[string]any{"method": "GET"},
			Relations: []facts.Relation{{Kind: facts.RelHandledBy, Target: "svc.handler"}}},
	}
}

// dependentsByRepo lists a report's dependents as repo:name, and the ones it
// reached through an interface.
func dependentsByRepo(report Report) (all, viaIface []string) {
	for _, nodes := range report.ByDepth {
		for _, n := range nodes {
			all = append(all, n.Repo+":"+n.Name)
			if n.ThroughInterface {
				viaIface = append(viaIface, n.Repo+":"+n.Name)
			}
		}
	}
	return all, viaIface
}

func endpointPrecisions(report Report) []string {
	var out []string
	for _, e := range report.Endpoints {
		out = append(out, e.Repo+" "+e.Path+" "+e.Precision)
	}
	return out
}

// An interface method declared in two repositories is one node per repository, and
// its has_method edge names it by its scoped key. The implementation still reaches
// the callers of its own repository's interface method, and only those.
func TestAnalyze_SharedInterfaceMethodReachesItsCallers(t *testing.T) {
	s := facts.NewStore()
	for _, repo := range []string{"a", "b"} {
		s.Add(
			sharedSym(repo, "svc.Service", facts.SymbolInterface, map[string]any{"implementers": []string{"svc.MyService"}}),
			sharedSym(repo, "svc.Service.Do", facts.SymbolMethod, map[string]any{"receiver": "Service"}),
			sharedSym(repo, "svc.MyService", facts.SymbolStruct, nil),
			sharedSym(repo, "svc.MyService.Do", facts.SymbolMethod, map[string]any{"receiver": "MyService"},
				facts.Relation{Kind: facts.RelCalls, Target: "svc.helper"}),
			sharedSym(repo, "svc.helper", facts.SymbolFunc, nil),
		)
	}
	s.Add(servedHandler("a", "svc.Service.Do")...)
	s.Add(sharedSym("b", "svc.caller", facts.SymbolFunc, nil, facts.Relation{Kind: facts.RelCalls, Target: "svc.Service.Do"}))
	s.BuildGraph()

	r := resolve.Resolver{Store: s, RepoPaths: map[string]string{"a": "/x/a", "b": "/x/b"}}
	report, err := Analyze(r, Request{Target: facts.ScopedName("a", "svc.helper")})
	if err != nil {
		t.Fatal(err)
	}
	all, viaIface := dependentsByRepo(report)
	if !slices.Equal(viaIface, []string{"a:svc.Service.Do"}) {
		t.Errorf("reached through an interface: %v, want a:svc.Service.Do (all: %v)", viaIface, all)
	}
	if !slices.Contains(all, "a:svc.handler") {
		t.Errorf("the caller of the interface method is missing: %v", all)
	}
	for _, d := range all {
		if d[:2] != "a:" {
			t.Errorf("dependent %s is in the other repository: %v", d, all)
		}
	}
	if got := endpointPrecisions(report); !slices.Equal(got, []string{"a /things call"}) {
		t.Errorf("endpoints = %v, want a /things call", got)
	}

	// b's helper reaches b's interface method and its caller, and no endpoint of a.
	report, err = Analyze(r, Request{Target: facts.ScopedName("b", "svc.helper")})
	if err != nil {
		t.Fatal(err)
	}
	all, viaIface = dependentsByRepo(report)
	if !slices.Equal(viaIface, []string{"b:svc.Service.Do"}) || !slices.Contains(all, "b:svc.caller") {
		t.Errorf("b's dependents %v, through an interface %v, want b:svc.Service.Do and b:svc.caller", all, viaIface)
	}
	for _, d := range all {
		if d[:2] != "b:" {
			t.Errorf("dependent %s is in the other repository: %v", d, all)
		}
	}
	if len(report.Endpoints) != 0 {
		t.Errorf("b's helper reaches endpoints %v, served only by a", endpointPrecisions(report))
	}

	// The forward walk and the path search cross the same hop, from the interface
	// method to the implementation in its repository.
	g := s.Graph()
	inverse := map[string][]string{}
	for impl, ims := range InterfaceDispatch(s, g) {
		for _, im := range ims {
			inverse[im] = append(inverse[im], impl)
		}
	}
	path := g.FindPathDispatching(facts.ScopedName("a", "svc.Service.Do"), facts.ScopedName("a", "svc.helper"), nil, 5, inverse)
	if !path.Found {
		t.Errorf("no path from the interface method to the helper through its implementation")
	}
	fwd := g.TraverseDispatching([]string{facts.ScopedName("b", "svc.Service.Do")}, "forward", nil, nil, 3, 50, inverse)
	for _, n := range fwd.Nodes {
		if n.Repo == "a" {
			t.Errorf("forward from b's interface method reached a's %s", n.Name)
		}
	}
}

// An interface declared in two repositories with a method only one of them has: the
// implementation that covers every method of it is the only one a call can run, so
// an endpoint reached through it is reached by calls.
func TestAnalyze_SharedInterfaceSoleImplementationCountsEveryMethod(t *testing.T) {
	s := facts.NewStore()
	for _, repo := range []string{"a", "b"} {
		s.Add(
			sharedSym(repo, "svc.Service", facts.SymbolInterface, map[string]any{"implementers": []string{"svc.MyService"}}),
			sharedSym(repo, "svc.Service.Do", facts.SymbolMethod, map[string]any{"receiver": "Service"}),
			sharedSym(repo, "svc.MyService", facts.SymbolStruct, nil),
			sharedSym(repo, "svc.MyService.Do", facts.SymbolMethod, map[string]any{"receiver": "MyService"}),
		)
	}
	s.Add(
		sharedSym("a", "svc.Service.Extra", facts.SymbolMethod, map[string]any{"receiver": "Service"}),
		sharedSym("a", "svc.MyService.Extra", facts.SymbolMethod, map[string]any{"receiver": "MyService"},
			facts.Relation{Kind: facts.RelCalls, Target: "svc.helper"}),
		// Other has Extra but not Do: it cannot be what a Service runs.
		sharedSym("a", "svc.Other", facts.SymbolStruct, nil),
		sharedSym("a", "svc.Other.Extra", facts.SymbolMethod, map[string]any{"receiver": "Other"}),
		sharedSym("a", "svc.helper", facts.SymbolFunc, nil),
	)
	s.Add(servedHandler("a", "svc.Service.Extra")...)
	s.BuildGraph()

	r := resolve.Resolver{Store: s, RepoPaths: map[string]string{"a": "/x/a", "b": "/x/b"}}
	report, err := Analyze(r, Request{Target: "svc.helper"})
	if err != nil {
		t.Fatal(err)
	}
	if got := endpointPrecisions(report); !slices.Equal(got, []string{"a /things call"}) {
		t.Errorf("endpoints = %v, want a /things call", got)
	}
}

// An implementer whose method is promoted from an embedded type declared in two
// repositories: the embedded type is named by its scoped key, and its method is still
// the one the interface runs.
func TestAnalyze_MethodPromotedFromSharedEmbeddedType(t *testing.T) {
	s := facts.NewStore()
	for _, repo := range []string{"a", "b"} {
		s.Add(
			sharedSym(repo, "svc.Base", facts.SymbolStruct, nil),
			sharedSym(repo, "svc.Base.Do", facts.SymbolMethod, map[string]any{"receiver": "Base"},
				facts.Relation{Kind: facts.RelCalls, Target: "svc.helper"}),
			sharedSym(repo, "svc.helper", facts.SymbolFunc, nil),
		)
	}
	s.Add(
		sharedSym("a", "svc.Service", facts.SymbolInterface, map[string]any{"implementers": []string{"svc.MyService"}}),
		sharedSym("a", "svc.Service.Do", facts.SymbolMethod, map[string]any{"receiver": "Service"}),
		sharedSym("a", "svc.Service.Name", facts.SymbolMethod, map[string]any{"receiver": "Service"}),
		sharedSym("a", "svc.MyService", facts.SymbolStruct, nil, facts.Relation{Kind: facts.RelImplements, Target: "svc.Base"}),
		sharedSym("a", "svc.MyService.Name", facts.SymbolMethod, map[string]any{"receiver": "MyService"}),
	)
	s.Add(servedHandler("a", "svc.Service.Do")...)
	s.BuildGraph()

	r := resolve.Resolver{Store: s, RepoPaths: map[string]string{"a": "/x/a", "b": "/x/b"}}
	report, err := Analyze(r, Request{Target: facts.ScopedName("a", "svc.helper")})
	if err != nil {
		t.Fatal(err)
	}
	all, viaIface := dependentsByRepo(report)
	if !slices.Equal(viaIface, []string{"a:svc.Service.Do"}) {
		t.Errorf("reached through an interface: %v, want a:svc.Service.Do (all: %v)", viaIface, all)
	}
	if len(report.Endpoints) != 1 || report.Endpoints[0].Path != "/things" {
		t.Errorf("endpoints = %v, want /things", endpointPrecisions(report))
	}
}
