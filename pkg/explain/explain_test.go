package explain

import (
	"strconv"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/bootstrap"
)

// newTestEngine builds a bootstrap.Engine with no config file (falls back to
// defaults) so tests can populate its store directly.
func newTestEngine(t *testing.T) *bootstrap.Engine {
	t.Helper()
	eng, _, err := bootstrap.NewEngine(bootstrap.Options{ConfigPath: "/nonexistent/mcp-arch.yaml"})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return eng
}

// fixtureFacts builds a small but representative fact set: two modules, a few
// symbols of distinct kinds, a route, a storage table, and dependency edges that
// make module "internal/b" a coupling hotspot (fan-in 6).
func fixtureFacts() []facts.Fact {
	ff := []facts.Fact{
		{Kind: facts.KindModule, Name: "internal/a", File: "internal/a"},
		{Kind: facts.KindModule, Name: "internal/b", File: "internal/b"},
		{Kind: facts.KindSymbol, Name: "internal/a.DoThing", File: "internal/a/x.go", Line: 10,
			Props: map[string]any{"symbol_kind": facts.SymbolFunc},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "internal/a"},
				{Kind: facts.RelCalls, Target: "internal/b.Helper"}}},
		{Kind: facts.KindSymbol, Name: "internal/b.Helper", File: "internal/b/y.go", Line: 5,
			Props:     map[string]any{"symbol_kind": facts.SymbolFunc},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "internal/b"}}},
		{Kind: facts.KindSymbol, Name: "internal/b.Store", File: "internal/b/y.go", Line: 20,
			Props:     map[string]any{"symbol_kind": facts.SymbolStruct},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "internal/b"}}},
		{Kind: facts.KindSymbol, Name: "internal/b.Reader", File: "internal/b/y.go", Line: 30,
			Props:     map[string]any{"symbol_kind": facts.SymbolInterface},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "internal/b"}}},
		{Kind: facts.KindRoute, Name: "GET /things", Props: map[string]any{"method": "get"}},
		{Kind: facts.KindStorage, Name: "things", File: "internal/b/y.go"},
	}

	// Six modules each importing internal/b → fan-in 6 → medium criticality.
	for _, src := range []string{"internal/a", "internal/c", "internal/d", "internal/e", "internal/f", "internal/g"} {
		ff = append(ff, facts.Fact{
			Kind:      facts.KindDependency,
			Name:      src + " -> internal/b",
			File:      src + "/dep.go",
			Props:     map[string]any{"source": "internal"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "internal/b"}},
		})
	}
	// One external dependency.
	ff = append(ff, facts.Fact{
		Kind: facts.KindDependency, Name: "internal/a -> github.com/x/y", File: "internal/a/x.go",
		Props:     map[string]any{"source": "external"},
		Relations: []facts.Relation{{Kind: facts.RelImports, Target: "github.com/x/y"}},
	})
	return ff
}

func computeFixture(t *testing.T) *Report {
	t.Helper()
	eng := newTestEngine(t)
	eng.Store().Add(fixtureFacts()...)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{
		Meta: facts.SnapshotMeta{
			RepoPath:    "/repo/demo",
			GeneratedAt: "2026-06-17T00:00:00Z",
			Duration:    "42ms",
			Extractors:  []string{"go"},
		},
		Insights: []facts.Insight{
			{Title: "Architecture pattern: Go-standard", Confidence: 0.85},
			{Title: "Cyclic dependency detected (3 modules)", Confidence: 1.0},
			{Title: "Layer violation: domain -> adapter", Confidence: 0.5},
			{Title: "Cross-repo dependencies (4 edges)", Confidence: 1.0},
		},
	})
	return Compute(eng)
}

