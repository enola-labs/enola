package swiftextractor

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// endpointRoutes returns "METHOD path" for every route fact, sorted.
func endpointRoutes(ff []routeFact) []string {
	var out []string
	for _, f := range ff {
		out = append(out, f.method+" "+f.name)
	}
	sort.Strings(out)
	return out
}

type routeFact struct{ method, name string }

func routesOf(t *testing.T, src string, defaultPrefix string) []string {
	t.Helper()
	var rf []routeFact
	for _, f := range extractEndpointFacts([]byte(src), "Sources/Core/Endpoints.swift", "Sources/Core", defaultPrefix) {
		rf = append(rf, routeFact{f.PropString("method"), f.Name})
	}
	return endpointRoutes(rf)
}

func wantRoutes(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("routes:\n got  %q\n want %q", got, want)
	}
}

// A switch whose clauses share one line, separated by `;`, maps every clause.
func TestSwitchReturns_OneLineClauses(t *testing.T) {
	got := switchReturns(`
        switch self { case .list: return "reports.json"; case .send: return "send.json" }
    `, swiftReturnString)
	if got["list"] != "reports.json" || got["send"] != "send.json" || len(got) != 2 {
		t.Errorf("one-line clauses: got %q", got)
	}
	got = switchReturns(`switch self { case .login: return .post }`, swiftReturnEnumCase)
	if got["login"] != "post" || len(got) != 1 {
		t.Errorf("one-line single clause: got %q", got)
	}
}

// Grouped labels and a `default:` on one line, each in its own clause.
func TestSwitchReturns_OneLineGroupedAndDefault(t *testing.T) {
	got := switchReturns(`switch self { case .list, .product: return .get; case .add: return .post; default: return .delete }`, swiftReturnEnumCase)
	want := map[string]string{"list": "get", "product": "get", "add": "post", swiftDefaultLabel: "delete"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("label %q: got %q, want %q (all %q)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d labels, want %d: %q", len(got), len(want), got)
	}
}

// A brace block inside a clause does not end it, a `case` inside a nested block or
// an `if case` is not a clause of the switch, and a `;` inside a string is text.
func TestSwitchReturns_OneLineNestedBraces(t *testing.T) {
	got := switchReturns(`switch self { case .a(let x): if case .some = x { return "a/x" }; return "a"; case .b: return "b;case .c: x"; case .d: return "d" }`, swiftReturnString)
	want := map[string]string{"a": "a/x", "b": "b;case .c: x", "d": "d"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("label %q: got %q, want %q (all %q)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d labels, want %d: %q", len(got), len(want), got)
	}
}

// One-line and multi-line clauses mixed in one switch.
func TestSwitchReturns_MixedOneAndMultiLine(t *testing.T) {
	got := switchReturns(`
      switch self {
      case .a: return "a"; case .b: return "b"
      case .c,
           .d:
         return "cd"
      case .e: return "e"
      }
    `, swiftReturnString)
	want := map[string]string{"a": "a", "b": "b", "c": "cd", "d": "cd", "e": "e"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("label %q: got %q, want %q (all %q)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d labels, want %d: %q", len(got), len(want), got)
	}
}

// An endpoint enum whose path and method switches are written on one line yields
// one route per case.
func TestExtractEndpointFacts_OneLineSwitches(t *testing.T) {
	src := `extension CatalogEndpoint {
    var urlPathComponent: String {
        switch self { case .list: return "products"; case .product(let id): return "products/\(id)" }
    }
    var method: HTTPMethod {
        switch self { case .list, .product: return .get }
    }
}
`
	wantRoutes(t, routesOf(t, src, "api/v1"), "GET api/v1/products", "GET api/v1/products/{}")

	src = `extension AuthEndpoint {
    var urlPathComponent: String {
        switch self { case .login: return "auth/login" }
    }
    var method: HTTPMethod {
        switch self { case .login: return .post }
    }
}
`
	wantRoutes(t, routesOf(t, src, ""), "POST auth/login")
}

// The example in docs/extraction/swift.md, read from the doc itself, yields the
// routes the doc says it does. The protocol and its extension go in one file and the
// endpoint type in another, as the doc describes them ("in a different declaration").
func TestEndpointDocExample(t *testing.T) {
	block := swiftDocExample(t)
	cut := strings.Index(block, "enum ReportsEndpoint")
	if cut < 0 {
		t.Fatal("doc example has no ReportsEndpoint")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "App/Assets.xcassets/Contents.json", "{}\n")
	mustWrite(t, dir, "Sources/Core/APIEndpoint.swift", block[:cut])
	mustWrite(t, dir, "Sources/Core/ReportsEndpoint.swift", block[cut:])
	ff, err := New().Extract(context.Background(), dir, []string{"Sources/Core/APIEndpoint.swift", "Sources/Core/ReportsEndpoint.swift"})
	if err != nil {
		t.Fatal(err)
	}
	var rf []routeFact
	for _, f := range ff {
		if f.Kind == "route" {
			rf = append(rf, routeFact{f.PropString("method"), f.Name})
		}
	}
	wantRoutes(t, endpointRoutes(rf), "GET v2/reports.json", "POST v2/reports.json")
}

// swiftDocExample returns the first Swift code block of the endpoint-enum section of
// docs/extraction/swift.md.
func swiftDocExample(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "extraction", "swift.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	i := strings.Index(text, "## Routes — endpoint enums with a protocol-extension prefix")
	if i < 0 {
		t.Fatal("swift.md: endpoint-enum section not found")
	}
	text = text[i:]
	start := strings.Index(text, "```swift\n")
	if start < 0 {
		t.Fatal("swift.md: no swift block in the endpoint-enum section")
	}
	text = text[start+len("```swift\n"):]
	end := strings.Index(text, "```")
	if end < 0 {
		t.Fatal("swift.md: unterminated swift block")
	}
	return text[:end]
}

// A switch already written one clause per line passes through unchanged, so every
// multi-line switch reads exactly as before.
func TestSplitSwitchClauses_MultiLineUnchanged(t *testing.T) {
	for _, body := range []string{`
      switch self {
      case .send: return "v2"
      case .list, .sourceType:
         return "public/v1"
      case .alpha, .beta,
           .gamma:
         if flag { return "x" }
         return "y"
      default:
         return "z"
      }
   `, `"core/v3"`, ` return .post `} {
		if got := splitSwitchClauses(body); got != body {
			t.Errorf("multi-line body changed:\n%s\n---\n%s", body, got)
		}
	}
}
