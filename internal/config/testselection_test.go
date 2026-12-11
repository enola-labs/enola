package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRepoTestSelectionReadsOnlyTheRepositorysOwnConfig(t *testing.T) {
	repo := t.TempDir()
	if got, err := RepoTestSelection(repo); err != nil || len(got.Ignore) != 0 || len(got.Reads) != 0 {
		t.Fatalf("no config is the zero value: %+v, %v", got, err)
	}
	cfg := "repo: .\nignore: [\"vendor/**\"]\ntest_selection:\n  ignore: [\"NOTES.txt\"]\n  reads:\n    - files: [\"**/*.md\"]\n      packages: [\"docs\"]\n"
	if err := os.WriteFile(filepath.Join(repo, "mcp-arch.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := RepoTestSelection(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Ignore, []string{"NOTES.txt"}) || len(got.Reads) != 1 || !slices.Equal(got.Reads[0].Packages, []string{"docs"}) {
		t.Errorf("got %+v", got)
	}
	if err := os.WriteFile(filepath.Join(repo, "mcp-arch.yaml"), []byte("test_selection: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RepoTestSelection(repo); err == nil {
		t.Error("a config that does not parse must fail, not select as if it said nothing")
	}
}
