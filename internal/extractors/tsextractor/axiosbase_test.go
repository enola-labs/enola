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
// without one and a receiver reached through another object are read exactly as
// before. A call to an absolute URL goes where it says, since axios uses the base only
// for a relative URL: an external route to that host, with no instance_base (#869).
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
	wantClientRoutes(t, ff, "src/api.ts", "GET /plain", "GET /nobase", "GET /through-store", "GET /x")
	if f := clientRouteProps(t, ff, "src/api.ts", "GET /x"); f.PropString("host") != "other.example.com" || f.PropString("instance_base") != "" {
		t.Errorf("absolute call URL: host=%q instance_base=%q, want other.example.com and none", f.PropString("host"), f.PropString("instance_base"))
	}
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

// clientRouteProps finds the client route of a file by "METHOD path".
func clientRouteProps(t *testing.T, ff []facts.Fact, file, route string) facts.Fact {
	t.Helper()
	for _, f := range ff {
		if f.Kind == facts.KindRoute && f.PropString(facts.PropRole) == facts.RoleClient && f.File == file &&
			f.PropString("method")+" "+f.Name == route {
			return f
		}
	}
	t.Fatalf("%s has no client route %q; has %q", file, route, clientRoutesIn(ff, file))
	return facts.Fact{}
}

