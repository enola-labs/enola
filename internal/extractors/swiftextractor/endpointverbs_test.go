package swiftextractor

import (
	"fmt"
	"sort"
	"testing"
)

// endpointWithMethod is an endpoint enum whose `method` property is the given one.
func endpointWithMethod(method string) string {
	return `enum CartEndpoint: APIEndpoint {
    case show
    case add
    case remove
    var urlPathComponent: String {
        switch self {
        case .show: return "cart"
        case .add: return "cart/items"
        case .remove: return "cart/items/remove"
        }
    }
` + method + `
}
`
}

// A `method` property returns its verb as an enum case, a string literal in either
// case, or a raw-value initializer; each spelling gives the verb it names.
func TestEndpointMethodVerbSpellings(t *testing.T) {
	perCase := func(typ, show, add, remove string) string {
		return fmt.Sprintf(`    var method: %s {
        switch self {
        case .show: return %s
        case .add: return %s
        case .remove: return %s
        }
    }`, typ, show, add, remove)
	}
	want := []string{"DELETE cart/items/remove", "GET cart", "POST cart/items"}
	for name, method := range map[string]string{
		"enum case":        perCase("HTTPMethod", ".get", ".post", ".delete"),
		"string upper":     perCase("String", `"GET"`, `"POST"`, `"DELETE"`),
		"string lower":     perCase("String", `"get"`, `"post"`, `"delete"`),
		"raw value":        perCase("HTTPMethod", `HTTPMethod(rawValue: "GET")!`, `HTTPMethod(rawValue: "POST")!`, `HTTPMethod(rawValue: "DELETE")!`),
		"init raw value":   perCase("HTTPMethod", `.init(rawValue: "get")!`, `.init(rawValue: "post")!`, `.init(rawValue: "delete")!`),
		"string, one line": `    var method: String { switch self { case .show: return "GET"; case .add: return "POST"; case .remove: return "DELETE" } }`,
	} {
		t.Run(name, func(t *testing.T) {
			wantRoutes(t, routesOf(t, endpointWithMethod(method), ""), want...)
		})
	}
	// A single-value method property applies its verb to every case.
	for name, method := range map[string]string{
		"single string":    `    var method: String { return "POST" }`,
		"single raw value": `    var method: HTTPMethod { return HTTPMethod(rawValue: "POST")! }`,
	} {
		t.Run(name, func(t *testing.T) {
			wantRoutes(t, routesOf(t, endpointWithMethod(method), ""),
				"POST cart", "POST cart/items", "POST cart/items/remove")
		})
	}
	// A string that is no verb leaves the default.
	wantRoutes(t, routesOf(t, endpointWithMethod(`    var method: String { return "card" }`), ""),
		"GET cart", "GET cart/items", "GET cart/items/remove")
}

// A request wrapper takes its verb as a string or a raw-value initializer as well:
// at the call site, as a stored default, and as a computed default.
func TestWrapperEndpoint_StringVerbs(t *testing.T) {
	dir := t.TempDir()
	defFile := "Sources/Core/Requests.swift"
	mustWrite(t, dir, defFile, `extension API {
   struct StrRequest {
      var urlPrefixComponent = "core/v3"
      var urlPathComponent: String
      var method: String = "POST"
   }
}
`)
	// In a file of its own: the computed-property finder reads a stored `var method`
	// before it as the start of the next brace body.
	patchFile := "Sources/Core/PatchOnly.swift"
	mustWrite(t, dir, patchFile, `extension API {
   struct PatchOnly {
      var urlPrefixComponent = "core/v3"
      var urlPathComponent: String
   }
}
extension API.PatchOnly: APIEndpoint { public var method: String { "PATCH" } }
`)
	callFile := "Sources/Feature/Svc.swift"
	mustWrite(t, dir, callFile, `func f(id: String) {
   _ = API.StrRequest(urlPathComponent: "a/\(id)")
   _ = API.StrRequest(urlPathComponent: "b/\(id)", method: "DELETE")
   _ = API.StrRequest(urlPathComponent: "c/\(id)", method: HTTPMethod(rawValue: "PUT")!)
   _ = API.PatchOnly(urlPathComponent: "d/\(id)")
}
`)
	got := map[string]string{}
	for _, f := range extractCallSiteEndpointFacts(dir, []string{defFile, patchFile, callFile}, "", testModuleForFile) {
		got[f.Name] = f.PropString("method")
	}
	for path, verb := range map[string]string{
		"core/v3/a/{}": "POST",
		"core/v3/b/{}": "DELETE",
		"core/v3/c/{}": "PUT",
		"core/v3/d/{}": "PATCH",
	} {
		if got[path] != verb {
			t.Errorf("%s: want %s, got %+v", path, verb, got)
		}
	}
}

// A request base class whose `method:` parameter defaults to a string verb, called
// with a string or raw-value verb, gives those verbs.
func TestRouteBase_StringVerbs(t *testing.T) {
	bases := map[string]string{}
	for _, b := range routeBases(`open class Request<Response> {
    public init(endpoint: String, method: String = "POST") {}
}
`) {
		bases[b.name] = b.defaultVerb
	}
	if bases["Request"] != "POST" {
		t.Fatalf("string default verb: got %+v", bases)
	}
	var got []string
	for _, c := range routeBaseCalls(`final class A: Request<Empty> {
    init() { super.init(endpoint: "a") }
}
final class B: Request<Empty> {
    init() { super.init(endpoint: "b", method: "DELETE") }
}
final class C: Request<Empty> {
    init() { super.init(endpoint: "c", method: HTTPMethod(rawValue: "PUT")!) }
}
`, bases) {
		got = append(got, c.verb+" "+c.path)
	}
	sort.Strings(got)
	wantRoutes(t, got, "POST a", "DELETE b", "PUT c")
}
