package mining

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func symbolPropFact(name, file string, props map[string]any) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Props: props}
}

func samePropStore() []facts.Fact {
	var ff []facts.Fact
	for i := 0; i < 12; i++ {
		ff = append(ff, storageFact(fmt.Sprintf("boiler_%02d", i), []string{"id", "created_at"}, nil))
	}
	for i := 0; i < 3; i++ {
		ff = append(ff, storageFact(fmt.Sprintf("bare_%02d", i), []string{"uuid"}, nil))
	}
	return ff
}

func TestMineSuppressesSamePropImplications(t *testing.T) {
	report := Mine(storeOf(samePropStore()), DefaultConfig())
	for _, c := range report.Candidates {
		if strings.Contains(c.Statement, "whose columns contains") {
			t.Errorf("a same-prop implication survived: %s", c.Statement)
		}
	}
	if got := suppressedFor(report, FamilyPropImplication).Tautological; got != 2 {
		t.Errorf("tautological count = %d, want 2 (id->created_at and created_at->id)", got)
	}
}

func TestMineSuppressesEchoedValueAcrossProps(t *testing.T) {
	var ff []facts.Fact
	for i := 0; i < 12; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("Gql%02d", i), fmt.Sprintf("src/gql%02d.rb", i),
			map[string]any{"framework": "graphql", "type": "graphql"}))
	}
	for i := 0; i < 3; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("Rest%02d", i), fmt.Sprintf("src/rest%02d.rb", i),
			map[string]any{"framework": "rest", "type": "soap"}))
	}
	report := Mine(storeOf(ff), DefaultConfig())
	for _, c := range report.Candidates {
		if strings.Contains(c.Statement, "graphql also have") {
			t.Errorf("an echoed-value implication survived: %s", c.Statement)
		}
	}
	if got := suppressedFor(report, FamilyPropImplication).Tautological; got != 2 {
		t.Errorf("tautological count = %d, want 2 (both echoed directions)", got)
	}
}

func TestMineKeepsInformativeImplicationsUnderSuppression(t *testing.T) {
	report := Mine(storeOf(companyFKStore()), DefaultConfig())
	findCandidate(t, report, FamilyPropImplication, "columns contains company_id also have fk_constraints containing company_id->companies")
}

func TestMineSuppressesReversedDuplicateImplications(t *testing.T) {
	var ff []facts.Fact
	for i := 0; i < 10; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("Both%02d", i), fmt.Sprintf("src/both%02d.rb", i),
			map[string]any{"p": "aaa", "q": "bbb"}))
	}
	for i := 0; i < 5; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("Neither%02d", i), fmt.Sprintf("src/neither%02d.rb", i),
			map[string]any{"p": "zzz", "q": "yyy"}))
	}
	report := Mine(storeOf(ff), DefaultConfig())
	var directions []Candidate
	for _, c := range report.Candidates {
		if strings.Contains(c.Statement, "aaa") && strings.Contains(c.Statement, "bbb") {
			directions = append(directions, c)
		}
	}
	if len(directions) != 1 {
		t.Fatalf("want exactly one direction of the pair, got %d:\n%s", len(directions), statements(report))
	}
	if !strings.Contains(directions[0].Statement, "whose p contains aaa") {
		t.Errorf("the kept direction should be the identity-first one, got: %s", directions[0].Statement)
	}
	if got := suppressedFor(report, FamilyPropImplication).Tautological; got != 1 {
		t.Errorf("tautological count = %d, want 1 (the reversed duplicate)", got)
	}
}

func pathMirroredNamingStore() []facts.Fact {
	var ff []facts.Fact
	for i := 0; i < 12; i++ {
		name := fmt.Sprintf("app/assets/f%02d.js", i)
		ff = append(ff, symbolPropFact(name, name, nil))
	}
	for i := 0; i < 12; i++ {
		name := fmt.Sprintf("app/javascript/g%02d.js", i)
		ff = append(ff, symbolPropFact(name, name, nil))
	}
	for i := 0; i < 10; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("Lib::A%02d", i), fmt.Sprintf("lib/x/a%02d.rb", i), nil))
	}
	return ff
}

