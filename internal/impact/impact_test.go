package impact

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/resolve"
	"github.com/enola-labs/enola/internal/testutil/testpath"
)

func TestCanonicalTarget_FileRefUsesExtensionlessDependencyNode(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindFileRef, Name: "ui/src/api/api.ts", File: "ui/src/api/api.ts"},
		facts.Fact{Kind: facts.KindDependency, Name: "ui/src/page -> ui/src/api/api", Relations: []facts.Relation{
			{Kind: facts.RelImports, Target: "ui/src/api/api"},
		}},
	)
	got, res := canonicalTarget(store, "ui/src/api/api.ts")
	if got != "ui/src/api/api" {
		t.Fatalf("canonical target = %q", got)
	}
	if res == nil || res.Query != "ui/src/api/api.ts" || res.Matched != got {
		t.Fatalf("normalization was not disclosed: %+v", res)
	}
}

func TestCanonicalTarget_GenuineFileRefStaysPut(t *testing.T) {
	store := facts.NewStore()
	store.Add(facts.Fact{Kind: facts.KindFileRef, Name: "ui/src/setup.ts", File: "ui/src/setup.ts"})
	got, res := canonicalTarget(store, "ui/src/setup.ts")
	if got != "ui/src/setup.ts" || res != nil {
		t.Fatalf("got %q, %+v", got, res)
	}
}

func TestPythonFileImpactIncludesImportsAndSymbolCallers(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindFileRef, Name: "app/db.py", File: "app/db.py", Props: map[string]any{"language": "python"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "app/db.load", File: "app/db.py"},
		facts.Fact{Kind: facts.KindFileRef, Name: "app/service.py", File: "app/service.py", Relations: []facts.Relation{{Kind: facts.RelImports, Target: "app/db.py"}}},
		facts.Fact{Kind: facts.KindFileRef, Name: "app/api.py", File: "app/api.py", Relations: []facts.Relation{{Kind: facts.RelImports, Target: "app/service.py"}}},
		facts.Fact{Kind: facts.KindFileRef, Name: "config.yaml", File: "config.yaml", Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "app/db.load"}}},
	)
	s.BuildGraph()
	for _, target := range []string{"app/db.py", testpath.Abs("/work/shop/app/db.py")} {
		r, err := Analyze(resolve.Resolver{Store: s, RepoPath: testpath.Abs("/work/shop")}, Request{Target: target})
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, nodes := range r.ByDepth {
			for _, n := range nodes {
				seen[n.Name] = true
			}
		}
		for _, name := range []string{"app/service.py", "app/api.py", "config.yaml"} {
			if !seen[name] {
				t.Errorf("%s: missing dependent %s: %+v", target, name, r)
			}
		}
	}
}

func TestPythonSymbolQueryDoesNotExpandACollidingFileReference(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "app/db.py", File: "app/db.py", Props: map[string]any{"language": "python", "symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindFileRef, Name: "app/db.py", File: "app/db.py", Props: map[string]any{"language": "python"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "app/db.other", File: "app/db.py", Props: map[string]any{"language": "python", "symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "caller", File: "caller.py", Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "app/db.other"}}},
	)
	s.BuildGraph()
	r, err := Analyze(resolve.Resolver{Store: s}, Request{Target: "kind:symbol app/db.py"})
	if err != nil {
		t.Fatal(err)
	}
	if r.SeedKind == SeedsFile {
		t.Fatal("symbol query expanded into the colliding file")
	}
	for _, nodes := range r.ByDepth {
		for _, n := range nodes {
			if n.Name == "caller" {
				t.Error("included a caller of an unrelated function")
			}
		}
	}
}

func TestPythonFileReferenceRequiresUniqueRepositoryAndFile(t *testing.T) {
	for _, order := range [][]string{{"shop", "ledger"}, {"ledger", "shop"}} {
		s := facts.NewStore()
		for _, repo := range order {
			s.Add(facts.Fact{Kind: facts.KindFileRef, Name: "app/db.py", File: repo + "/app/db.py", Repo: repo, RepoPrefixed: true, Props: map[string]any{"language": "python"}})
		}
		if f, ok := pythonFileReference(s, "app/db.py", ""); ok {
			t.Errorf("unscoped reference chose %s: %+v", f.Repo, f)
		}
		s.Add(facts.Fact{Kind: facts.KindSymbol, Name: "app/db.py", File: "tools/db.py", Repo: "tools"})
		for _, repo := range order {
			f, ok := pythonFileReference(s, "app/db.py", repo)
			if !ok || f.Repo != repo || f.File != repo+"/app/db.py" {
				t.Errorf("scope %s returned %+v, %v", repo, f, ok)
			}
		}
		if f, ok := pythonFileReference(s, "app/db.py", "missing"); ok {
			t.Errorf("missing repository returned %+v", f)
		}
	}
	s := facts.NewStore()
	for _, file := range []string{"one/db.py", "two/db.py"} {
		s.Add(facts.Fact{Kind: facts.KindFileRef, Name: "app/db.py", File: file, Repo: "shop", Props: map[string]any{"language": "python"}})
	}
	if f, ok := pythonFileReference(s, "app/db.py", "shop"); ok {
		t.Errorf("two files under one name returned %+v", f)
	}
}

