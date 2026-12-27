package server_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// With at, the whole answer is about the recorded revision: a cycle committed after
// it is not one of its insights.
func TestE2E_ImpactAtAnswersFromTheRecordedRevision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := startInMemory(t)
	s.repo = t.TempDir()
	write := func(path, body string) {
		t.Helper()
		full := filepath.Join(s.repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/impact\n\ngo 1.21\n")
	write("pkg/a/a.go", "package a\n\nfunc Alpha() {}\n")
	write("pkg/b/b.go", "package b\n\nimport \"example.com/impact/pkg/a\"\n\nfunc Beta() {\n\ta.Alpha()\n}\n")
	s.snapshot(t)
	write("pkg/a/c.go", "package a\n\nimport \"example.com/impact/pkg/b\"\n\nfunc Gamma() {\n\tb.Beta()\n}\n")
	s.snapshot(t)

	impact := func(at, mode string) string {
		t.Helper()
		args := map[string]any{"target": "pkg/a", "output_mode": mode}
		if at != "" {
			args["at"] = at
		}
		res := s.call(t, "impact_analysis", args)
		if res.IsError {
			t.Fatalf("impact_analysis at %q: %s", at, text(res))
		}
		return text(res)
	}
	const insights = "## Architectural insights touching this target"

	if out := impact("", "summary"); !strings.Contains(out, insights) {
		t.Fatalf("the current graph has a cycle through pkg/a:\n%s", out)
	}
	before := impact("HEAD~1", "summary")
	if !strings.Contains(before, "Answering against revision") {
		t.Errorf("the summary must say which revision answered:\n%s", before)
	}
	if strings.Contains(before, insights) {
		t.Errorf("the revision before the cycle must not report it:\n%s", before)
	}
	if out := impact("HEAD", "summary"); !strings.Contains(out, insights) {
		t.Errorf("the revision with the cycle must report it:\n%s", out)
	}

	var doc struct {
		Revision *struct {
			ID string `json:"id"`
		} `json:"revision"`
	}
	full := impact("HEAD~1", "full")
	if err := json.Unmarshal([]byte(full), &doc); err != nil {
		t.Fatalf("full output is not JSON: %v\n%s", err, full)
	}
	if doc.Revision == nil || doc.Revision.ID == "" {
		t.Errorf("the full output must name the revision:\n%s", full)
	}
	if out := impact("", "full"); strings.Contains(out, `"revision"`) {
		t.Errorf("without at there is no revision to name:\n%s", out)
	}
}
