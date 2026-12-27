package check_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/diff"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/explainers/cycles"
	"github.com/enola-labs/enola/internal/extractors/goextractor"
	"github.com/enola-labs/enola/internal/extractors/pythonextractor"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/check"
)

// checkPolicyCycles names the cycles explainer explicitly. These end-to-end tests are
// about the gate mechanics — a new cycle fails, a pre-existing one does not — and an
// empty Policy now enforces nothing, so the policy has to be stated for them to mean
// anything. See check.DefaultFailExplainers.
func checkPolicyCycles() check.Policy {
	return check.Policy{FailExplainers: []string{"cycles"}}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo builds a two-package Go module with a single a→b import and returns an engine
// primed with the Go extractor and the cycles explainer.
func newRepo(t *testing.T) (string, *engine.Engine) {
	t.Helper()
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "go.mod"), "module testmod\n\ngo 1.21\n")
	writeFile(t, filepath.Join(repo, "pkg", "a", "a.go"), "package a\n\nimport \"testmod/pkg/b\"\n\nfunc A() { b.B() }\n")
	writeFile(t, filepath.Join(repo, "pkg", "b", "b.go"), "package b\n\nfunc B() {}\n")

	eng, err := engine.New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExplainer(cycles.New())
	return repo, eng
}

// currentOf builds the "current" snapshot the way the CLI does — from the live store,
// so it reflects the whole graph rather than only the last repo indexed.
func currentOf(eng *engine.Engine) *facts.Snapshot {
	snap := eng.Snapshot()
	return &facts.Snapshot{Meta: snap.Meta, Facts: eng.Store().All(), Insights: snap.Insights}
}

// TestGate_NewCycleFailsTheBuild is the whole loop end to end on a real repository:
// snapshot → pin baseline → introduce an import cycle → re-snapshot → grade. The gate
// must exit 1, and it must name the cycle.
func TestGate_NewCycleFailsTheBuild(t *testing.T) {
	repo, eng := newRepo(t)
	ctx := context.Background()

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	if err := eng.SetBaseline(repo); err != nil {
		t.Fatalf("set baseline: %v", err)
	}

	// b now imports a, closing the loop a→b→a.
	writeFile(t, filepath.Join(repo, "pkg", "b", "b.go"),
		"package b\n\nimport \"testmod/pkg/a\"\n\nfunc B() {}\n\nfunc B2() { a.A() }\n")

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}

	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.OutputDir(repo), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}

	v := check.Evaluate(diff.Compute(base, currentOf(eng)), checkPolicyCycles())

	if v.Status != check.StatusRegression {
		t.Errorf("status = %q, want %q\n%s", v.Status, check.StatusRegression, v.Render())
	}
	if v.ExitCode() != 1 {
		t.Errorf("exit = %d, want 1", v.ExitCode())
	}
	if len(v.Failures) == 0 {
		t.Fatalf("no failures recorded\n%s", v.Render())
	}
	if src := v.Failures[0].Source; src != "cycles" {
		t.Errorf("failure source = %q, want %q", src, "cycles")
	}
	if out := v.Render(); !strings.Contains(strings.ToLower(out), "cyclic") {
		t.Errorf("render did not name the cycle:\n%s", out)
	}
}

// TestGate_NoChangeIsClean covers the case a gate is asked to answer most often, and
// the one where a false positive is most damaging: nothing changed.
//
// It also pins the same-second regression. GeneratedAt has second resolution, so a
// baseline pinned and re-diffed inside one second yields a zero gap; while that counted
// as "the baseline is newer than the current snapshot", this exited non-zero on an
// untouched repository.
func TestGate_NoChangeIsClean(t *testing.T) {
	repo, eng := newRepo(t)
	ctx := context.Background()

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	if err := eng.SetBaseline(repo); err != nil {
		t.Fatalf("set baseline: %v", err)
	}
	// Re-snapshot with the source untouched.
	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}

	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.OutputDir(repo), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}

	v := check.Evaluate(diff.Compute(base, currentOf(eng)), checkPolicyCycles())

	if v.Status != check.StatusClean {
		t.Errorf("status = %q, want %q — an unchanged repo must pass\n%s", v.Status, check.StatusClean, v.Render())
	}
	if v.ExitCode() != 0 {
		t.Errorf("exit = %d, want 0\n%s", v.ExitCode(), v.Render())
	}
	if len(v.BlockingKinds) > 0 {
		t.Errorf("unchanged repo reported blocking comparability: %v\n%s", v.BlockingKinds, v.Render())
	}
}

