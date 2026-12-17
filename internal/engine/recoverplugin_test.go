package engine_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/explainers/cycles"
	"github.com/enola-labs/enola/internal/extractors/goextractor"
	"github.com/enola-labs/enola/internal/facts"
)

// panickingExtractor detects every repository and panics on the first file named
// panic_me.go, standing in for an extractor bug on one input.
type panickingExtractor struct{ inDetect bool }

func (panickingExtractor) Name() string { return "boom" }

func (p panickingExtractor) Detect(string) (bool, error) {
	if p.inDetect {
		panic("detect bug")
	}
	return true, nil
}

func (panickingExtractor) Extract(_ context.Context, _ string, files []string) ([]facts.Fact, error) {
	for _, f := range files {
		if strings.HasSuffix(f, "panic_me.go") {
			var lines []int
			_ = lines[len(f)] // a runtime error, as a real bug would be
		}
	}
	return nil, nil
}

type panickingExplainer struct{}

func (panickingExplainer) Name() string { return "boom-explainer" }

func (panickingExplainer) Explain(context.Context, *facts.Store) ([]facts.Insight, error) {
	panic("explainer bug")
}

func panicRepo(t *testing.T, module string) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module "+module+"\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "a.go"), "package "+module+"\n\nfunc A() { B() }\n\nfunc B() {}\n")
	writeFile(t, filepath.Join(dir, "panic_me.go"), "package "+module+"\n\nfunc C() {}\n")
	return dir
}

func panicEngine(t *testing.T, ext panickingExtractor) *engine.Engine {
	t.Helper()
	cfg := config.Default()
	cfg.Extractors = append(cfg.Extractors, "boom")
	cfg.Explainers = append(cfg.Explainers, "boom-explainer")
	eng, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExtractor(ext)
	eng.RegisterExplainer(panickingExplainer{})
	eng.RegisterExplainer(cycles.New())
	return eng
}

// boomError finds the guarded panic among the run's parse errors.
func boomError(t *testing.T, snap *facts.Snapshot) facts.ParseError {
	t.Helper()
	for _, pe := range snap.Meta.ParseErrorSample {
		if pe.Extractor == "boom" {
			return pe
		}
	}
	t.Fatalf("no parse error recorded for the panicking extractor; sample: %+v", snap.Meta.ParseErrorSample)
	return facts.ParseError{}
}

func hasSymbol(store []facts.Fact, suffix string) bool {
	for _, f := range store {
		if f.Kind == facts.KindSymbol && strings.HasSuffix(f.Name, suffix) {
			return true
		}
	}
	return false
}

// A panic in one extractor on one file costs that extractor's output: the run
// finishes, the other extractors' facts are there, and the receipt names the
// extractor and the frame that panicked.
func TestRecoverPlugin_ExtractorPanicIsAParseError(t *testing.T) {
	repo := panicRepo(t, "one")
	eng := panicEngine(t, panickingExtractor{})
	snap, err := eng.GenerateSnapshot(context.Background(), repo, false)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	pe := boomError(t, snap)
	for _, want := range []string{"extractor boom panicked", "index out of range", "panickingExtractor.Extract", "recoverplugin_test.go"} {
		if !strings.Contains(pe.Msg, want) {
			t.Errorf("parse error %q does not contain %q", pe.Msg, want)
		}
	}
	if !hasSymbol(eng.Store().FactsRef(), ".B") {
		t.Error("the go extractor's facts are missing after another extractor panicked")
	}
}

func TestRecoverPlugin_DetectPanicIsAParseError(t *testing.T) {
	repo := panicRepo(t, "one")
	eng := panicEngine(t, panickingExtractor{inDetect: true})
	snap, err := eng.GenerateSnapshot(context.Background(), repo, false)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if pe := boomError(t, snap); !strings.Contains(pe.Msg, "detect bug") {
		t.Errorf("parse error %q does not carry the panic value", pe.Msg)
	}
}

// In a cluster the members are extracted on prefetch goroutines, where a panic
// would take the whole process down, MCP server included.
func TestRecoverPlugin_ClusterPrefetchSurvivesAPanic(t *testing.T) {
	repos := []string{panicRepo(t, "one"), panicRepo(t, "two")}
	eng := panicEngine(t, panickingExtractor{})
	snaps, err := eng.GenerateCluster(context.Background(), repos, false)
	if err != nil {
		t.Fatalf("generate cluster: %v", err)
	}
	recorded := false
	for _, snap := range snaps {
		for _, pe := range snap.Meta.ParseErrorSample {
			recorded = recorded || (pe.Extractor == "boom" && strings.Contains(pe.Msg, "panicked"))
		}
	}
	if !recorded {
		t.Error("no member snapshot records the panic as a parse error")
	}
	if !hasSymbol(eng.Store().FactsRef(), ".B") {
		t.Error("the go extractor's facts are missing from the cluster")
	}
}

// A panicking explainer is skipped like an erroring one; the others still report.
func TestRecoverPlugin_ExplainerPanicSkipsOnlyThatExplainer(t *testing.T) {
	repo := panicRepo(t, "one")
	eng := panicEngine(t, panickingExtractor{})
	snap, err := eng.GenerateSnapshot(context.Background(), repo, false)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	for _, name := range snap.Meta.Explainers {
		if name == "boom-explainer" {
			t.Error("the panicking explainer is listed as having run")
		}
	}
	found := false
	for _, name := range snap.Meta.Explainers {
		found = found || name == "cycles"
	}
	if !found {
		t.Errorf("cycles did not run after another explainer panicked; ran: %v", snap.Meta.Explainers)
	}
}