func TestCompute_Languages(t *testing.T) {
	eng := newTestEngine(t)
	// Modules in three languages, with c dominant (mirrors a kernel-like repo
	// parsed by the "cpp" extractor but mostly written in C).
	eng.Store().Add(
		facts.Fact{Kind: facts.KindModule, Name: "kernel", File: "kernel", Props: map[string]any{"language": "c"}},
		facts.Fact{Kind: facts.KindModule, Name: "fs", File: "fs", Props: map[string]any{"language": "c"}},
		facts.Fact{Kind: facts.KindModule, Name: "mm", File: "mm", Props: map[string]any{"language": "c"}},
		facts.Fact{Kind: facts.KindModule, Name: "scripts/kconfig", File: "scripts/kconfig", Props: map[string]any{"language": "cpp"}},
		facts.Fact{Kind: facts.KindModule, Name: "tools/perf", File: "tools/perf", Props: map[string]any{"language": "python"}},
	)
	eng.Store().BuildGraph()
	// Extractor name "cpp" must NOT be what surfaces as the language.
	eng.SetSnapshot(&facts.Snapshot{Meta: facts.SnapshotMeta{Extractors: []string{"cpp", "python"}}})

	r := Compute(eng)
	want := []string{"c", "cpp", "python"} // prevalence order: 3×c, 1×cpp, 1×python (ties alphabetical)
	if len(r.Languages) != len(want) {
		t.Fatalf("Languages = %v, want %v", r.Languages, want)
	}
	for i := range want {
		if r.Languages[i] != want[i] {
			t.Fatalf("Languages = %v, want %v", r.Languages, want)
		}
	}
	if out := r.Render(); !strings.Contains(out, "Languages:") || !strings.Contains(out, "c, cpp, python") {
		t.Errorf("Render() should show real languages, got:\n%s", out)
	}
}

// TestCompute_LanguagesFallback verifies that when no module carries a language
// prop (a pre-language snapshot), the render falls back to the extractor names.
func TestCompute_LanguagesFallback(t *testing.T) {
	r := computeFixture(t) // fixture modules carry no language prop; Extractors=["go"]
	if len(r.Languages) != 0 {
		t.Errorf("Languages should be empty without language props, got %v", r.Languages)
	}
	if out := r.Render(); !strings.Contains(out, "Languages:           go") {
		t.Errorf("Render() should fall back to extractor name 'go', got:\n%s", out)
	}
}

func TestCompute_KindCounts(t *testing.T) {
	r := computeFixture(t)

	want := map[string]int{
		facts.KindModule:     2,
		facts.KindSymbol:     4,
		facts.KindRoute:      1,
		facts.KindStorage:    1,
		facts.KindDependency: 7,
	}
	got := map[string]int{}
	for _, kc := range r.KindCounts {
		got[kc.Label] = kc.Count
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("kind %q: got %d, want %d", k, got[k], n)
		}
	}
	if _, ok := got[facts.KindService]; ok {
		t.Errorf("service kind should be omitted when zero")
	}
}

func TestCompute_RelationCounts(t *testing.T) {
	r := computeFixture(t)

	want := map[string]int{
		facts.RelDeclares: 4, // the 4 symbol facts
		facts.RelCalls:    1, // DoThing -> Helper
		facts.RelImports:  7, // the 7 dependency facts
	}
	got := map[string]int{}
	for _, rc := range r.RelationCounts {
		got[rc.Label] = rc.Count
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("relation %q: got %d, want %d", k, got[k], n)
		}
	}
	if _, ok := got[facts.RelInstantiates]; ok {
		t.Errorf("instantiates relation should be omitted when zero")
	}
}

func TestCompute_SymbolKinds(t *testing.T) {
	r := computeFixture(t)
	got := map[string]int{}
	for _, sk := range r.SymbolKinds {
		got[sk.Label] = sk.Count
	}
	if got[facts.SymbolFunc] != 2 {
		t.Errorf("function count: got %d, want 2", got[facts.SymbolFunc])
	}
	if got[facts.SymbolStruct] != 1 || got[facts.SymbolInterface] != 1 {
		t.Errorf("struct/interface counts wrong: %+v", got)
	}
	// Descending order: function (2) should come before struct/interface (1).
	if r.SymbolKinds[0].Label != facts.SymbolFunc {
		t.Errorf("symbol kinds not sorted by count desc: %+v", r.SymbolKinds)
	}
}

