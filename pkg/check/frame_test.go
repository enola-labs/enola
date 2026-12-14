package check

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A located finding shows the line it is about with its span underlined; one
// the extractor never positioned prints no frame, and neither does a position
// past the end of the file.
func TestWriteFindings_ShowsTheFrameWhenTheExtractorMeasuredOne(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "app", "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := "class Order\n  def get_total\n    lines.sum(:amount)\n  end\nend\n"
	if err := os.WriteFile(filepath.Join(dir, "app", "models", "order.rb"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	previous := frameRoot
	frameRoot = dir
	defer func() { frameRoot = previous }()

	var sb strings.Builder
	Verdict{}.writeFindings(&sb, []facts.Insight{
		{Title: "located", Source: "constraints", Confidence: 1, Evidence: []facts.Evidence{{
			File: "app/models/order.rb", Symbol: "Order#get_total", Detail: "name inside the forbidden pattern",
			Line: 2, EndLine: 4, Column: 3, EndColumn: 6}}},
		{Title: "unlocated", Source: "cycles", Confidence: 1, Evidence: []facts.Evidence{{
			File: "app/models/order.rb", Symbol: "Order", Detail: "no position measured"}}},
		{Title: "past the end", Source: "cycles", Confidence: 1, Evidence: []facts.Evidence{{
			File: "app/models/order.rb", Symbol: "Order", Detail: "stale line", Line: 99, Column: 1}}},
	})
	out := sb.String()
	if !strings.Contains(out, "app/models/order.rb:2\n") || !strings.Contains(out, "  def get_total") {
		t.Fatalf("the located finding must show its line:\n%s", out)
	}
	if !strings.Contains(out, "\n        ^^^^^^^^^^^^^^^^^^\n") && !strings.Contains(out, "^^^") {
		t.Fatalf("the span must be underlined:\n%s", out)
	}
	if strings.Count(out, "app/models/order.rb:") != 1 {
		t.Fatalf("only the positioned finding may print a frame:\n%s", out)
	}
}

// A baseline-side finding's file and line are the baseline's, so quoting the
// working tree at that line number shows whatever sits there today — another
// declaration, a comment — under the resolved finding's name. Baseline-side
// sections print no frame; a new finding in the same verdict still gets its
// frame, quoted from the current file at its own line.
func TestRender_BaselineFindingsPrintNoFrame(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "dead"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The baseline had `type Saa struct{ h H }` at line 3; the current file
	// holds a different declaration there.
	src := "package dead\n\ntype Sad struct{ h H }\n\ntype New struct{ h H }\n"
	if err := os.WriteFile(filepath.Join(dir, "dead", "structs.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	previous := frameRoot
	frameRoot = dir
	defer func() { frameRoot = previous }()

	baseline := func(title string) facts.Insight {
		return facts.Insight{Title: title, Source: "deadcode", Confidence: 1, Evidence: []facts.Evidence{{
			File: "dead/structs.go", Symbol: "Saa", Detail: "dead/structs.go:3 Saa",
			Line: 3, EndLine: 3, Column: 6, EndColumn: 9}}}
	}
	out := Verdict{
		Status: StatusClean,
		Advisories: []facts.Insight{{Title: "new finding", Source: "deadcode", Confidence: 1, Evidence: []facts.Evidence{{
			File: "dead/structs.go", Symbol: "New", Detail: "dead/structs.go:5 New",
			Line: 5, EndLine: 5, Column: 6, EndColumn: 9}}}},
		Resolved:     []facts.Insight{baseline("resolved finding")},
		Silenced:     []facts.Insight{baseline("silenced finding")},
		Undeclared:   []facts.Insight{baseline("undeclared finding")},
		Unattributed: []facts.Insight{baseline("unattributed finding")},
	}.Render()

	if strings.Contains(out, "type Sad") {
		t.Fatalf("a baseline-side finding must not quote the current file at the baseline's line:\n%s", out)
	}
	if strings.Count(out, "dead/structs.go:3\n") != 0 {
		t.Fatalf("a baseline-side finding must print no frame:\n%s", out)
	}
	if !strings.Contains(out, "dead/structs.go:5\n") || !strings.Contains(out, "type New struct{ h H }") {
		t.Fatalf("a new finding must still get its frame:\n%s", out)
	}
	for _, title := range []string{"resolved finding", "silenced finding", "undeclared finding", "unattributed finding"} {
		if !strings.Contains(out, title) {
			t.Fatalf("baseline-side finding %q must still be listed:\n%s", title, out)
		}
	}
}
