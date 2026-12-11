package server_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/enola-labs/enola/pkg/bootstrap"
)

// The server's config is for the directory it started in. test_selection names paths of
// one repository, so select_tests takes it from the selected repository's own config.
func TestSelectTestsTakesTestSelectionFromTheRepository(t *testing.T) {
	const ignoreNotes = "test_selection:\n  ignore: [\"NOTES.txt\"]\n"
	const diff = "--- a/NOTES.txt\n+++ b/NOTES.txt\n@@ -1 +1 @@\n-one\n+two\n"
	full := func(t *testing.T, repoConfig bool) bool {
		t.Helper()
		serverConfig := filepath.Join(t.TempDir(), "mcp-arch.yaml")
		if err := os.WriteFile(serverConfig, []byte(ignoreNotes), 0o644); err != nil {
			t.Fatal(err)
		}
		eng, cfg, err := bootstrap.NewEngine(bootstrap.Options{ConfigPath: serverConfig})
		if err != nil {
			t.Fatal(err)
		}
		s := connect(t, eng, cfg)
		s.repo = copyTree(t, filepath.Join("..", "engine", "testdata", "repos", "go_sample"), t.TempDir())
		if err := os.WriteFile(filepath.Join(s.repo, "NOTES.txt"), []byte("two\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if repoConfig {
			if err := os.WriteFile(filepath.Join(s.repo, "mcp-arch.yaml"), []byte(ignoreNotes), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		s.snapshot(t)
		res := s.call(t, "select_tests", map[string]any{"diff": diff, "output_mode": "full"})
		if res.IsError {
			t.Fatalf("select_tests: %s", text(res))
		}
		var sel struct {
			Full bool `json:"full"`
		}
		if err := json.Unmarshal([]byte(text(res)), &sel); err != nil {
			t.Fatalf("%v: %s", err, text(res))
		}
		return sel.Full
	}
	if !full(t, false) {
		t.Error("the server's own config narrowed a repository that declares nothing")
	}
	if full(t, true) {
		t.Error("the repository's own test_selection.ignore was not applied")
	}
}
