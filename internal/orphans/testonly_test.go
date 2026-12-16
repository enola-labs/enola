package orphans

import (
	"strings"
	"testing"
)

// A symbol only test code reaches is not dead (something calls it) and not used
// (the application never does). It is its own class, and each way test use can
// reach the index has to land on the test side.
func TestTestOnlyClassification(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"Orders::Cleanup","file":"app/orders/cleanup.rb","props":{"symbol_kind":"class"}}
{"kind":"symbol","name":"Orders::Cleanup.run","file":"app/orders/cleanup.rb","props":{"symbol_kind":"method"},"relations":[{"kind":"calls","target":"Orders::Archive.store"}]}
{"kind":"symbol","name":"Orders::Archive","file":"app/orders/archive.rb","props":{"symbol_kind":"class"}}
{"kind":"symbol","name":"Orders::Archive.store","file":"app/orders/archive.rb","props":{"symbol_kind":"method"}}
{"kind":"symbol","name":"Orders::Report","file":"app/orders/report.rb","props":{"symbol_kind":"class"}}
{"kind":"symbol","name":"Orders::Report.build","file":"app/orders/report.rb","props":{"symbol_kind":"method"}}
{"kind":"symbol","name":"orders.format_total","file":"orders/totals.py","props":{"symbol_kind":"function"}}
{"kind":"symbol","name":"orders.unused","file":"orders/totals.py","props":{"symbol_kind":"function"}}
{"kind":"symbol","name":"tests/test_totals.check","file":"tests/test_totals.py","props":{"symbol_kind":"function"},"relations":[{"kind":"calls","target":"orders.format_total"}]}
{"kind":"symbol","name":"Billing::Job.perform","file":"app/billing/job.rb","props":{"symbol_kind":"method"},"relations":[{"kind":"calls","target":"Orders::Report.build"}]}
{"kind":"test_ref","name":"spec/orders/cleanup_spec.rb","file":"spec/orders/cleanup_spec.rb","relations":[{"kind":"calls","target":"Orders::Cleanup.run"}]}
{"kind":"test_ref","name":"spec/orders/report_spec.rb","file":"spec/orders/report_spec.rb","relations":[{"kind":"calls","target":"Orders::Report.build"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))

	cases := []struct {
		name  string
		class string // "" means not reported
	}{
		{"Orders::Cleanup.run", classTestOnly}, // only a spec calls it
		{"Orders::Cleanup", classTestOnly},     // its only member's use is test use
		{"Orders::Archive.store", ""},          // called by Cleanup.run, a production symbol
		{"Orders::Report.build", ""},           // a spec and production both call it
		{"Orders::Report", ""},                 // its member is used in production
		{"orders.format_total", classTestOnly}, // called from a symbol declared in a test tree
		{"orders.unused", classIsolated},       // nothing calls it
		{"Billing::Job.perform", classUnreferenced},
	}
	for _, c := range cases {
		o, reported := got[c.name]
		switch {
		case c.class == "" && reported:
			t.Errorf("%s: reported as %s, want not reported", c.name, o.Class)
		case c.class != "" && !reported:
			t.Errorf("%s: not reported, want %s", c.name, c.class)
		case c.class != "" && o.Class != c.class:
			t.Errorf("%s: class %s, want %s", c.name, o.Class, c.class)
		}
	}
	if o := got["Orders::Cleanup.run"]; !strings.Contains(o.Note, "test code") {
		t.Errorf("a test-only finding must say so in its note, got %q", o.Note)
	}
}

