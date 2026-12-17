package server_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	inthistory "github.com/enola-labs/enola/internal/history"
	"github.com/enola-labs/enola/internal/testutil/testpath"
	"github.com/enola-labs/enola/pkg/history"
)

// The schema documents limit=0 as "all", and omitting limit as the default page of 20.
// limit=0 used to be read as omission, so a caller asking for the whole timeline got the
// newest 20 and nothing said the rest existed.
func TestArchitectureHistory_LimitZeroIsAll(t *testing.T) {
	testpath.SetHome(t, t.TempDir())
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	root, err := history.Root(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	const recorded = 25
	for i := 1; i <= recorded; i++ {
		entry := history.Entry{
			ID: fmt.Sprintf("sha256:%064d", i), Repo: "r", Epoch: "e1",
			At:  fmt.Sprintf("2026-11-01T10:%02d:00Z", i),
			Git: &facts.GitInfo{Ref: "main", Commit: fmt.Sprintf("%040d", i)},
		}
		if _, err := inthistory.Append(root, entry, inthistory.Options{}); err != nil {
			t.Fatal(err)
		}
	}

	eng, cfg := newTestEngine(t)
	s := connect(t, eng, cfg)
	lines := func(args map[string]any) (int, string) {
		args["repo_path"] = repo
		out := text(s.call(t, "architecture_history", args))
		n := 0
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "  2026-11-01T") {
				n++
			}
		}
		return n, out
	}

	for _, tc := range []struct {
		name  string
		args  map[string]any
		want  int
		shown bool
	}{
		{"omitted", map[string]any{}, 20, true},
		{"zero", map[string]any{"limit": 0}, recorded, false},
		{"negative", map[string]any{"limit": -1}, recorded, false},
		{"five", map[string]any{"limit": 5}, 5, true},
		{"above the total", map[string]any{"limit": 100}, recorded, false},
	} {
		n, out := lines(tc.args)
		if n != tc.want {
			t.Errorf("%s: listed %d revisions, want %d:\n%s", tc.name, n, tc.want, out)
		}
		footer := fmt.Sprintf("Showing the newest %d of %d revisions", tc.want, recorded)
		if got := strings.Contains(out, footer); got != tc.shown {
			t.Errorf("%s: footer %q present=%v, want %v:\n%s", tc.name, footer, got, tc.shown, out)
		}
	}
}
