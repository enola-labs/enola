package pythonextractor

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestExtractConfiguredEntryPoints(t *testing.T) {
	repo := t.TempDir()
	files := []string{"pkg/service.py", "image/app.py", "config.yaml", "settings.ini", "image/Dockerfile"}
	writePy(t, repo, files[0], "def factory(): pass\ndef configured(): pass\ndef unused(): pass\n")
	writePy(t, repo, files[1], "def lambda_handler(event, context): pass\ndef unused(): pass\n")
	writePy(t, repo, files[2], `factory: pkg.service:factory
description: Use pkg.service.unused when needed
"pkg.service.unused": ignored
external: thirdparty.service.unused
missing: pkg.service.missing
`)
	writePy(t, repo, files[3], "[runtime]\nhostname_callable = pkg.service.configured\n# ignored = pkg.service.unused\n")
	writePy(t, repo, files[4], "FROM public.ecr.aws/lambda/python:3.12\nCMD [\"app.lambda_handler\"]\n")
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	refs := make(map[string]map[string]bool)
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.PropAny("reference_source") == "configuration" {
			refs[f.File] = targets(f)
		}
	}
	for file, target := range map[string]string{
		"config.yaml":      "pkg/service.factory",
		"settings.ini":     "pkg/service.configured",
		"image/Dockerfile": "image/app.lambda_handler",
	} {
		if len(refs[file]) != 1 || !refs[file][target] {
			t.Errorf("%s references %v, want only %s", file, refs[file], target)
		}
	}
}

func TestConfiguredValuesDoNotTreatDockerArgumentsAsHandlers(t *testing.T) {
	for _, content := range []string{
		`CMD ["echo", "app.unused"]`,
		`RUN echo "app.unused"`,
		`# CMD ["app.unused"]`,
	} {
		if refs := configuredPythonValues("Dockerfile", []byte(content)); len(refs) != 0 {
			t.Errorf("%q yielded %v", content, refs)
		}
	}
}

func TestAST_FactoryStringsAndFallbackCallbacks(t *testing.T) {
	src := `
def default_processor(): pass
def initialize(processor=None):
    selected = processor or default_processor
    serve("pkg.service:factory")
    serve(f"pkg.service:unused{processor}")
`
	ff := astExtractIdx(t, "service.py", src)
	f := byName(ff)["service.initialize"]
	if !slices.Contains(relsByKind(f, facts.RelNames), "service.default_processor") || hasCallTo(f, "service.default_processor") {
		t.Errorf("fallback must name its callback without inventing a call: %+v", f.Relations)
	}
	if !hasCallTo(f, "pkg.service:factory") {
		t.Error("missing configured factory reference")
	}
	if hasCallTo(f, "pkg.service.unused") {
		t.Error("interpolated strings must not be treated as literal entry points")
	}
	shadowed := astExtractIdx(t, "service.py", `
def default_processor(): pass
def initialize(default_processor, processor=None):
    selected = processor or default_processor
`)
	if slices.Contains(relsByKind(byName(shadowed)["service.initialize"], facts.RelNames), "service.default_processor") {
		t.Error("a shadowing parameter must not reference the module-level function")
	}
}

func TestFactoryStringsRequireDeclaredSymbols(t *testing.T) {
	repo := t.TempDir()
	files := []string{"docs/source/en/_config.py", "pkg/service.py"}
	writePy(t, repo, files[0], "title = 'English'\n")
	writePy(t, repo, files[1], `
def factory(): pass
def start():
    serve("pkg.service:factory")
    assert entity == "en:Japan"
    serve("pkg.service:missing")
`)
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	f := byName(ff)["pkg/service.start"]
	if !hasCallTo(f, "pkg/service.factory") {
		t.Errorf("declared factory was lost: %+v", f.Relations)
	}
	for _, target := range []string{"en.Japan", "en:Japan", "pkg/service.missing", "pkg.service:missing"} {
		if hasCallTo(f, target) {
			t.Errorf("data or missing factory produced a call to %s", target)
		}
	}
}

func TestAST_LiteralReflectionAndCallableMetadata(t *testing.T) {
	ff := astExtractIdx(t, "service.py", `
from pkg import permissions
def hostname(): pass
def load():
    callback = getattr(permissions, "resource_name_for_dag")
    configured = f"{hostname.__module__}.hostname"
`)
	f := byName(ff)["service.load"]
	for _, target := range []string{"pkg.permissions.resource_name_for_dag", "service.hostname"} {
		if !slices.Contains(relsByKind(f, facts.RelNames), target) || hasCallTo(f, target) {
			t.Errorf("reflection/metadata must name %s without inventing a call: %+v", target, f.Relations)
		}
	}
	shadowed := astExtractIdx(t, "service.py", `
from pkg import permissions
def load(getattr):
    getattr(permissions, "resource_name_for_dag")
`)
	if slices.Contains(relsByKind(byName(shadowed)["service.load"], facts.RelNames), "pkg.permissions.resource_name_for_dag") {
		t.Error("shadowed getattr is not builtin reflective dispatch")
	}
}

