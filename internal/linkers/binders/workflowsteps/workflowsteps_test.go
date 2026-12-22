package workflowsteps

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func contract(repo, path, name string) facts.Fact {
	return facts.Fact{Kind: facts.KindFileRef, Repo: repo, Name: path, File: path,
		Props: map[string]any{facts.PropContractName: name}}
}

func workflow(repo, path string, steps ...map[string]any) facts.Fact {
	f := contract(repo, path, "flow")
	f.Props[facts.PropWorkflowSteps] = steps
	return f
}

func step(index int, target, resolution string, candidates ...string) map[string]any {
	return map[string]any{"index": index, "line": 10 + index, "step_id": target + "_step", "target": target,
		"resolution": resolution, "candidates": append([]string{}, candidates...)}
}

func dependsOn(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelDependsOn {
			out = append(out, r.Target)
		}
	}
	return out
}

func find(t *testing.T, store *facts.Store, repo, name string) facts.Fact {
	t.Helper()
	for _, f := range store.ByName(name) {
		if f.Repo == repo {
			return f
		}
	}
	t.Fatalf("no %s in %s", name, repo)
	return facts.Fact{}
}

// A step its own repository could not resolve resolves to the one other repository
// declaring the name; several are ambiguous and none stays unresolved. A step its
// own repository resolved, or that it found ambiguous, is never looked up elsewhere,
// and its record from extraction is never rewritten.
func TestUnresolvedStepsResolveAcrossRepositories(t *testing.T) {
	store := facts.NewStore()
	flow := workflow("acme", "nodes/flow/contract.yaml",
		step(0, "status_check", "resolved", "nodes/status_check/contract.yaml"),
		step(1, "remote_only", "unresolved"),
		step(2, "twice_remote", "unresolved"),
		step(3, "missing_check", "unresolved"),
		step(4, "local_and_remote", "resolved", "nodes/local/contract.yaml"),
	)
	extracted := flow.PropAny(facts.PropWorkflowSteps)
	store.Add(
		flow,
		contract("acme", "nodes/status_check/contract.yaml", "status_check"),
		contract("acme", "nodes/local/contract.yaml", "local_and_remote"),
		contract("market", "src/market/nodes/remote_only/contract.yaml", "remote_only"),
		contract("market", "src/market/nodes/twice/contract.yaml", "twice_remote"),
		contract("other", "nodes/twice/contract.yaml", "twice_remote"),
		contract("other", "nodes/status_check/contract.yaml", "status_check"),
		contract("other", "nodes/local/contract.yaml", "local_and_remote"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	got := find(t, store, "acme", "nodes/flow/contract.yaml")
	want := []map[string]any{
		{"index": 1, "line": 11, "step_id": "remote_only_step", "target": "remote_only", "resolution": "resolved",
			"candidates": []map[string]any{{"repo": "market", "path": "src/market/nodes/remote_only/contract.yaml"}}},
		{"index": 2, "line": 12, "step_id": "twice_remote_step", "target": "twice_remote", "resolution": "ambiguous",
			"candidates": []map[string]any{{"repo": "market", "path": "src/market/nodes/twice/contract.yaml"}, {"repo": "other", "path": "nodes/twice/contract.yaml"}}},
		{"index": 3, "line": 13, "step_id": "missing_check_step", "target": "missing_check", "resolution": "unresolved",
			"candidates": []map[string]any{}},
	}
	if records := got.PropAny(facts.PropCrossRepoSteps); !reflect.DeepEqual(records, want) {
		t.Errorf("cross_repo_steps =\n%v\nwant\n%v", records, want)
	}
	if !reflect.DeepEqual(got.PropAny(facts.PropWorkflowSteps), extracted) {
		t.Errorf("workflow_steps was rewritten: %v", got.PropAny(facts.PropWorkflowSteps))
	}
	if deps := dependsOn(got); !reflect.DeepEqual(deps, []string{"src/market/nodes/remote_only/contract.yaml"}) {
		t.Errorf("depends_on = %v, want only the remote contract", deps)
	}
	// Binding again, as a rebuilt store does, adds nothing.
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if deps := dependsOn(find(t, store, "acme", "nodes/flow/contract.yaml")); len(deps) != 1 {
		t.Errorf("second bind: depends_on = %v", deps)
	}
}

// One repository alone has nothing to look in: the record from extraction is all.
func TestSingleRepositoryRecordsNothing(t *testing.T) {
	store := facts.NewStore()
	store.Add(workflow("acme", "nodes/flow/contract.yaml", step(0, "remote_only", "unresolved")))
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if v := find(t, store, "acme", "nodes/flow/contract.yaml").PropAny(facts.PropCrossRepoSteps); v != nil {
		t.Errorf("cross_repo_steps = %v, want none", v)
	}
}

// Steps decoded from JSON (a cached or restored fact) resolve the same way, and a
// contract whose path the workflow's own repository also uses is recorded but not
// linked: the relation would land at home.
func TestDecodedStepsAndAPathTakenAtHome(t *testing.T) {
	var decoded []any
	if err := json.Unmarshal([]byte(`[{"index":0,"line":7,"target":"remote_only","resolution":"unresolved","candidates":[]}]`), &decoded); err != nil {
		t.Fatal(err)
	}
	flow := contract("acme", "nodes/flow/contract.yaml", "flow")
	flow.Props[facts.PropWorkflowSteps] = decoded
	store := facts.NewStore()
	store.Add(
		flow,
		facts.Fact{Kind: facts.KindFileRef, Repo: "acme", Name: "nodes/remote/contract.yaml", File: "nodes/remote/contract.yaml"},
		contract("market", "nodes/remote/contract.yaml", "remote_only"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	got := find(t, store, "acme", "nodes/flow/contract.yaml")
	records := Steps(got.PropAny(facts.PropCrossRepoSteps))
	if len(records) != 1 || records[0]["resolution"] != "resolved" || records[0]["index"] != float64(0) {
		t.Errorf("cross_repo_steps = %v", records)
	}
	if deps := dependsOn(got); len(deps) != 0 {
		t.Errorf("depends_on = %v, want none", deps)
	}
}

// Two steps resolved to two repositories that hold their contracts at one path keep
// two links, each placed in its repository by target_repos; binding again adds
// nothing. A step whose path the workflow's own repository also holds is recorded
// and not linked, whichever repository declares it.
func TestStepsResolvedToOnePathInTwoRepositoriesKeepTwoLinks(t *testing.T) {
	const shared = "src/shared/contract.yaml"
	for _, order := range [][]string{{"shelf", "studio"}, {"studio", "shelf"}} {
		store := facts.NewStore()
		store.Add(
			workflow("caller", "src/flow/contract.yaml",
				step(0, "one_remote", "unresolved"),
				step(1, "second_remote", "unresolved"),
				step(2, "at_home_path", "unresolved"),
			),
			contract("caller", "src/home/contract.yaml", "home"),
			contract(order[0], shared, map[string]string{"shelf": "one_remote", "studio": "second_remote"}[order[0]]),
			contract(order[1], shared, map[string]string{"shelf": "one_remote", "studio": "second_remote"}[order[1]]),
			contract("unrelated", shared, "unrelated"),
			contract("shelf", "src/home/contract.yaml", "at_home_path"),
		)
		for range 2 {
			if err := New().Bind(context.Background(), store); err != nil {
				t.Fatal(err)
			}
		}
		got := find(t, store, "caller", "src/flow/contract.yaml")
		if deps := dependsOn(got); !reflect.DeepEqual(deps, []string{shared, shared}) {
			t.Fatalf("%v: depends_on %v, want the shared path twice", order, deps)
		}
		want := []map[string]any{
			{"kind": facts.RelDependsOn, "target": shared, "repo": "shelf"},
			{"kind": facts.RelDependsOn, "target": shared, "repo": "studio"},
		}
		if placed := Steps(got.PropAny(facts.PropTargetRepos)); !reflect.DeepEqual(placed, want) {
			t.Fatalf("%v: target_repos %v, want %v", order, placed, want)
		}
	}
}

// Declarations are counted, not repositories: two contracts declaring the name in
// one other repository are ambiguous and link nowhere.
func TestTwoDeclarationsInOneOtherRepositoryAreAmbiguous(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		workflow("acme", "nodes/flow/contract.yaml", step(0, "twice", "unresolved")),
		contract("market", "nodes/a/contract.yaml", "twice"),
		contract("market", "nodes/b/contract.yaml", "twice"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	got := find(t, store, "acme", "nodes/flow/contract.yaml")
	want := []map[string]any{
		{"index": 0, "line": 10, "step_id": "twice_step", "target": "twice", "resolution": "ambiguous",
			"candidates": []map[string]any{{"repo": "market", "path": "nodes/a/contract.yaml"}, {"repo": "market", "path": "nodes/b/contract.yaml"}}},
	}
	if records := got.PropAny(facts.PropCrossRepoSteps); !reflect.DeepEqual(records, want) {
		t.Errorf("cross_repo_steps =\n%v\nwant\n%v", records, want)
	}
	if deps := dependsOn(got); len(deps) != 0 {
		t.Errorf("depends_on = %v, want none", deps)
	}
}
