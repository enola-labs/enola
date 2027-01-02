package swiftextractor

import (
	"context"
	"sort"
	"strings"
	"testing"
)

// appSources is a SwiftUI app with a request wrapper called from its view model,
// and no Info.plist or asset catalog on disk.
var appSources = map[string]string{
	"App/ShopApp.swift": `import SwiftUI

@main
struct ShopApp: App {
    var body: some Scene {
        WindowGroup { OrdersView() }
    }
}
`,
	"App/OrdersView.swift": `import SwiftUI

struct OrdersView: View {
    @StateObject var model = OrdersViewModel()
    var body: some View {
        Text("Orders")
    }
}
`,
	"App/OrdersViewModel.swift": `import Foundation

final class OrdersViewModel: ObservableObject {
    @Published var count = 0
    func load(id: String) {
        _ = API.Request(urlPathComponent: "orders/\(id)", method: .delete)
        _ = API.Request(urlPathComponent: "orders")
    }
}
`,
	"App/Request.swift": `import Foundation

enum HTTPMethod: String { case get, post, put, delete }

enum API {
    struct Request {
        var urlPrefixComponent = "api/v1"
        var urlPathComponent: String
        var method: HTTPMethod = .get
    }
}
`,
}

// appGateOutput runs the extractor over appSources plus extra and returns the
// routes and the iOS component roles it records, sorted.
func appGateOutput(t *testing.T, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	var rels []string
	for rel, src := range appSources {
		mustWrite(t, dir, rel, src)
		rels = append(rels, rel)
	}
	for rel, src := range extra {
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
		switch {
		case f.Kind == "route":
			out = append(out, "route "+f.PropString("method")+" "+f.Name)
		case f.PropString("ios_component") != "":
			out = append(out, f.Name+" "+f.PropString("ios_component"))
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// An app is recognized by the application target its project declares, so an app
// whose Info.plist is generated and that has no asset catalog keeps its call-site
// routes and its iOS component roles. A command-line tool target, or no project at
// all, is no app.
func TestAppTargetWithoutIOSMarkers(t *testing.T) {
	app := strings.Join([]string{
		"App.OrdersView swiftui_view",
		"App.OrdersViewModel viewmodel",
		"App.ShopApp swiftui_app",
		"route DELETE api/v1/orders/{}",
		"route GET api/v1/orders",
	}, "\n")
	pbxproj := func(productType string) string {
		return "// !$*UTF8*$!\n{\n\tobjects = {\n\t\tROOT = {\n\t\t\tisa = PBXProject;\n\t\t\ttargets = (\n\t\t\t\tAAAA,\n\t\t\t);\n\t\t};\n" +
			"\t\tAAAA = {\n\t\t\tisa = PBXNativeTarget;\n\t\t\tname = Shop;\n" +
			"\t\t\tproductType = \"" + productType + "\";\n\t\t};\n\t};\n\trootObject = ROOT;\n}\n"
	}
	for name, tc := range map[string]struct {
		extra map[string]string
		want  string
	}{
		"xcodegen app": {map[string]string{
			"project.yml": "name: Shop\ntargets:\n  Shop:\n    type: application\n    platform: iOS\n    sources: [App]\n" +
				"    info:\n      path: App/Info.plist\n      properties:\n        UILaunchScreen: {}\n",
		}, app},
		"xcode project app": {map[string]string{
			"Shop.xcodeproj/project.pbxproj": pbxproj("com.apple.product-type.application"),
		}, app},
		"asset catalog": {map[string]string{
			"App/Assets.xcassets/Contents.json": `{"info":{"author":"xcode","version":1}}`,
		}, app},
		"xcodegen tool": {map[string]string{
			"project.yml": "name: Shop\ntargets:\n  Shop:\n    type: tool\n    platform: macOS\n    sources: [App]\n",
		}, ""},
		"xcode project tool": {map[string]string{
			"Shop.xcodeproj/project.pbxproj": pbxproj("com.apple.product-type.tool"),
		}, ""},
		"no project": {nil, ""},
	} {
		if got := appGateOutput(t, tc.extra); got != tc.want {
			t.Errorf("%s:\n got\n%s\n want\n%s", name, got, tc.want)
		}
	}
}

// An asset catalog at the root of the repository marks an app, as one a level or two
// down does. One deeper than that is not looked for, and without a marker there is no app.
func TestRootAssetCatalogMarksAnIOSApp(t *testing.T) {
	const catalog = `{"info":{"author":"xcode","version":1}}`
	app := strings.Join([]string{
		"App.OrdersView swiftui_view",
		"App.OrdersViewModel viewmodel",
		"App.ShopApp swiftui_app",
		"route DELETE api/v1/orders/{}",
		"route GET api/v1/orders",
	}, "\n")
	for name, tc := range map[string]struct {
		extra map[string]string
		isApp bool
		want  string
	}{
		"root asset catalog":  {map[string]string{"Assets.xcassets/Contents.json": catalog}, true, app},
		"three levels down":   {map[string]string{"App/Shared/UI/Assets.xcassets/Contents.json": catalog}, false, ""},
		"no plist or catalog": {nil, false, ""},
	} {
		dir := t.TempDir()
		for rel, src := range appSources {
			mustWrite(t, dir, rel, src)
		}
		for rel, src := range tc.extra {
			mustWrite(t, dir, rel, src)
		}
		if got := detectiOSProject(dir); got != tc.isApp {
			t.Errorf("%s: detectiOSProject = %v, want %v", name, got, tc.isApp)
		}
		if got := appGateOutput(t, tc.extra); got != tc.want {
			t.Errorf("%s:\n got\n%s\n want\n%s", name, got, tc.want)
		}
	}
}
