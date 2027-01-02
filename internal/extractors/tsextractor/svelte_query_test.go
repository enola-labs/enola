package tsextractor

import (
	"maps"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestFileRoutes_SvelteKitQueryMethod(t *testing.T) {
	ff := extractAllSvelteKit(t, map[string]string{
		"src/routes/api/local/+server.ts": `export async function GET() { return new Response(); }
export async function QUERY() { return new Response(); }`,
		"src/routes/api/alias/+server.ts": `async function read() { return new Response(); }
export { read as QUERY };`,
		"src/routes/api/shared/+server.ts": `export { QUERY } from "../../../lib/handlers";`,
		"src/lib/handlers.ts":              `export async function QUERY() { return new Response(); }`,
	})
	got := map[string]string{}
	for _, f := range ff {
		if f.Kind != facts.KindRoute || f.PropString("framework") != "sveltekit" || f.PropString("type") != "server" {
			continue
		}
		var target string
		for _, r := range f.Relations {
			if r.Kind == facts.RelHandledBy {
				target = r.Target
			}
		}
		got[f.PropString("method")+" "+f.Name] = target
	}
	want := map[string]string{
		"GET /api/local":    "src/routes/api/local.GET",
		"QUERY /api/local":  "src/routes/api/local.QUERY",
		"QUERY /api/alias":  "src/routes/api/alias.read",
		"QUERY /api/shared": "src/lib.QUERY",
	}
	if !maps.Equal(got, want) {
		t.Errorf("routes = %v, want %v", got, want)
	}
	query, ok := findFact(ff, "src/routes/api/local.QUERY")
	if !ok || query.PropString("web_component") != "route_handler" || query.PropString("method") != "QUERY" {
		t.Errorf("QUERY is not a route handler: %+v", query)
	}
	nextGet := false
	for _, f := range extractAll(t, map[string]string{
		"src/app/api/local/route.ts": `export async function GET() { return new Response(); }
export async function QUERY() { return new Response(); }`,
	}, true) {
		if f.Kind == facts.KindRoute && f.Name == "/api/local" && f.PropString("method") == "GET" {
			nextGet = true
		}
		if f.PropString("method") == "QUERY" {
			t.Errorf("Next.js must not serve QUERY: %+v", f)
		}
	}
	if !nextGet {
		t.Error("Next.js control route GET was not detected")
	}
}

func TestExtractHTTPClientFacts_QueryMethod(t *testing.T) {
	src := `fetch('/fetch', { method: 'QUERY' });
const a = request({ url: '/action', type: 'query', token });
const b = request({ url: '/method', method: 'QUERY' });
const url = '/identifier';
const c = request({ url: url, method: 'QUERY' });`
	got := byNameMethod(extractHTTPClientFacts([]byte(src), "src/client.ts"))
	for path, want := range map[string]string{"/fetch": "QUERY", "/action": "GET", "/method": "QUERY", "/identifier": "QUERY"} {
		if got[path] != want {
			t.Errorf("%s: want %s, got %v", path, want, got)
		}
	}
}
