package unmatchedroutes

import (
	"bufio"
	"bytes"
	"encoding/json"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// writtenRequests writes the store as facts.jsonl and returns, per fact id, the
// target_id of each of its requests relations.
func writtenRequests(t *testing.T, store *facts.Store) map[string][]string {
	t.Helper()
	var buf bytes.Buffer
	if err := store.WriteJSONL(&buf); err != nil {
		t.Fatalf("WriteJSONL: %v", err)
	}
	out := map[string][]string{}
	sc := bufio.NewScanner(&buf)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var line struct {
			ID        string `json:"id"`
			Relations []struct {
				Kind     string `json:"kind"`
				Target   string `json:"target"`
				TargetID string `json:"target_id"`
			} `json:"relations"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("decode %s: %v", sc.Text(), err)
		}
		for _, r := range line.Relations {
			if r.Kind == facts.RelRequests {
				out[line.ID] = append(out[line.ID], r.TargetID)
			}
		}
	}
	return out
}

func requestsOf(store *facts.Store, repo, name string) []string {
	var out []string
	for _, f := range store.All() {
		if f.Kind == facts.KindRoute && f.Repo == repo && f.Name == name {
			for _, r := range f.Relations {
				if r.Kind == facts.RelRequests {
					out = append(out, r.Target)
				}
			}
		}
	}
	return out
}

// A client route the linker matched requests the server route it matched, and the
// written target_id is that route's id. Two clients whose call sites share the server
// route's name each point at the server route, never at each other or at themselves,
// which is what a name alone would resolve to.
func TestRequestsJoinsEachClientCallToTheMatchedServerRoute(t *testing.T) {
	store := facts.NewStore()
	web := clientRouteFact("web", "/api/v1/admin/orders", "GET")
	web.File = "src/api.ts"
	ios := clientRouteFact("ios", "/api/v1/admin/orders", "GET")
	ios.File = "App/Endpoints.swift"
	server := serverRouteFact("api", "/api/v1/admin/orders", "GET")
	server.File = "internal/httpapi/admin.go"
	unknown := clientRouteFact("web", "/api/v1/nowhere/{id}", "GET")
	unknown.File = "src/api.ts"
	external := clientRouteFact("web", "https://payments.example.com/v1/charges", "POST")
	external.File = "src/pay.ts"
	store.Add(web, ios, server, unknown, external)

	bind(t, store)

	for _, repo := range []string{"web", "ios"} {
		if got := requestsOf(store, repo, "/api/v1/admin/orders"); len(got) != 1 || got[0] != "/api/v1/admin/orders" {
			t.Fatalf("%s requests = %v, want the one server route", repo, got)
		}
	}
	if got := requestsOf(store, "web", "/api/v1/nowhere/{id}"); got != nil {
		t.Fatalf("an unmatched call requests %v, want nothing", got)
	}
	if got := requestsOf(store, "web", "https://payments.example.com/v1/charges"); got != nil {
		t.Fatalf("an external call requests %v, want nothing", got)
	}
	if got := requestsOf(store, "api", "/api/v1/admin/orders"); got != nil {
		t.Fatalf("the server route requests %v, want nothing", got)
	}

	written := writtenRequests(t, store)
	want := server.Identity()
	for _, client := range []facts.Fact{web, ios} {
		ids := written[client.Identity()]
		if len(ids) != 1 || ids[0] != want {
			t.Fatalf("%s requests target_id = %v, want the server route's id %s", client.Repo, ids, want)
		}
	}
	if len(written) != 2 {
		t.Fatalf("requests written on %d facts, want the two client routes: %v", len(written), written)
	}
}

// A call its own repository serves keeps its matched_routes entry but requests
// nothing: the relation records a reach between repositories.
func TestRequestsSkipsAMatchInTheCallersOwnRepository(t *testing.T) {
	store := facts.NewStore()
	call := clientRouteFact("web", "/api/items/{id}", "GET")
	call.File = "src/api.ts"
	own := serverRouteFact("web", "/api/items/{itemId}", "GET")
	own.File = "server/items.ts"
	other := serverRouteFact("backend", "/api/orders/{id}", "GET")
	other.File = "orders.go"
	store.Add(call, own, other)

	bind(t, store)

	if got := requestsOf(store, "web", "/api/items/{id}"); got != nil {
		t.Fatalf("a call its own repository serves requests %v, want nothing", got)
	}
}

// Like matched_routes, the relation follows the linker across re-links: a call that
// stops resolving loses it, and a re-bind never duplicates it.
func TestRequestsFollowTheLinkerAcrossRebinds(t *testing.T) {
	store := facts.NewStore()
	call := clientRouteFact("web", "/api/items/{id}", "GET")
	call.File = "src/api.ts"
	server := serverRouteFact("backend", "/api/items/{itemId}", "GET")
	server.File = "items.go"
	store.Add(call, server)

	bind(t, store)
	bind(t, store)
	if got := requestsOf(store, "web", "/api/items/{id}"); len(got) != 1 || got[0] != "/api/items/{itemId}" {
		t.Fatalf("requests after two binds = %v, want one", got)
	}

	replica := serverRouteFact("replica", "/api/items/{itemId}", "GET")
	replica.File = "items.go"
	store.Add(replica)
	bind(t, store)
	if got := requestsOf(store, "web", "/api/items/{id}"); got != nil {
		t.Fatalf("stale requests survived a re-link that made the call ambiguous: %v", got)
	}
}
