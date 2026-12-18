package swiftextractor

import (
	"context"
	"sort"
	"strings"
	"testing"
)

const prefixProtocolSrc = `protocol APIEndpoint {
    var urlPrefixComponent: String { get }
    var urlPathComponent: String { get }
    var method: HTTPMethod { get }
}

extension APIEndpoint {
    var urlPrefixComponent: String { "api/v1" }
}
`

const prefixEndpointSrc = `enum CartEndpoint: APIEndpoint {
    case get
    case add
}

extension CartEndpoint {
    var urlPathComponent: String {
        switch self {
        case .get: return "cart"
        case .add: return "cart/items"
        }
    }
    var method: HTTPMethod {
        switch self {
        case .get: return .get
        case .add: return .post
        }
    }
}
`

// extractRoutes runs the extractor over files written into a fresh repository and
// returns "METHOD path" for every route, sorted.
func extractRoutes(t *testing.T, files map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	var rels []string
	for rel, src := range files {
		mustWrite(t, dir, rel, src)
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	ff, err := New().Extract(context.Background(), dir, rels)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range ff {
		if f.Kind == "route" {
			out = append(out, f.PropString("method")+" "+f.Name)
		}
	}
	sort.Strings(out)
	return out
}

// The protocol extension's default prefix reaches the endpoint routes whatever the
// repository looks like: an app with a generated Info.plist and no asset catalog
// (XcodeGen, an Xcode project, a SwiftUI @main app) and a plain Swift package alike.
// The protocol requirement is the evidence for the prefix, not an iOS marker on disk.
func TestDefaultPrefixWithoutIOSMarkers(t *testing.T) {
	want := "GET api/v1/cart|POST api/v1/cart/items"
	layouts := map[string]map[string]string{
		"xcodegen app": {
			"project.yml": "name: Shop\ntargets:\n  Shop:\n    type: application\n    platform: iOS\n    sources: [Shop]\n" +
				"    settings:\n      base:\n        GENERATE_INFOPLIST_FILE: YES\n",
		},
		"xcode project app": {
			"Shop.xcodeproj/project.pbxproj": "// !$*UTF8*$!\n{\n\tobjects = {\n\t\tAAAA = {\n\t\t\tisa = PBXNativeTarget;\n\t\t\tname = Shop;\n" +
				"\t\t\tproductType = \"com.apple.product-type.application\";\n\t\t};\n\t};\n}\n",
		},
		"swiftui app": {
			"Shop/App/ShopApp.swift": "import SwiftUI\n\n@main\nstruct ShopApp: App {\n    var body: some Scene { WindowGroup { Text(\"x\") } }\n}\n",
		},
		"swift package": {
			"Package.swift": "// swift-tools-version:5.9\nimport PackageDescription\n\nlet package = Package(name: \"Shop\", targets: [.target(name: \"Shop\")])\n",
		},
	}
	for name, extra := range layouts {
		files := map[string]string{
			"Shop/Networking/APIEndpoint.swift":  prefixProtocolSrc,
			"Shop/Networking/CartEndpoint.swift": prefixEndpointSrc,
		}
		if name == "swift package" {
			files = map[string]string{
				"Sources/Shop/APIEndpoint.swift":  prefixProtocolSrc,
				"Sources/Shop/CartEndpoint.swift": prefixEndpointSrc,
			}
		}
		for rel, src := range extra {
			files[rel] = src
		}
		if got := strings.Join(extractRoutes(t, files), "|"); got != want {
			t.Errorf("%s: routes %q, want %q", name, got, want)
		}
	}
}

// Without a protocol declaring the prefix requirement there is no default prefix.
func TestDefaultPrefixNeedsTheProtocol(t *testing.T) {
	got := extractRoutes(t, map[string]string{
		"Sources/Shop/CartEndpoint.swift": prefixEndpointSrc,
		"Sources/Shop/Other.swift":        "struct Widget {\n    var urlPrefixComponent: String { \"core/v3\" }\n}\n",
	})
	if strings.Join(got, "|") != "GET cart|POST cart/items" {
		t.Errorf("routes %q, want no prefix", got)
	}
}
