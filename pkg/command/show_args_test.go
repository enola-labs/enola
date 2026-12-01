package command

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSplitRevAndRepo(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, d := range []string{"docs", "feature/x", "repo"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("notes", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs("docs")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args      []string
		recorded  string // the one revision recorded in the working directory
		rev, repo string
		fails     bool
	}{
		{args: nil},
		// Two: the last is the repository, whatever the first is on disk.
		{args: []string{"docs", "."}, rev: "docs", repo: "."},
		{args: []string{"docs", "."}, recorded: "docs", rev: "docs", repo: "."},
		{args: []string{"notes", "."}, rev: "notes", repo: "."},
		{args: []string{"feature/x", "."}, rev: "feature/x", repo: "."},
		{args: []string{"feature/x", "repo"}, recorded: "feature/x", rev: "feature/x", repo: "repo"},
		{args: []string{"@1", "repo"}, rev: "@1", repo: "repo"},
		{args: []string{"docs", "docs"}, rev: "docs", repo: "docs"},
		// The other order, only when the last is no path.
		{args: []string{".", "@1"}, rev: "@1", repo: "."},
		{args: []string{".", "docs"}, rev: ".", repo: "docs"},
		{args: []string{"@1", "nowhere"}, fails: true},
		{args: []string{".", "./nowhere"}, fails: true},
		{args: []string{"@1", "docs", "."}, fails: true},
		// One: a path, unless a revision of that name is recorded.
		{args: []string{"."}, repo: "."},
		{args: []string{"docs"}, repo: "docs"},
		{args: []string{"notes"}, repo: "notes"},
		{args: []string{"feature/x"}, repo: "feature/x"},
		{args: []string{"docs"}, recorded: "docs", rev: "docs"},
		{args: []string{"notes"}, recorded: "notes", rev: "notes"},
		{args: []string{"feature/x"}, recorded: "feature/x", rev: "feature/x"},
		{args: []string{"./docs"}, recorded: "./docs", repo: "./docs"},
		{args: []string{abs}, recorded: abs, repo: abs},
		{args: []string{"./nowhere"}, fails: true},
		{args: []string{"main"}, rev: "main"},
		{args: []string{"HEAD~1"}, rev: "HEAD~1"},
	} {
		rev, repo, err := splitRevAndRepo(c.args, func(s string) bool { return c.recorded != "" && s == c.recorded })
		if (err != nil) != c.fails || rev != c.rev || repo != c.repo {
			t.Errorf("%q with %q recorded = (%q, %q, %v), want (%q, %q), fails %v", c.args, c.recorded, rev, repo, err, c.rev, c.repo, c.fails)
		}
	}
}

func TestSplitRangeAndRepo(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, d := range []string{"a..b", "repo"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		args       []string
		spec, repo string
		fails      bool
	}{
		{args: []string{".."}, spec: ".."},
		{args: []string{"..", "."}, spec: "..", repo: "."},
		{args: []string{"a..b"}, spec: "a..b"},
		{args: []string{"a..b", "repo"}, spec: "a..b", repo: "repo"},
		{args: []string{"repo", "x..y"}, spec: "x..y", repo: "repo"},
		{args: []string{"x..y"}, spec: "x..y"},
		{args: []string{"../" + filepath.Base(mustGetwd(t))}, repo: "../" + filepath.Base(mustGetwd(t))},
		{args: []string{"."}, repo: "."},
		{args: []string{"x..y", "nowhere"}, fails: true},
	} {
		spec, repo, err := splitRangeAndRepo(c.args)
		if (err != nil) != c.fails || spec != c.spec || repo != c.repo {
			t.Errorf("%q = (%q, %q, %v), want (%q, %q), fails %v", c.args, spec, repo, err, c.spec, c.repo, c.fails)
		}
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
