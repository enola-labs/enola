package constraints

import (
	"context"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/intent"
)

func goPackage(name, dir, repo string) facts.Fact {
	return facts.Fact{Kind: facts.KindModule, Name: name, File: dir, Repo: repo,
		Props: map[string]any{"language": "go"}}
}

// A witness written when Go packages were named by directory goes on naming the breach
// it named, whatever the rule form and wherever in the witness the name stands.
func TestSameWitness(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		goPackage("example.com/app", ".", ""),
		goPackage("example.com/app/legacy", "legacy", ""),
		goPackage("example.com/app/pkg/a", "pkg/a", ""),
		goPackage("example.com/app/pkg/b", "pkg/b", ""),
		goPackage("one.example/shared", "one/shared", "one"),
		goPackage("two.example/shared", "two/shared", "two"),
	)
	g := newGoNames(store)
	for _, tc := range []struct {
		name, written, reported string
		want                    bool
	}{
		{"as reported", "example.com/app/legacy.Row is measured in old", "example.com/app/legacy.Row is measured in old", true},
		{"symbol without an arrow", "legacy.Row is measured in old", "example.com/app/legacy.Row is measured in old", true},
		{"method", "legacy.Row.Save is measured in old", "example.com/app/legacy.Row.Save is measured in old", true},
		{"root package symbol", "..main is measured in old", "example.com/app.main is measured in old", true},
		{"symbols at both ends of an edge", "pkg/a.F -> pkg/b.G via calls", "example.com/app/pkg/a.F -> example.com/app/pkg/b.G via calls", true},
		{"one end outside the repository", "pkg/a.F -> log.Printf via calls", "example.com/app/pkg/a.F -> log.Printf via calls", true},
		{"import edge", "pkg/a -> example.com/app/pkg/b -> pkg/b via imports", "example.com/app/pkg/a -> example.com/app/pkg/b -> example.com/app/pkg/b via imports", true},
		{"reach", "pkg/a.F reaches pkg/b.G", "example.com/app/pkg/a.F reaches example.com/app/pkg/b.G", true},
		{"listed with commas", "pkg/a, pkg/b depend on each other in a circle", "example.com/app/pkg/a, example.com/app/pkg/b depend on each other in a circle", true},

		{"another symbol", "legacy.Row is measured in old", "example.com/app/legacy.Append is measured in old", false},
		{"another package", "pkg/a.F is measured in old", "example.com/app/pkg/b.F is measured in old", false},
		{"another component", "legacy.Row is measured in old", "example.com/app/legacy.Row is measured in new", false},
		{"another relation", "pkg/a.F -> pkg/b.G via calls", "example.com/app/pkg/a.F -> example.com/app/pkg/b.G via imports", false},
		{"fewer words", "legacy.Row", "example.com/app/legacy.Row is measured in old", false},
		{"directory of two repositories", "shared.F is measured in old", "one.example/shared.F is measured in old", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := g.sameWitness(tc.written, tc.reported); got != tc.want {
				t.Errorf("sameWitness(%q, %q) = %v, want %v", tc.written, tc.reported, got, tc.want)
			}
		})
	}
}

func legacyStore(witnesses ...string) *facts.Store {
	var exempt []intent.ConstraintExemption
	for _, w := range witnesses {
		exempt = append(exempt, intent.ConstraintExemption{Witness: w, Owner: "dana", Because: "backfill", Since: "2026-08-01"})
	}
	store := facts.NewStore()
	store.Add(
		componentIntent("old", "legacy/**"),
		facts.Fact{Kind: facts.KindIntent, Name: "rule: r", File: "enola/constraints/r.yaml", Props: map[string]any{
			"intent_kind": "rule", "rule": "r", "forbid_fact": "old", "mode": "strict",
			"because": "retired", "source": "enola/constraints/r.yaml", "exempt": intent.EncodeExemptions(exempt)}},
		goPackage("example.com/app/legacy", "legacy", ""),
	)
	for _, n := range []string{"Append", "Row"} {
		store.Add(facts.Fact{Kind: facts.KindSymbol, Name: "example.com/app/legacy." + n, File: "legacy/store.go",
			Props: map[string]any{"language": "go"}})
	}
	return store
}

func TestExplain_DirectoryFormExemptionOfASymbol(t *testing.T) {
	store := legacyStore("legacy.Row is measured in old")
	insights, err := New().Explain(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	var exempted, violations, dead []string
	for _, in := range insights {
		switch {
		case strings.HasPrefix(in.Title, "Exempted from constraint "):
			exempted = append(exempted, in.Title)
		case strings.Contains(in.Title, "matches nothing"):
			dead = append(dead, in.Title)
		case strings.Contains(in.Title, " violated: "):
			violations = append(violations, in.Title)
		}
	}
	if len(exempted) != 1 || !strings.HasSuffix(exempted[0], ": legacy.Row is measured in old") {
		t.Errorf("exempted = %q, want the one witness as written", exempted)
	}
	if len(dead) != 0 {
		t.Errorf("dead exemptions = %q, want none", dead)
	}
	for _, v := range violations {
		if strings.Contains(v, "legacy.Row ") {
			t.Errorf("the exempted symbol is still reported: %q", v)
		}
	}
	if !strings.Contains(strings.Join(violations, "\n"), "legacy.Append is measured in old") {
		t.Errorf("violations = %q, want the symbol nobody exempted", violations)
	}
}

func TestMembershipIndex_ExemptsDirectoryForm(t *testing.T) {
	index := NewMembershipIndex(legacyStore("legacy.Row is measured in old").All())
	if !index.Exempts("r", "example.com/app/legacy.Row is measured in old") {
		t.Error("a directory-form exemption does not answer for the witness it excuses")
	}
	if index.Exempts("r", "example.com/app/legacy.Append is measured in old") {
		t.Error("an exemption answers for a witness it does not name")
	}
}
