package check_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/diff"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/bootstrap"
	"github.com/enola-labs/enola/pkg/check"
)

const lostCallerTitle = "Endpoint lost its last caller: GET /api/v1/promotions in api"

// TestGate_RouteLosingItsLastCallerFails is the two-repo loop end to end: a Go
// backend and a TypeScript client generated as one cluster, the baseline pinned,
// the client's call to one endpoint removed, and the cluster regenerated. Before
// the per-route finding, the only trace was a count moving inside the unused-routes
// finding for the backend, which is never graded, so the gate passed.
func TestGate_RouteLosingItsLastCallerFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	api, web := filepath.Join(root, "api"), filepath.Join(root, "web")
	writeFile(t, filepath.Join(api, "go.mod"), "module example.com/api\n\ngo 1.21\n\nrequire github.com/go-chi/chi/v5 v5.0.12\n")
	writeFile(t, filepath.Join(api, "main.go"), `package main

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func listPromotions(w http.ResponseWriter, r *http.Request) {}
func listOrders(w http.ResponseWriter, r *http.Request)     {}
func listUsers(w http.ResponseWriter, r *http.Request)      {}

func main() {
	r := chi.NewRouter()
	r.Get("/api/v1/promotions", listPromotions)
	r.Get("/api/v1/orders", listOrders)
	r.Get("/api/v1/users", listUsers)
	http.ListenAndServe(":8080", r)
}
`)
	writeFile(t, filepath.Join(web, "package.json"), `{"name":"web","version":"1.0.0","dependencies":{"axios":"^1.6.0"}}`)
	client := filepath.Join(web, "src", "api.ts")
	writeFile(t, client, `import axios from "axios";

export async function loadPromotions() {
  return axios.get("/api/v1/promotions");
}

export async function loadOrders() {
  return axios.get("/api/v1/orders");
}
`)

	eng, _, err := bootstrap.NewEngine(bootstrap.Options{ConfigPath: filepath.Join(root, "no-such-config.yaml")})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	ctx := context.Background()
	members := []string{api, web}
	if _, err := eng.GenerateCluster(ctx, members, false); err != nil {
		t.Fatalf("first cluster snapshot: %v", err)
	}
	if err := eng.WriteArtifacts(api); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	if err := eng.SetBaseline(members...); err != nil {
		t.Fatalf("set baseline: %v", err)
	}

	writeFile(t, client, `import axios from "axios";

export async function loadOrders() {
  return axios.get("/api/v1/orders");
}
`)
	if _, err := eng.GenerateCluster(ctx, members, false); err != nil {
		t.Fatalf("second cluster snapshot: %v", err)
	}
	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.GraphDir(members), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}
	snap := eng.Snapshot()
	d := diff.Compute(base, &facts.Snapshot{Meta: eng.GraphMeta(members), Facts: eng.Store().All(), Insights: snap.Insights})

	enforced := check.Evaluate(d, check.Policy{FailExplainers: []string{"coverage", "unused-routes"}, MinConfidence: 0.6})
	if enforced.ExitCode() != 1 {
		t.Fatalf("exit = %d, want 1 under --fail-on unused-routes\n%s", enforced.ExitCode(), enforced.Render())
	}
	var found bool
	for _, in := range enforced.Failures {
		if in.Title != lostCallerTitle {
			continue
		}
		found = true
		if len(in.Evidence) < 2 || !strings.HasSuffix(in.Evidence[1].File, "src/api.ts") {
			t.Errorf("evidence does not name the lost client call: %+v", in.Evidence)
		}
	}
	if !found {
		t.Fatalf("no %q failure\n%s", lostCallerTitle, enforced.Render())
	}

	// The pull request that removed the call is in web, so annotations for web
	// put the finding on the client's own file, relative to web's root, and do
	// not name the server's file, which web's checkout does not have.
	enforced = check.AttachSources(enforced, members, eng.MetaFor)
	out, err := enforced.Annotations(check.HostGitHub, "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "::error file=src/api.ts,line=4,title=unused-routes::") || strings.Contains(string(out), "main.go") {
		t.Errorf("annotations for web do not place the lost caller on web's call site:\n%s", out)
	}
	if _, err := enforced.Annotations(check.HostGitHub, "", "nope"); err == nil {
		t.Error("annotations for a repository the check did not grade must refuse")
	}
	if out := enforced.Summarize().Render(); !strings.Contains(out, "Change summary: a cluster of 2 repositories (api, web)") {
		t.Errorf("the summary does not name the cluster:\n%s", out)
	}

	reported := check.Evaluate(d, check.Policy{})
	if reported.ExitCode() != 0 {
		t.Errorf("exit = %d, want 0 with no policy\n%s", reported.ExitCode(), reported.Render())
	}
	if !strings.Contains(reported.Render(), lostCallerTitle) {
		t.Errorf("finding not reported without a policy:\n%s", reported.Render())
	}
}