func TestCompute_RoutesStorageDeps(t *testing.T) {
	r := computeFixture(t)
	if r.Routes != 1 {
		t.Errorf("routes: got %d, want 1", r.Routes)
	}
	if len(r.RoutesByMethod) != 1 || r.RoutesByMethod[0].Label != "GET" {
		t.Errorf("routes by method wrong: %+v", r.RoutesByMethod)
	}
	if r.Storage != 1 {
		t.Errorf("storage: got %d, want 1", r.Storage)
	}
	src := map[string]int{}
	for _, d := range r.DepSources {
		src[d.Label] = d.Count
	}
	if src["internal"] != 6 || src["external"] != 1 {
		t.Errorf("dep sources wrong: %+v", src)
	}
}

func TestCompute_Insights(t *testing.T) {
	r := computeFixture(t)
	if r.Architecture != "Go-standard" {
		t.Errorf("architecture: got %q, want Go-standard", r.Architecture)
	}
	if r.ArchConfidence != 0.85 {
		t.Errorf("arch confidence: got %v, want 0.85", r.ArchConfidence)
	}
	if r.Cycles != 1 {
		t.Errorf("cycles: got %d, want 1", r.Cycles)
	}
	if r.LayerViolations != 1 {
		t.Errorf("layer violations: got %d, want 1", r.LayerViolations)
	}
	if r.CrossRepoEdges != 4 {
		t.Errorf("cross-repo edges: got %d, want 4", r.CrossRepoEdges)
	}
}

func TestCompute_Hotspots(t *testing.T) {
	r := computeFixture(t)
	if len(r.Hotspots) == 0 {
		t.Fatal("expected at least one hotspot")
	}
	// internal/b has fan-in 6 → medium criticality, top of the list.
	top := r.Hotspots[0]
	if top.Module != "internal/b" {
		t.Errorf("top hotspot: got %q, want internal/b", top.Module)
	}
	if top.FanIn != 6 {
		t.Errorf("internal/b fan-in: got %d, want 6", top.FanIn)
	}
	if top.Criticality != "medium" {
		t.Errorf("internal/b criticality: got %q, want medium", top.Criticality)
	}
	if r.MediumCriticality < 1 {
		t.Errorf("expected MediumCriticality >= 1, got %d", r.MediumCriticality)
	}
	// internal/b is reached (reverse) by the importing modules → blast radius > 0.
	if top.BlastRadius <= 0 {
		t.Errorf("expected positive blast radius for internal/b, got %d", top.BlastRadius)
	}
}

// TestComputeHotspots_BlastRadiusIsModuleGranular: blast radius counts distinct
// dependent MODULES, not symbols/facts — so adding many symbols to the hub module
// does not inflate it. Guards the module-granularity fix (an all-node reverse count
// saturates in a densely-coupled Rails graph).
func TestComputeHotspots_BlastRadiusIsModuleGranular(t *testing.T) {
	var ff []facts.Fact
	ff = append(ff, facts.Fact{Kind: facts.KindModule, Name: "app/hub", File: "app/hub"})
	// 5 modules each import app/hub (one dependency fact per importer).
	for i := 0; i < 5; i++ {
		mod := "app/m" + strconv.Itoa(i)
		ff = append(ff, facts.Fact{Kind: facts.KindModule, Name: mod, File: mod})
		ff = append(ff, facts.Fact{Kind: facts.KindDependency, File: mod + "/dep.go",
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "app/hub"}}})
	}
	// 20 symbols declared in app/hub — must NOT count toward its blast radius.
	for i := 0; i < 20; i++ {
		ff = append(ff, facts.Fact{Kind: facts.KindSymbol, Name: "app/hub.S" + strconv.Itoa(i),
			File: "app/hub/s.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "app/hub"}}})
	}

	eng := newTestEngine(t)
	eng.Store().Add(ff...)
	eng.Store().BuildGraph()
	var r Report
	computeHotspots(eng.Store(), &r)

	var hub *Hotspot
	for i := range r.Hotspots {
		if r.Hotspots[i].Module == "app/hub" {
			hub = &r.Hotspots[i]
		}
	}
	if hub == nil {
		t.Fatalf("app/hub should be a hotspot; got %+v", r.Hotspots)
	}
	if hub.BlastRadius != 5 {
		t.Errorf("blast radius should be the 5 dependent modules (not inflated by 20 symbols), got %d", hub.BlastRadius)
	}
}

func TestRender_ContainsHeadlineNumbers(t *testing.T) {
	r := computeFixture(t)
	out := r.Render()
	for _, want := range []string{
		"Repository explanation: /repo/demo",
		"Architectural kinds",
		"Relations",
		"Symbol breakdown",
		"Impact analysis (hotspots)",
		"Go-standard",
		"internal/b",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render output missing %q\n---\n%s", want, out)
		}
	}
}

