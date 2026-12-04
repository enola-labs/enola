package cycles

import (
	"context"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// fileStore is a TypeScript repository of the given directories and file imports,
// each "from.ts>to.ts", or "from.ts>target" for an import that resolved to no file.
func fileStore(dirs []string, imports ...string) *facts.Store {
	s := facts.NewStore()
	for _, d := range dirs {
		s.Add(facts.Fact{Kind: facts.KindModule, Name: d, File: d, Props: map[string]any{"language": "typescript"}})
	}
	for i, imp := range imports {
		from, to, _ := strings.Cut(imp, ">")
		props := map[string]any{"language": "typescript"}
		target := strings.TrimSuffix(to, ".ts")
		if strings.HasSuffix(to, ".ts") {
			props[facts.PropImportFile] = to
		}
		s.Add(facts.Fact{Kind: facts.KindDependency, Name: from + " -> " + to, File: from, Line: i + 1, Props: props,
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: target}}})
	}
	return s
}

func onlyCycle(t *testing.T, s *facts.Store) facts.Insight {
	t.Helper()
	insights, err := New().Explain(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if len(insights) != 1 {
		t.Fatalf("want one cycle, got %+v", insights)
	}
	return insights[0]
}

// Two directories whose files import each other one way each: a cycle of
// directories, no loop of files. The finding says so, drops the initialization
// claim, and names the imports behind each direction.
func TestExplain_DirectoryCycleWithNoFileCycle(t *testing.T) {
	in := onlyCycle(t, fileStore([]string{"web/search", "web/search/partials"},
		"web/search/Page.ts>web/search/partials/Hint.ts",
		"web/search/Page.ts>web/search/partials/Picker.ts",
		"web/search/partials/Picker.ts>web/search/types.ts",
	))
	if want := "Cyclic dependency detected (2 directories, no file cycle)"; in.Title != want {
		t.Errorf("title %q, want %q", in.Title, want)
	}
	for _, want := range []string{
		"No file imports back a file that imports it",
		"web/search -> web/search/partials, 2 imports (web/search/Page.ts:1 imports web/search/partials/Hint.ts; web/search/Page.ts:2 imports web/search/partials/Picker.ts)",
		"web/search/partials -> web/search, 1 import (web/search/partials/Picker.ts:3 imports web/search/types.ts)",
	} {
		if !strings.Contains(in.Description, want) {
			t.Errorf("description lacks %q:\n%s", want, in.Description)
		}
	}
	if acts := strings.Join(in.Actions, "\n"); !strings.Contains(acts, "into a directory both sides can import") {
		t.Errorf("actions:\n%s", acts)
	}
	if strings.Contains(in.Description, "initialization") {
		t.Errorf("a directory-only cycle claims initialization issues:\n%s", in.Description)
	}
	if in.Metrics[MetricFileCycle] != false || in.Metrics[MetricLevel] != "directories" {
		t.Errorf("metrics %+v", in.Metrics)
	}
	if in.Confidence != 1.0 {
		t.Errorf("confidence %v, want 1.0: the cycle of directories is real", in.Confidence)
	}
	if len(in.Evidence) != 2 || in.Evidence[0].Fact != "web/search" {
		t.Errorf("evidence %+v, want the two directories as before", in.Evidence)
	}
}

// Files that import each other across the directories are a file cycle, printed
// along real imports; a loop of files inside one directory is not one.
func TestExplain_DirectoryCycleWithAFileCycle(t *testing.T) {
	in := onlyCycle(t, fileStore([]string{"a", "b"},
		"a/x.ts>b/y.ts",
		"b/y.ts>a/x.ts",
		"a/p.ts>a/q.ts",
		"a/q.ts>a/p.ts",
	))
	if want := "Cyclic dependency detected (2 directories, file cycle)"; in.Title != want {
		t.Errorf("title %q, want %q", in.Title, want)
	}
	if !strings.Contains(in.Description, "a/x.ts -> b/y.ts -> a/x.ts") {
		t.Errorf("description lacks the file cycle:\n%s", in.Description)
	}
	if in.Metrics[MetricFileCycle] != true {
		t.Errorf("metrics %+v", in.Metrics)
	}

	inside := onlyCycle(t, fileStore([]string{"a", "b"},
		"a/x.ts>b/y.ts",
		"b/z.ts>a/w.ts",
		"a/p.ts>a/q.ts",
		"a/q.ts>a/p.ts",
	))
	if inside.Metrics[MetricFileCycle] != false {
		t.Errorf("a file loop inside one directory made the cycle one of files: %s", inside.Title)
	}
}

// An import between the directories that resolved to no file could close a file
// loop the check cannot see; the description counts them.
func TestExplain_DirectoryCycleCountsUnresolvedImports(t *testing.T) {
	in := onlyCycle(t, fileStore([]string{"a", "b"},
		"a/x.ts>b/y.ts",
		"b/z.ts>a/missing",
	))
	if !strings.Contains(in.Description, "1 import between them resolved to no file") {
		t.Errorf("description:\n%s", in.Description)
	}
}
