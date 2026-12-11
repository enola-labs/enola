package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A configuration file that names code is a file_ref node named by its path. Its
// impact used to dereference a name resolution only a path-to-file lookup sets, and
// the panic took the whole server down.
func TestImpact_FileRefTargetIsANode(t *testing.T) {
	dir := t.TempDir()
	for rel, body := range map[string]string{
		"pyproject.toml":                    "[project]\nname = \"example\"\n",
		"example/handlers/check.py":         "class CheckHandler:\n    def handle(self):\n        return 1\n",
		"example/nodes/check/contract.yaml": "name: check\nnode_type: EFFECT\nhandler_routing:\n  default_handler: example.handlers.check:CheckHandler\n",
		"example/nodes/flow/contract.yaml": `name: flow
node_type: ORCHESTRATOR
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - step_config: {node: check}
`,
	} {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := startInMemory(t)
	if res := s.call(t, "generate_snapshot", map[string]any{"repo_path": dir}); res.IsError {
		t.Fatal(text(res))
	}
	for _, target := range []string{"example/nodes/check/contract.yaml", "kind:file_ref example/nodes/check/contract.yaml"} {
		for _, mode := range []string{"summary", "compact", "full"} {
			res := s.call(t, "impact_analysis", map[string]any{"target": target, "output_mode": mode})
			out := text(res)
			// Summary names the dependent's module, compact and full the node itself.
			want := "example/nodes/flow/contract.yaml"
			if mode == "summary" {
				want = "example/nodes/flow (1 dependents)"
			}
			if res.IsError || !strings.Contains(out, want) {
				t.Errorf("%s (%s): the contract that runs it is missing:\n%s", target, mode, out)
			}
			if strings.Contains(out, "is a file, not a node") {
				t.Errorf("%s (%s): a file_ref is a node:\n%s", target, mode, out)
			}
		}
	}
}