// An absolute baseURL names the host every request of the instance goes to, so a call
// through it is tagged with that host as a call to the same absolute URL is: the
// rule `fetch("https://…")` follows, localhost included. A base whose host is not
// literal stays unread, and a relative base names no host.
func TestAxiosInstanceBase_AbsoluteBaseNamesTheHost(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/stripe.ts": `import axios from "axios";
export const stripe = axios.create({ baseURL: "https://api.stripe.com/v1" });
export const bare = axios.create({ baseURL: "https://api.stripe.com" });
export const local = axios.create({ baseURL: "http://localhost:9000/store" });
export const rel = axios.create({ baseURL: "/api" });
export const listStripeCustomers = () => stripe.get("/customers");
export const listStripeCharges = () => fetch("https://api.stripe.com/v1/charges");
export const localCarts = () => fetch("http://localhost:9000/store/carts");
`,
		"src/customers.ts": `import { stripe, bare, local, rel } from "./stripe";
export const listCustomers = (id: string) => stripe.get(` + "`customers/${id}`" + `);
export const balance = () => bare.get("/v1/balance");
export const products = () => local.post("/products");
export const me = () => rel.get("/me");
`,
		"src/dynamic.ts": `import axios from "axios";
const port = process.env.PORT;
const api = axios.create({ baseURL: ` + "`http://localhost:${port}`" + ` });
export const health = () => api.get("/health");
`,
	})
	for _, c := range []struct{ file, route, host, base string }{
		{"src/stripe.ts", "GET /v1/customers", "api.stripe.com", "/v1"},
		{"src/stripe.ts", "GET /v1/charges", "api.stripe.com", ""},
		{"src/stripe.ts", "GET /store/carts", "localhost:9000", ""},
		{"src/customers.ts", "GET /v1/customers/{}", "api.stripe.com", "/v1"},
		{"src/customers.ts", "GET /v1/balance", "api.stripe.com", ""},
		{"src/customers.ts", "POST /store/products", "localhost:9000", "/store"},
	} {
		f := clientRouteProps(t, ff, c.file, c.route)
		if ext, _ := f.PropAny("external").(bool); !ext || f.PropString("host") != c.host {
			t.Errorf("%s %s: external=%v host=%q, want external host %q", c.file, c.route, f.PropAny("external"), f.PropString("host"), c.host)
		}
		if got := f.PropString("instance_base"); got != c.base {
			t.Errorf("%s %s: instance_base=%q, want %q", c.file, c.route, got, c.base)
		}
	}
	for _, route := range []string{"GET /api/me"} {
		if f := clientRouteProps(t, ff, "src/customers.ts", route); f.PropAny("external") != nil || f.PropString("host") != "" {
			t.Errorf("relative base %s tagged external, host %q", route, f.PropString("host"))
		}
	}
	if f := clientRouteProps(t, ff, "src/dynamic.ts", "GET /health"); f.PropAny("external") != nil || f.PropString("instance_base") != "" {
		t.Errorf("an unread base changed its call: %v", f.Props)
	}
}

// An instance reaches its callers through a module that passes it on: `export { x }
// from`, `export { x as y } from`, `export *`, or an import exported again. A cycle
// of such modules ends.
func TestAxiosInstanceBase_ReexportedInstance(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/api/http.ts": `import axios from "axios";
const inner = axios.create({ baseURL: "/api/v1" });
export const http = axios.create({ baseURL: "/api/v1" });
export const admin = axios.create({ baseURL: "/admin" });
export { inner as gateway };
export default inner;
`,
		"src/api/index.ts": `export { http } from "./http";
export { admin as adminClient } from "./http";
export { default as fallback } from "./http";
export * from "./nested";
`,
		"src/api/nested/index.ts": `export * from "../http";
export * from "../loop";
`,
		"src/api/loop.ts": `export * from "./nested";
`,
		"src/api/again.ts": `import { http } from "./http";
export { http };
`,
		"src/api/inline.ts": `import axios from "axios";
export default axios.create({ baseURL: "/inline" });
`,
		"src/api/inline-barrel.ts": `export { default as inline } from "./inline";
`,
		"src/inline-user.ts": `import { inline } from "./api/inline-barrel";
export const i = () => inline.get("/i");
`,
		"src/catalog.ts": `import { http, adminClient, fallback, gateway } from "./api";
import { http as again } from "./api/again";
export const listProducts = () => http.get("/products");
export const users = () => adminClient.get("/users");
export const fb = () => fallback.get("/fb");
export const gw = () => gateway.get("/gw");
export const ag = () => again.get("/again");
`,
	})
	wantClientRoutes(t, ff, "src/catalog.ts",
		"GET /api/v1/products", "GET /admin/users", "GET /api/v1/fb", "GET /api/v1/gw", "GET /api/v1/again")
	wantClientRoutes(t, ff, "src/inline-user.ts", "GET /inline/i")
}

// A baseURL imported by name from a module that declares it as a literal, or as a value
// that folds to one in that module, is as readable as one declared in the creating
// file. Anything else stays unread: a value from the environment, or one the
// declaring module imports in turn.
func TestAxiosInstanceBase_ImportedConstantBase(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/config.ts": `import { HOST } from "./env";
const ROOT = "/api";
export const API_BASE = "/api/v1";
export const V2 = ROOT + "/v2";
export const ENV_BASE = process.env.API_BASE;
export const FROM_HOST = HOST + "/v3";
export const STRIPE = "https://api.stripe.com/v1";
`,
		"src/env.ts": `export const HOST = "https://example.com";
`,
		"src/consts/index.ts": `export { API_BASE as BASE } from "../config";
`,
		"src/http.ts": `import axios from "axios";
import { API_BASE, V2, ENV_BASE, FROM_HOST, STRIPE } from "./config";
import { BASE } from "./consts";
export const http = axios.create({ baseURL: API_BASE });
export const v2 = axios.create({ baseURL: V2 });
export const env = axios.create({ baseURL: ENV_BASE });
export const host = axios.create({ baseURL: FROM_HOST });
export const stripe = axios.create({ baseURL: STRIPE });
export const viaBarrel = axios.create({ baseURL: BASE });
export const listProducts = () => http.get("/products");
`,
		"src/calls.ts": `import { http, v2, env, host, stripe, viaBarrel } from "./http";
export const a = () => http.get("/a");
export const b = () => v2.get("/b");
export const c = () => env.get("/c");
export const d = () => host.get("/d");
export const e = () => stripe.get("/e");
export const f = () => viaBarrel.get("/f");
`,
		"src/shadow.ts": `import axios from "axios";
import { API_BASE } from "./config";
export function make(API_BASE: string) {
  return API_BASE;
}
export const shadowed = axios.create({ baseURL: API_BASE });
export const s = () => shadowed.get("/s");
`,
	})
	wantClientRoutes(t, ff, "src/http.ts", "GET /api/v1/products")
	wantClientRoutes(t, ff, "src/calls.ts",
		"GET /api/v1/a", "GET /api/v2/b", "GET /c", "GET /d", "GET /v1/e", "GET /api/v1/f")
	if f := clientRouteProps(t, ff, "src/calls.ts", "GET /v1/e"); f.PropString("host") != "api.stripe.com" {
		t.Errorf("imported absolute base lost its host: %v", f.Props)
	}
	wantClientRoutes(t, ff, "src/shadow.ts", "GET /s")
}

// A request helper over an instance sends its caller's path to the base a direct call
// on the instance would: the host of an absolute base, and a base read from an
// imported constant (#868).
func TestAxiosInstanceBase_HelperGetsTheWholeBase(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"package.json": `{"name":"web","dependencies":{"axios":"1.0.0"}}`,
		"src/config.ts": `export const API_BASE = "/api/v2";
`,
		"src/stripe.ts": `import axios from "axios";
const stripe = axios.create({ baseURL: "https://api.stripe.com/v1" });
const request = (path: string) => stripe.get(path);
export const listCustomers = () => request("/customers");
export const listCharges = () => stripe.get("/charges");
`,
		"src/orders.ts": `import axios from "axios";
import { API_BASE } from "./config";
const api = axios.create({ baseURL: API_BASE });
const request = (path: string) => api.get(path);
export const listOrders = () => request("/orders");
export const listInvoices = () => api.get("/invoices");
`,
	})
	wantClientRoutes(t, ff, "src/orders.ts", "GET /api/v2/invoices", "GET /api/v2/orders")
	wantClientRoutes(t, ff, "src/stripe.ts", "GET /v1/charges", "GET /v1/customers")
	for _, c := range []struct{ file, route, host, base string }{
		{"src/orders.ts", "GET /api/v2/orders", "", "/api/v2"},
		{"src/orders.ts", "GET /api/v2/invoices", "", "/api/v2"},
		{"src/stripe.ts", "GET /v1/customers", "api.stripe.com", "/v1"},
		{"src/stripe.ts", "GET /v1/charges", "api.stripe.com", "/v1"},
	} {
		f := clientRouteProps(t, ff, c.file, c.route)
		ext, _ := f.PropAny("external").(bool)
		if ext != (c.host != "") || f.PropString("host") != c.host {
			t.Errorf("%s %s: external=%v host=%q, want host %q", c.file, c.route, f.PropAny("external"), f.PropString("host"), c.host)
		}
		if got := f.PropString("instance_base"); got != c.base {
			t.Errorf("%s %s: instance_base=%q, want %q", c.file, c.route, got, c.base)
		}
	}
}
