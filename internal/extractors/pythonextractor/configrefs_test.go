package pythonextractor

import (
	"context"
	"reflect"
	"slices"
	"strings"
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

// The OmniNode handler fixtures: HandlerScore in toy/handlers.py and a decoy of
// the same name in toy/other.py, with the contract declaring its handler in each
// of the shapes a node contract uses.
func TestContractHandlerDeclaredByModuleAndClassLinks(t *testing.T) {
	const (
		root    = "handler:\n  module: toy.handlers\n  class: HandlerScore\n"
		routes  = "handler_routing:\n  routing_strategy: operation_match\n"
		entry   = "  handlers:\n    - operation: score\n      handler:\n        name: HandlerScore\n        module: toy.handlers\n"
		def     = "  default_handler: toy.handlers:HandlerScore\n"
		want    = "src/toy/handlers.HandlerScore"
		nothing = ""
	)
	cases := []struct {
		name, block, link string
	}{
		{"root", root, want},
		{"root_name", strings.Replace(root, "class:", "name:", 1), want},
		{"route", routes + entry, want},
		{"both", root + routes + entry, want},
		{"both_plus_default", root + routes + entry + def, want},
		{"scalar_only", routes + def, want},
		{"missing_class", strings.ReplaceAll(root, "HandlerScore", "Absent"), nothing},
		{"missing_module", strings.ReplaceAll(root, "toy.handlers", "toy.absent"), nothing},
		{"unrelated", strings.Replace(root, "handler:", "notes:", 1), nothing},
		{"input_model", strings.Replace(root, "handler:", "input_model:", 1), nothing},
		{"separate_entries", routes + "  handlers:\n    - operation: first\n      handler:\n        name: HandlerScore\n    - operation: second\n      handler:\n        module: toy.handlers\n", nothing},
		{"class_and_name_disagree", "handler:\n  module: toy.handlers\n  class: HandlerScore\n  name: Other\n", nothing},
		{"class_and_name_agree", "handler:\n  module: toy.handlers\n  class: HandlerScore\n  name: HandlerScore\n", want},
		{"not_a_contract", root, nothing}, // the header below drops node_type
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			header := "name: score\nnode_type: compute\n"
			if tc.name == "not_a_contract" {
				header = "name: score\n"
			}
			files := []string{"pyproject.toml", "src/toy/__init__.py", "src/toy/handlers.py", "src/toy/other.py", "src/toy/nodes/score/contract.yaml"}
			writePy(t, repo, files[0], "[project]\nname = \"toy\"\n")
			writePy(t, repo, files[1], "")
			writePy(t, repo, files[2], "class HandlerScore:\n    pass\n")
			writePy(t, repo, files[3], "class HandlerScore:\n    pass\n")
			writePy(t, repo, files[4], header+tc.block)
			ff, err := New().Extract(context.Background(), repo, files)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range ff {
				if f.Kind == facts.KindFileRef && f.File == files[4] {
					got = append(got, relsByKind(f, facts.RelCalls)...)
				}
			}
			var wantLinks []string
			if tc.link != "" {
				wantLinks = []string{tc.link}
			}
			if !slices.Equal(got, wantLinks) {
				t.Errorf("calls = %v, want %v", got, wantLinks)
			}
		})
	}
}

