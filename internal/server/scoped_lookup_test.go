package server_test

import (
	"strings"
	"testing"
)

// sharedLibRepos snapshots two TypeScript repositories that each have a lib module
// declaring lib.helper, a name the graph holds as one node per repository.
func sharedLibRepos(t *testing.T) *session {
	t.Helper()
	parent := t.TempDir()
	alpha := writeRepo(t, parent, "alpha", map[string]string{
		"package.json": `{"name": "alpha"}`,
		"lib/util.ts":  "export function helper(s: string): string {\n  return s.toUpperCase();\n}\n",
		"lib/only.ts":  "export function alphaOnly(): number {\n  return 1;\n}\n",
	})
	beta := writeRepo(t, parent, "beta", map[string]string{
		"package.json": `{"name": "beta"}`,
		"lib/util.ts":  "export function helper(s: string): string {\n  return s.toLowerCase();\n}\n",
	})
	s := startInMemory(t)
	if res := s.call(t, "generate_snapshot", map[string]any{"repo_paths": []string{alpha, beta}}); res.IsError {
		t.Fatalf("repo_paths: %s", text(res))
	}
	return s
}

// The graph names one repository's node of a shared name repo:<label> <name>, and
// impact_analysis, traverse and find_path take that form back. The lookup tools must
// read it the same way: the name, in that repository only.
func TestLookupTools_AcceptScopedName(t *testing.T) {
	s := sharedLibRepos(t)
	wantBeta := func(t *testing.T, tool string, args map[string]any) {
		t.Helper()
		res := s.call(t, tool, args)
		out := text(res)
		if res.IsError {
			t.Fatalf("%s(%v) refused the scoped form:\n%s", tool, args, out)
		}
		if !strings.Contains(out, "beta/lib/util.ts") || strings.Contains(out, "alpha/lib/util.ts") {
			t.Errorf("%s(%v) did not answer for beta alone:\n%s", tool, args, out)
		}
	}
	t.Run("explore symbol", func(t *testing.T) {
		wantBeta(t, "explore", map[string]any{"focus": "repo:beta lib.helper"})
	})
	t.Run("explore module", func(t *testing.T) {
		wantBeta(t, "explore", map[string]any{"focus": "repo:beta lib"})
	})
	t.Run("query_facts name", func(t *testing.T) {
		wantBeta(t, "query_facts", map[string]any{"name": "repo:beta lib.helper"})
	})
	t.Run("query_facts names", func(t *testing.T) {
		wantBeta(t, "query_facts", map[string]any{"names": []string{"repo:beta lib.helper"}})
	})
	t.Run("query_facts names in two repositories", func(t *testing.T) {
		res := s.call(t, "query_facts", map[string]any{"names": []string{"repo:beta lib.helper", "repo:alpha lib.helper"}})
		if !res.IsError || !strings.Contains(text(res), "one repository") {
			t.Errorf("names scoped to two repositories should be refused, got:\n%s", text(res))
		}
	})
	t.Run("show_symbol", func(t *testing.T) {
		wantBeta(t, "show_symbol", map[string]any{"name": "repo:beta lib.helper"})
	})
	t.Run("locate names", func(t *testing.T) {
		out := text(s.call(t, "locate", map[string]any{"names": []string{"repo:beta lib.helper"}}))
		if !strings.Contains(out, `"match": "one"`) || !strings.Contains(out, "beta/lib/util.ts") {
			t.Errorf("locate did not resolve the scoped name to beta's declaration:\n%s", out)
		}
	})
	t.Run("bare name unchanged", func(t *testing.T) {
		out := text(s.call(t, "show_symbol", map[string]any{"name": "lib.helper"}))
		if !strings.Contains(out, "alpha/lib/util.ts") || !strings.Contains(out, "beta/lib/util.ts") {
			t.Errorf("a bare shared name should still show every declaration:\n%s", out)
		}
	})
}