// unresolvedFixtureFacts mimics a Python snapshot before import resolution:
// module names are slash paths but dependency import targets are raw dotted
// paths that match no module.
func unresolvedFixtureFacts() []facts.Fact {
	return []facts.Fact{
		{Kind: facts.KindModule, Name: "src/airflow/models", File: "src/airflow/models"},
		{Kind: facts.KindModule, Name: "src/airflow/utils", File: "src/airflow/utils"},
		{Kind: facts.KindDependency, Name: "src/airflow/utils -> airflow.models",
			File:      "src/airflow/utils/dates.py",
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "airflow.models"}}},
	}
}

func TestCompute_CouplingUnresolved(t *testing.T) {
	eng := newTestEngine(t)
	eng.Store().Add(unresolvedFixtureFacts()...)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{Meta: facts.SnapshotMeta{RepoPath: "/repo/py"}})
	r := Compute(eng)

	if !r.CouplingUnresolved {
		t.Error("expected CouplingUnresolved=true when no import edge resolves")
	}
	if len(r.Hotspots) != 0 {
		t.Errorf("expected no hotspots, got %d", len(r.Hotspots))
	}
	if r.HighCriticality+r.MediumCriticality != 0 {
		t.Errorf("expected zero criticality counts, got high=%d medium=%d", r.HighCriticality, r.MediumCriticality)
	}
}

func TestCompute_CouplingResolved_NoFlag(t *testing.T) {
	// The standard fixture's dependency targets are slash module names → resolved.
	r := computeFixture(t)
	if r.CouplingUnresolved {
		t.Error("CouplingUnresolved should be false when import edges resolve")
	}
}

func TestRender_CouplingUnresolvedNote(t *testing.T) {
	eng := newTestEngine(t)
	eng.Store().Add(unresolvedFixtureFacts()...)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{Meta: facts.SnapshotMeta{RepoPath: "/repo/py"}})
	out := Compute(eng).Render()
	if !strings.Contains(out, "coupling could not be resolved") {
		t.Errorf("expected unresolved-coupling note in output\n%s", out)
	}

	// The standard (resolved) fixture must NOT carry the note.
	if std := computeFixture(t).Render(); strings.Contains(std, "coupling could not be resolved") {
		t.Errorf("resolved fixture should not show the note\n%s", std)
	}
}

// subModuleFixtureFacts mimics a Kotlin snapshot: the internal import Target is a
// type-level path one segment below the module dir (e.g. "a/b/SomeType"), and an
// external import is dotted. computeHotspots must walk up to module "a/b".
func subModuleFixtureFacts() []facts.Fact {
	return []facts.Fact{
		{Kind: facts.KindModule, Name: "a/b", File: "a/b"},
		{Kind: facts.KindModule, Name: "a/c", File: "a/c"},
		{Kind: facts.KindDependency, Name: "a/c -> a/b/SomeType", File: "a/c/User.kt",
			Props:     map[string]any{"source": "internal"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "a/b/SomeType"}}},
		{Kind: facts.KindDependency, Name: "a/c -> org.ext.Foo", File: "a/c/User.kt",
			Props:     map[string]any{"source": "external"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "org.ext.Foo"}}},
	}
}