func fileStore() *facts.Store {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/a.Alpha", Repo: "shop", File: "pkg/a/a.go", Line: 3},
		// Beta calls Alpha from the same file: part of the file, not a dependent of it.
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/a.Beta", Repo: "shop", File: "pkg/a/a.go", Line: 9,
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg/a.Alpha"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/b.UsesAlpha", Repo: "shop", File: "pkg/b/b.go", Line: 4,
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg/a.Alpha"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/c.UsesBeta", Repo: "shop", File: "pkg/c/c.go", Line: 4,
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg/a.Beta"}}},
		facts.Fact{Kind: facts.KindDependency, Name: "pkg/d -> fmt", Repo: "shop", File: "pkg/d/d.go",
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "fmt"}}},
	)
	s.BuildGraph()
	return s
}

// A source file is not a node. Asked about one, the answer is the impact of the
// symbols it declares, taken together, and it says so.
func TestAnalyze_FilePathIsTheSymbolsItDeclares(t *testing.T) {
	root := testpath.Abs("/work/shop")
	r := resolve.Resolver{Store: fileStore(), RepoPath: root}
	for _, target := range []string{"pkg/a/a.go", filepath.Join(root, "pkg/a/a.go")} {
		report, err := Analyze(r, Request{Target: target})
		if err != nil {
			t.Fatalf("Analyze(%q): %v", target, err)
		}
		if !report.Resolved() || report.Target != "pkg/a/a.go" || report.Resolution.Matched != "pkg/a/a.go" {
			t.Errorf("Analyze(%q): target %q, resolution %+v; want the file", target, report.Target, report.Resolution)
		}
		if got := strings.Join(report.Seeds, ","); got != "pkg/a.Alpha,pkg/a.Beta" {
			t.Errorf("Analyze(%q): seeds = %s", target, got)
		}
		var deps []string
		for _, n := range report.ByDepth[1] {
			deps = append(deps, n.Name)
		}
		if got := strings.Join(deps, ","); got != "pkg/b.UsesAlpha,pkg/c.UsesBeta" || report.TotalDependents != 2 {
			t.Errorf("Analyze(%q): dependents %s, total %d; want the two callers outside the file", target, got, report.TotalDependents)
		}
	}
}

// A file with no symbol has nothing to walk back from, and a path to no file is
// still an unknown name: neither becomes an empty answer.
func TestAnalyze_FilePathWithoutSymbolsStaysAnError(t *testing.T) {
	r := resolve.Resolver{Store: fileStore()}
	for _, target := range []string{"pkg/d/d.go", "pkg/a/missing.go"} {
		if report, err := Analyze(r, Request{Target: target}); err == nil {
			t.Errorf("Analyze(%q) = %+v; want an error", target, report)
		}
	}
}

// namespaceStore is compactly nested Ruby: no file declares Shop on its own, so the
// only node named Shop is a generated stub.
func namespaceStore() *facts.Store {
	sym := func(name, file, kind string, props map[string]any, calls ...string) facts.Fact {
		p := map[string]any{"symbol_kind": kind, "language": "ruby"}
		for k, v := range props {
			p[k] = v
		}
		f := facts.Fact{Kind: facts.KindSymbol, Name: name, Repo: "mono", File: file, Line: 1, Props: p}
		for _, c := range calls {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: c})
		}
		return f
	}
	generated := map[string]any{"generated": true}
	s := facts.NewStore()
	s.Add(
		sym("Shop", "mono/config/stubs/modules.rb", facts.SymbolInterface, generated),
		sym("Shop::Orders", "mono/config/stubs/modules.rb", facts.SymbolInterface, generated),
		sym("Shop::Orders::Facade", "mono/packs/shop/app/public/shop/orders/facade.rb", facts.SymbolInterface, nil),
		sym("Shop::Orders::Facade.place", "mono/packs/shop/app/public/shop/orders/facade.rb", facts.SymbolFunc, nil, "Shop::Orders::Place.for"),
		sym("Shop::Orders::Place", "mono/packs/shop/app/domain/shop/orders/place.rb", facts.SymbolClass, nil),
		sym("Shop::Orders::Place.for", "mono/packs/shop/app/domain/shop/orders/place.rb", facts.SymbolFunc, nil),
		// Callers outside the namespace: one through the facade, one straight to a class.
		sym("Billing::Charge#run", "mono/packs/billing/app/domain/billing/charge.rb", facts.SymbolMethod, nil, "Shop::Orders::Facade.place"),
		sym("Admin::OrdersController#index", "mono/packs/admin/app/controllers/admin/orders_controller.rb", facts.SymbolMethod, nil, "Shop::Orders::Place.for"),
		// Shopping is not nested under Shop: a prefix of the name, not of the namespace.
		sym("Shopping::Cart", "mono/packs/cart/app/domain/shopping/cart.rb", facts.SymbolClass, nil),
	)
	s.BuildGraph()
	return s
}

func dependentNames(report Report) []string {
	var names []string
	for d, nodes := range report.ByDepth {
		if d == 0 {
			continue
		}
		for _, n := range nodes {
			names = append(names, n.Name)
		}
	}
	slices.Sort(names)
	return names
}

// A namespace declared only compactly resolves to its stub, and its impact is its
// nested constants' impact: the stub alone has no dependents.
func TestAnalyze_NamespaceRollsUpNestedConstants(t *testing.T) {
	r := resolve.Resolver{Store: namespaceStore()}
	for _, tc := range []struct {
		target    string
		wantSeeds string
		wantDeps  string
	}{
		{"Shop", "Shop::Orders::Facade,Shop::Orders::Facade.place,Shop::Orders::Place,Shop::Orders::Place.for",
			"Admin::OrdersController#index,Billing::Charge#run"},
		{"Shop::Orders", "Shop::Orders::Facade,Shop::Orders::Facade.place,Shop::Orders::Place,Shop::Orders::Place.for",
			"Admin::OrdersController#index,Billing::Charge#run"},
	} {
		report, err := Analyze(r, Request{Target: tc.target, MaxDepth: 1})
		if err != nil {
			t.Fatalf("Analyze(%q): %v", tc.target, err)
		}
		if report.SeedKind != SeedsNamespace {
			t.Errorf("Analyze(%q): seed kind %q, want namespace", tc.target, report.SeedKind)
		}
		if got := strings.Join(report.Seeds, ","); got != tc.wantSeeds {
			t.Errorf("Analyze(%q): seeds = %s, want %s", tc.target, got, tc.wantSeeds)
		}
		if got := strings.Join(dependentNames(report), ","); got != tc.wantDeps {
			t.Errorf("Analyze(%q): dependents = %s, want %s", tc.target, got, tc.wantDeps)
		}
	}
}