// TestGate_PreExistingCycleIsNotARegression is the ratchet property the gate inherits
// from the diff: a cycle that was already there before the change must not fail the
// build, or the gate would be unusable on any repository that is not already perfect.
func TestGate_PreExistingCycleIsNotARegression(t *testing.T) {
	repo, eng := newRepo(t)
	ctx := context.Background()

	// Start WITH the cycle already in place.
	writeFile(t, filepath.Join(repo, "pkg", "b", "b.go"),
		"package b\n\nimport \"testmod/pkg/a\"\n\nfunc B() {}\n\nfunc B2() { a.A() }\n")

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	if err := eng.SetBaseline(repo); err != nil {
		t.Fatalf("set baseline: %v", err)
	}

	// An unrelated edit that leaves the cycle exactly as it was.
	writeFile(t, filepath.Join(repo, "pkg", "c", "c.go"), "package c\n\nfunc C() {}\n")

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}

	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.OutputDir(repo), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}

	v := check.Evaluate(diff.Compute(base, currentOf(eng)), checkPolicyCycles())

	if v.Status != check.StatusClean {
		t.Errorf("status = %q, want %q — a pre-existing cycle is not a regression\n%s",
			v.Status, check.StatusClean, v.Render())
	}
}

// TestGate_ShrunkCycleIsNotARegression is the end-to-end form of the diff rule pinned in
// TestCompute_ShrunkCycleIsAltered: a change that only deletes a module from a cycle must
// not fail `--fail-on cycles`, because the cycle is the same finding, smaller.
func TestGate_ShrunkCycleIsNotARegression(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "go.mod"), "module testmod\n\ngo 1.21\n")
	writeFile(t, filepath.Join(repo, "pkg", "a", "a.go"), "package a\n\nimport \"testmod/pkg/b\"\n\nfunc A() { b.B() }\n")
	writeFile(t, filepath.Join(repo, "pkg", "b", "b.go"), "package b\n\nimport \"testmod/pkg/c\"\n\nfunc B() { c.C() }\n")
	writeFile(t, filepath.Join(repo, "pkg", "c", "c.go"), "package c\n\nimport (\n\t\"testmod/pkg/a\"\n\t\"testmod/pkg/d\"\n)\n\nfunc C() { a.A(); d.D() }\n")
	writeFile(t, filepath.Join(repo, "pkg", "d", "d.go"), "package d\n\nimport \"testmod/pkg/a\"\n\nfunc D() { a.A() }\n")

	eng, err := engine.New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExplainer(cycles.New())
	ctx := context.Background()

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	if err := eng.SetBaseline(repo); err != nil {
		t.Fatalf("set baseline: %v", err)
	}

	// Delete d and drop c's import of it; the surviving a, b, c still form a cycle.
	if err := os.Remove(filepath.Join(repo, "pkg", "d", "d.go")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "pkg", "c", "c.go"), "package c\n\nimport \"testmod/pkg/a\"\n\nfunc C() { a.A() }\n")

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}

	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.OutputDir(repo), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}

	v := check.Evaluate(diff.Compute(base, currentOf(eng)), checkPolicyCycles())

	if v.Status == check.StatusRegression {
		t.Errorf("a shrunken cycle must not fail the gate:\n%s", v.Render())
	}
	if v.ExitCode() != 0 {
		t.Errorf("exit = %d, want 0\n%s", v.ExitCode(), v.Render())
	}
	if len(v.FindingsChanged) != 1 || v.FindingsChanged[0].After.Source != "cycles" {
		t.Errorf("the cycle must be reported as altered, got %d altered findings:\n%s", len(v.FindingsChanged), v.Render())
	}
}

// TestGate_ShrunkCycleClosedByNewImportIsARegression is the end-to-end form of the
// guard pinned in TestCompute_ShrunkCycleWithAddedEdgeStaysNew, on a REAL snapshot: the
// added edge's source is a dependency name ("src/c -> src/a"), not a bare module name,
// so the guard must resolve both ends to their modules before deciding. A cycle the
// change closes with a new import is a new regression, not a shrink.
func TestGate_ShrunkCycleClosedByNewImportIsARegression(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "go.mod"), "module testmod\n\ngo 1.21\n")
	writeFile(t, filepath.Join(repo, "pkg", "a", "a.go"), "package a\n\nimport \"testmod/pkg/b\"\n\nfunc A() { b.B() }\n")
	writeFile(t, filepath.Join(repo, "pkg", "b", "b.go"), "package b\n\nimport \"testmod/pkg/c\"\n\nfunc B() { c.C() }\n")
	writeFile(t, filepath.Join(repo, "pkg", "c", "c.go"), "package c\n\nimport \"testmod/pkg/d\"\n\nfunc C() { d.D() }\n")
	writeFile(t, filepath.Join(repo, "pkg", "d", "d.go"), "package d\n\nimport \"testmod/pkg/a\"\n\nfunc D() { a.A() }\n")

	eng, err := engine.New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExplainer(cycles.New())
	ctx := context.Background()

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	if err := eng.SetBaseline(repo); err != nil {
		t.Fatalf("set baseline: %v", err)
	}

	// Delete d and re-aim c at a: the surviving a, b, c form a cycle only because of
	// the NEW c→a import, so this is a new regression, not a shrunken old one.
	if err := os.Remove(filepath.Join(repo, "pkg", "d", "d.go")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "pkg", "c", "c.go"), "package c\n\nimport \"testmod/pkg/a\"\n\nfunc C() { a.A() }\n")

	if _, err := eng.GenerateSnapshot(ctx, repo, false); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}

	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.OutputDir(repo), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}

	v := check.Evaluate(diff.Compute(base, currentOf(eng)), checkPolicyCycles())

	if v.Status != check.StatusRegression {
		t.Errorf("a cycle closed by a new import must fail the gate, status = %q\n%s", v.Status, v.Render())
	}
	if v.ExitCode() == 0 {
		t.Errorf("exit = 0, want non-zero\n%s", v.Render())
	}
	if len(v.FindingsChanged) != 0 {
		t.Errorf("a cycle closed by a new import is not a shrink, got %d altered findings:\n%s", len(v.FindingsChanged), v.Render())
	}
}