func TestAST_FallbackConstantsAreNotConstructors(t *testing.T) {
	ff := astExtractIdx(t, "service.py", `
API_ROOT_PATH = "/api"
def path(root=None):
    return root or API_ROOT_PATH
`)
	f := byName(ff)["service.path"]
	if slices.Contains(relsByKind(f, facts.RelInstantiates), "API_ROOT_PATH") {
		t.Error("reading a constant must not invent a constructor edge")
	}
}

func TestPythonConfigurationAffectsCacheKey(t *testing.T) {
	for _, file := range []string{"runtime/config.yaml", "settings.ini", "image/Dockerfile", "pyproject.toml"} {
		if !New().AffectsKey(file) {
			t.Errorf("configuration %s must invalidate Python references", file)
		}
	}
	if New().AffectsKey("web/app.ts") || New().OwnsFile("config.yaml") {
		t.Error("key dependency must not claim configuration ownership or unrelated source")
	}
}

func TestContractWorkflowStepsDependOnTheContractsTheyRun(t *testing.T) {
	repo := t.TempDir()
	files := []string{
		"pkg/handler.py",
		"nodes/check/contract.yaml",
		"nodes/notify/contract.yaml",
		"nodes/flow/contract.yaml",
		"nodes/twin_a/contract.yaml",
		"nodes/twin_b/contract.yaml",
		"deploy/values.yaml",
	}
	writePy(t, repo, files[0], "class Handler: pass\n")
	writePy(t, repo, files[1], "name: check\nnode_type: EFFECT\nhandler_routing:\n  default_handler: pkg.handler:Handler\n")
	writePy(t, repo, files[2], "name: notify\nnode_type: EFFECT\n")
	writePy(t, repo, files[3], `name: flow
node_type: ORCHESTRATOR
step_config:
  node: notify
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - node_id: a
          step_config: {node: check}
        - node_id: b
          step_config: {node: check}
        - node_id: c
          step_config: {node: flow}
        - node_id: d
          step_config: {node: twin}
        - node_id: e
          step_config: {node: elsewhere}
`)
	writePy(t, repo, files[4], "name: twin\nnode_type: EFFECT\n")
	writePy(t, repo, files[5], "name: twin\nnode_type: EFFECT\n")
	writePy(t, repo, files[6], `name: values
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - step_config: {node: check}
`)
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	refs := make(map[string]facts.Fact)
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.PropAny("reference_source") == "configuration" {
			refs[f.File] = f
		}
	}
	// One edge per contract run (check twice is one edge); a contract never depends
	// on itself, a name two contracts declare and a name none declares link nowhere,
	// and `node:` outside the workflow's steps names nothing.
	flow := refs["nodes/flow/contract.yaml"]
	if got := relsByKind(flow, facts.RelDependsOn); !slices.Equal(got, []string{"nodes/check/contract.yaml"}) {
		t.Errorf("flow depends on %v, want only the check contract", got)
	}
	// The check contract keeps its handler reference. The notify contract names no
	// code and nothing runs it: it is a node with no relations. A document without
	// node_type is no contract and gets nothing.
	if !targets(refs["nodes/check/contract.yaml"])["pkg/handler.Handler"] {
		t.Errorf("check contract lost its handler: %+v", refs["nodes/check/contract.yaml"].Relations)
	}
	for _, file := range []string{"nodes/notify/contract.yaml", "nodes/twin_a/contract.yaml"} {
		if f, ok := refs[file]; !ok || len(f.Relations) != 0 {
			t.Errorf("%s: want a file_ref with no relations, got %v %+v", file, ok, f.Relations)
		}
	}
	if f, ok := refs["deploy/values.yaml"]; ok {
		t.Errorf("deploy/values.yaml: unexpected file_ref %+v", f.Relations)
	}
}