// A class is not a namespace even when constants nest under it, and a module with
// nothing nested under it is just itself.
func TestAnalyze_NamespaceRollupOnlyForNamespaces(t *testing.T) {
	r := resolve.Resolver{Store: namespaceStore()}
	for _, target := range []string{"Shop::Orders::Place", "Shop::Orders::Facade", "Shopping::Cart"} {
		report, err := Analyze(r, Request{Target: target, MaxDepth: 1})
		if err != nil {
			t.Fatalf("Analyze(%q): %v", target, err)
		}
		if report.SeedKind != "" || len(report.Seeds) != 0 {
			t.Errorf("Analyze(%q): seeds %v (%s); want the node itself", target, report.Seeds, report.SeedKind)
		}
	}
}

// packStore is two packages with manifests, each a root whose code sits in
// subdirectories, plus a package holding code directly.
func packStore() *facts.Store {
	sym := func(name, file string, calls ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindSymbol, Name: name, Repo: "mono", File: file, Line: 1,
			Props: map[string]any{"symbol_kind": facts.SymbolClass, "language": "ruby"}}
		for _, c := range calls {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: c})
		}
		return f
	}
	manifest := func(dir string, deps ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindModule, Name: dir, Repo: "mono", File: "mono/" + dir + "/package.yml",
			Props: map[string]any{"packwerk": true}}
		for _, d := range deps {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelDependsOn, Target: d})
		}
		return f
	}
	s := facts.NewStore()
	s.Add(
		manifest("packs/orders"),
		manifest("packs/billing", "packs/orders"),
		manifest("packs/admin"),
		facts.Fact{Kind: facts.KindModule, Name: "packs/flat", Repo: "mono"},
		// Inside packs/orders: a top-level constant outside the pack's own namespace,
		// a caller inside the pack, and the pack's own spec.
		sym("Orders::Facade", "mono/packs/orders/app/public/orders/facade.rb"),
		sym("Receipts::Mailer", "mono/packs/orders/app/domain/receipts/mailer.rb"),
		sym("Orders::Internal", "mono/packs/orders/app/domain/orders/internal.rb", "Orders::Facade"),
		facts.Fact{Kind: facts.KindTestRef, Name: "packs/orders/spec/orders/facade_spec.rb", Repo: "mono",
			File:      "mono/packs/orders/spec/orders/facade_spec.rb",
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "Orders::Facade"}}},
		// Outside it.
		sym("Billing::Invoice", "mono/packs/billing/app/domain/billing/invoice.rb", "Orders::Facade"),
		sym("Admin::Report", "mono/packs/admin/app/domain/admin/report.rb", "Receipts::Mailer"),
		sym("Admin::Export", "mono/packs/admin/app/domain/admin/export.rb", "Receipts::Mailer"),
		// The package root's README is prose: it does not make the root a package
		// with code of its own.
		facts.Fact{Kind: facts.KindSymbol, Name: "packs/orders/README.md", Repo: "mono", File: "mono/packs/orders/README.md",
			Props:     map[string]any{"symbol_kind": facts.SymbolDocument, "language": "markdown"},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "packs/orders"}, {Kind: facts.RelNames, Target: "Orders::Facade"}}},
		// A guide elsewhere linking into the package: prose, not a dependent.
		facts.Fact{Kind: facts.KindSymbol, Name: "docs/guide.md#orders", Repo: "mono", File: "mono/docs/guide.md",
			Props:     map[string]any{"symbol_kind": facts.SymbolSection, "language": "markdown"},
			Relations: []facts.Relation{{Kind: facts.RelNames, Target: "Orders::Facade"}, {Kind: facts.RelNames, Target: "packs/orders"}}},
		// A mixin from another package, projected onto an includer in each package:
		// the member is the mixin's node, so the other includer is not a dependent.
		facts.Fact{Kind: facts.KindSymbol, Name: "Audit::Trackable", Repo: "mono", File: "mono/packs/audit/app/public/audit/trackable.rb",
			Props: map[string]any{"symbol_kind": facts.SymbolInterface, "language": "ruby"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "Audit::Trackable.track", Repo: "mono", File: "mono/packs/audit/app/public/audit/trackable.rb",
			Props: map[string]any{"symbol_kind": facts.SymbolFunc, "language": "ruby"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "Orders::Ledger", Repo: "mono", File: "mono/packs/orders/app/domain/orders/ledger.rb",
			Props:     map[string]any{"symbol_kind": facts.SymbolClass, "language": "ruby", facts.PropMixinMembers: map[string]any{"Audit::Trackable.track": "include"}},
			Relations: []facts.Relation{{Kind: facts.RelHasMethod, Target: "Audit::Trackable.track"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "Admin::Ledger", Repo: "mono", File: "mono/packs/admin/app/domain/admin/ledger.rb",
			Props:     map[string]any{"symbol_kind": facts.SymbolClass, "language": "ruby", facts.PropMixinMembers: map[string]any{"Audit::Trackable.track": "include"}},
			Relations: []facts.Relation{{Kind: facts.RelHasMethod, Target: "Audit::Trackable.track"}}},
		// A package with code directly in it already is a node of its own.
		sym("Flat::Thing", "mono/packs/flat/thing.rb"),
		sym("Billing::UsesFlat", "mono/packs/billing/app/domain/billing/uses_flat.rb", "Flat::Thing"),
	)
	s.BuildGraph()
	return s
}

// A package root is the code beneath it: its dependents are the callers of every
// symbol declared there, its own code and tests are not, and the manifest edge
// still counts. Dependents are grouped by owning package.
func TestAnalyze_DirectoryModuleRollsUpSymbolsBeneathIt(t *testing.T) {
	r := resolve.Resolver{Store: packStore(), RepoPaths: map[string]string{"mono": testpath.Abs("/work/mono")}}
	report, err := Analyze(r, Request{Target: "packs/orders", MaxDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.SeedKind != SeedsDirectory {
		t.Fatalf("seed kind %q, want directory", report.SeedKind)
	}
	if got := strings.Join(report.Seeds, ","); got != "Orders::Facade,Orders::Internal,Orders::Ledger,Receipts::Mailer" {
		t.Errorf("seeds = %s; tests beneath the directory are not seeds", got)
	}
	if got := strings.Join(dependentNames(report), ","); got != "Admin::Export,Admin::Report,Billing::Invoice,packs/billing" {
		t.Errorf("dependents = %s; want the outside callers and the declaring manifest only", got)
	}
	var packages []string
	for _, p := range report.Packages {
		packages = append(packages, p.Package+"="+strconv.Itoa(p.Dependents))
	}
	if got := strings.Join(packages, ","); got != "mono/packs/admin=2,mono/packs/billing=2" {
		t.Errorf("packages = %s", got)
	}
}

func TestAnalyze_DirectoryModuleWithOwnCodeIsItself(t *testing.T) {
	r := resolve.Resolver{Store: packStore(), RepoPaths: map[string]string{"mono": testpath.Abs("/work/mono")}}
	report, err := Analyze(r, Request{Target: "packs/flat", MaxDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.SeedKind != "" {
		t.Errorf("seed kind %q; a package with code of its own is walked as itself", report.SeedKind)
	}
}

// A directory nothing names is still a path: answered from the code beneath it.
func TestAnalyze_UnnamedDirectoryPath(t *testing.T) {
	r := resolve.Resolver{Store: packStore(), RepoPaths: map[string]string{"mono": testpath.Abs("/work/mono")}}
	report, err := Analyze(r, Request{Target: "packs/orders/app/domain/receipts", MaxDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.SeedKind != SeedsDirectory || strings.Join(report.Seeds, ",") != "Receipts::Mailer" {
		t.Fatalf("seeds %v (%s)", report.Seeds, report.SeedKind)
	}
	if got := strings.Join(dependentNames(report), ","); got != "Admin::Export,Admin::Report" {
		t.Errorf("dependents = %s", got)
	}
}

// A class's impact is its own members' callers. A member it gained from a mixin is
// the mixin's node, shared with every other includer, so walking from it would
// report those includers as dependents of this class.
func TestAnalyze_ClassIgnoresMixedInMembers(t *testing.T) {
	r := resolve.Resolver{Store: packStore(), RepoPaths: map[string]string{"mono": testpath.Abs("/work/mono")}}
	report, err := Analyze(r, Request{Target: "Orders::Ledger", MaxDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := dependentNames(report); len(got) != 0 {
		t.Errorf("dependents = %v; another includer of the same mixin is not one", got)
	}
}

// A Go package is a module with code in its own directory. Its functions are the
// package, not its dependents: they used to come back at depth 1 and bury the
// importers. The importing modules are listed by hop from a walk over imports.
func TestAnalyze_PackageListsImportersNotItsOwnSymbols(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindModule, Name: "modules/uri", File: "modules/uri", Props: map[string]any{"language": "go"}},
		facts.Fact{Kind: facts.KindModule, Name: "services/migrations", File: "services/migrations", Props: map[string]any{"language": "go"}},
		facts.Fact{Kind: facts.KindModule, Name: "routers/web", File: "routers/web", Props: map[string]any{"language": "go"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "modules/uri.Open", File: "modules/uri/uri.go",
			Props: map[string]any{"symbol_kind": "function"}, Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: "modules/uri"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "services/migrations.Migrate", File: "services/migrations/m.go",
			Props: map[string]any{"symbol_kind": "function"}, Relations: []facts.Relation{
				{Kind: facts.RelDeclares, Target: "services/migrations"}, {Kind: facts.RelCalls, Target: "modules/uri.Open"}}},
		facts.Fact{Kind: facts.KindDependency, Name: "services/migrations -> modules/uri", File: "services/migrations/m.go",
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "modules/uri"}}},
		facts.Fact{Kind: facts.KindDependency, Name: "routers/web -> services/migrations", File: "routers/web/w.go",
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "services/migrations"}}},
	)
	store.BuildGraph()
	report, err := Analyze(resolve.Resolver{Store: store}, Request{Target: "modules/uri"})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, m := range report.Modules {
		got = append(got, m.Module+":"+strconv.Itoa(m.Depth))
	}
	if want := []string{"services/migrations:1", "routers/web:2"}; !slices.Equal(got, want) {
		t.Errorf("Modules = %v, want %v", got, want)
	}

	// max_depth bounds the symbol walk, not the package list: a depth of 1 still
	// names the importer two hops away.
	shallow, err := Analyze(resolve.Resolver{Store: store}, Request{Target: "modules/uri", MaxDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(shallow.Modules) != 2 {
		t.Errorf("max_depth 1 cut the package list: %v", shallow.Modules)
	}

	// A target importing another target is one of its importers.
	both, err := Analyze(resolve.Resolver{Store: store}, Request{Targets: []string{"modules/uri", "services/migrations"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []ModuleDependent{{Module: "routers/web", Depth: 1}, {Module: "services/migrations", Depth: 1}}; !slices.Equal(both.Modules, want) {
		t.Errorf("Modules of both = %v, want %v", both.Modules, want)
	}
	if report.SeedKind != SeedsPackage || !slices.Equal(report.Seeds, []string{"modules/uri.Open"}) {
		t.Errorf("the package's own symbol should be a seed: kind=%q seeds=%v", report.SeedKind, report.Seeds)
	}
	for depth, nodes := range report.ByDepth {
		for _, n := range nodes {
			if depth > 0 && n.Name == "modules/uri.Open" {
				t.Errorf("the package's own function is listed as its dependent at depth %d", depth)
			}
		}
	}
}

// A call through an interface reaches every implementation: the callers of the
// interface method are dependents of each implementing method, in the listing and
// in the count alike.
func TestAnalyze_ImplementationReachesCallersThroughTheInterface(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "lib.Store", File: "lib/store.swift",
			Props: map[string]any{"symbol_kind": facts.SymbolInterface}},
		facts.Fact{Kind: facts.KindSymbol, Name: "lib.Store.flush", File: "lib/store.swift",
			Props: map[string]any{"symbol_kind": facts.SymbolMethod, "receiver": "Store"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "lib.DiskStore", File: "lib/disk.swift",
			Props:     map[string]any{"symbol_kind": facts.SymbolStruct},
			Relations: []facts.Relation{{Kind: facts.RelImplements, Target: "lib.Store"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "lib.DiskStore.flush", File: "lib/disk.swift",
			Props: map[string]any{"symbol_kind": facts.SymbolMethod, "receiver": "DiskStore"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "app.flushAny", File: "app/run.swift",
			Props:     map[string]any{"symbol_kind": facts.SymbolFunc},
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "lib.Store.flush"}}},
	)
	s.BuildGraph()
	report, err := Analyze(resolve.Resolver{Store: s}, Request{Target: "lib.DiskStore.flush"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, nodes := range report.ByDepth {
		for _, n := range nodes {
			names = append(names, n.Name)
		}
	}
	if !slices.Contains(names, "app.flushAny") {
		t.Errorf("dependents %v miss the caller through the interface", names)
	}
	if report.TotalDependents < len(names) {
		t.Errorf("count %d below the %d listed", report.TotalDependents, len(names))
	}
}

// A method implementing several interfaces crosses them in one order, so the same
// question has the same answer every time: the edges listed, the nodes a cap admits
// and the order they are in.
func TestAnalyze_MethodOfSeveralInterfacesAnswersTheSameEveryTime(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "lib.Disk", File: "lib/disk.go",
			Props: map[string]any{"symbol_kind": facts.SymbolStruct}},
		facts.Fact{Kind: facts.KindSymbol, Name: "lib.Disk.Flush", File: "lib/disk.go",
			Props: map[string]any{"symbol_kind": facts.SymbolMethod, "receiver": "Disk"}},
	)
	ifaces := []string{"lib.Cache", "lib.Queue", "lib.Store", "lib.Table"}
	for _, iface := range ifaces {
		s.Add(
			facts.Fact{Kind: facts.KindSymbol, Name: iface, File: "lib/iface.go",
				Props: map[string]any{"symbol_kind": facts.SymbolInterface, "implementers": []string{"lib.Disk"}}},
			facts.Fact{Kind: facts.KindSymbol, Name: iface + ".Flush", File: "lib/iface.go",
				Props: map[string]any{"symbol_kind": facts.SymbolMethod, "receiver": iface}},
		)
	}
	s.BuildGraph()
	r := resolve.Resolver{Store: s}
	for range 50 {
		report, err := Analyze(r, Request{Target: "lib.Disk.Flush", MaxNodes: 4})
		if err != nil {
			t.Fatal(err)
		}
		var listed, crossed []string
		for _, n := range report.ByDepth[1] {
			listed = append(listed, n.Name)
		}
		for _, e := range report.Edges {
			if e.Kind == facts.RelImplements && e.Source == "lib.Disk.Flush" {
				crossed = append(crossed, e.Target)
			}
		}
		if want := []string{"lib.Cache.Flush", "lib.Queue.Flush"}; !slices.Equal(listed, append([]string{"lib.Disk"}, want...)) || !slices.Equal(crossed, want) {
			t.Fatalf("listed %v, crossed %v, want %v", listed, crossed, want)
		}
		if got := InterfaceDispatch(s, s.Graph())["lib.Disk.Flush"]; !slices.IsSorted(got) || len(got) != len(ifaces) {
			t.Fatalf("interface methods %v are not all four in name order", got)
		}
	}
}

// overlapStore is two symbols with three dependents each, two of them shared.
func overlapStore() *facts.Store {
	sym := func(name, file string, calls ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Line: 1,
			Props: map[string]any{"symbol_kind": facts.SymbolFunc}}
		for _, c := range calls {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: c})
		}
		return f
	}
	s := facts.NewStore()
	s.Add(
		sym("pkg/a.Alpha", "pkg/a/a.go"),
		sym("pkg/b.Beta", "pkg/b/b.go"),
		sym("pkg/c.OnlyAlpha", "pkg/c/c.go", "pkg/a.Alpha"),
		sym("pkg/c.OnlyBeta", "pkg/c/c.go", "pkg/b.Beta"),
		sym("pkg/c.Both", "pkg/c/c.go", "pkg/a.Alpha", "pkg/b.Beta"),
		sym("pkg/d.Top", "pkg/d/d.go", "pkg/c.Both"),
	)
	s.BuildGraph()
	return s
}

func TestAnalyze_TargetsCountASharedDependentOnce(t *testing.T) {
	r := resolve.Resolver{Store: overlapStore()}
	for _, target := range []string{"pkg/a.Alpha", "pkg/b.Beta"} {
		report, err := Analyze(r, Request{Target: target})
		if err != nil {
			t.Fatal(err)
		}
		if report.TotalDependents != 3 {
			t.Fatalf("%s alone: total %d, want 3", target, report.TotalDependents)
		}
	}

	report, err := Analyze(r, Request{Targets: []string{"pkg/a.Alpha", "pkg/b.Beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if report.TotalDependents != 4 {
		t.Errorf("total = %d, want the union's 4", report.TotalDependents)
	}
	want := []string{"pkg/c.Both", "pkg/c.OnlyAlpha", "pkg/c.OnlyBeta", "pkg/d.Top"}
	if got := dependentNames(report); !slices.Equal(got, want) {
		t.Errorf("dependents = %v, want %v", got, want)
	}
	if len(report.Targets) != 2 || report.Targets[0].Target != "pkg/a.Alpha" || report.Targets[1].Target != "pkg/b.Beta" {
		t.Errorf("targets = %+v, want Alpha and Beta", report.Targets)
	}
}

// Beta calls Alpha, and each has a dependent in the other's repository: the union holds
// Beta and both repositories, whichever target comes first.
func TestAnalyze_TargetsThatDependOnEachOther(t *testing.T) {
	sym := func(repo, name string, calls ...string) facts.Fact {
		f := facts.Fact{Kind: facts.KindSymbol, Name: name, Repo: repo, File: repo + "/pkg/f.go", Line: 1,
			Props: map[string]any{"symbol_kind": facts.SymbolFunc}}
		for _, c := range calls {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: c})
		}
		return f
	}
	s := facts.NewStore()
	s.Add(
		sym("one", "pkg/a.Alpha"),
		sym("two", "pkg/b.Beta", "pkg/a.Alpha"),
		sym("one", "pkg/c.UsesBeta", "pkg/b.Beta"),
		sym("three", "pkg/d.Top", "pkg/b.Beta"),
	)
	s.BuildGraph()

	for _, tc := range []struct {
		targets, deps, repos []string
	}{
		{[]string{"pkg/a.Alpha"}, []string{"pkg/b.Beta", "pkg/c.UsesBeta", "pkg/d.Top"}, []string{"three", "two"}},
		{[]string{"pkg/b.Beta"}, []string{"pkg/c.UsesBeta", "pkg/d.Top"}, []string{"one", "three"}},
		{[]string{"pkg/a.Alpha", "pkg/b.Beta"}, []string{"pkg/b.Beta", "pkg/c.UsesBeta", "pkg/d.Top"}, []string{"one", "three", "two"}},
		{[]string{"pkg/b.Beta", "pkg/a.Alpha"}, []string{"pkg/b.Beta", "pkg/c.UsesBeta", "pkg/d.Top"}, []string{"one", "three", "two"}},
	} {
		report, err := Analyze(resolve.Resolver{Store: s}, Request{Targets: tc.targets})
		if err != nil {
			t.Fatal(err)
		}
		if got := dependentNames(report); !slices.Equal(got, tc.deps) || report.TotalDependents != len(tc.deps) {
			t.Errorf("%v: dependents = %v (total %d), want %v", tc.targets, got, report.TotalDependents, tc.deps)
		}
		if !slices.Equal(report.CrossRepoImpact, tc.repos) {
			t.Errorf("%v: cross-repo impact = %v, want %v", tc.targets, report.CrossRepoImpact, tc.repos)
		}
	}
}

func TestAnalyze_MaxNodesCapsTheUnion(t *testing.T) {
	r := resolve.Resolver{Store: overlapStore()}
	// The cap counts the targets. Each target alone fits in 4, so only a cap on the
	// union truncates.
	const maxNodes = 4
	for _, target := range []string{"pkg/a.Alpha", "pkg/b.Beta"} {
		report, err := Analyze(r, Request{Target: target, MaxNodes: maxNodes})
		if err != nil {
			t.Fatal(err)
		}
		if report.Stats.Truncated {
			t.Fatalf("%s alone is truncated at %d nodes", target, maxNodes)
		}
	}

	report, err := Analyze(r, Request{Targets: []string{"pkg/a.Alpha", "pkg/b.Beta"}, MaxNodes: maxNodes})
	if err != nil {
		t.Fatal(err)
	}
	if got := dependentNames(report); len(got) != 2 || !report.Stats.Truncated {
		t.Errorf("listed %v, truncated %v; want 2 dependents beside the 2 targets, truncated", got, report.Stats.Truncated)
	}
	if report.TotalDependents != 4 {
		t.Errorf("total = %d, want an exact 4 under the cap", report.TotalDependents)
	}
}

// A target that depends on another is a dependent, so the cap drops it like any other.
func TestAnalyze_MaxNodesCapsDependentTargets(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg.A", File: "pkg/a.go", Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg.B"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg.B", File: "pkg/b.go", Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg.A"}}},
	)
	s.BuildGraph()
	for maxNodes, truncated := range map[int]bool{1: true, 2: false} {
		report, err := Analyze(resolve.Resolver{Store: s}, Request{Targets: []string{"pkg.A", "pkg.B"}, MaxNodes: maxNodes})
		if err != nil {
			t.Fatal(err)
		}
		if got := dependentNames(report); len(got) != maxNodes || report.Stats.Truncated != truncated || report.TotalDependents != 2 {
			t.Errorf("cap %d: listed %v, truncated %v, total %d", maxNodes, got, report.Stats.Truncated, report.TotalDependents)
		}
	}
}

// A Python file's walk crosses no interface, beside another target as alone; that other
// target's walk still does, at its own depth: flush_any is 3 from other.run, by Disk.flush.
func TestAnalyze_PythonFileStaysDirectInAUnion(t *testing.T) {
	sym := func(name, file, kind string, rels ...facts.Relation) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Props: map[string]any{"symbol_kind": kind}, Relations: rels}
	}
	implements := facts.Relation{Kind: facts.RelImplements, Target: "app/store.Store"}
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindFileRef, Name: "app/disk.py", File: "app/disk.py", Props: map[string]any{"language": "python"}},
		sym("app/store.Store", "app/store.py", facts.SymbolInterface),
		sym("app/store.Store.flush", "app/store.py", facts.SymbolMethod),
		sym("app/disk.Disk", "app/disk.py", facts.SymbolClass, implements),
		sym("app/disk.Disk.flush", "app/disk.py", facts.SymbolMethod, facts.Relation{Kind: facts.RelCalls, Target: "app/other.run"}),
		sym("app/mem.Mem", "app/mem.py", facts.SymbolClass, implements),
		sym("app/mem.Mem.flush", "app/mem.py", facts.SymbolMethod),
		sym("app/other.run", "app/other.py", facts.SymbolFunc),
		sym("app/main.flush_any", "app/main.py", facts.SymbolFunc, facts.Relation{Kind: facts.RelCalls, Target: "app/store.Store.flush"}),
	)
	s.BuildGraph()
	for _, tc := range []struct {
		targets  []string
		maxDepth int
		want     bool
	}{
		{[]string{"app/disk.py"}, 3, false},
		{[]string{"app/disk.py", "app/other.run"}, 2, false},
		{[]string{"app/disk.py", "app/other.run"}, 3, true},
		{[]string{"app/disk.py", "app/mem.Mem.flush"}, 2, true},
	} {
		report, err := Analyze(resolve.Resolver{Store: s}, Request{Targets: tc.targets, MaxDepth: tc.maxDepth})
		if err != nil {
			t.Fatal(err)
		}
		got := dependentNames(report)
		if slices.Contains(got, "app/main.flush_any") != tc.want || report.TotalDependents != len(got) {
			t.Errorf("%v at depth %d: dependents = %v (total %d), caller through the interface listed should be %v", tc.targets, tc.maxDepth, got, report.TotalDependents, tc.want)
		}
	}
}