func TestMineSuppressesConstructionSatisfiedNaming(t *testing.T) {
	report := Mine(storeOf(pathMirroredNamingStore()), DefaultConfig())
	for _, c := range report.Candidates {
		if c.Family != FamilyNaming {
			continue
		}
		if strings.Contains(c.Statement, "are named app/") {
			t.Errorf("a path-mirroring naming candidate survived: %s", c.Statement)
		}
	}
	findCandidate(t, report, FamilyNaming, "under lib/ are named Lib::*")
	if got := suppressedFor(report, FamilyNaming).Tautological; got < 3 {
		t.Errorf("tautological naming count = %d, want at least 3 (app/, app/assets/, app/javascript/)", got)
	}
}

func TestMineSuppressesSingleMemberNamingClusters(t *testing.T) {
	ff := []facts.Fact{
		symbolPropFact("Solo::Thing", "solo/dir/thing.rb", nil),
		symbolPropFact("Other::X", "other/dir/x.rb", nil),
	}
	cfg := DefaultConfig()
	cfg.MinSupport = 1
	report := Mine(storeOf(ff), cfg)
	for _, c := range report.Candidates {
		if c.Family == FamilyNaming {
			t.Errorf("a single-member naming cluster survived: %s", c.Statement)
		}
	}
	if got := suppressedFor(report, FamilyNaming).Tautological; got < 2 {
		t.Errorf("tautological naming count = %d, want at least 2", got)
	}
}

func TestMineIncludeTautologiesPrintsThem(t *testing.T) {
	cfg := DefaultConfig()
	cfg.IncludeTautologies = true
	report := Mine(storeOf(samePropStore()), cfg)
	findCandidate(t, report, FamilyPropImplication, "whose columns contains id also have columns containing created_at")
	for _, sc := range report.Suppressed {
		if sc.Tautological != 0 {
			t.Errorf("%s counted %d tautological under --include-tautologies, want 0", sc.Family, sc.Tautological)
		}
	}
}

func TestWriteTextCountsTautologicalSuppression(t *testing.T) {
	report := Mine(storeOf(samePropStore()), DefaultConfig())
	var text bytes.Buffer
	report.WriteText(&text, 0)
	if !strings.Contains(text.String(), "2 tautological candidate(s) suppressed") {
		t.Errorf("report text does not carry the tautology counter:\n%s", text.String())
	}
	if !strings.Contains(text.String(), "--include-tautologies") {
		t.Errorf("report text does not name the escape flag:\n%s", text.String())
	}
}

// A comment is prose. Twelve symbols whose comments share their words must not
// be read as twelve symbols obeying a rule.
func TestMineDoesNotMineTheDocProp(t *testing.T) {
	var ff []facts.Fact
	for i := 0; i < 12; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("Handler%02d", i), fmt.Sprintf("src/h%02d.rb", i),
			map[string]any{"framework": "rails", facts.PropDoc: "Handles the request and returns it."}))
	}
	report := Mine(storeOf(ff), DefaultConfig())
	for _, c := range report.Candidates {
		if strings.Contains(c.Statement, "doc") || strings.Contains(c.Statement, "Handles") {
			t.Errorf("a rule was mined out of a comment: %s", c.Statement)
		}
	}
}

// A body version is one symbol's fingerprint. Twelve symbols sharing one (twelve
// identical stubs) are not twelve symbols obeying a rule either.
func TestMineDoesNotMineTheBodyHash(t *testing.T) {
	var ff []facts.Fact
	for i := 0; i < 12; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("Stub%02d", i), fmt.Sprintf("src/s%02d.go", i),
			map[string]any{"framework": "gin", facts.PropBodyHash: "4db0a590fce4a66b"}))
	}
	report := Mine(storeOf(ff), DefaultConfig())
	for _, c := range report.Candidates {
		if strings.Contains(c.Statement, facts.PropBodyHash) {
			t.Errorf("a rule was mined out of a body version: %s", c.Statement)
		}
	}
}

func TestConstructionSatisfiedPatternBehindAModulePath(t *testing.T) {
	cases := []struct {
		cluster, pattern string
		want             bool
	}{
		{"internal/x", "internal/x.*", true},
		{"internal/x", "example.com/m/internal/x.*", true},
		{"internal/x", "example.com/m/internal/*", true},
		{"internal", "example.com/m/internal/*", true},
		{"internal/x", "example.com/m/internal/x/*", true},
		// A different directory, or one that only ends in the same letters, is a real claim.
		{"internal/x", "example.com/m/internal/y.*", false},
		{"internal/x", "example.com/m/notinternal/x.*", false},
		{"internal/x", "example.com/m/internal/x.New*", false},
		{"internal", "example.com/m/internal/x.*", true},
		{"internal", "example.com/m/internal/x/y.*", true},
		{"internal", "example.com/m/internal/x.New*", false},
		{"internal", "example.com/m/internalx.*", false},
		{"internal/x", "*Handler", false},
		// The module path alone: every name in the module carries it.
		{"internal/x", "example.com/m/*", true},
		{"internal/x", "example.com/*", true},
		{"internal/x", "example.*", true},
		{"internal/x", "other.com/*", false},
	}
	for _, c := range cases {
		if got := constructionSatisfiedPattern(c.cluster, c.pattern, map[string]bool{"example.com/m/": true}); got != c.want {
			t.Errorf("constructionSatisfiedPattern(%q, %q) = %v, want %v", c.cluster, c.pattern, got, c.want)
		}
	}
}