func TestContractHandlerRefsRecordHowEachResolved(t *testing.T) {
	repo := t.TempDir()
	files := []string{"pkg/__init__.py", "pkg/handlers.py", "nodes/score/contract.yaml"}
	writePy(t, repo, files[0], "")
	writePy(t, repo, files[1], "class HandlerScore:\n    pass\nclass HandlerOther:\n    pass\n")
	writePy(t, repo, files[2], `name: score
node_type: compute
handler:
  module: pkg.handlers
  class: HandlerScore
handler_routing:
  handlers:
    - operation: a
      handler: {module: pkg.handlers, name: HandlerScore}
    - operation: b
      handler: {module: pkg.handlers, name: Missing}
    - operation: c
      handler: {name: HandlerOther}
    - operation: d
      handler: {module: pkg.handlers, class: HandlerScore, name: HandlerOther}
    - operation: e
      handler: pkg.handlers:HandlerOther
`)
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	var contract facts.Fact
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == files[2] {
			contract = f
		}
	}
	got, _ := contract.PropAny(propHandlerRefs).([]map[string]any)
	want := []map[string]any{
		{"path": "handler", "line": 4, "module": "pkg.handlers", "class": "HandlerScore", "resolution": "resolved", "target": "pkg/handlers.HandlerScore"},
		{"path": "handler_routing.handlers[0].handler", "line": 9, "module": "pkg.handlers", "class": "HandlerScore", "resolution": "resolved", "target": "pkg/handlers.HandlerScore"},
		{"path": "handler_routing.handlers[1].handler", "line": 11, "module": "pkg.handlers", "class": "Missing", "resolution": "unresolved"},
		{"path": "handler_routing.handlers[2].handler", "line": 13, "module": "", "class": "HandlerOther", "resolution": "unresolved"},
		{"path": "handler_routing.handlers[3].handler", "line": 15, "module": "pkg.handlers", "class": "HandlerScore", "name": "HandlerOther", "resolution": "ambiguous"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("handler_refs =\n%v\nwant\n%v", got, want)
	}
	// One link per distinct target: the scalar factory form still links through the
	// value walk, the two declarations of HandlerScore are one edge, and the
	// ambiguous mapping links neither of its classes on its own account.
	rels := relsByKind(contract, facts.RelCalls)
	slices.Sort(rels)
	if !slices.Equal(rels, []string{"pkg/handlers.HandlerOther", "pkg/handlers.HandlerScore"}) {
		t.Errorf("calls = %v", rels)
	}
}

// A step's record names the contracts in a directory called exactly what the step
// runs that declare another name, apart from its candidates: a rename that kept the
// directory. The hint never changes resolution, candidates or links.
func TestWorkflowStepNamesARenamedDirectoryAsAHint(t *testing.T) {
	flow := `name: flow
node_type: ORCHESTRATOR
workflow_coordination:
  workflow_definition:
    execution_graph:
      nodes:
        - step_config: {node: status_check}
`
	cases := []struct {
		name       string
		contracts  map[string]string // file -> declared name ("" for a YAML that is no contract)
		resolution string
		candidates []string
		hints      []map[string]any
	}{
		{"original", map[string]string{"nodes/status_check/contract.yaml": "status_check"},
			"resolved", []string{"nodes/status_check/contract.yaml"}, nil},
		{"renamed", map[string]string{"nodes/status_check/contract.yaml": "service_status"},
			"unresolved", []string{}, []map[string]any{{"path": "nodes/status_check/contract.yaml", "declares": "service_status"}}},
		{"collision", map[string]string{"nodes/status_check/contract.yaml": "service_status", "nodes/status_copy/contract.yaml": "status_check"},
			"resolved", []string{"nodes/status_copy/contract.yaml"}, []map[string]any{{"path": "nodes/status_check/contract.yaml", "declares": "service_status"}}},
		{"duplicate", map[string]string{"nodes/status_check/contract.yaml": "status_check", "nodes/status_copy/contract.yaml": "status_check"},
			"ambiguous", []string{"nodes/status_check/contract.yaml", "nodes/status_copy/contract.yaml"}, nil},
		{"prefix_is_no_match", map[string]string{"nodes/node_status_check/contract.yaml": "other"},
			"unresolved", []string{}, nil},
		{"no_contract_in_directory", map[string]string{"deploy/status_check/values.yaml": ""},
			"unresolved", []string{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			files := []string{"nodes/flow/contract.yaml"}
			writePy(t, repo, files[0], flow)
			for file, name := range tc.contracts {
				body := "name: " + name + "\nnode_type: EFFECT\n"
				if name == "" {
					body = "name: values\n"
				}
				writePy(t, repo, file, body)
				files = append(files, file)
			}
			slices.Sort(files)
			ff, err := New().Extract(context.Background(), repo, files)
			if err != nil {
				t.Fatal(err)
			}
			var got facts.Fact
			for _, f := range ff {
				if f.Kind == facts.KindFileRef && f.File == "nodes/flow/contract.yaml" {
					got = f
				}
			}
			steps, _ := got.PropAny(propWorkflowSteps).([]map[string]any)
			if len(steps) != 1 {
				t.Fatalf("workflow_steps = %v", got.PropAny(propWorkflowSteps))
			}
			step := steps[0]
			if step["resolution"] != tc.resolution || !reflect.DeepEqual(step["candidates"], tc.candidates) {
				t.Errorf("resolution %v candidates %v, want %v %v", step["resolution"], step["candidates"], tc.resolution, tc.candidates)
			}
			hints, _ := step[workflowStepDirectoryHints].([]map[string]any)
			if !reflect.DeepEqual(hints, tc.hints) {
				t.Errorf("directory_hints = %v, want %v", hints, tc.hints)
			}
			var wantLinks []string
			if tc.resolution == "resolved" {
				wantLinks = tc.candidates
			}
			if rels := relsByKind(got, facts.RelDependsOn); !slices.Equal(rels, wantLinks) {
				t.Errorf("depends_on = %v, want %v", rels, wantLinks)
			}
		})
	}
}