func TestAnalyze_OneTargetIsReportedAsBefore(t *testing.T) {
	s := overlapStore()
	r := resolve.Resolver{Store: s}
	const target = "pkg/a.Alpha"
	want := s.Graph().ImpactSet(target, 0, 0, true)
	for name, req := range map[string]Request{
		"target":              {Target: target},
		"targets of one":      {Targets: []string{target}},
		"the same name twice": {Target: target, Targets: []string{target}},
	} {
		req.IncludeForward = true
		report, err := Analyze(r, req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(report.ImpactResult, want) {
			t.Errorf("%s: result = %+v, want the single-node walk %+v", name, report.ImpactResult, want)
		}
		if report.Targets != nil || report.Seeds != nil || report.SeedKind != "" {
			t.Errorf("%s: targets %v, seeds %v (%s); want none", name, report.Targets, report.Seeds, report.SeedKind)
		}
	}
}

// One endpoint served by two repositories is listed in repository order, however many
// other endpoints the list holds.
func TestEndpointsOf_SameEndpointInTwoRepositories(t *testing.T) {
	s := facts.NewStore()
	var seeds []string
	add := func(repo, handler, path string) {
		s.Add(
			facts.Fact{Kind: facts.KindSymbol, Name: handler, Repo: repo, File: "app/list.go",
				Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
			facts.Fact{Kind: facts.KindRoute, Name: path, Repo: repo, File: "app/routes.go",
				Props:     map[string]any{"method": "GET"},
				Relations: []facts.Relation{{Kind: facts.RelHandledBy, Target: handler}}},
		)
		seeds = append(seeds, handler)
	}
	add("shop", "app.list", "/items")
	add("api", "app.list", "/items")
	for i := range 40 {
		add("api", fmt.Sprintf("app.h%02d", i), fmt.Sprintf("/h%02d", i))
	}
	s.BuildGraph()
	for range 50 {
		out, _ := endpointsOf(s, s.Graph(), seeds, nil)
		var got []string
		for _, e := range out {
			if e.Path == "/items" {
				got = append(got, e.Repo)
			}
		}
		if !slices.Equal(got, []string{"api", "shop"}) {
			t.Fatalf("/items listed for %v", got)
		}
	}
}

func TestAnalyze_UnionGoverningIntentAndDeduplication(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/a.Alpha", Repo: "svc", File: "pkg/a/a.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/b.Beta", Repo: "svc", File: "pkg/b/b.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/c.Caller", Repo: "svc", File: "pkg/c/c.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc},
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg/a.Alpha"}, {Kind: facts.RelCalls, Target: "pkg/b.Beta"}}},
		facts.Fact{Kind: facts.KindIntent, Name: "page-a", Repo: "svc", File: "docs/a.md", Props: map[string]any{"intent_kind": "page", "title": "A"}},
		facts.Fact{Kind: facts.KindIntent, Name: "page-b", Repo: "svc", File: "docs/b.md", Props: map[string]any{"intent_kind": "page", "title": "B"}},
		facts.Fact{Kind: facts.KindIntent, Name: "anchor-a-1", Repo: "svc", File: "docs/a.md", Props: map[string]any{"intent_kind": "anchor", "intent_owner": "svc", "path": "pkg/a/a.go"}},
		facts.Fact{Kind: facts.KindIntent, Name: "anchor-a-2", Repo: "svc", File: "docs/a.md", Props: map[string]any{"intent_kind": "anchor", "intent_owner": "svc", "path": "pkg/b/b.go"}},
		facts.Fact{Kind: facts.KindIntent, Name: "anchor-b-1", Repo: "svc", File: "docs/b.md", Props: map[string]any{"intent_kind": "anchor", "intent_owner": "svc", "path": "pkg/b/b.go"}},
	)
	s.BuildGraph()
	report, err := Analyze(resolve.Resolver{Store: s}, Request{Targets: []string{"pkg/a.Alpha", "pkg/b.Beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.GoverningIntent) != 2 || report.GoverningIntent[0].Page != "docs/a.md" || report.GoverningIntent[1].Page != "docs/b.md" {
		t.Fatalf("GoverningIntent = %+v, want [docs/a.md docs/b.md]", report.GoverningIntent)
	}
	if !strings.Contains(report.Summary, "governed by 2 intent page(s)") {
		t.Errorf("Summary = %q, want governing page count", report.Summary)
	}
	if report.TotalDependents != 1 {
		t.Errorf("TotalDependents = %d, want 1", report.TotalDependents)
	}
}

func TestAnalyze_MultiTargetErrorsAndFileDirSeeds(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/a.Alpha", File: "pkg/a/a.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "beta.Beta", File: "pkg/b/b.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "beta.Gamma", File: "pkg/b/b2.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/c.Caller", File: "pkg/c/c.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc},
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg/a.Alpha"}, {Kind: facts.RelCalls, Target: "beta.Beta"}}},
	)
	s.BuildGraph()
	r := resolve.Resolver{Store: s}

	if _, err := Analyze(r, Request{}); err == nil {
		t.Error("expected error when no target is provided")
	}
	if _, err := Analyze(r, Request{Targets: []string{"pkg/a.Alpha", "pkg/missing.Nope"}}); err == nil {
		t.Error("expected error when one of multiple targets does not resolve")
	}
	report, err := Analyze(r, Request{Targets: []string{"pkg/a/a.go", "pkg/b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Targets) != 2 || report.Targets[0].SeedKind != SeedsFile || report.Targets[1].SeedKind != SeedsDirectory {
		t.Errorf("Targets = %+v, want [file directory]", report.Targets)
	}
	if report.TotalDependents != 1 {
		t.Errorf("TotalDependents = %d, want 1", report.TotalDependents)
	}
}

func TestAnalyze_MultiTargetAmbiguousStopsBeforeWalking(t *testing.T) {
	s := facts.NewStore()
	s.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/a.Alpha", File: "pkg/a/a.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/c.Caller", File: "pkg/c/c.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc},
			Relations: []facts.Relation{{Kind: facts.RelCalls, Target: "pkg/a.Alpha"}}},
		facts.Fact{Kind: facts.KindSymbol, Name: "pkg/x1.dup", Repo: "r1", File: "pkg/x1/x.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "app.dup", Repo: "r1", File: "app/x.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
		facts.Fact{Kind: facts.KindSymbol, Name: "app.dup", Repo: "r2", File: "app/x.go", Props: map[string]any{"symbol_kind": facts.SymbolFunc}},
	)
	s.BuildGraph()
	report, err := Analyze(resolve.Resolver{Store: s}, Request{Targets: []string{"pkg/a.Alpha", "app.dup"}})
	if err != nil {
		t.Fatal(err)
	}
	if report.Resolution == nil || report.Resolution.Matched != "" || !report.Resolution.Ambiguous {
		t.Fatalf("Resolution = %+v, want ambiguous unmatched resolution", report.Resolution)
	}
	if report.TotalDependents != 0 || len(report.ByDepth) != 0 {
		t.Errorf("expected no walk on ambiguous target, got total=%d byDepth=%v", report.TotalDependents, report.ByDepth)
	}
}

