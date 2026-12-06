package moduleedges

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/explainers/common"
	"github.com/enola-labs/enola/internal/facts"
)

func module(name string) facts.Fact {
	return facts.Fact{Kind: facts.KindModule, Name: name, File: name, Repo: "app",
		Props: map[string]any{"language": "ruby"}}
}

func symbol(name, file string, relations ...facts.Relation) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Name: name, File: file, Repo: "app",
		Props: map[string]any{"language": "ruby", "symbol_kind": "method"}, Relations: relations}
}

func calls(targets ...string) []facts.Relation {
	out := make([]facts.Relation, 0, len(targets))
	for _, t := range targets {
		out = append(out, facts.Relation{Kind: facts.RelCalls, Target: t})
	}
	return out
}

func derivedEdges(store *facts.Store) map[string]int {
	out := map[string]int{}
	for _, f := range store.ByKind(facts.KindDependency) {
		if f.PropString(DerivedProp) != derivedFromSymbols {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelImports {
				weight, _ := f.Props[WeightProp].(int)
				out[strings.TrimPrefix(f.Name, "module-edge: ")] = weight
				_ = r
			}
		}
	}
	return out
}

// A call whose target resolves to a symbol in another directory is a module
// edge, weighted by how many symbol edges stand behind it. A call inside one
// directory is not an edge, a call naming no known symbol derives nothing,
// and a test directory contributes none.
func TestBind_ResolvedSymbolEdgesBecomeWeightedModuleEdges(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/services"), module("app/models"), module("app/jobs"), module("spec/services"),
		symbol("Reports::Build#call", "app/services/reports/build.rb", calls("Order#total", "Order#lines", "Reports::Build#collect", "vanished_helper")...),
		symbol("Reports::Build#collect", "app/services/reports/build.rb"),
		symbol("Order#total", "app/models/order.rb", calls("ImportJob#perform")...),
		symbol("Order#lines", "app/models/order.rb"),
		symbol("ImportJob#perform", "app/jobs/import_job.rb"),
		symbol("Reports::BuildSpec#test", "spec/services/reports/build_spec.rb", calls("Reports::Build#call")...),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	got := derivedEdges(store)
	if got["app/services -> app/models"] != 2 {
		t.Errorf("two calls into app/models are one edge of weight two: %v", got)
	}
	if got["app/models -> app/jobs"] != 1 {
		t.Errorf("single call edge missing: %v", got)
	}
	names := make([]string, 0, len(got))
	for name := range got {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) != 2 {
		t.Fatalf("a same-directory call, an unresolved name and a spec directory derive nothing: %v", names)
	}
}

// A pair an extractor already connected keeps the extractor's edge: this
// fills the gap where nobody emitted one, it does not restate what was read.
func TestBind_PairsAnExtractorConnectedAreLeftAlone(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("src/api"), module("src/core"),
		facts.Fact{Kind: facts.KindDependency, Name: "src/api/client.ts", File: "src/api/client.ts", Repo: "app",
			Props:     map[string]any{"language": "typescript"},
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "src/core"}}},
		symbol("ApiClient.fetch", "src/api/client.ts", calls("CoreThing.read")...),
		symbol("CoreThing.read", "src/core/thing.ts"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := derivedEdges(store); len(got) != 0 {
		t.Fatalf("the extractor already connected this pair: %v", got)
	}
}

