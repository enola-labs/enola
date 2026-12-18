package swiftextractor

import (
	"sort"
	"strings"
	"testing"
)

// typeRoutes returns "METHOD path" for every endpoint route a Swift file yields,
// sorted.
func typeRoutes(t *testing.T, src, defaultPrefix string) []string {
	t.Helper()
	var out []string
	for _, f := range extractEndpointFacts([]byte(src), "Sources/Net/Endpoints.swift", "Sources/Net", defaultPrefix) {
		out = append(out, f.PropString("method")+" "+f.Name)
	}
	sort.Strings(out)
	return out
}

func wantTypeRoutes(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("routes:\n got  %q\n want %q", got, want)
	}
}

// endpointEnum writes one endpoint enum and an extension holding its path and
// method switches, one clause per line.
func endpointEnum(name string, cases ...[3]string) string {
	var b strings.Builder
	b.WriteString("enum " + name + ": APIEndpoint {\n")
	for _, c := range cases {
		b.WriteString("    case " + c[0] + "\n")
	}
	b.WriteString("}\n\nextension " + name + " {\n    var urlPathComponent: String {\n        switch self {\n")
	for _, c := range cases {
		b.WriteString("        case ." + c[0] + ": return \"" + c[1] + "\"\n")
	}
	b.WriteString("        }\n    }\n    var method: HTTPMethod {\n        switch self {\n")
	for _, c := range cases {
		b.WriteString("        case ." + c[0] + ": return ." + c[2] + "\n")
	}
	b.WriteString("        }\n    }\n}\n\n")
	return b.String()
}

// Two endpoint enums in one file, each with its own extension: both are read.
func TestExtractEndpointFacts_TwoTypesInOneFile(t *testing.T) {
	src := endpointEnum("CatalogEndpoint", [3]string{"list", "products", "get"}, [3]string{"product", "products/\\(id)", "get"}) +
		endpointEnum("CartEndpoint", [3]string{"get", "cart", "get"}, [3]string{"add", "cart/items", "post"})
	wantTypeRoutes(t, typeRoutes(t, src, "api/v1"),
		"GET api/v1/products", "GET api/v1/products/{}", "GET api/v1/cart", "POST api/v1/cart/items")
}

// Five endpoint enums in one file, the way a networking layer keeps them together.
func TestExtractEndpointFacts_FiveTypesInOneFile(t *testing.T) {
	src := "import Foundation\n\n" +
		endpointEnum("AuthEndpoint", [3]string{"login", "auth/login", "post"}) +
		endpointEnum("CatalogEndpoint", [3]string{"list", "products", "get"}, [3]string{"product", "products/\\(id)", "get"}) +
		endpointEnum("CartEndpoint", [3]string{"get", "cart", "get"}, [3]string{"add", "cart/items", "post"}, [3]string{"remove", "cart/items/\\(itemId)", "delete"}) +
		endpointEnum("OrdersEndpoint", [3]string{"list", "orders", "get"}, [3]string{"place", "orders", "post"}, [3]string{"order", "orders/\\(id)", "get"}) +
		endpointEnum("AccountEndpoint", [3]string{"get", "account", "get"}, [3]string{"registerDevice", "devices", "post"})
	wantTypeRoutes(t, typeRoutes(t, src, "api/v1"),
		"POST api/v1/auth/login",
		"GET api/v1/products", "GET api/v1/products/{}",
		"GET api/v1/cart", "POST api/v1/cart/items", "DELETE api/v1/cart/items/{}",
		"GET api/v1/orders", "POST api/v1/orders", "GET api/v1/orders/{}",
		"GET api/v1/account", "POST api/v1/devices")
}