func TestReport_TargetLines(t *testing.T) {
	if got := (Report{}).TargetLines(); len(got) != 0 {
		t.Fatalf("empty TargetLines = %v, want empty", got)
	}
	r := Report{
		Targets: []TargetOrigin{
			{Query: "pkg/a.Alpha", Target: "pkg/a.Alpha"},
			{
				Query:      "alpha",
				Target:     "pkg/a.Alpha",
				Seeds:      []string{"pkg/a.Alpha", "pkg/a.Beta"},
				SeedKind:   SeedsFile,
				Resolution: &resolve.NameResolution{Alternatives: []string{"pkg/b.Alpha"}},
				Declarations: []facts.Declaration{
					{Repo: "r1", File: "a.go", Line: 1},
					{Repo: "r2", File: "b.go", Line: 2},
				},
			},
		},
	}
	got := r.TargetLines()
	if len(got) != 2 || got[0] != "pkg/a.Alpha" {
		t.Fatalf("TargetLines = %q", got)
	}
	for _, want := range []string{`"alpha" → pkg/a.Alpha`, "(file, 2 symbols)", "; also matched: pkg/b.Alpha"} {
		if !strings.Contains(got[1], want) {
			t.Errorf("TargetLines[1] = %q, want substring %q", got[1], want)
		}
	}
}
