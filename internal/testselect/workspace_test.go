package testselect

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWorkspaceModulesReadsTheUseDirectives(t *testing.T) {
	repo := t.TempDir()
	if got := workspaceModules(repo); got != nil {
		t.Fatalf("no go.work uses nothing: %q", got)
	}
	work := "go 1.22\n\n// a comment\nuse ./single\nuse (\n\t. // skip:lint\n\t./apps/a\n\t\"./quoted\"\n\t../outside\n\t/abs/path\n)\n"
	if err := os.WriteFile(filepath.Join(repo, "go.work"), []byte(work), 0o644); err != nil {
		t.Fatal(err)
	}
	want := []string{"single", ".", "apps/a", "quoted"}
	if got := workspaceModules(repo); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