// A module-level `Alias = Class` is no symbol, but configuration names the class by
// it: a handler naming the alias links the class the same module binds it to. An
// alias of an imported class, a reassigned name, or a non-class value links nothing.
func TestContractHandlerNamingAClassAliasLinksTheClass(t *testing.T) {
	repo := t.TempDir()
	files := []string{"pkg/__init__.py", "pkg/handlers.py", "pkg/other.py", "nodes/run/contract.yaml"}
	writePy(t, repo, files[0], "")
	writePy(t, repo, files[1], `from pkg.other import Imported
class HandlerNew:
    pass
HandlerOld = HandlerNew
ImportedAlias = Imported
Twice = HandlerNew
Twice = HandlerNew
Value = 3
`)
	writePy(t, repo, files[2], "class Imported:\n    pass\n")
	writePy(t, repo, files[3], `name: run
node_type: compute
handler:
  module: pkg.handlers
  class: HandlerOld
handler_routing:
  handlers:
    - operation: a
      handler: {module: pkg.handlers, name: ImportedAlias}
    - operation: b
      handler: {module: pkg.handlers, name: Twice}
    - operation: c
      handler: {module: pkg.handlers, name: Value}
`)
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	var contract facts.Fact
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == files[3] {
			contract = f
		}
	}
	got, _ := contract.PropAny(propHandlerRefs).([]map[string]any)
	resolution := map[string]string{}
	for _, r := range got {
		resolution[r["class"].(string)] = r["resolution"].(string) + " " + str(r["target"])
	}
	want := map[string]string{
		"HandlerOld":    "resolved pkg/handlers.HandlerNew",
		"ImportedAlias": "resolved pkg/other.Imported",
		"Twice":         "unresolved ",
		"Value":         "unresolved ",
	}
	if !reflect.DeepEqual(resolution, want) {
		t.Errorf("handler_refs = %v, want %v", resolution, want)
	}
	for _, s := range ff {
		if s.Kind == facts.KindSymbol && strings.HasSuffix(s.Name, ".HandlerOld") {
			t.Errorf("an alias became a symbol: %s", s.Name)
		}
	}
	if rels := relsByKind(contract, facts.RelCalls); !slices.Equal(rels, []string{"pkg/handlers.HandlerNew", "pkg/other.Imported"}) {
		t.Errorf("calls = %v", rels)
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// A handler naming an alias links the class only while nothing else may bind either
// name: a later del, import, tuple or conditional target, or a class name rebound
// before the alias, leaves it unresolved. A class rebound after the alias keeps it.
func TestContractHandlerNamingARebindingAliasStaysUnresolved(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"assigned once", "Alias = Shield\n", "pkg/ops.Shield"},
		{"class rebound after", "Alias = Shield\nShield = None\n", "pkg/ops.Shield"},
		{"deleted", "Alias = Shield\ndel Alias\n", ""},
		{"import rebinds the alias", "Alias = Shield\nfrom pkg.remote import Away as Alias\n", ""},
		{"import rebinds the class first", "from pkg.remote import Away as Shield\nAlias = Shield\n", ""},
		{"value rebinds the class first", "Shield = None\nAlias = Shield\n", ""},
		{"tuple target", "Alias = Shield\nAlias, flag = Other, 1\n", ""},
		{"conditional target", "Alias = Shield\nif True:\n    Alias = Other\n", ""},
		{"for target", "Alias = Shield\nfor Alias in (Other,):\n    pass\n", ""},
		{"with target", "Alias = Shield\nwith open('x') as Alias:\n    pass\n", ""},
		{"global write", "Alias = Shield\ndef reset():\n    global Alias\n    Alias = Other\n", ""},
		{"star import after", "Alias = Shield\nfrom pkg.remote import *\n", ""},
		{"star import between class and alias", "from pkg.remote import *\nAlias = Shield\n", ""},
		{"match capture", "Alias = Shield\nmatch Other:\n    case Alias:\n        pass\n", ""},
		{"match as", "Alias = Shield\nmatch Other:\n    case object() as Alias:\n        pass\n", ""},
		{"match star", "Alias = Shield\nmatch [Other]:\n    case [*Alias]:\n        pass\n", ""},
		{"match mapping rest", "Alias = Shield\nmatch {'a': 1}:\n    case {'a': 1, **Alias}:\n        pass\n", ""},
		{"match class argument", "Alias = Shield\nmatch Other:\n    case Shield(Alias) | Shield(name=Alias):\n        pass\n", ""},
		{"match capture of the class first", "match Other:\n    case Shield:\n        pass\nAlias = Shield\n", ""},
		{"match without a capture", "Alias = Shield\nmatch Other:\n    case Alias():\n        pass\n    case Shield.Alias:\n        pass\n    case Other(Alias=1):\n        pass\n", "pkg/ops.Shield"},
		{"default", "Alias = Shield\ndef build(x=(Alias := Other)):\n    pass\n", ""},
		{"method default", "Alias = Shield\nclass K:\n    def build(self, x=(Alias := Other)):\n        pass\n", "pkg/ops.Shield"},
		{"lambda default", "Alias = Shield\nbuild = lambda x=(Alias := Other): x\n", ""},
		{"lambda body", "Alias = Shield\nbuild = lambda x: (Alias := x)\n", "pkg/ops.Shield"},
		{"annotation", "Alias = Shield\ndef build(x: (Alias := Other)):\n    pass\n", ""},
		{"return annotation", "Alias = Shield\ndef build() -> (Alias := Other):\n    pass\n", ""},
		{"base class", "Alias = Shield\nclass K((Alias := Other)):\n    pass\n", ""},
		{"parameter name", "Alias = Shield\ndef build(Alias, Shield=None):\n    pass\n", "pkg/ops.Shield"},
		{"global write of the class", "def reset():\n    global Shield\n    Shield = Other\nreset()\nAlias = Shield\n", ""},
		{"function local", "def build():\n    Alias = Other\nAlias = Shield\n", "pkg/ops.Shield"},
		{"global read", "Alias = Shield\ndef build():\n    global Alias, Shield\n    return Alias, Shield\n", "pkg/ops.Shield"},
		{"global write in a nested function", "Alias = Shield\ndef build():\n    def reset():\n        global Alias\n        for Alias in (Other,):\n            pass\n", ""},
		{"global del", "Alias = Shield\ndef reset():\n    global Alias\n    del Alias\n", ""},
		{"global import", "Alias = Shield\ndef reset():\n    global Alias\n    from pkg.remote import Away as Alias\n", ""},
		{"global capture", "Alias = Shield\ndef reset(x):\n    global Alias\n    match x:\n        case Alias:\n            pass\n", ""},
		{"global walrus in a comprehension", "Alias = Shield\ndef reset():\n    global Alias\n    return [Alias := Other for _ in (1,)]\n", ""},
		{"global class", "Alias = Shield\ndef reset():\n    global Alias\n    class Alias:\n        pass\n", ""},
		{"global write in a class body", "class K:\n    global Shield\n    Shield = Other\nAlias = Shield\n", ""},
		{"annotation before", "Alias: type\nAlias = Shield\n", "pkg/ops.Shield"},
		{"annotation after", "Alias = Shield\nAlias: type\n", "pkg/ops.Shield"},
		{"annotation of the class", "Shield: type\nAlias = Shield\n", "pkg/ops.Shield"},
		{"walrus in an annotation", "Alias = Shield\nflag: (Alias := Other)\n", ""},
		{"annotated assignment", "Alias = Shield\nAlias: type = Other\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := t.TempDir()
			files := []string{"pkg/__init__.py", "pkg/ops.py", "pkg/remote.py", "job/contract.yaml"}
			writePy(t, repo, files[0], "")
			writePy(t, repo, files[1], "class Shield:\n    pass\nclass Other:\n    pass\n"+c.body)
			writePy(t, repo, files[2], "class Away:\n    pass\n")
			writePy(t, repo, files[3], "name: probe\nnode_type: compute\nhandler: {module: pkg.ops, class: Alias}\n")
			ff, err := New().Extract(context.Background(), repo, files)
			if err != nil {
				t.Fatal(err)
			}
			var contract facts.Fact
			for _, f := range ff {
				if f.Kind == facts.KindFileRef && f.File == files[3] {
					contract = f
				}
			}
			var want []string
			if c.want != "" {
				want = []string{c.want}
			}
			if rels := relsByKind(contract, facts.RelCalls); !slices.Equal(rels, want) {
				t.Errorf("calls = %v, want %v", rels, want)
			}
		})
	}
}
