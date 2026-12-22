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

// TestGate_CoverageFailureNamesTheCall: a backend renames the route a client calls,
// so the client's call stops resolving and the gate fails on coverage. The failure
// used to name only the client service and its directory; it now names the call, the
// route it asks for and the line it is written on, which is in the other repository.
func TestGate_CoverageFailureNamesTheCall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	api, web := filepath.Join(root, "api"), filepath.Join(root, "web")
	writeFile(t, filepath.Join(api, "go.mod"), "module example.com/api\n\ngo 1.21\n\nrequire github.com/go-chi/chi/v5 v5.0.12\n")
	server := filepath.Join(api, "main.go")
	const serverSrc = `package main

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func listProducts(w http.ResponseWriter, r *http.Request)   {}
func listPromotions(w http.ResponseWriter, r *http.Request) {}

func main() {
	r := chi.NewRouter()
	r.Get("/api/v1/products", listProducts)
	r.Get("/api/v1/promotions", listPromotions)
	http.ListenAndServe(":8080", r)
}
`
	writeFile(t, server, serverSrc)
	writeFile(t, filepath.Join(web, "package.json"), `{"name":"web","version":"1.0.0","dependencies":{"axios":"^1.6.0"}}`)
	writeFile(t, filepath.Join(web, "src", "api", "catalog.ts"), `import axios from "axios";

export async function listProducts() {
  const res = await axios.get("/api/v1/products");
  return res.data;
}

export async function listPromotions() {
  const res = await axios.get("/api/v1/promotions");
  return res.data;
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

	writeFile(t, server, strings.Replace(serverSrc, `"/api/v1/promotions"`, `"/api/v1/offers"`, 1))
	if _, err := eng.GenerateCluster(ctx, members, false); err != nil {
		t.Fatalf("second cluster snapshot: %v", err)
	}
	base, err := engine.LoadSnapshotDir(engine.ResolveBaselineDir(eng.GraphDir(members), "pinned"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}
	snap := eng.Snapshot()
	d := diff.Compute(base, &facts.Snapshot{Meta: eng.GraphMeta(members), Facts: eng.Store().All(), Insights: snap.Insights})

	v := check.Evaluate(d, check.Policy{FailExplainers: []string{"coverage"}, MinConfidence: 0.6})
	if v.ExitCode() != 1 {
		t.Fatalf("exit = %d, want 1 under --fail-on coverage\n%s", v.ExitCode(), v.Render())
	}
	var found bool
	for _, in := range v.Failures {
		if in.Source != "coverage" {
			continue
		}
		found = true
		if in.Title != "Partial coverage: service web has 1 unresolved outbound call site(s)" {
			t.Errorf("title = %q, want the summary title unchanged", in.Title)
		}
		if len(in.Evidence) == 0 || in.Evidence[0].Detail != "http_client 1/2 resolved (1 unresolved)" {
			t.Errorf("the summary must stay the first evidence row: %+v", in.Evidence)
		}
		var named bool
		for _, ev := range in.Evidence {
			named = named || (strings.HasSuffix(ev.File, "src/api/catalog.ts") && ev.Line == 9 &&
				ev.Detail == "GET /api/v1/promotions (path_unknown)")
		}
		if !named {
			t.Errorf("evidence does not name the call at src/api/catalog.ts:9: %+v", in.Evidence)
		}
	}
	if !found {
		t.Fatalf("no coverage failure\n%s", v.Render())
	}
}