// A type that writes its method before its path, after another type: each path is
// paired with its own type's verbs, not with the first method in the file.
func TestExtractEndpointFacts_MethodBeforePath(t *testing.T) {
	src := `enum UploadEndpoint: APIEndpoint {
    case put
    var method: HTTPMethod {
        switch self {
        case .put: return .put
        }
    }
    var urlPathComponent: String {
        switch self {
        case .put: return "uploads"
        }
    }
}

enum FeedEndpoint: APIEndpoint {
    case list
    var method: HTTPMethod {
        switch self {
        case .list: return .get
        }
    }
    var urlPathComponent: String {
        switch self {
        case .list: return "feed"
        }
    }
}
`
	wantTypeRoutes(t, typeRoutes(t, src, ""), "PUT uploads", "GET feed")
}

// A path in one type and a method in another are never paired: neither type is an
// endpoint.
func TestExtractEndpointFacts_NoPairingAcrossTypes(t *testing.T) {
	src := `struct Paths {
    var path: String {
        switch self {
        case .home: return "home"
        }
    }
}

struct Verbs {
    var method: HTTPMethod {
        switch self {
        case .home: return .post
        }
    }
}
`
	wantTypeRoutes(t, typeRoutes(t, src, ""))
}

// Endpoint types nested in one namespace enum are read one by one, each with its own
// prefix.
func TestExtractEndpointFacts_NestedTypes(t *testing.T) {
	src := `enum API {
    enum Users: APIEndpoint {
        case me
        var urlPrefixComponent: String { "v3" }
        var urlPathComponent: String {
            switch self {
            case .me: return "users/me"
            }
        }
        var method: HTTPMethod {
            switch self {
            case .me: return .get
            }
        }
    }
    enum Posts: APIEndpoint {
        case create
        var urlPathComponent: String {
            switch self {
            case .create: return "posts"
            }
        }
        var method: HTTPMethod {
            switch self {
            case .create: return .post
            }
        }
    }
}
`
	wantTypeRoutes(t, typeRoutes(t, src, "v2"), "GET v3/users/me", "POST v2/posts")
}

// The protocol, its default prefix and the endpoint type in one file: the
// protocol's requirements are not the endpoint's properties.
func TestExtractEndpointFacts_ProtocolInSameFile(t *testing.T) {
	src := `protocol APIEndpoint {
    var urlPrefixComponent: String { get }
    var urlPathComponent: String { get }
    var method: HTTPMethod { get }
}

extension APIEndpoint {
    var urlPrefixComponent: String { "v2" }
}

enum ReportsEndpoint: APIEndpoint {
    case list
    case send([String: Any])
}

extension ReportsEndpoint {
    var urlPathComponent: String {
        switch self {
        case .list: return "reports.json"
        case .send: return "reports.json"
        }
    }
    var method: HTTPMethod {
        switch self {
        case .list: return .get
        case .send: return .post
        }
    }
}
`
	wantTypeRoutes(t, typeRoutes(t, src, "v2"), "GET v2/reports.json", "POST v2/reports.json")
}

// An extension in a file of its own, its enum declared elsewhere, reads as before,
// and each route sits on its own type's path property.
func TestExtractEndpointFacts_ExtensionInOwnFileAndLines(t *testing.T) {
	src := `import Foundation

extension CartEndpoint {
    var urlPathComponent: String {
        switch self {
        case .get: return "cart"
        }
    }
    var method: HTTPMethod {
        switch self {
        case .get: return .get
        }
    }
}
`
	ff := extractEndpointFacts([]byte(src), "Sources/Net/Cart.swift", "Sources/Net", "api/v1")
	if len(ff) != 1 || ff[0].Name != "api/v1/cart" || ff[0].Line != 4 {
		t.Fatalf("own-file extension: %+v", ff)
	}

	two := endpointEnum("AEndpoint", [3]string{"a", "a", "get"}) + endpointEnum("BEndpoint", [3]string{"b", "b", "get"})
	lines := map[string]int{}
	for _, f := range extractEndpointFacts([]byte(two), "Sources/Net/E.swift", "Sources/Net", "") {
		lines[f.Name] = f.Line
	}
	// AEndpoint's urlPathComponent is on line 6; BEndpoint's is 17 lines further.
	if lines["a"] != 6 || lines["b"] != 23 {
		t.Errorf("route lines: got %v, want a=6 b=23", lines)
	}
}