func TestCompute_SubModuleTargetWalkUp(t *testing.T) {
	eng := newTestEngine(t)
	eng.Store().Add(subModuleFixtureFacts()...)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{Meta: facts.SnapshotMeta{RepoPath: "/repo/kt"}})
	r := Compute(eng)

	if r.CouplingUnresolved {
		t.Error("sub-module import target should resolve via walk-up, not flag unresolved")
	}
	if len(r.Hotspots) == 0 {
		t.Fatal("expected a hotspot for module a/b")
	}
	if r.Hotspots[0].Module != "a/b" || r.Hotspots[0].FanIn != 1 {
		t.Errorf("expected a/b fan-in 1, got %+v", r.Hotspots[0])
	}
}

func TestResolveToModule(t *testing.T) {
	mods := map[string]bool{"a/b": true, "a": true}
	cases := map[string]string{
		"a/b/SomeType": "a/b", // walk up one segment
		"a/b":          "a/b", // exact module
		"a/x/y":        "a",   // walk up to ancestor module
		"org.ext.Foo":  "",    // dotted external, no '/' module
		"zzz":          "",    // unknown
	}
	for in, want := range cases {
		if got := resolveToModule(in, mods); got != want {
			t.Errorf("resolveToModule(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHelpers(t *testing.T) {
	if firstParenInt("Cross-repo dependencies (7 edges)") != 7 {
		t.Error("firstParenInt failed for 7")
	}
	if firstParenInt("no parens here") != 0 {
		t.Error("firstParenInt should be 0 with no parens")
	}
	if got := firstParenInt("Deep dependency chain: src/app/(group)/step2 (depth 8)"); got != 8 {
		t.Errorf("firstParenInt read a route group's digits: got %d, want 8", got)
	}
	if got := firstParenInt("High cyclomatic complexity: app/(v2)/page.render (81)"); got != 81 {
		t.Errorf("firstParenInt read a route group's digits: got %d, want 81", got)
	}
	if firstParenInt("Cyclic dependency detected (12 modules)") != 12 {
		t.Error("firstParenInt failed for 12")
	}
	if criticalityLabel(10) != "high" || criticalityLabel(5) != "medium" || criticalityLabel(1) != "low" {
		t.Error("criticalityLabel thresholds wrong")
	}
	if fileDir("internal/a/x.go") != "internal/a" {
		t.Errorf("fileDir wrong: %q", fileDir("internal/a/x.go"))
	}
	if fileDir("main.go") != "." {
		t.Errorf("fileDir of bare file should be '.', got %q", fileDir("main.go"))
	}
}

func TestCodeHealthHelpers(t *testing.T) {
	if got := nameBetween("High fan-in symbol: internal/a.DoThing (18 dependents)", "High fan-in symbol:", " ("); got != "internal/a.DoThing" {
		t.Errorf("nameBetween (paren): got %q", got)
	}
	if got := nameBetween("Large public surface: pkg/api exports 19 of 20 symbols (95%)", "Large public surface:", " exports"); got != "pkg/api" {
		t.Errorf("nameBetween (exports): got %q", got)
	}
	if got := allInts("(fan-in 64, fan-out 20)"); len(got) != 2 || got[0] != 64 || got[1] != 20 {
		t.Errorf("allInts: got %v", got)
	}
	if got := surfaceDetail(allInts("exports 19 of 20 symbols (95%)")); got != "19/20 (95%)" {
		t.Errorf("surfaceDetail: got %q", got)
	}
	if got := fanDetail([]int{64, 20}); got != "fan-in 64 / out 20" {
		t.Errorf("fanDetail: got %q", got)
	}
	// metricInts must ignore digits that appear before the marker (i.e. in the name).
	if got := metricInts("Call-graph hotspot: pkg/x.Sha256Hash (fan-in 30, fan-out 12)", "("); len(got) != 2 || got[0] != 30 || got[1] != 12 {
		t.Errorf("metricInts (hotspot, digit name): got %v, want [30 12]", got)
	}
	if got := metricInts("Call-graph hotspot: app/(group)/step2.run (fan-in 30, fan-out 12)", "("); len(got) != 2 || got[0] != 30 || got[1] != 12 {
		t.Errorf("metricInts (hotspot, route group): got %v, want [30 12]", got)
	}
	if got := metricInts("Large public surface: pkg/oauth2 exports 40 of 44 symbols (91%)", " exports"); len(got) != 3 || got[0] != 40 || got[1] != 44 || got[2] != 91 {
		t.Errorf("metricInts (surface, digit name): got %v, want [40 44 91]", got)
	}
}

// codeHealthInsights covers all 5 new explainer titles, with 6 god-class entries
// to exercise the count vs. the top-N display cap.
func codeHealthInsights() []facts.Insight {
	ins := []facts.Insight{
		{Title: "Call-graph hotspot: pkg/x.Hub (fan-in 30, fan-out 12)"},
		{Title: "Deep dependency chain: cmd/app (depth 9)"},
		{Title: "Large public surface: pkg/api exports 40 of 44 symbols (91%)"},
		{Title: "High cyclomatic complexity: pkg/x.Parse (108)"},
	}
	// Six high-fan-in symbols, descending, to test Count=6 but Top capped at 5.
	for i, n := range []int{90, 80, 70, 60, 50, 40} {
		ins = append(ins, facts.Insight{
			Title: "High fan-in symbol: pkg/x.Sym" + string(rune('A'+i)) + " (" + strconv.Itoa(n) + " dependents)",
		})
	}
	return ins
}

// TestCompute_CodeHealth_DigitsInNames is a regression guard: metric parsing
// must not be corrupted by digits inside a symbol/module name (Sha256Hash,
// oauth2, x509, ...). Before the fix, allInts scanned the whole title, so name
// digits were misread — a hotspot on "Sha256Hash" rendered "fan-in 256 / out 30"
// and a surface on "oauth2" rendered "2/40 (44%)". The digit-free codeHealth
// fixtures never exercised this.
func TestCompute_CodeHealth_DigitsInNames(t *testing.T) {
	eng := newTestEngine(t)
	eng.Store().Add(fixtureFacts()...)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{
		Meta: facts.SnapshotMeta{RepoPath: "/repo/digits"},
		Insights: []facts.Insight{
			{Title: "Call-graph hotspot: pkg/x.Sha256Hash (fan-in 30, fan-out 12)"},
			{Title: "Large public surface: pkg/oauth2 exports 40 of 44 symbols (91%)"},
			{Title: "High fan-in symbol: pkg/x.Base64Encoder (18 dependents)"},
			{Title: "Deep dependency chain: pkg/utf8 (depth 9)"},
			{Title: "High cyclomatic complexity: pkg/x.ParseX509 (108)"},
		},
	})
	r := Compute(eng)

	byLabel := map[string]FindingGroup{}
	for _, g := range r.CodeHealth {
		byLabel[g.Label] = g
	}
	if d := byLabel["call-graph hotspots"].Top[0]; d.Name != "pkg/x.Sha256Hash" || d.Detail != "fan-in 30 / out 12" {
		t.Errorf("hotspot with digit name: got name=%q detail=%q, want pkg/x.Sha256Hash / 'fan-in 30 / out 12'", d.Name, d.Detail)
	}
	if d := byLabel["large public surfaces"].Top[0]; d.Name != "pkg/oauth2" || d.Detail != "40/44 (91%)" {
		t.Errorf("surface with digit name: got name=%q detail=%q, want pkg/oauth2 / '40/44 (91%%)'", d.Name, d.Detail)
	}
	if d := byLabel["most depended-upon symbols (high fan-in)"].Top[0]; d.Name != "pkg/x.Base64Encoder" || d.Detail != "18 dependents" {
		t.Errorf("god-class with digit name: got name=%q detail=%q", d.Name, d.Detail)
	}
	if d := byLabel["deep dependency chains"].Top[0]; d.Name != "pkg/utf8" || d.Detail != "depth 9" {
		t.Errorf("depth with digit name: got name=%q detail=%q", d.Name, d.Detail)
	}
	if d := byLabel["complexity outliers"].Top[0]; d.Name != "pkg/x.ParseX509" || d.Detail != "complexity 108" {
		t.Errorf("complexity with digit name: got name=%q detail=%q", d.Name, d.Detail)
	}
}

// A route group puts a "(" inside a name, before the metric, and digits can
// follow it ("app/(group)/step2", "(v2)"). The metric is the title's last
// parenthetical; reading the first one took the name's digits instead.
func TestCompute_CodeHealth_RouteGroupsInNames(t *testing.T) {
	eng := newTestEngine(t)
	eng.Store().Add(fixtureFacts()...)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{
		Meta: facts.SnapshotMeta{RepoPath: "/repo/groups"},
		Insights: []facts.Insight{
			{Source: "hotspots", Title: "Call-graph hotspot: src/app/(group)/step2.run (fan-in 30, fan-out 12)", Confidence: 0.9},
			{Source: "exported-surface", Title: "Large public surface: src/app/(v2)/step3 exports 40 of 44 symbols (91%)", Confidence: 0.9},
			{Source: "god-class", Title: "High fan-in symbol: src/app/(group)/step2.load (18 dependents)", Confidence: 0.9},
			{Source: "dependency-depth", Title: "Deep dependency chain: app/(use-page-wrapper)/apps/(homepage)/step2 (depth 15)", Confidence: 0.9},
			{Source: "complexity-outliers", Title: "High cyclomatic complexity: src/app/(group)/step2.wizard (83)", Confidence: 0.9},
		},
	})
	r := Compute(eng)

	byLabel := map[string]FindingGroup{}
	for _, g := range r.CodeHealth {
		byLabel[g.Label] = g
	}
	for label, want := range map[string][2]string{
		"call-graph hotspots":                      {"src/app/(group)/step2.run", "fan-in 30 / out 12"},
		"large public surfaces":                    {"src/app/(v2)/step3", "40/44 (91%)"},
		"most depended-upon symbols (high fan-in)": {"src/app/(group)/step2.load", "18 dependents"},
		"deep dependency chains":                   {"app/(use-page-wrapper)/apps/(homepage)/step2", "depth 15"},
		"complexity outliers":                      {"src/app/(group)/step2.wizard", "complexity 83"},
	} {
		g := byLabel[label]
		if len(g.Top) == 0 {
			t.Errorf("%s: no finding", label)
			continue
		}
		if d := g.Top[0]; d.Name != want[0] || d.Detail != want[1] {
			t.Errorf("%s: got name=%q detail=%q, want %q / %q", label, d.Name, d.Detail, want[0], want[1])
		}
	}

	var said []string
	for _, it := range summarize(r, nil).WorthALook {
		said = append(said, it.Text)
	}
	for _, want := range []string{"Used from 18 places.", "Has 83 separate paths"} {
		found := false
		for _, text := range said {
			found = found || strings.Contains(text, want)
		}
		if !found {
			t.Errorf("worth a look should say %q, got %q", want, said)
		}
	}
}

func computeCodeHealth(t *testing.T) *Report {
	t.Helper()
	eng := newTestEngine(t)
	eng.Store().Add(fixtureFacts()...)
	eng.Store().BuildGraph()
	eng.SetSnapshot(&facts.Snapshot{
		Meta:     facts.SnapshotMeta{RepoPath: "/repo/health"},
		Insights: codeHealthInsights(),
	})
	return Compute(eng)
}

func TestCompute_CodeHealth(t *testing.T) {
	r := computeCodeHealth(t)

	// Fixed display order, only non-empty groups present.
	wantOrder := []string{
		"most depended-upon symbols (high fan-in)",
		"call-graph hotspots",
		"deep dependency chains",
		"large public surfaces",
		"complexity outliers",
	}
	if len(r.CodeHealth) != len(wantOrder) {
		t.Fatalf("got %d groups, want %d: %+v", len(r.CodeHealth), len(wantOrder), r.CodeHealth)
	}
	byLabel := map[string]FindingGroup{}
	for i, g := range r.CodeHealth {
		if g.Label != wantOrder[i] {
			t.Errorf("group %d: got %q, want %q", i, g.Label, wantOrder[i])
		}
		byLabel[g.Label] = g
	}

	god := byLabel["most depended-upon symbols (high fan-in)"]
	if god.Count != 6 {
		t.Errorf("god-class count: got %d, want 6", god.Count)
	}
	if len(god.Top) != topPerGroup {
		t.Errorf("god-class Top: got %d, want %d (capped)", len(god.Top), topPerGroup)
	}
	if god.Top[0].Name != "pkg/x.SymA" || god.Top[0].Detail != "90 dependents" {
		t.Errorf("god-class top item: got %+v", god.Top[0])
	}
	if d := byLabel["call-graph hotspots"].Top[0].Detail; d != "fan-in 30 / out 12" {
		t.Errorf("hotspot detail: got %q", d)
	}
	if d := byLabel["large public surfaces"].Top[0].Detail; d != "40/44 (91%)" {
		t.Errorf("surface detail: got %q", d)
	}
	if d := byLabel["deep dependency chains"].Top[0].Detail; d != "depth 9" {
		t.Errorf("depth detail: got %q", d)
	}
	if d := byLabel["complexity outliers"].Top[0].Detail; d != "complexity 108" {
		t.Errorf("complexity detail: got %q", d)
	}
}

func TestRender_CodeHealth(t *testing.T) {
	out := computeCodeHealth(t).Render()
	for _, want := range []string{
		"Code health",
		"most depended-upon symbols (high fan-in)",
		"pkg/x.SymA",
		"90 dependents",
		"complexity outliers",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q\n---\n%s", want, out)
		}
	}
}