// A directory name is repo-relative and names collide across repositories, so
// a call whose target sits in another repository derives nothing: that seam is
// the cross-repo linker's, measured rather than inferred from a shared name.
func TestBind_CallsIntoAnotherRepositoryDeriveNothing(t *testing.T) {
	store := facts.NewStore()
	other := func(f facts.Fact) facts.Fact { f.Repo = "sibling"; return f }
	store.Add(
		module("app/services"),
		other(module("app/models")),
		symbol("Reports::Build#call", "app/services/reports/build.rb", calls("Order#total")...),
		other(symbol("Order#total", "app/models/order.rb")),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := derivedEdges(store); len(got) != 0 {
		t.Fatalf("a cross-repository call must derive no module edge: %v", got)
	}
}

func injects(targets ...string) []facts.Relation {
	out := make([]facts.Relation, 0, len(targets))
	for _, t := range targets {
		out = append(out, facts.Relation{Kind: facts.RelInjects, Target: t})
	}
	return out
}

// A constructor-injected collaborator is how a dependency is declared under a DI
// container, and there is frequently no call or import edge beside it: the
// container does the constructing. The pair must reach the module layer, under the
// same guards as every other relation — a target naming no known symbol derives
// nothing, and one inside the same directory is not an edge.
func TestBind_InjectedCollaboratorsBecomeModuleEdges(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/controllers"), module("app/services"), module("app/models"),
		symbol("UsersController", "app/controllers/users_controller.rb",
			injects("UserService", "AuditService", "UsersController#helper", "ContainerRegisteredThing")...),
		symbol("UsersController#helper", "app/controllers/users_controller.rb"),
		symbol("UserService", "app/services/user_service.rb"),
		symbol("AuditService", "app/services/audit_service.rb"),
		symbol("Order", "app/models/order.rb"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	edges := derivedEdges(store)
	if got, ok := edges["app/controllers -> app/services"]; !ok || got != 2 {
		t.Errorf("injection edges = %v, want app/controllers -> app/services weighted 2", edges)
	}
	if _, ok := edges["app/controllers -> app/controllers"]; ok {
		t.Error("an injection inside one directory is not a module edge")
	}
	if _, ok := edges["app/controllers -> app/models"]; ok {
		t.Error("derived an edge for an injected name no symbol declares")
	}
}

// The pair an extractor already stated stays the extractor's. An injection that
// merely restates an import must not appear twice in the module graph.
func TestBind_InjectionDoesNotRestateAnExtractorEdge(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/controllers"), module("app/services"),
		facts.Fact{Kind: facts.KindDependency, Name: "app/controllers/users_controller.rb", File: "app/controllers/users_controller.rb", Repo: "app",
			Relations: []facts.Relation{{Kind: facts.RelImports, Target: "app/services"}}},
		symbol("UsersController", "app/controllers/users_controller.rb", injects("UserService")...),
		symbol("UserService", "app/services/user_service.rb"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if edges := derivedEdges(store); len(edges) != 0 {
		t.Errorf("restated an edge the extractor already carries: %v", edges)
	}
}

// Two repositories carrying the same symbol name must derive the same edges
// whatever order their facts arrive in. Keyed by name alone, the last repo read
// owned the name, so a union read in a different order (a baseline replay puts
// its re-read member at the tail) derived different edges from identical facts
// and diffed against its own pin.
func TestBind_SharedSymbolNamesResolveWithinTheirOwnRepository(t *testing.T) {
	build := func(reverse bool) map[string]int {
		other := func(f facts.Fact) facts.Fact { f.Repo = "sibling"; return f }
		ours := []facts.Fact{
			module("app/services"), module("app/models"),
			symbol("Reports::Build#call", "app/services/reports/build.rb", calls("Order#total")...),
			symbol("Order#total", "app/models/order.rb"),
		}
		theirs := []facts.Fact{
			other(module("app/services")), other(module("lib/billing")),
			other(symbol("Invoice#issue", "app/services/invoice.rb", calls("Order#total")...)),
			other(symbol("Order#total", "lib/billing/order.rb")),
		}
		store := facts.NewStore()
		if reverse {
			store.Add(theirs...)
			store.Add(ours...)
		} else {
			store.Add(ours...)
			store.Add(theirs...)
		}
		if err := New().Bind(context.Background(), store); err != nil {
			t.Fatal(err)
		}
		return derivedEdges(store)
	}
	forward, backward := build(false), build(true)
	if len(forward) != 2 {
		t.Fatalf("each repository resolves Order#total in its own module: %v", forward)
	}
	keysF, keysB := make([]string, 0, len(forward)), make([]string, 0, len(backward))
	for k := range forward {
		keysF = append(keysF, k)
	}
	for k := range backward {
		keysB = append(keysB, k)
	}
	sort.Strings(keysF)
	sort.Strings(keysB)
	if strings.Join(keysF, ",") != strings.Join(keysB, ",") {
		t.Fatalf("derivation depends on fact order:\n forward  %v\n backward %v", keysF, keysB)
	}
}

func TestClassifyUnresolvedTarget(t *testing.T) {
	known := map[string]bool{
		"src.Widget::run":  true,
		"src.Other::run":   true,
		"spec.Helper#call": true,
		"src.Unique::save": true,
	}
	short := map[string]int{}
	for name := range known {
		short[symbolShortName(name)]++
	}

	tests := []struct {
		target, want string
	}{
		{"spec.Helper#call", reasonKnownUnplaced},
		{"wrong.Scope::save", reasonUniqueShort},
		{"wrong.Scope::run", reasonAmbiguousShort},
		{"external::send", reasonUnknown},
	}
	for _, tt := range tests {
		if got := classifyUnresolvedTarget(tt.target, known, short); got != tt.want {
			t.Errorf("classifyUnresolvedTarget(%q) = %q, want %q", tt.target, got, tt.want)
		}
	}
}

func TestFormatBreakdown_IsStableAndLeadsWithLargestGap(t *testing.T) {
	got := formatBreakdown(map[string]int{"cpp/calls/no_symbol_match": 9, "cpp/calls/unique_short_name_match": 3, "c/calls/no_symbol_match": 9})
	want := "c/calls/no_symbol_match=9, cpp/calls/no_symbol_match=9, cpp/calls/unique_short_name_match=3"
	if got != want {
		t.Fatalf("formatBreakdown = %q, want %q", got, want)
	}
}

func TestFormatTopTargets_IsStableAndBounded(t *testing.T) {
	got := formatTopTargets(map[string]int{"z": 2, "b": 4, "a": 4, "c": 1}, 3)
	if want := "a=4, b=4, z=2"; got != want {
		t.Fatalf("formatTopTargets = %q, want %q", got, want)
	}
}

// An appended repository's files carry its label, and the edge is added after the
// engine put it there. The edge sits at a file of its source module, so it carries the label
// too; a repository indexed alone has bare files and a bare edge.
func TestBind_EdgeFileFollowsHowTheRepositoryNamesPaths(t *testing.T) {
	repo := func(label, prefix string) []facts.Fact {
		return []facts.Fact{
			{Kind: facts.KindModule, Name: "app/models", File: prefix + "app/models", Repo: label},
			{Kind: facts.KindModule, Name: "app/jobs", File: prefix + "app/jobs", Repo: label},
			{Kind: facts.KindSymbol, Name: label + "Model", File: prefix + "app/models/m.rb", Repo: label, RepoPrefixed: prefix != "",
				Relations: []facts.Relation{{Kind: facts.RelCalls, Target: label + "Job"}}},
			{Kind: facts.KindSymbol, Name: label + "Job", File: prefix + "app/jobs/j.rb", Repo: label, RepoPrefixed: prefix != ""},
		}
	}
	files := func(store *facts.Store) map[string]string {
		out := map[string]string{}
		for _, f := range store.ByKind(facts.KindDependency) {
			if f.PropString(DerivedProp) == derivedFromSymbols {
				out[f.Repo] = f.File
			}
		}
		return out
	}

	union := facts.NewStore()
	union.Add(repo("shop", "shop/")...)
	union.Add(repo("blog", "blog/")...)
	if err := New().Bind(context.Background(), union); err != nil {
		t.Fatal(err)
	}
	if got := files(union); got["shop"] != "shop/app/models/m.rb" || got["blog"] != "blog/app/models/m.rb" {
		t.Errorf("appended repositories: edge files = %v, want each under its label", got)
	}

	alone := facts.NewStore()
	alone.Add(repo("shop", "")...)
	if err := New().Bind(context.Background(), alone); err != nil {
		t.Fatal(err)
	}
	if got := files(alone); got["shop"] != "app/models/m.rb" {
		t.Errorf("a repository indexed alone: edge file = %q, want the bare path of the calling file", got["shop"])
	}
}

// A call is attributed to the module of the file that declares the caller, not
// to whichever module won the placement of the caller's name. Two production
// modules declaring User#save used to give the winner every call the loser
// made, so the binder derived an edge from a directory that never made it.
func TestBind_ACallIsAttributedToTheModuleOfItsOwnFile(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/models"), module("lib/ext"), module("app/services"),
		symbol("User#save", "app/models/user.rb"),
		symbol("User#save", "lib/ext/user.rb", calls("Mailer#deliver")...),
		symbol("Mailer#deliver", "app/services/mailer.rb"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	edges := derivedEdges(store)
	if _, wrong := edges["app/models -> app/services"]; wrong {
		t.Errorf("credited the call to the module that did not make it: %v", edges)
	}
	if got := edges["lib/ext -> app/services"]; got != 1 {
		t.Errorf("lib/ext -> app/services = %d, want 1: %v", got, edges)
	}
}

// The same call with the declarations read in the other order: the answer does
// not depend on which declaration was read last.
func TestBind_ACallIsAttributedToTheModuleOfItsOwnFileInEitherOrder(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/models"), module("lib/ext"), module("app/services"),
		symbol("User#save", "lib/ext/user.rb", calls("Mailer#deliver")...),
		symbol("User#save", "app/models/user.rb"),
		symbol("Mailer#deliver", "app/services/mailer.rb"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	edges := derivedEdges(store)
	if _, wrong := edges["app/models -> app/services"]; wrong {
		t.Errorf("credited the call to the module that did not make it: %v", edges)
	}
	if got := edges["lib/ext -> app/services"]; got != 1 {
		t.Errorf("lib/ext -> app/services = %d, want 1: %v", got, edges)
	}
}

// A name two production modules of one repository declare resolves to neither.
// Nothing in the graph says which one a reference means, so no edge is derived;
// picking the smallest was an order-free tie-break and still a guess.
func TestBind_ANameTwoModulesDeclareIsRefusedAsATarget(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/models"), module("lib/ext"), module("app/services"),
		symbol("User#save", "app/models/user.rb"),
		symbol("User#save", "lib/ext/user.rb"),
		symbol("Mailer#deliver", "app/services/mailer.rb", calls("User#save")...),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if edges := derivedEdges(store); len(edges) != 0 {
		t.Errorf("derived an edge to a name two modules declare: %v", edges)
	}
}

func openingSymbol(name, file string, relations ...facts.Relation) facts.Fact {
	f := symbol(name, file, relations...)
	f.Props["namespace_only"] = true
	return f
}

// A namespace opening wraps other declarations and adds nothing to the name, so
// the many files that open `Spree` do not make Spree ambiguous: the one file
// that declares it owns it, and a reference to it is an edge into that module.
func TestBind_NamespaceOpeningsDoNotMakeAnOwnedNameAmbiguous(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("core/lib"), module("api/app"), module("admin/app"),
		symbol("Spree", "core/lib/spree.rb"),
		openingSymbol("Spree", "api/app/spree/api.rb"),
		openingSymbol("Spree", "admin/app/spree/admin.rb"),
		symbol("Spree::Admin::Run#call", "admin/app/spree/admin/run.rb", calls("Spree")...),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := derivedEdges(store); got["admin/app -> core/lib"] != 1 {
		t.Errorf("a reference to a namespace one file declares should land there: %v", got)
	}
}

// A reopening that adds methods is a declaration, so two of them still leave the
// name unplaceable, whatever number of bare openings sit beside them.
func TestBind_AReopeningThatAddsMembersStaysAmbiguousBesideOpenings(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/models"), module("modules/costs"), module("app/services"), module("api/app"),
		symbol("WorkPackage", "app/models/work_package.rb"),
		symbol("WorkPackage", "modules/costs/patches/work_package.rb"),
		openingSymbol("WorkPackage", "api/app/work_package.rb"),
		symbol("Mailer#deliver", "app/services/mailer.rb", calls("WorkPackage")...),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := derivedEdges(store); len(got) != 0 {
		t.Errorf("derived an edge to a name two modules declare: %v", got)
	}
}

// A name seen only as openings in several modules is still not placed on a guess.
func TestBind_ANameOnlyOpenedInTwoModulesIsStillRefused(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("a/lib"), module("b/lib"), module("c/lib"),
		openingSymbol("Shared", "a/lib/shared/x.rb"),
		openingSymbol("Shared", "b/lib/shared/y.rb"),
		symbol("Use#call", "c/lib/use.rb", calls("Shared")...),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := derivedEdges(store); len(got) != 0 {
		t.Errorf("derived an edge to a name only opened in two modules: %v", got)
	}
}

func rubyClass(name, file string, relations ...facts.Relation) facts.Fact {
	f := symbol(name, file, relations...)
	f.Props["symbol_kind"] = "class"
	return f
}

// Zeitwerk loads a constant from the file its name spells, so of several
// modules reopening a name the one holding that file owns it. A reopening in a
// plugin's lib with a different file name does not make it ambiguous again.
func TestBind_TheFileZeitwerkLoadsOwnsAReopenedName(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("actionpack/lib"), module("actionpack/lib/abstract_controller"), module("app/services"),
		rubyClass("AbstractController", "actionpack/lib/abstract_controller.rb"),
		rubyClass("AbstractController", "actionpack/lib/abstract_controller/deprecator.rb"),
		symbol("Run#call", "app/services/run.rb", calls("AbstractController")...),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := derivedEdges(store); got["app/services -> actionpack/lib"] != 1 {
		t.Errorf("the reference should land on the file Zeitwerk loads: %v", got)
	}
}

// Two modules each holding the file the name spells are two owners: an engine's
// own app/models/work_package.rb beside the host's. Nothing says which is meant.
func TestBind_TwoFilesZeitwerkWouldLoadLeaveTheNameRefused(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app/models"), module("modules/costs"), module("app/services"),
		rubyClass("WorkPackage", "app/models/work_package.rb"),
		rubyClass("WorkPackage", "modules/costs/app/models/work_package.rb"),
		symbol("Run#call", "app/services/run.rb", calls("WorkPackage")...),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if got := derivedEdges(store); len(got) != 0 {
		t.Errorf("derived an edge to a name two owners hold: %v", got)
	}
}

func TestUnderscore(t *testing.T) {
	for in, want := range map[string]string{"ActiveSupport": "active_support", "OpenProject": "open_project", "HTMLHelper": "html_helper", "Spree": "spree", "Oauth2Token": "oauth2_token"} {
		if got := underscore(in); got != want {
			t.Errorf("underscore(%q) = %q, want %q", in, got, want)
		}
	}
}

// A call through a stored function value reaches code that imports the caller's
// module (it stored the value there), so rolling it up would draw the import
// backwards. Calls the caller names still roll up from the same symbol.
func TestBind_StoredFunctionCallsDeriveNoEdge(t *testing.T) {
	caller := symbol("options.Recommended.ApplyTo", "server/options/recommended.go",
		calls("sample.Options.Config.func1", "admission.New")...)
	caller.SetProp(facts.PropStoredCalls, []string{"sample.Options.Config.func1"})
	store := facts.NewStore()
	store.Add(
		module("server/options"), module("sample/server"), module("admission"),
		caller,
		symbol("sample.Options.Config.func1", "sample/server/start.go"),
		symbol("admission.New", "admission/new.go"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	got := derivedEdges(store)
	if _, ok := got["server/options -> sample/server"]; ok {
		t.Errorf("a stored-function call derived a module edge: %v", got)
	}
	if got["server/options -> admission"] != 1 {
		t.Errorf("a named call from the same symbol must still roll up: %v", got)
	}
}

// An extractor names an import's target at its own granularity: a file stem
// (`src/core/thing`), a file with its extension (`src/core/thing.svelte`), a
// relative path. Each connects the module that holds the file, and a pair
// connected that way is not derived again.
func TestBind_AFileImportConnectsTheModuleThatHoldsIt(t *testing.T) {
	for _, target := range []string{"src/core/thing", "src/core/thing.svelte", "../core/thing"} {
		store := facts.NewStore()
		store.Add(
			module("src/api"), module("src/core"),
			facts.Fact{Kind: facts.KindDependency, Name: "src/api -> " + target, File: "src/api/client.ts", Repo: "app",
				Props:     map[string]any{"language": "typescript"},
				Relations: []facts.Relation{{Kind: facts.RelImports, Target: target}}},
			symbol("ApiClient.fetch", "src/api/client.ts", calls("CoreThing.read")...),
			symbol("CoreThing.read", "src/core/thing.ts"),
		)
		if err := New().Bind(context.Background(), store); err != nil {
			t.Fatal(err)
		}
		if got := derivedEdges(store); len(got) != 0 {
			t.Errorf("import %q already connects src/api -> src/core: derived %v", target, got)
		}
	}
}

// The module graph places a dependency at the module enclosing its file. A
// derived edge sitting at its source module's directory was placed at that
// directory's parent, so the edge left a module that never made the call.
func TestBind_TheModuleGraphReadsADerivedEdgeFromItsSourceModule(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		module("app"), module("app/models"), module("app/jobs"),
		symbol("Order#total", "app/models/order.rb", calls("ImportJob#perform")...),
		symbol("Order#lines", "app/models/a_order.rb", calls("ImportJob#perform")...),
		symbol("ImportJob#perform", "app/jobs/import_job.rb"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	graph := common.BuildModuleGraph(store)
	if got := graph["app/models"]; len(got) != 1 || got[0] != "app/jobs" {
		t.Errorf("app/models imports %v, want [app/jobs]", got)
	}
	if got := graph["app"]; len(got) != 0 {
		t.Errorf("app made no call, yet imports %v", got)
	}
	for _, f := range store.ByKind(facts.KindDependency) {
		if f.PropString(DerivedProp) == derivedFromSymbols && (f.File != "app/models/a_order.rb" || f.Line != 0) {
			t.Errorf("edge sits at %s:%d, want the first file that makes one of its calls", f.File, f.Line)
		}
	}
}

// A module whose imports are complete derives no edge: a compilation unit uses
// another only through an import the extractor read, so a pair with none is a
// symbol edge resolved past what the code can see. A module without the mark, in
// the same store, still derives its edges.
func TestBind_ModuleWithCompleteImportsDerivesNothing(t *testing.T) {
	closed := module("Sources/SaveCore")
	closed.Props[facts.PropImportsComplete] = true
	store := facts.NewStore()
	store.Add(
		closed, module("Sources/DiskCore"), module("App/Feature"),
		symbol("Sources/SaveCore.save", "Sources/SaveCore/Save.swift", calls("Sources/DiskCore.DiskStore.flush")...),
		symbol("App/Feature.run", "App/Feature/Run.swift", calls("Sources/DiskCore.DiskStore.flush")...),
		symbol("Sources/DiskCore.DiskStore.flush", "Sources/DiskCore/DiskStore.swift"),
	)
	if err := New().Bind(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	got := derivedEdges(store)
	if _, ok := got["Sources/SaveCore -> Sources/DiskCore"]; ok {
		t.Errorf("a module with complete imports derived %v", got)
	}
	if _, ok := got["App/Feature -> Sources/DiskCore"]; !ok {
		t.Errorf("a module without the mark derives its edge: %v", got)
	}
}