// Go symbols are named by import path, so a naming candidate restating that a
// package's symbols carry its import path is suppressed like any other tautology.
func TestMineSuppressesGoImportPathNaming(t *testing.T) {
	ff := []facts.Fact{{Kind: facts.KindModule, Name: "example.com/m/internal/x", File: "internal/x"}}
	for i := 0; i < 12; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("example.com/m/internal/x.F%02d", i), "internal/x/x.go", nil))
	}
	report := Mine(storeOf(ff), DefaultConfig())
	for _, c := range report.Candidates {
		if c.Family == FamilyNaming && strings.Contains(c.Statement, "named example.") {
			t.Errorf("an import-path naming candidate survived: %s", c.Statement)
		}
	}
	if got := suppressedFor(report, FamilyNaming).Tautological; got == 0 {
		t.Error("the import-path naming candidate was not counted as tautological")
	}
}

// A rule that ends in what the extractor decided a declaration is, or that links two
// of the labels it gave a fact, describes the parser, not the code: "symbols with a
// receiver are methods", "nestjs routes are server routes". A convention between
// declarations, such as the fields of a DTO all carrying a decorator, stays.
func TestMineSuppressesClassificationImplications(t *testing.T) {
	var ff []facts.Fact
	for i := 0; i < 12; i++ {
		ff = append(ff, symbolPropFact(fmt.Sprintf("dto.Input.f%02d", i), "src/dto.ts", map[string]any{
			"receiver":    "Input",
			"symbol_kind": "variable",
			"language":    "typescript",
			"decorators":  "IsOptional",
		}))
		ff = append(ff, symbolPropFact(fmt.Sprintf("svc.f%02d", i), "src/svc.ts", map[string]any{
			"symbol_kind":   "function",
			"language":      "typescript",
			"framework":     "react",
			"web_component": "component",
		}))
	}
	report := Mine(storeOf(ff), DefaultConfig())
	var kept []string
	for _, c := range report.Candidates {
		if c.Family != FamilyPropImplication {
			continue
		}
		kept = append(kept, c.Statement)
		for _, p := range []string{"symbol_kind containing", "language containing", "web_component containing", "framework containing"} {
			if strings.Contains(c.Statement, "also have "+p) || strings.Contains(c.Statement, "facts have "+p) {
				t.Errorf("a classification rule survived: %s", c.Statement)
			}
		}
	}
	// One direction of the 12/12 pair survives; which one is the reversed-duplicate
	// pass's choice.
	found := false
	for _, s := range kept {
		found = found || s == "12/12 symbol facts whose receiver contains Input also have decorators containing IsOptional" ||
			s == "12/12 symbol facts whose decorators contains IsOptional also have receiver containing Input"
	}
	if !found {
		t.Errorf("the decorator convention was suppressed; kept %q", kept)
	}
	with := DefaultConfig()
	with.IncludeTautologies = true
	if n := len(Mine(storeOf(ff), with).Candidates); n <= len(kept) {
		t.Errorf("--include-tautologies shows %d, want more than the %d kept", n, len(kept))
	}
}

func TestTautologicalImplicationPairs(t *testing.T) {
	for _, tc := range []struct {
		a, c string
		want bool
	}{
		{"receiver", "symbol_kind", true},
		{"title", "language", true},
		{"decorators", "takes_parameters", true},
		{"framework", "role", true},
		{"symbol_kind", "token_source", true},
		{"superclass_module", "superclass", true},
		{"receiver", "decorators", false},
		{"superclass_module", "decorators", false},
	} {
		if got := tautologicalImplication(propPair{tc.a, "x"}, propPair{tc.c, "y"}); got != tc.want {
			t.Errorf("%s => %s: %v, want %v", tc.a, tc.c, got, tc.want)
		}
	}
}