func TestCompute_CodeHealth_OmittedWhenEmpty(t *testing.T) {
	r := computeFixture(t) // fixture has only the original 4 insight types
	if len(r.CodeHealth) != 0 {
		t.Errorf("expected no code-health groups, got %+v", r.CodeHealth)
	}
	if strings.Contains(r.Render(), "Code health") {
		t.Error("Code health section should be omitted when empty")
	}
}

// goChainFacts is three Go packages named by import path and filed under their
// directories, the shape every Go module has had since packages were named by
// import path: a imports b, b imports c.
func goChainFacts() []facts.Fact {
	var ff []facts.Fact
	for _, d := range []string{"a", "b", "c"} {
		ff = append(ff, facts.Fact{Kind: facts.KindModule, Name: "example.com/app/" + d, File: d,
			Props: map[string]any{"language": "go"}})
	}
	for _, e := range [][2]string{{"a", "b"}, {"b", "c"}} {
		ff = append(ff, facts.Fact{Kind: facts.KindDependency,
			Name: "example.com/app/" + e[0] + " -> example.com/app/" + e[1], File: e[0] + "/x.go",
			Props:     map[string]any{"language": "go", "source": "internal"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "example.com/app/" + e[1]}}})
	}
	return ff
}

// A Go package's importer is the package named by import path, not the file's
// directory: resolved by directory, no Go module had any fan-out, and a blast
// radius stopped after one hop because the reverse edges named directories.
func TestHotspotsResolveGoImporterByImportPath(t *testing.T) {
	eng := newTestEngine(t)
	eng.Store().Add(goChainFacts()...)
	eng.Store().BuildGraph()
	var r Report
	computeHotspots(eng.Store(), &r)

	byName := map[string]Hotspot{}
	for _, h := range r.Hotspots {
		byName[h.Module] = h
	}
	if got := byName["example.com/app/a"].FanOut; got != 1 {
		t.Errorf("example.com/app/a fan-out: got %d, want 1; hotspots %+v", got, r.Hotspots)
	}
	if got := byName["example.com/app/b"].FanOut; got != 1 {
		t.Errorf("example.com/app/b fan-out: got %d, want 1", got)
	}
	if got := byName["example.com/app/c"].BlastRadius; got != 2 {
		t.Errorf("example.com/app/c blast radius: got %d, want 2 (b directly, a through b)", got)
	}
}
