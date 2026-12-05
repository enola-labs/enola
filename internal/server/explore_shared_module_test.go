package server_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// A module name declared in several repositories is several modules. explore must
// not answer for whichever repository loaded first: it names each one in the form
// that explores it.
func TestExplore_SharedModuleNameNamesEveryRepository(t *testing.T) {
	t.Run("module name", func(t *testing.T) {
		s := sharedLibRepos(t)
		out := text(s.call(t, "explore", map[string]any{"focus": "lib"}))
		for _, want := range []string{"repo:alpha lib", "repo:beta lib"} {
			if !strings.Contains(out, want) {
				t.Errorf("explore(lib) does not name %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "## Symbols") {
			t.Errorf("explore(lib) answered for one repository:\n%s", out)
		}
	})
	t.Run("go package directory", func(t *testing.T) {
		root := t.TempDir()
		alpha, beta := filepath.Join(root, "alpha"), filepath.Join(root, "beta")
		writeGoRepo(t, alpha, "AlphaUpper")
		writeGoRepo(t, beta, "BetaUpper")
		s := startInMemory(t)
		if res := s.call(t, "generate_snapshot", map[string]any{"repo_paths": []string{alpha, beta}}); res.IsError {
			t.Fatalf("repo_paths: %s", text(res))
		}
		out := text(s.call(t, "explore", map[string]any{"focus": "internal/svc"}))
		for _, want := range []string{"example.com/alpha/internal/svc", "example.com/beta/internal/svc"} {
			if !strings.Contains(out, want) {
				t.Errorf("explore(internal/svc) does not name %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "AlphaUpper") || strings.Contains(out, "BetaUpper") {
			t.Errorf("explore(internal/svc) answered for one repository:\n%s", out)
		}
	})
}
