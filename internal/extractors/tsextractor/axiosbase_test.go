package tsextractor

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// clientRoutesIn lists the client routes of one file as "METHOD path".
func clientRoutesIn(ff []facts.Fact, file string) []string {
	var out []string
	for _, f := range ff {
		if f.Kind == facts.KindRoute && f.PropString(facts.PropRole) == facts.RoleClient && f.File == file {
			out = append(out, f.PropString("method")+" "+f.Name)
		}
	}
	sort.Strings(out)
	return out
}

func wantClientRoutes(t *testing.T, ff []facts.Fact, file string, want ...string) {
	t.Helper()
	got := clientRoutesIn(ff, file)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s client routes = %q, want %q", file, got, want)
	}
}

// An axios instance sends every request to its baseURL joined with the path the call
// passes, so `http.get("/products")` on `axios.create({ baseURL: "/api/v1" })` is a
// request to /api/v1/products, in the file that creates the instance.
func TestAxiosInstanceBase_SameFile(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/api.ts": `import axios from "axios";
const http = axios.create({ baseURL: "/api/v1" });
export const listProducts = () => http.get("/products");
export const getProduct = (id: string) => http.get<Product>(` + "`/products/${id}`" + `);
export const order = () => http.post("/orders", { a: 1 });
`,
	})
	wantClientRoutes(t, ff, "src/api.ts",
		"GET /api/v1/products", "GET /api/v1/products/{}", "POST /api/v1/orders")
}

// The instance is usually created once and imported everywhere: by name, renamed, or
// as the module's default export, written inline or as a name.
func TestAxiosInstanceBase_ImportedInstance(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/http.ts": `import axios from "axios";
export const http = axios.create({ baseURL: "/api/v1" });
`,
		"src/catalog.ts": `import { http } from "./http";
export const listProducts = () => http.get("/products");
`,
		"src/renamed.ts": `import { http as client } from "./http";
export const cart = () => client.delete("/cart");
`,
		"src/inline-default.ts": `import axios from "axios";
export default axios.create({ baseURL: "/api/v2" });
`,
		"src/uses-inline-default.ts": `import api from "./inline-default";
export const me = () => api.get("/me");
`,
		"src/named-default.ts": `import axios from "axios";
const instance = axios.create({ baseURL: "/api/v3", timeout: 1000 });
export default instance;
`,
		"src/uses-named-default.ts": `import v3 from "./named-default";
export const teams = () => v3.put("/teams");
`,
		"src/clause.ts": `import axios from "axios";
const inner = axios.create({ baseURL: "/api/v4" });
export { inner as gateway };
`,
		"src/uses-clause.ts": `import { gateway } from "./clause";
export const pay = () => gateway.post("/payments");
`,
	})
	wantClientRoutes(t, ff, "src/catalog.ts", "GET /api/v1/products")
	wantClientRoutes(t, ff, "src/renamed.ts", "DELETE /api/v1/cart")
	wantClientRoutes(t, ff, "src/uses-inline-default.ts", "GET /api/v2/me")
	wantClientRoutes(t, ff, "src/uses-named-default.ts", "PUT /api/v3/teams")
	wantClientRoutes(t, ff, "src/uses-clause.ts", "POST /api/v4/payments")
}

// A baseURL written as a file-local constant is as literal as one written inline.
func TestAxiosInstanceBase_ConstantBase(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/http.ts": `import axios from "axios";
const BASE = "/api/v1";
export const api = axios.create({ baseURL: BASE });
`,
		"src/users.ts": `import { api } from "./http";
export const users = () => api.get("/users");
`,
	})
	wantClientRoutes(t, ff, "src/users.ts", "GET /api/v1/users")
}

// An absolute baseURL names the host the requests go to; the path after it is the
// prefix every route carries.
func TestAxiosInstanceBase_AbsoluteBaseKeepsThePath(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/http.ts": `import axios from "axios";
export const api = axios.create({ baseURL: "https://api.example.com/api/v1" });
export const bare = axios.create({ baseURL: "https://api.example.com" });
`,
		"src/users.ts": `import { api, bare } from "./http";
export const users = () => api.get("/users");
export const health = () => bare.get("/health");
`,
	})
	wantClientRoutes(t, ff, "src/users.ts", "GET /api/v1/users", "GET /health")
}

// axios joins baseURL and the path with exactly one slash, whichever side has it, and
// a path with no leading slash is relative to the base, not to the page.
func TestAxiosInstanceBase_JoinsWithOneSlash(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/api.ts": `import axios from "axios";
const slash = axios.create({ baseURL: "/api/v1/" });
const plain = axios.create({ baseURL: "/api/v2" });
export const a = () => slash.get("/one");
export const b = () => slash.get("two");
export const c = () => plain.get("/three");
export const d = () => plain.get("four/five");
export const e = (id: string) => plain.get(` + "`six/${id}`" + `);
`,
	})
	wantClientRoutes(t, ff, "src/api.ts",
		"GET /api/v1/one", "GET /api/v1/two", "GET /api/v2/three", "GET /api/v2/four/five", "GET /api/v2/six/{}")
}

// A baseURL known only at run time is not a prefix anyone can read off the source:
// those calls keep the path they pass, exactly as before.
func TestAxiosInstanceBase_RuntimeBaseStaysUnprefixed(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/env.ts": `import axios from "axios";
export const env = axios.create({ baseURL: process.env.API_URL });
`,
		"src/reset.ts": `import axios from "axios";
export const later = axios.create({ baseURL: "/api/v1" });
later.defaults.baseURL = window.location.origin + "/v9";
`,
		"src/importer-resets.ts": `import axios from "axios";
export const shared = axios.create({ baseURL: "/api/v1" });
`,
		"src/calls.ts": `import { env } from "./env";
import { later } from "./reset";
import { shared } from "./importer-resets";
shared.defaults.baseURL = "/elsewhere";
export const a = () => env.get("/a");
export const b = () => later.get("/b");
export const c = () => shared.get("/c");
`,
	})
	wantClientRoutes(t, ff, "src/calls.ts", "GET /a", "GET /b", "GET /c")
}

// Only an instance with a baseURL changes anything: plain axios, an instance created
// without one, a receiver reached through another object, and a call to an absolute
// URL are read exactly as before.
func TestAxiosInstanceBase_OtherCallsUnchanged(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/api.ts": `import axios from "axios";
const http = axios.create({ baseURL: "/api/v1" });
const nobase = axios.create({ timeout: 500 });
export const a = () => axios.get("/plain");
export const b = () => nobase.get("/nobase");
export const c = (store: any) => store.http.get("/through-store");
export const d = () => http.get("https://other.example.com/x");
`,
	})
	wantClientRoutes(t, ff, "src/api.ts", "GET /plain", "GET /nobase", "GET /through-store")
	for _, f := range ff {
		if f.Kind == facts.KindRoute && strings.Contains(f.Name, "other.example.com") {
			t.Errorf("absolute call URL produced %q", f.Name)
		}
	}
}

// A request helper over an instance with a base sends its caller's path under that
// base, in the file that declares it and in the files that import it.
func TestAxiosInstanceBase_HelperOverAnInstance(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/utilities/api.ts": `import axios from 'axios'

const api = axios.create({ baseURL: '/api/v2/', withCredentials: true })

export async function apiGet<T>(url: string) {
  const response = await api.get<T>(url)
  return response.data
}

export async function apiPatch<T>(url: string, data?: unknown) {
  const response = await api.patch<T>(` + "`/admin${url}`" + `, data)
  return response.data
}

export const ping = () => apiGet('/ping')
export const any = (resource: string) => apiGet(` + "`/${resource}`" + `)
`,
		"src/data/tickets.ts": `import { apiGet, apiPatch } from '../utilities/api'

export const getTeams = () => apiGet('/teams')
export const moveTicket = (id: number) => apiPatch(` + "`/tickets/${id}`" + `, {})
`,
	})
	wantClientRoutes(t, ff, "src/utilities/api.ts", "GET /api/v2/ping")
	wantClientRoutes(t, ff, "src/data/tickets.ts", "GET /api/v2/teams", "PATCH /api/v2/admin/tickets/{}")
}

// The base is no segment of the call's own: a call whose path is wholly dynamic,
// `http.get(`/${resource}`)`, names nothing, and stays without a route as it was
// without the base.
func TestAxiosInstanceBase_DynamicPathStaysDropped(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/api.ts": `import axios from "axios";
const http = axios.create({ baseURL: "/api/v1" });
export const all = (resource: string) => http.get(` + "`/${resource}`" + `);
export const one = (resource: string, id: string) => http.put(` + "`/${resource}/${id}`" + `);
export const rel = (resource: string) => http.get(` + "`${resource}`" + `);
export const kept = (id: string) => http.get(` + "`/cases/${id}`" + `);
`,
	})
	wantClientRoutes(t, ff, "src/api.ts", "GET /api/v1/cases/{}")
}