func TestEveryNodeContractRecordsItsDeclaredName(t *testing.T) {
	repo := t.TempDir()
	files := []string{"nodes/alone/contract.yaml", "nodes/flow/contract.yaml", "deploy/values.yaml", "pkg/handler.py", "nodes/coded/contract.yaml"}
	writePy(t, repo, files[0], "name: node_alone\nnode_type: EFFECT\n")
	writePy(t, repo, files[1], `name: flow
node_type: ORCHESTRATOR
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - step_config: {node: somewhere_else}
`)
	writePy(t, repo, files[2], "name: values\nhandler: pkg.handler:Handler\n")
	writePy(t, repo, files[3], "class Handler: pass\n")
	writePy(t, repo, files[4], "name: coded\nnode_type: COMPUTE\nhandler_routing:\n  default_handler: pkg.handler:Handler\n")
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.PropAny("reference_source") == "configuration" {
			got[f.File] = f.PropAny(propContractName)
		}
	}
	// A contract nothing runs and that names no code still declares a name another
	// repository's workflow can run it by; a plain YAML file that names code is a
	// file_ref without one.
	want := map[string]any{
		"nodes/alone/contract.yaml": "node_alone",
		"nodes/flow/contract.yaml":  "flow",
		"nodes/coded/contract.yaml": "coded",
		"deploy/values.yaml":        nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("contract names = %v, want %v", got, want)
	}
}

func TestContractRunByAWorkflowIsANodeWithoutCode(t *testing.T) {
	repo := t.TempDir()
	files := []string{"a/contract.yaml", "b/contract.yaml"}
	writePy(t, repo, files[0], "name: first\nnode_type: EFFECT\n")
	writePy(t, repo, files[1], `name: second
node_type: ORCHESTRATOR
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - step_config: {node: first}
`)
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, f := range ff {
		if f.Kind == facts.KindFileRef {
			got[f.Name] = relsByKind(f, facts.RelDependsOn)
		}
	}
	want := map[string][]string{"a/contract.yaml": nil, "b/contract.yaml": {"a/contract.yaml"}}
	if len(got) != 2 || len(got["a/contract.yaml"]) != 0 || !slices.Equal(got["b/contract.yaml"], want["b/contract.yaml"]) {
		t.Errorf("file_refs = %v, want %v", got, want)
	}
}

func TestWorkflowStepsRecordHowEachStepResolved(t *testing.T) {
	repo := t.TempDir()
	files := []string{"nodes/check/contract.yaml", "nodes/flow/contract.yaml", "nodes/twin_b/contract.yaml", "nodes/twin_a/contract.yaml"}
	writePy(t, repo, files[0], "name: check\nnode_type: EFFECT\n")
	writePy(t, repo, files[1], `name: flow
node_type: ORCHESTRATOR
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - node_id: a
          step_config: {node: check}
        - description: no step_config
        - step_config: {node: check}
        - node_id: c
          step_config: {node: flow}
        - node_id: d
          step_config: {node: twin}
        - node_id: e
          step_config: {node: elsewhere}
`)
	writePy(t, repo, files[2], "name: twin\nnode_type: EFFECT\n")
	writePy(t, repo, files[3], "name: twin\nnode_type: EFFECT\n")
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	var flow facts.Fact
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == "nodes/flow/contract.yaml" {
			flow = f
		}
	}
	got, _ := flow.PropAny(propWorkflowSteps).([]map[string]any)
	twins := []string{"nodes/twin_a/contract.yaml", "nodes/twin_b/contract.yaml"}
	want := []map[string]any{
		{"index": 0, "line": 8, "step_id": "a", "target": "check", "resolution": "resolved", "candidates": []string{"nodes/check/contract.yaml"}},
		{"index": 2, "line": 10, "target": "check", "resolution": "resolved", "candidates": []string{"nodes/check/contract.yaml"}},
		{"index": 3, "line": 12, "step_id": "c", "target": "flow", "resolution": "self", "candidates": []string{"nodes/flow/contract.yaml"}},
		{"index": 4, "line": 14, "step_id": "d", "target": "twin", "resolution": "ambiguous", "candidates": twins},
		{"index": 5, "line": 16, "step_id": "e", "target": "elsewhere", "resolution": "unresolved", "candidates": []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("workflow_steps =\n%v\nwant\n%v", got, want)
	}
	// Recording a step changes no relation: the ambiguous, self and unresolved steps
	// still link nowhere, and the repeated step is one edge.
	if rels := relsByKind(flow, facts.RelDependsOn); !slices.Equal(rels, []string{"nodes/check/contract.yaml"}) {
		t.Errorf("flow depends on %v, want only the check contract", rels)
	}
}

func TestWorkflowWhoseStepsAllMissIsStillANode(t *testing.T) {
	repo := t.TempDir()
	writePy(t, repo, "flow/contract.yaml", `name: flow
node_type: ORCHESTRATOR
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - step_config: {node: missing_check}
`)
	ff, err := New().Extract(context.Background(), repo, []string{"flow/contract.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == "flow/contract.yaml" {
			if steps, _ := f.PropAny(propWorkflowSteps).([]map[string]any); len(steps) != 1 || steps[0]["resolution"] != "unresolved" {
				t.Errorf("workflow_steps = %v", f.PropAny(propWorkflowSteps))
			}
			return
		}
	}
	t.Error("a workflow none of whose steps resolves has no file_ref, so its misses are unreadable")
}
