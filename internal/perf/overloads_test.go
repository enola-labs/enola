package perf

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// overloadStore holds three overloads of one C++ method, a caller that calls one of
// them in a loop with args arguments (no count when args < -1), and, when last is
// set, the looping overload declared last.
func overloadStore(args int, loopingLast bool) *facts.Store {
	store := facts.NewStore()
	add := func(line, params, scaling int, extra map[string]any) {
		props := map[string]any{"language": "cpp", "symbol_kind": "method",
			"parameter_count": params, "loop_depth": 1, "loop_count": 1, "scaling_loop_depth": scaling}
		for k, v := range extra {
			props[k] = v
		}
		store.Add(facts.Fact{Kind: facts.KindSymbol, Name: "Geo.MElement::pnt", Repo: "r", File: "Geo/MElement.cpp", Line: line, Props: props})
	}
	looping := func(line int) { add(line, 2, 1, nil) }
	if !loopingLast {
		looping(1097)
	}
	add(1067, 4, 0, nil)
	add(1081, 4, 0, map[string]any{"parameter_min": 3})
	if loopingLast {
		looping(1097)
	}
	props := map[string]any{"language": "cpp", "symbol_kind": "method", "loop_depth": 1, "loop_count": 1,
		"scaling_loop_depth": 1, "calls_in_loop": []string{"Geo.MElement::pnt"},
		"calls_in_scaling_loop": []string{"Geo.MElement::pnt"}, "calls_in_scaling_loop_depth": []int{1}}
	if args >= -1 {
		props["calls_in_scaling_loop_args"] = []int{args}
	}
	store.Add(facts.Fact{Kind: facts.KindSymbol, Name: "Opt.MetaEl::setFlatTop", Repo: "r", File: "Opt/MetaEl.cpp", Line: 376,
		Props: props, Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "Geo.MElement::pnt"}}})
	return store
}

// A call compounds with the overload its argument count reaches, not with whichever
// overload of the name was declared last.
func TestCompounded_CallReadsTheOverloadItsArgumentsReach(t *testing.T) {
	if f, ok := findFinding(Analyze(overloadStore(4, true)), "Opt.MetaEl::setFlatTop", "compounded"); ok {
		t.Errorf("four arguments reach only the loop-free overloads; got %+v", f)
	}
	if f, ok := findFinding(Analyze(overloadStore(3, true)), "Opt.MetaEl::setFlatTop", "compounded"); ok {
		t.Errorf("three arguments reach only the overload with a default; got %+v", f)
	}
	f, ok := findFinding(Analyze(overloadStore(2, false)), "Opt.MetaEl::setFlatTop", "compounded")
	if !ok {
		t.Fatal("two arguments reach the looping overload, declared first: no compounded finding")
	}
	if len(f.Evidence) == 0 || strings.Contains(strings.Join(f.Evidence, " "), overloadMark) {
		t.Errorf("evidence %q: want the callee by its name", f.Evidence)
	}
	// Where a count is missing or fits no overload, the name's one fact decides, as it
	// did: here the looping overload, declared last.
	for _, args := range []int{-2, -1, 7} {
		if _, ok := findFinding(Analyze(overloadStore(args, true)), "Opt.MetaEl::setFlatTop", "compounded"); !ok {
			t.Errorf("args %d: no compounded finding; the name's own fact loops", args)
		}
	}
}

func TestParamsAccepts(t *testing.T) {
	for _, tc := range []struct {
		props map[string]any
		n     int
		want  bool
	}{
		{map[string]any{"parameter_count": 2}, 2, true},
		{map[string]any{"parameter_count": 2}, 1, false},
		{map[string]any{"parameter_count": 3, "parameter_min": 1}, 1, true},
		{map[string]any{"parameter_count": 3, "parameter_min": 1}, 4, false},
		{map[string]any{"parameter_count": 2, "parameter_min": 1, "parameter_variadic": true}, 9, true},
		{map[string]any{}, 0, false},
	} {
		if got := paramsOf(tc.props).accepts(tc.n); got != tc.want {
			t.Errorf("%v accepts %d = %v, want %v", tc.props, tc.n, got, tc.want)
		}
	}
}

// Two overloads that both take the count differ by type, which the count cannot tell:
// while the name's own fact is one of them, it decides, as it did before.
func TestCompounded_CountThatFitsTheNamesOwnFactDecidesNothing(t *testing.T) {
	store := facts.NewStore()
	store.Add(facts.Fact{Kind: facts.KindSymbol, Name: "csg.Geometry::GetTopLevelObject", Repo: "r", File: "csg/geom.hpp", Line: 205,
		Props: map[string]any{"language": "cpp", "symbol_kind": "method", "parameter_count": 2, "parameter_min": 1,
			"loop_depth": 1, "loop_count": 1, "scaling_loop_depth": 1}})
	store.Add(facts.Fact{Kind: facts.KindSymbol, Name: "csg.Geometry::GetTopLevelObject", Repo: "r", File: "csg/geom.hpp", Line: 206,
		Props: map[string]any{"language": "cpp", "symbol_kind": "method", "parameter_count": 1}})
	store.Add(facts.Fact{Kind: facts.KindSymbol, Name: "csg.Geometry::Save", Repo: "r", File: "csg/geom.cpp", Line: 210,
		Props: map[string]any{"language": "cpp", "symbol_kind": "method", "loop_depth": 1, "loop_count": 1,
			"scaling_loop_depth": 1, "calls_in_loop": []string{"csg.Geometry::GetTopLevelObject"},
			"calls_in_scaling_loop": []string{"csg.Geometry::GetTopLevelObject"}, "calls_in_scaling_loop_depth": []int{1},
			"calls_in_scaling_loop_args": []int{1}},
		Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "csg.Geometry::GetTopLevelObject"}}})
	if f, ok := findFinding(Analyze(store), "csg.Geometry::Save", "compounded"); ok {
		t.Errorf("one argument fits the loop-free overload the name keeps; got %+v", f)
	}
}