func TestTestOnlyModes(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"orders.covered","file":"orders/a.py","props":{"symbol_kind":"function"}}
{"kind":"symbol","name":"orders.dead","file":"orders/a.py","props":{"symbol_kind":"function"}}
{"kind":"test_ref","name":"tests/test_a.py","relations":[{"kind":"calls","target":"orders.covered"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	cases := []struct {
		opts options
		want []string
	}{
		{options{Mode: "both", Visibility: "all"}, []string{"orders.covered", "orders.dead"}},
		{options{Mode: modeTestOnly, Visibility: "all"}, []string{"orders.covered"}},
		{options{Mode: classIsolated, Visibility: "all"}, []string{"orders.dead"}},
		{options{Mode: classUnreferenced, Visibility: "all"}, nil},
		{options{Mode: "both", Visibility: "all", deadOnly: true}, []string{"orders.dead"}},
	}
	for _, c := range cases {
		got := classify(syms, refs, c.opts)
		sortOrphans(got)
		var names []string
		for _, o := range got {
			names = append(names, o.Name)
		}
		if strings.Join(names, ",") != strings.Join(c.want, ",") {
			t.Errorf("mode=%s deadOnly=%v: got %v, want %v", c.opts.Mode, c.opts.deadOnly, names, c.want)
		}
	}

	sum := summarize(classify(syms, refs, options{Mode: "both", Visibility: "all"}), 2, 2, "both")
	if sum.TestOnly != 1 || sum.Isolated != 1 || sum.Unreferenced != 0 {
		t.Errorf("summary split: %+v", sum)
	}
}

// The dead-code explainer reports test-only symbols, but as a different finding:
// labelled, below the dead ones in confidence, and after them in the budget.
func TestExplainerLabelsTestOnly(t *testing.T) {
	insights := orphansToInsights([]Orphan{
		{Name: "orders.covered", Kind: "function", Class: classTestOnly, Confidence: confHigh, File: "orders/a.py"},
		{Name: "orders.dead", Kind: "function", Class: classIsolated, Confidence: confMedium, File: "orders/a.py"},
	})
	if len(insights) != 2 {
		t.Fatalf("got %d insights, want 2", len(insights))
	}
	if !strings.HasPrefix(insights[0].Title, "Dead code candidate") {
		t.Errorf("dead code must rank first, got %q", insights[0].Title)
	}
	testOnly := insights[1]
	if !strings.HasPrefix(testOnly.Title, "Test-only code candidate") {
		t.Errorf("test-only finding not labelled: %q", testOnly.Title)
	}
	if testOnly.Confidence >= insights[0].Confidence {
		t.Errorf("test-only confidence %.2f must sit below dead code's %.2f", testOnly.Confidence, insights[0].Confidence)
	}
}

func TestReferencedInProductionIgnoresTestsAndSelf(t *testing.T) {
	cases := []struct {
		name string
		add  func(r refIndex)
		prod bool
		any  bool
	}{
		{"test only", func(r refIndex) { r.addTest("x", "spec/x_spec.rb") }, false, true},
		{"self only", func(r refIndex) { r.add("x", "x") }, false, false},
		{"self and a test", func(r refIndex) { r.add("x", "x"); r.addTest("x", "spec/x_spec.rb") }, false, true},
		{"production", func(r refIndex) { r.addTest("x", "spec/x_spec.rb"); r.add("x", "Other.y") }, true, true},
	}
	for _, c := range cases {
		r := make(refIndex)
		c.add(r)
		if got := r["x"].referencedInProduction("x"); got != c.prod {
			t.Errorf("%s: referencedInProduction=%v, want %v", c.name, got, c.prod)
		}
		if got := r["x"].referenced("x"); got != c.any {
			t.Errorf("%s: referenced=%v, want %v", c.name, got, c.any)
		}
	}
}

// A symbol a framework invokes (a routed action, a registry contract) is an entry
// point however its references read, and so is a class entered through one of its
// own members: neither is dead or test-only because only specs name it.
func TestFrameworkRootsAreEntryPoints(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"Shop::OrdersController","file":"app/controllers/shop/orders_controller.rb","props":{"symbol_kind":"class"}}
{"kind":"symbol","name":"Shop::OrdersController#index","file":"app/controllers/shop/orders_controller.rb","props":{"symbol_kind":"method","root":"route"}}
{"kind":"symbol","name":"Orders::Purge","file":"app/orders/purge.rb","props":{"symbol_kind":"class"}}
{"kind":"symbol","name":"Orders::Purge.run","file":"app/orders/purge.rb","props":{"symbol_kind":"function","root":"registry"}}
{"kind":"symbol","name":"Orders::Unrouted","file":"app/orders/unrouted.rb","props":{"symbol_kind":"class"}}
{"kind":"test_ref","name":"spec/shop/orders_controller_spec.rb","file":"spec/shop/orders_controller_spec.rb","relations":[{"kind":"calls","target":"Shop::OrdersController"}]}
{"kind":"test_ref","name":"spec/orders/purge_spec.rb","file":"spec/orders/purge_spec.rb","relations":[{"kind":"calls","target":"Orders::Purge.run"}]}
{"kind":"test_ref","name":"spec/orders/unrouted_spec.rb","file":"spec/orders/unrouted_spec.rb","relations":[{"kind":"calls","target":"Orders::Unrouted"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	for _, name := range []string{"Shop::OrdersController", "Shop::OrdersController#index", "Orders::Purge", "Orders::Purge.run"} {
		if o, reported := got[name]; reported {
			t.Errorf("%s: reported as %s; a framework root is an entry point", name, o.Class)
		}
	}
	if o := got["Orders::Unrouted"]; o.Class != classTestOnly {
		t.Errorf("Orders::Unrouted: class %q, want %s (no root, only a spec)", o.Class, classTestOnly)
	}
	all := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all", IncludeEntrypoints: true}))
	if _, reported := all["Shop::OrdersController#index"]; !reported {
		t.Error("include_entrypoints must still list a rooted symbol")
	}
}

// A published library's exported API is written for the projects that install it,
// so tests being its only in-repo callers is the normal state, not a lead. The
// unexported code inside it, and the same API in an unpublished module, still are.
func TestTestOnlySkipsPublishedLibraryAPI(t *testing.T) {
	jsonl := `{"kind":"module","name":"src/Lib","file":"src/Lib/Lib.csproj","props":{"published":true}}
{"kind":"module","name":"src/Lib/Protocol","file":"src/Lib/Protocol"}
{"kind":"module","name":"src/App","file":"src/App"}
{"kind":"symbol","name":"src/Lib/Protocol.Result","file":"src/Lib/Protocol/Result.cs","props":{"symbol_kind":"class","exported":true},"relations":[{"kind":"declares","target":"src/Lib/Protocol"}]}
{"kind":"symbol","name":"src/Lib/Protocol.helper","file":"src/Lib/Protocol/Result.cs","props":{"symbol_kind":"function","exported":false},"relations":[{"kind":"declares","target":"src/Lib/Protocol"}]}
{"kind":"symbol","name":"src/App.Options","file":"src/App/Options.cs","props":{"symbol_kind":"class","exported":true},"relations":[{"kind":"declares","target":"src/App"}]}
{"kind":"test_ref","name":"tests/LibTests.cs","file":"tests/LibTests.cs","relations":[{"kind":"calls","target":"src/Lib/Protocol.Result"},{"kind":"calls","target":"src/Lib/Protocol.helper"},{"kind":"calls","target":"src/App.Options"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))

	if o, reported := got["src/Lib/Protocol.Result"]; reported {
		t.Errorf("exported API of a published module (found by walking up from a subfolder) reported as %s", o.Class)
	}
	if got["src/Lib/Protocol.helper"].Class != classTestOnly {
		t.Errorf("unexported code in a published module: want %s, got %+v", classTestOnly, got["src/Lib/Protocol.helper"])
	}
	if got["src/App.Options"].Class != classTestOnly {
		t.Errorf("exported code in an unpublished module: want %s, got %+v", classTestOnly, got["src/App.Options"])
	}
}

// A Go package is published or not by itself: every one has a module fact of its own,
// and the packages below a published one that its internal/ directories hide are not.
func TestTestOnlyGoInternalIsNotPublished(t *testing.T) {
	jsonl := `{"kind":"module","name":"acme.dev/lib","file":".","props":{"language":"go","published":true}}
{"kind":"module","name":"acme.dev/lib/internal/x","file":"internal/x","props":{"language":"go"}}
{"kind":"symbol","name":"acme.dev/lib.Do","file":"lib.go","props":{"symbol_kind":"function","exported":true,"language":"go"},"relations":[{"kind":"declares","target":"acme.dev/lib"}]}
{"kind":"symbol","name":"acme.dev/lib/internal/x.Hidden","file":"internal/x/x.go","props":{"symbol_kind":"function","exported":true,"language":"go"},"relations":[{"kind":"declares","target":"acme.dev/lib/internal/x"}]}
{"kind":"test_ref","name":"lib_test.go","file":"lib_test.go","relations":[{"kind":"calls","target":"acme.dev/lib.Do"},{"kind":"calls","target":"acme.dev/lib/internal/x.Hidden"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if o, reported := got["acme.dev/lib.Do"]; reported {
		t.Errorf("exported API of a published package reported as %s", o.Class)
	}
	if got["acme.dev/lib/internal/x.Hidden"].Class != classTestOnly {
		t.Errorf("exported code under internal/: want %s, got %+v", classTestOnly, got["acme.dev/lib/internal/x.Hidden"])
	}
}

// A generator's templates are copied into applications and never run where they
// live, so they are not orphans; a templates/ directory elsewhere is ordinary code.
func TestGeneratorTemplatesAreNotOrphans(t *testing.T) {
	for p, want := range map[string]bool{
		"lib/generators/templates/controllers/sessions_controller.rb": true,
		"lib/generators/devise/templates/devise.rb":                   true,
		"app/views/templates/mailer.rb":                               false,
		"lib/generators/devise/devise_generator.rb":                   false,
	} {
		if got := isFrameworkLoadedPath(p); got != want {
			t.Errorf("isFrameworkLoadedPath(%q) = %v, want %v", p, got, want)
		}
	}
}

// A directory named with Tests inside a .NET project is that project's own code; a project
// directory so named, one the build says is a test project and a project of shared test
// infrastructure hold tests.
func TestTestsDirectoryInsideAProjectIsItsSource(t *testing.T) {
	jsonl := `{"kind":"module","name":"tools/Monitor/src","file":"tools/Monitor/src/Monitor.csproj","props":{"msbuild":true,"language":"csharp"}}
{"kind":"module","name":"src/Viewer.Test.Common","file":"src/Viewer.Test.Common/V.csproj","props":{"msbuild":true,"language":"csharp"}}
{"kind":"module","name":"src/UnitTests","file":"src/UnitTests/U.csproj","props":{"msbuild":true,"language":"csharp"}}
{"kind":"symbol","name":"core/Helpers.Parse","file":"core/Helpers/Parse.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"core/Helpers"}]}
{"kind":"symbol","name":"core/Helpers.Shared","file":"core/Helpers/Shared.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"core/Helpers"}]}
{"kind":"symbol","name":"core/Helpers.Unit","file":"core/Helpers/Unit.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"core/Helpers"}]}
{"kind":"symbol","name":"tools/Monitor/src/Commands/WebTests.Create","file":"tools/Monitor/src/Commands/WebTests/Create.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"tools/Monitor/src/Commands/WebTests"},{"kind":"instantiates","target":"core/Helpers.Parse"}]}
{"kind":"symbol","name":"src/Viewer.Test.Common/RerenderTests.Case","file":"src/Viewer.Test.Common/RerenderTests/Case.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"src/Viewer.Test.Common/RerenderTests"},{"kind":"instantiates","target":"core/Helpers.Shared"}]}
{"kind":"symbol","name":"src/UnitTests.Case","file":"src/UnitTests/Case.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"src/UnitTests"},{"kind":"instantiates","target":"core/Helpers.Unit"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))

	if o, ok := got["core/Helpers.Parse"]; ok {
		t.Errorf("used by a command of a production project, reported as %s", o.Class)
	}
	if _, ok := got["tools/Monitor/src/Commands/WebTests.Create"]; !ok {
		t.Error("an unreferenced command is not a candidate: its directory read as tests")
	}
	for _, name := range []string{"core/Helpers.Shared", "core/Helpers.Unit"} {
		if o := got[name]; o.Class != classTestOnly {
			t.Errorf("%s: class %q, want %s", name, o.Class, classTestOnly)
		}
	}
	for _, name := range []string{"src/Viewer.Test.Common/RerenderTests.Case", "src/UnitTests.Case"} {
		if o, ok := got[name]; ok {
			t.Errorf("test code %s reported as %s", name, o.Class)
		}
	}
}

// A C# property is matched by its bare name, so a test reading `args.Reason` says nothing
// about a type whose Reason is one of several. A name only one type has still does.
func TestSharedPropertyNameIsNoTestUseOfAType(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"src/Omnibar.ChangedArgs","file":"src/Omnibar/ChangedArgs.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"src/Omnibar"}]}
{"kind":"symbol","name":"src/Omnibar.ChangedArgs.Reason","file":"src/Omnibar/ChangedArgs.cs","props":{"symbol_kind":"variable","language":"csharp"},"relations":[{"kind":"declares","target":"src/Omnibar"}]}
{"kind":"symbol","name":"src/Omnibar.Bar.Raise","file":"src/Omnibar/Bar.cs","props":{"symbol_kind":"method","language":"csharp"},"relations":[{"kind":"declares","target":"src/Omnibar"},{"kind":"instantiates","target":"src/Omnibar.ChangedArgs"}]}
{"kind":"symbol","name":"src/Data.SearchArgs","file":"src/Data/SearchArgs.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"src/Data"}]}
{"kind":"symbol","name":"src/Data.SearchArgs.Reason","file":"src/Data/SearchArgs.cs","props":{"symbol_kind":"variable","language":"csharp"},"relations":[{"kind":"declares","target":"src/Data"}]}
{"kind":"symbol","name":"src/Data.Limits","file":"src/Data/Limits.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"src/Data"}]}
{"kind":"symbol","name":"src/Data.Limits.Ceiling","file":"src/Data/Limits.cs","props":{"symbol_kind":"variable","language":"csharp"},"relations":[{"kind":"declares","target":"src/Data"}]}
{"kind":"test_ref","name":"tests/BarTests.cs","file":"tests/BarTests.cs","relations":[{"kind":"calls","target":"args.Reason"},{"kind":"calls","target":"limits.Ceiling"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))

	if o := got["src/Data.SearchArgs"]; o.Class != classIsolated {
		t.Errorf("a class nothing names: class %q, want %s", o.Class, classIsolated)
	}
	if o, ok := got["src/Omnibar.ChangedArgs"]; ok {
		t.Errorf("a class production constructs is reported as %s", o.Class)
	}
	if o := got["src/Data.Limits"]; o.Class != classTestOnly {
		t.Errorf("a class whose own property a test reads: class %q, want %s", o.Class, classTestOnly)
	}
}

// A test's short reference stays in its language family: a TypeScript test's local
// `event` is no test use of a PHP function `event`, which stays unreferenced, while a
// PHP test calling a PHP helper still makes it test-only, and a Swift test still
// reaches a C function, a language with no family.
func TestTestReferenceShortNameStaysInItsFamily(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"event","file":"core/src/helpers.php","props":{"symbol_kind":"function","language":"php"},"relations":[{"kind":"declares","target":"core/src"}]}
{"kind":"symbol","name":"resolve","file":"core/src/helpers.php","props":{"symbol_kind":"function","language":"php"},"relations":[{"kind":"declares","target":"core/src"}]}
{"kind":"symbol","name":"lib.c_hash","file":"lib/hash.c","props":{"symbol_kind":"function","language":"c"},"relations":[{"kind":"declares","target":"lib"}]}
{"kind":"test_ref","name":"js/tests/states/Deck.test.ts","file":"js/tests/states/Deck.test.ts","props":{"language":"typescript"},"relations":[{"kind":"calls","target":"js/tests/states.event"}]}
{"kind":"test_ref","name":"tests/HelpersTest.php","file":"tests/HelpersTest.php","props":{"language":"php"},"relations":[{"kind":"calls","target":"resolve"}]}
{"kind":"test_ref","name":"Tests/HashTests.swift","file":"Tests/HashTests.swift","props":{"language":"swift"},"relations":[{"kind":"calls","target":"c_hash"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))

	if o := got["event"]; o.Class == classTestOnly {
		t.Errorf("a PHP function a TypeScript test's local shares a name with: class %q, want not %s", o.Class, classTestOnly)
	}
	if o := got["resolve"]; o.Class != classTestOnly {
		t.Errorf("a PHP helper a PHP test calls: class %q, want %s", o.Class, classTestOnly)
	}
	if o := got["lib.c_hash"]; o.Class != classTestOnly {
		t.Errorf("a C function a Swift test calls: class %q, want %s", o.Class, classTestOnly)
	}
}

// The shared-property rule holds for a test reference that names its language: a C#
// test reading `args.Reason` is still no use of a type whose Reason is one of several.
func TestSharedPropertyNameIsNoTestUseOfATypeFromAScopedTest(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"src/Omnibar.ChangedArgs","file":"src/Omnibar/ChangedArgs.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"src/Omnibar"}]}
{"kind":"symbol","name":"src/Omnibar.ChangedArgs.Reason","file":"src/Omnibar/ChangedArgs.cs","props":{"symbol_kind":"variable","language":"csharp"},"relations":[{"kind":"declares","target":"src/Omnibar"}]}
{"kind":"symbol","name":"src/Omnibar.Bar.Raise","file":"src/Omnibar/Bar.cs","props":{"symbol_kind":"method","language":"csharp"},"relations":[{"kind":"declares","target":"src/Omnibar"},{"kind":"instantiates","target":"src/Omnibar.ChangedArgs"}]}
{"kind":"symbol","name":"src/Data.SearchArgs","file":"src/Data/SearchArgs.cs","props":{"symbol_kind":"class","language":"csharp"},"relations":[{"kind":"declares","target":"src/Data"}]}
{"kind":"symbol","name":"src/Data.SearchArgs.Reason","file":"src/Data/SearchArgs.cs","props":{"symbol_kind":"variable","language":"csharp"},"relations":[{"kind":"declares","target":"src/Data"}]}
{"kind":"test_ref","name":"tests/BarTests.cs","file":"tests/BarTests.cs","props":{"language":"csharp"},"relations":[{"kind":"calls","target":"args.Reason"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if o := got["src/Data.SearchArgs"]; o.Class != classIsolated {
		t.Errorf("a class nothing names: class %q, want %s", o.Class, classIsolated)
	}
}

// A JVM package is published or not by itself, as a Go package is: each has a module
// fact, and an internal or impl package below a published one is left unmarked by the
// extractor, so walking up to its published parent would publish it again.
func TestTestOnlyJVMInternalIsNotPublished(t *testing.T) {
	jsonl := `{"kind":"module","name":"core/src/main/kotlin/acme","file":"core/src/main/kotlin/acme","props":{"language":"kotlin","published":true}}
{"kind":"module","name":"core/src/main/kotlin/acme/internal","file":"core/src/main/kotlin/acme/internal","props":{"language":"kotlin"}}
{"kind":"symbol","name":"core/src/main/kotlin/acme.Client","file":"core/src/main/kotlin/acme/Client.kt","props":{"symbol_kind":"class","exported":true,"language":"kotlin"},"relations":[{"kind":"declares","target":"core/src/main/kotlin/acme"}]}
{"kind":"symbol","name":"core/src/main/kotlin/acme/internal.accessor","file":"core/src/main/kotlin/acme/internal/internal.kt","props":{"symbol_kind":"function","exported":true,"language":"kotlin"},"relations":[{"kind":"declares","target":"core/src/main/kotlin/acme/internal"}]}
{"kind":"test_ref","name":"core/src/test/kotlin/acme/ClientTest.kt","file":"core/src/test/kotlin/acme/ClientTest.kt","props":{"language":"kotlin"},"relations":[{"kind":"calls","target":"core/src/main/kotlin/acme.Client"},{"kind":"calls","target":"core/src/main/kotlin/acme/internal.accessor"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if o, reported := got["core/src/main/kotlin/acme.Client"]; reported {
		t.Errorf("exported API of a published package reported as %s", o.Class)
	}
	if got["core/src/main/kotlin/acme/internal.accessor"].Class != classTestOnly {
		t.Errorf("exported code in an internal package: want %s, got %+v", classTestOnly, got["core/src/main/kotlin/acme/internal.accessor"])
	}
}

// A private member can be named from its own file only. A test calling something else
// by the same short name (its own `logger`, a builder's `logger(...)`) is no use of it,
// and must not make its class test-only.
func TestPrivateMemberUseFromAnotherFileIsNoUseOfItsType(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"lib/src/main/java/x/util.Registry","file":"lib/src/main/java/x/util/Registry.java","props":{"symbol_kind":"class","exported":true,"language":"java"},"relations":[{"kind":"declares","target":"lib/src/main/java/x/util"}]}
{"kind":"symbol","name":"lib/src/main/java/x/util.Registry.logger","file":"lib/src/main/java/x/util/Registry.java","props":{"symbol_kind":"constant","exported":false,"private":true,"language":"java"},"relations":[{"kind":"declares","target":"lib/src/main/java/x/util"}]}
{"kind":"symbol","name":"lib/src/main/java/x/util.Registry.register","file":"lib/src/main/java/x/util/Registry.java","props":{"symbol_kind":"method","exported":true,"language":"java"},"relations":[{"kind":"declares","target":"lib/src/main/java/x/util"},{"kind":"calls","target":"lib/src/main/java/x/util.Registry.logger"}]}
{"kind":"symbol","name":"lib/src/main/java/x/util.Clock","file":"lib/src/main/java/x/util/Clock.java","props":{"symbol_kind":"class","exported":true,"language":"java"},"relations":[{"kind":"declares","target":"lib/src/main/java/x/util"}]}
{"kind":"symbol","name":"lib/src/main/java/x/util.Clock.now","file":"lib/src/main/java/x/util/Clock.java","props":{"symbol_kind":"method","exported":true,"language":"java"},"relations":[{"kind":"declares","target":"lib/src/main/java/x/util"}]}
{"kind":"test_ref","name":"app/src/test/java/y/BuilderTest.java","file":"app/src/test/java/y/BuilderTest.java","props":{"language":"java"},"relations":[{"kind":"calls","target":"logger"},{"kind":"calls","target":"now"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if o := got["lib/src/main/java/x/util.Registry"]; o.Class == classTestOnly {
		t.Errorf("a private member's name in another file made its class test-only: %+v", o)
	}
	if o := got["lib/src/main/java/x/util.Clock"]; o.Class != classTestOnly {
		t.Errorf("a public member's test use is test use of its class: want %s, got %+v", classTestOnly, o)
	}
}

// A public member only tests call is asked about, not told to go: it is often
// intended API kept and tested on purpose. A non-public one is the likely leftover
// (bughunt 429).
func TestTestOnlyNoteAsksAboutPublicAPI(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"Lib.rotr","file":"lib/bits.rb","props":{"symbol_kind":"method","exported":true}}
{"kind":"symbol","name":"Lib.scratch","file":"lib/bits.rb","props":{"symbol_kind":"method","exported":false}}
{"kind":"test_ref","name":"spec/bits_spec.rb","file":"spec/bits_spec.rb","relations":[{"kind":"calls","target":"Lib.rotr"},{"kind":"calls","target":"Lib.scratch"}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	api, helper := got["Lib.rotr"], got["Lib.scratch"]
	if api.Class != classTestOnly || helper.Class != classTestOnly {
		t.Fatalf("classes %q %q, want test-only both", api.Class, helper.Class)
	}
	if !strings.Contains(api.Note, "intended API") || strings.HasPrefix(api.Note, "referenced only") {
		t.Errorf("public API note %q must ask whether it is intended", api.Note)
	}
	if !strings.Contains(helper.Note, "likely a leftover") {
		t.Errorf("helper note %q must call it a likely leftover", helper.Note)
	}
	if a := testOnlyAction(api); !strings.HasPrefix(a, "Decide whether") {
		t.Errorf("public API action %q", a)
	}
	if a := testOnlyAction(helper); !strings.HasPrefix(a, "Confirm no production caller") {
		t.Errorf("helper action %q", a)
	}
}

// Code the configuration declares test or tooling (code_role) is a test source,
// as a SwiftPM test target is: what only it calls is test-only, and it is never a
// production candidate itself (bughunt 432).
func TestDeclaredRoleCodeIsATestSource(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"core.used","file":"src/core/core.go","props":{"symbol_kind":"function"}}
{"kind":"symbol","name":"core.onlyTooling","file":"src/core/core.go","props":{"symbol_kind":"function"}}
{"kind":"symbol","name":"app.main","file":"cmd/app/main.go","props":{"symbol_kind":"function","framework_registered":true},"relations":[{"kind":"calls","target":"core.used"}]}
{"kind":"symbol","name":"release.run","file":"tools/release/main.go","props":{"symbol_kind":"function","code_role":"tooling"},"relations":[{"kind":"calls","target":"core.onlyTooling"}]}
{"kind":"symbol","name":"release.unused","file":"tools/release/main.go","props":{"symbol_kind":"function","code_role":"tooling"}}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if o, ok := got["core.onlyTooling"]; !ok || o.Class != classTestOnly {
		t.Errorf("core.onlyTooling = %+v (reported %v), want test-only", o, ok)
	}
	for _, name := range []string{"release.run", "release.unused", "core.used"} {
		if o, ok := got[name]; ok {
			t.Errorf("%s reported as %s, want not reported", name, o.Class)
		}
	}
}