// gradeChange pins the before tree as the baseline, applies after (an empty content
// deletes the file), and grades the change under --fail-on cycles.
func gradeChange(t *testing.T, before, after map[string]string) check.Verdict {
	t.Helper()
	repo := t.TempDir()
	for p, content := range before {
		writeFile(t, filepath.Join(repo, p), content)
	}
	eng, err := engine.New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExtractor(pythonextractor.New())
	eng.RegisterExplainer(cycles.New())
	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	if err := eng.SetBaseline(repo); err != nil {
		t.Fatalf("set baseline: %v", err)
	}
	for p, content := range after {
		if content == "" {
			if err := os.Remove(filepath.Join(repo, p)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		writeFile(t, filepath.Join(repo, p), content)
	}
	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.OutputDir(repo), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}
	return check.Evaluate(diff.Compute(base, currentOf(eng)), checkPolicyCycles())
}

// TestGate_PythonCycles grades cycles in a language whose imports name files: the
// cycle's members are directories (app/a) and the change touches app/a/core.
func TestGate_PythonCycles(t *testing.T) {
	const pyproject = "[project]\nname = \"cyc\"\n"
	importing := func(name string, deps ...string) string {
		s := ""
		for _, d := range deps {
			s += "from app." + d + ".core import " + d + "\n"
		}
		return s + "\ndef " + name + "():\n    return 1\n"
	}
	tree := func(c, d string) map[string]string {
		m := map[string]string{"pyproject.toml": pyproject, "app/__init__.py": "\n",
			"app/a/core.py": importing("a", "b"), "app/b/core.py": importing("b", "c"), "app/c/core.py": c}
		if d != "" {
			m["app/d/core.py"] = d
		}
		return m
	}
	for _, tc := range []struct {
		name          string
		before, after map[string]string
		exit, altered int
	}{
		{"an import closes a cycle", tree(importing("c"), ""), map[string]string{"app/c/core.py": importing("c", "a")}, 1, 0},
		{"a cycle gains a member", tree(importing("c", "a"), importing("d")),
			map[string]string{"app/c/core.py": importing("c", "d"), "app/d/core.py": importing("d", "a")}, 1, 0},
		{"a cycle loses a member", tree(importing("c", "a", "d"), importing("d", "a")),
			map[string]string{"app/c/core.py": importing("c", "a"), "app/d/core.py": ""}, 0, 1},
		{"a new import closes the smaller cycle", tree(importing("c", "d"), importing("d", "a")),
			map[string]string{"app/c/core.py": importing("c", "a"), "app/d/core.py": ""}, 1, 0},
		{"the import runs inside a function", tree(importing("c"), ""),
			map[string]string{"app/c/core.py": "def c():\n    from app.a.core import a\n    return a()\n"}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := gradeChange(t, tc.before, tc.after)
			if v.ExitCode() != tc.exit || len(v.FindingsChanged) != tc.altered {
				t.Errorf("exit = %d, altered = %d, want %d and %d\n%s", v.ExitCode(), len(v.FindingsChanged), tc.exit, tc.altered, v.Render())
			}
			if len(v.Incidental) != 0 {
				t.Errorf("the change caused what happened to the cycle, got incidental %+v", v.Incidental)
			}
		})
	}
}

// TestGate_ShrunkCycleWithACallInsideAMemberIsNotARegression: a new call within one
// remaining module closes no cycle.
func TestGate_ShrunkCycleWithACallInsideAMemberIsNotARegression(t *testing.T) {
	v := gradeChange(t, map[string]string{
		"go.mod":     "module testmod\n\ngo 1.21\n",
		"pkg/a/a.go": "package a\n\nimport \"testmod/pkg/b\"\n\nfunc F() { b.F() }\n",
		"pkg/b/b.go": "package b\n\nimport \"testmod/pkg/c\"\n\nfunc F() { c.F() }\n",
		"pkg/c/c.go": "package c\n\nimport (\n\t\"testmod/pkg/a\"\n\t\"testmod/pkg/d\"\n)\n\nfunc F() { a.F(); d.F() }\n",
		"pkg/d/d.go": "package d\n\nimport \"testmod/pkg/a\"\n\nfunc F() { a.F() }\n",
	}, map[string]string{
		"pkg/c/c.go": "package c\n\nimport \"testmod/pkg/a\"\n\nfunc helper() {}\n\nfunc F() { a.F(); helper() }\n",
		"pkg/d/d.go": "",
	})
	if v.ExitCode() != 0 || len(v.FindingsChanged) != 1 {
		t.Errorf("exit = %d, altered = %d, want 0 and 1\n%s", v.ExitCode(), len(v.FindingsChanged), v.Render())
	}
}
