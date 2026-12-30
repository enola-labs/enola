// Package orphans implements the "find_orphans" MCP tool, which
// surfaces orphan symbols — code that nothing references — from an Enola
// architectural snapshot, so users can pinpoint dead code to remove.
//
// Engine-boundary note: this package knows nothing about the engine. Register
// takes an accessor that yields the store the latest snapshot published, because
// a tool handler runs per call and must not be pinned to the store that existed
// when it was registered; ExplainSection takes a store outright, because it runs
// once, straight after a snapshot. Keeping the engine out is what lets this code
// live either side of the module boundary.
//
// Detection caveat: many extractors store call/implements edges as UNRESOLVED
// short names (e.g. "handleError", "json.NewDecoder", "HandlerV2.Create") while
// symbol facts carry canonical names (e.g. "internal/app/user.HandlerV2.Create").
// Exact-name reverse lookups therefore match almost nothing. We instead match
// references by short name with a deliberately conservative bias: a symbol counts
// as USED if any reference matches one of its short forms. This errs toward not
// flagging, so we never recommend deleting live code (cost: some real orphans with
// common names are missed). The exception is a Go package-level function, whose
// calls and function values the Go extractor resolves through imports; it is
// matched by package path (see refCandidates). Type usage (a struct used only as a
// field/param/return type) is not an edge in the snapshot at all, so struct/type
// findings are tagged lower-confidence.
package orphans

import (
	"context"
	"fmt"
	"math/bits"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/enola-labs/enola/internal/explainers/common"
	"github.com/enola-labs/enola/internal/explainers/deadmethods"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/mcputil"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Prop keys are the extractors' own string keys, which internal/facts does not
// export as constants. Fact-kind, relation, and symbol-kind values come from it
// (facts.Kind*, facts.Rel*, facts.Symbol*).
const (
	propSymbolKind = "symbol_kind"
	propExported   = "exported"
	// propOverride: symbol fact (Kotlin/Swift/Rust/Dart/C#/C++/Java) → the declaration
	// is an `override`, dispatched polymorphically through its supertype and never
	// referenced by its own literal name (framework lifecycle callbacks, interface
	// implementations). Java only sets it from `@Override`, which is optional, so Java
	// recall is partial by design: a supertype-name match would decide dead-code output
	// on a bare name match, which is not the same kind of fact.
	propOverride = "override"
	// propRequirement: a Swift protocol's requirement, a method with no body. It is
	// a contract its conforming types implement, reached through generics and
	// conformances the graph does not all record, and not deletable on its own, so
	// it is judged as an override is.
	propRequirement = "requirement"
	// propDIProvider: symbol fact (Kotlin) → a Dagger/Hilt @Provides/@Binds method,
	// invoked reflectively by the DI container, never by name.
	propDIProvider = "di_provider"
	// propAndroidComponent: symbol fact (Kotlin) → the Android component role
	// (activity, fragment, service, composable, …). The manifest/runtime-instantiated
	// roles are entry points with no in-code caller by construction.
	propAndroidComponent = "android_component"
	// propIOSComponent: symbol fact (Swift) → the iOS component role (swiftui_app,
	// swiftui_view, viewcontroller, viewmodel, …). Only the runtime-instantiated
	// role is an entry point; the rest are constructed by app code and their edges
	// are tracked. See iosEntryPointComponents.
	propIOSComponent = "ios_component"
	propHandler      = "handler" // route fact → its handler symbol (e.g. "h.GetByCode")
	// propWebComponent: symbol fact (TS/JS) → the React/Vue role (component, hook,
	// route_handler, composable). Rendered via JSX, wired by a data-driven route
	// table, or dispatched by the framework — usage that is only partially captured
	// as edges — so a TS/JS orphan of this shape is a lead to verify, not a certainty.
	propWebComponent = "web_component"
	// propLanguage: symbol fact → the source language ("typescript" for both TS & JS).
	// Confidence is language-aware: TS/JS usage (JSX, dynamic import, string dispatch)
	// is less completely edge-tracked than a plain Go/Rust call graph.
	propLanguage  = "language"
	propReexports = "reexports" // dependency fact (Python __init__.py) → re-exported short names
	// propCLICommand: symbol fact (Python) → a click/Typer CLI command or group
	// (@cli.command, @app.group). Registered with and dispatched by the CLI
	// framework, never called by name — an entry point, not dead code.
	propCLICommand = "cli_command"
	// propFrameworkRegistered: symbol fact → registered with a framework rather than
	// called by name: a Python function registered by a decorator (FastAPI
	// @app.exception_handler/@app.middleware/@app.on_event, Modal @app.function/
	// @app.local_entrypoint), or a TypeScript function held by an object literal that
	// was handed to a call (a store factory's actions, an RTK Query endpoint). The
	// receiver invokes it; nothing calls it by name, so it has no incoming call edge by
	// construction — an entry point, not dead code.
	propFrameworkRegistered = "framework_registered"
	// propObjectMember: symbol fact (TS/JS) → a function held by an object literal.
	// The object is a value: it is registered in a table, passed as a strategy, or
	// called through an interface far more often than by name, so a member nothing
	// names is weak evidence of dead code.
	propObjectMember = "object_member"
	// propCompileTimeContext marks a Rust function declared inside a const/static
	// initializer. Such a body can intentionally exist only for compile-time
	// type-checking or diagnostics, so absent runtime callers are weak evidence.
	propCompileTimeContext = "compile_time_context"
	// propSpringComponent: symbol fact (Java/Kotlin) → the Spring stereotype role
	// (a non-empty string: component/service/repository/controller/configuration).
	// The class is instantiated and wired by the Spring container via classpath
	// scanning, never referenced by its own name in code, so an unreferenced one is
	// an entry point, not dead code. (Dagger @Component interfaces carry di_component,
	// not this prop, so they are unaffected.)
	propSpringComponent = "component"
	// propDubboActivate: symbol fact (Java) → an Apache Dubbo @Activate SPI extension.
	// Instantiated by name by Dubbo's ExtensionLoader from a META-INF/dubbo service
	// file, never referenced in code — an entry point, not dead code.
	propDubboActivate = "dubbo_activate"
	// propScannedPlugin: symbol fact (Java) → a class discovered by runtime classpath
	// scanning for a plugin annotation (ThingsBoard @RuleNode). Instantiated by the
	// framework, never referenced by its own name — an entry point, not dead code.
	// (Dubbo SPI impls registered only in a META-INF service file are rescued instead
	// by a KindFileRef reference the Java extractor now emits, not by this prop.)
	propScannedPlugin = "scanned_plugin"
	// propAnonymous: symbol fact → a declaration the source leaves unnamed, given a
	// synthetic name (Dart `extension on T { ... }`). No source can spell that name, so
	// it is never referenced; its members are the candidates.
	propAnonymous = "anonymous"
	// propDynamicSendPrefixes: file-scope fact → static prefixes of interpolated
	// dispatch symbols (`:"report_#{type}"` → "report_"). Methods with these prefixes
	// are invoked by computed name (public_send/send) and have no call edge.
	propDynamicSendPrefixes = "dynamic_send_prefixes"
	// propReachedDynamicallyFrom: symbol fact (TS/JS) → the files where a computed
	// lookup on a namespace import of its module (`ns[key]`, a key the code does not
	// pin down) may read it. No edge is drawn, so it can still be reported, but only
	// as a weak lead.
	propReachedDynamicallyFrom = "reached_dynamically_from"
	// propBehindMacro: symbol fact (C/C++) → a function the parser read as a member
	// of its return type because of a macro in front of its name. The macro is an
	// export, a calling convention or an attribute, and what uses such a function
	// (a binding, a loader, a pointer table, another macro) is mostly no call.
	propBehindMacro = "behind_macro"
)

// Orphan classes.
const (
	classIsolated     = "isolated"     // no references in OR out
	classUnreferenced = "unreferenced" // no references in, but references others
	// classTestOnly: referenced, but only by test code (a spec or test file). The
	// application never reaches it, so it is dead in production and kept alive by its
	// own tests: deleting it means deleting those tests too. It is a lead, not a
	// deletion, and it is reported apart from the two dead classes above.
	classTestOnly = "test-only"
)

// modeTestOnly is the find_orphans mode that returns only test-only symbols. The
// class is spelled with a hyphen, the mode with an underscore like every other
// enumerated tool argument.
const modeTestOnly = "test_only"

// Confidence tiers.
const (
	confHigh   = "high"   // plain calls: incoming usage reliably captured as edges
	confMedium = "medium" // struct/class/interface: instantiate/inject/implement edges ARE tracked, so an orphan is a strong (but not certain — outside Go, type usage isn't tracked) dead-code lead
	confLow    = "low"    // method/type/const/var: usage is not edge-tracked
)

// UsageTracked reports whether this orphan's kind has its incoming usage reliably
// captured as edges — i.e. we can actually tell whether it is used. True for the
// high (function calls) and medium (class/interface instantiate/inject/implement)
// tiers; false only for the low tier, whose usage is NOT edge-tracked (methods,
// types, consts, vars), so a "low" orphan is a weak lead rather than a real
// finding. Consumers that must not raise false positives should count only
// UsageTracked orphans.
func (o Orphan) UsageTracked() bool { return o.Confidence != confLow }

// isUsageKind reports whether a relation kind represents a real symbol→symbol
// usage edge (as opposed to the structural "declares" or module-level "imports").
func isUsageKind(kind string) bool {
	switch kind {
	case facts.RelCalls, facts.RelImplements, facts.RelInstantiates, facts.RelInjects, facts.RelNames:
		return true
	}
	return false
}

// symInput is the per-symbol input to the pure classifier.
type symInput struct {
	Name    string
	Kind    string // symbol_kind: function, method, struct, interface, type, class, constant, variable
	File    string
	Line    int
	Repo    string
	Package string // declaring module (the declares-relation target)
	// ImportName is a Go symbol's name as code in another repository writes it,
	// under its module path ("github.com/acme/auth.DefaultConfig" for "..DefaultConfig").
	// Empty unless the repository's root package carries its module path.
	ImportName string
	Exported   bool
	UsageOut   bool // has at least one outgoing usage edge
	// Claimed records that the dead-methods explainer already reports this method.
	// That explainer asks the narrower question it can answer on Ruby, scoped to the
	// surfaces whose callers the graph can actually see, and leaves out the ones
	// where a name index reads wrong (models, controllers, views, serializers).
	// Where both can see a method, the scoped answer is the one worth reporting.
	Claimed bool
	// Framework/DI entry points: reached by the runtime/container via dispatch, not
	// by a call edge, so an absent incoming reference does not mean dead code.
	Override         bool   // an `override` — dispatched through its supertype
	DIProvider       bool   // a Dagger/Hilt @Provides/@Binds method
	AndroidComponent string // android_component role (activity, fragment, composable, …)
	IOSComponent     string // ios_component role (swiftui_app, swiftui_view, viewcontroller, …)
	WebComponent     string // web_component role (component, hook, route_handler, composable)
	Language         string // source language ("typescript" covers TS & JS)
	CLICommand       bool   // Python click/Typer CLI command/group — framework-dispatched
	FrameworkReg     bool   // Python decorator-registered handler (FastAPI/Modal) — framework-invoked
	ObjectMember     bool   // a function held by a TS/JS object literal — reached through the object
	Generated        bool   // declared in codegen output — unused surface is not a cleanup target
	CompileTime      bool   // Rust const/static-local function — may exist for compiler diagnostics only
	SpringComponent  string // Spring stereotype role (component/service/…) — container-instantiated
	DubboActivate    bool   // Apache Dubbo @Activate SPI extension — ExtensionLoader-instantiated
	ScannedPlugin    bool   // classpath-scanned plugin class (e.g. ThingsBoard @RuleNode)
	Anonymous        bool   // an unnamed Dart extension under a synthetic name nothing can spell
	// FrameworkRoot: the framework-roots binder marked the symbol, or one of a class's
	// own members, as invoked by a framework (a routed action, a job, a registry
	// contract, …). Its callers are the framework, so no reference is expected.
	FrameworkRoot bool
	// MainHolder: a Java class declaring a static main, which the launcher runs
	// by naming the class on its command line or in a manifest.
	MainHolder bool
	// Published: the symbol's module, or one above it, ships as a package
	// (facts.PropPublished). Its exported surface is written for callers outside
	// the repository, so tests may be its only in-repo callers by design.
	Published bool
	// Private: the language lets only the declaring type name it (facts.PropPrivate).
	// A use credited from another file is another symbol's of the same name.
	Private bool
	// ProjectSource: the file's path reads as test code and its project says otherwise
	// (msbuildProjects.ownSource).
	ProjectSource bool
	// TestTarget: the file is in a SwiftPM target the manifest makes test code (a
	// test target, or a library named as test support), wherever its directory is.
	TestTarget bool
	// TestSupport: the file's path does not read as test code, but only tests use
	// it (testSupportFiles). It is excluded as a test file is.
	TestSupport bool
	// QualifiedOnly: a Swift type nested in another type. Swift names it by its
	// bare name only inside its outer type, and the extractor binds every such use
	// to the full name, so only a reference to the full name is a use of it; its
	// last segment alone would credit every same-named nested type (each Codable
	// type's CodingKeys, each feature's State).
	QualifiedOnly bool
	// ReachedDynamically: the files of the computed namespace lookups that may read
	// this export (propReachedDynamicallyFrom).
	ReachedDynamically []string
	// ToolConfig: what a tool's config file exports for the tool (facts.PropToolConfig).
	ToolConfig bool
	// BehindMacro: declared behind a macro (propBehindMacro).
	BehindMacro bool
}

// Orphan is a single reported orphan symbol.
type Orphan struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Class      string `json:"class"`      // isolated | unreferenced | test-only
	Confidence string `json:"confidence"` // high | medium | low
	Package    string `json:"package,omitempty"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Repo       string `json:"repo,omitempty"`
	Exported   bool   `json:"exported"`
	Note       string `json:"note,omitempty"`
}

// options carries the resolved (defaulted) tool arguments into the pure core.
type options struct {
	Mode               string // both | isolated | unreferenced | test_only
	Kind               string
	Package            string
	Repo               string
	Visibility         string // all | exported | unexported
	Confidence         string // "" (all) | high | low
	IncludeTests       bool
	IncludeEntrypoints bool
	// deadOnly leaves test-only symbols out of mode=both. The consumers that predate
	// the class (the orphan_class annotation and the explain summary) count dead code
	// only: a symbol its tests still call was never in their numbers, and putting it
	// there would move every baseline taken before the class existed.
	deadOnly bool
}

// isTestPath reports whether a repo-relative file path is test or test-support
// code (test trees, and the mocks/fixtures/helpers that exist only to serve them).
// This matters because test files are excluded from the snapshot by config ignore,
// so the tests that consume a mock or helper aren't in the graph — without the
// exclusion, such test-support code is mis-reported as dead because its only
// callers are invisible.
//
// The rule itself lives in the OSS module (facts.IsTestPath). It used to be a local
// copy, one of three that had drifted apart in both directions — this one was
// missing `Tests`/`Mocks`/`__tests__` (1959 false orphans on a production iOS app, 34.5%
// of every orphan the repo reported) while perf's copy was missing the Gradle/KMP
// source sets, and the OSS god-class/hotspots explainers had no path check at all.
//
// Two of this copy's own rules were fixed/28 defects and did NOT survive the merge:
// `strings.Contains(p, "_test.")` claimed the production ActiveJob
// `finish_onboarding_ab_test.rb`, and an unqualified `test_` prefix claimed
// `app/jobs/test_job.rb` and superset's `superset/cli/test_db.py`. Real Ruby and
// Python tests live in a `spec/`/`test/`/`tests/` tree, which the segment rules
// already claim, so those two rules only ever removed production code from the
// analysis. See internal/facts/testpath.go for the measurements.
func isTestPath(p string) bool { return facts.IsTestPath(p) }

// spmTestTargets holds, per repository, the directories of the SwiftPM targets
// whose module the manifest made test code (module_role=test with spm_target): a
// test target or a test-support library, wherever the manifest puts it. The path
// rule only knows Tests/ and Sources/<Name>TestSupport.
type spmTestTargets map[string]map[string]bool

func spmTestTargetsOf(store *facts.Store) spmTestTargets {
	var out spmTestTargets
	for f := range store.OfKind(facts.KindModule) {
		if f.PropString("spm_target") == "" || f.PropString(facts.PropModuleRole) != facts.ModuleRoleTest {
			continue
		}
		if out == nil {
			out = spmTestTargets{}
		}
		if out[f.Repo] == nil {
			out[f.Repo] = map[string]bool{}
		}
		out[f.Repo][f.Name] = true
	}
	return out
}

// contains reports whether file is inside one of repo's test targets.
func (t spmTestTargets) contains(repo, file string) bool {
	dirs := t[repo]
	if len(dirs) == 0 {
		return false
	}
	for d := path.Dir(file); d != "." && d != "/" && d != ""; d = path.Dir(d) {
		if dirs[d] {
			return true
		}
	}
	return false
}

// msbuildProjects holds the MSBuild projects of a snapshot by repository and directory,
// true for one that is not a test project.
type msbuildProjects map[[2]string]bool

func msbuildProjectsOf(store *facts.Store) msbuildProjects {
	var out msbuildProjects
	for f := range store.OfKind(facts.KindModule) {
		if !f.PropBool("msbuild") {
			continue
		}
		if out == nil {
			out = msbuildProjects{}
		}
		// A project of test code need not say so: shared test infrastructure and test
		// tools carry the word in their path and no test SDK.
		out[[2]string{f.Repo, f.Name}] = f.PropString(facts.PropModuleRole) != facts.ModuleRoleTest &&
			!strings.Contains(f.Name, "Test")
	}
	return out
}

// ownSource reports whether a .NET file whose path reads as test code only by a directory
// named with Tests is source of the project it is inside of.
func (m msbuildProjects) ownSource(f *facts.Fact) bool {
	if len(m) == 0 || !isTestPath(f.File) {
		return false
	}
	switch f.PropString(propLanguage) {
	case "csharp", "vbnet", "fsharp":
	default:
		return false
	}
	for dir := factpath.Dir(f.File); dir != "" && dir != "."; dir = factpath.Dir(dir) {
		if production, ok := m[[2]string{f.Repo, dir}]; ok {
			return production && !facts.IsTestPathBelow(dir, f.File)
		}
	}
	return false
}

// isDunder reports whether a bare name is a Python dunder (e.g. "__init__",
// "__enter__"). Dunders are invoked implicitly by the runtime, never referenced
// by name, so they must not be reported as orphans.
func isDunder(bareName string) bool {
	return len(bareName) > 4 &&
		strings.HasPrefix(bareName, "__") && strings.HasSuffix(bareName, "__")
}

// lastSeg returns the substring after the final name separator ('.' or '#').
// "json.NewDecoder" → "NewDecoder"; "handleError" → "handleError";
// "PostsController#markdown_id" → "markdown_id" (Ruby instance methods).
func lastSeg(s string) string {
	if i := strings.LastIndexAny(s, ".#"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// candidateNames returns the short forms a symbol may be referenced by. The
// canonical name has the form "<pkg/dir>.<Sym>" or "<pkg/dir>.<Recv>.<Method>";
// the package directory uses '/' separators and attaches the symbol with '.'.
// Ruby instance methods use '#' as the receiver/method separator
// ("PostsController#markdown_id"), so both '.' and '#' are treated as name
// separators. Methods yield {Method, Recv.Method}; everything else yields {Sym}.
func candidateNames(name, kind string) []string {
	tail := name
	if i := strings.LastIndex(tail, "/"); i >= 0 {
		tail = tail[i+1:]
	}
	parts := strings.FieldsFunc(tail, func(r rune) bool { return r == '.' || r == '#' })
	n := len(parts)
	if n == 0 {
		return nil
	}
	// Strip a leading "::" — a top-level reopened class is named "::Post" but is
	// referenced as the bare "Post".
	final := strings.TrimPrefix(parts[n-1], "::")
	if final == "" {
		return nil
	}
	var out []string
	if kind == facts.SymbolMethod && n >= 2 {
		out = []string{final, strings.TrimPrefix(parts[n-2], "::") + "." + final}
	} else {
		out = []string{final}
	}
	// Ruby constants nest with "::"; a reference from inside the enclosing module
	// uses the short (last) segment, so match "AdPlugin::HouseAdSerializer" against
	// a bare "HouseAdSerializer" too. Other languages carry no "::", so this is a
	// no-op for them.
	if i := strings.LastIndex(final, "::"); i >= 0 {
		if seg := final[i+2:]; seg != "" {
			out = append(out, seg)
		}
	}
	// Ruby setters: `def foo=` yields the symbol "…foo=", but a call site `x.foo = v`
	// records the method as "foo" (no "="). Match the setter against that bare form
	// (and the "Recv.foo" form) so a setter used only via assignment is not mis-reported
	// as dead. Conservative: this only ADDS candidates, so it can never create a false
	// orphan (worst case, a getter call also keeps the same-named setter alive).
	if base, ok := strings.CutSuffix(final, "="); ok && base != "" {
		out = append(out, base)
		if kind == facts.SymbolMethod && n >= 2 {
			out = append(out, strings.TrimPrefix(parts[n-2], "::")+"."+base)
		}
	}
	// A declaration named with its file (`Lens.id@ProjectLenses_swift`, a member of a
	// Swift constrained extension) is referenced by its own name, which a use the
	// extractor could not tell apart from its namesakes arrives as. Additive, as above.
	if base := trimFileQualifier(final); base != final {
		out = append(out, base)
		if kind == facts.SymbolMethod && n >= 2 {
			out = append(out, strings.TrimPrefix(parts[n-2], "::")+"."+base)
		}
	}
	return out
}

// trimFileQualifier returns a final name segment less the `@<file>` qualifier a
// same-named declaration distinct per file carries (`id@ProjectLenses_swift`,
// `id@ProjectLenses_swift@2`); a segment without one, or led by `@`, unchanged.
func trimFileQualifier(seg string) string {
	if i := strings.IndexByte(seg, '@'); i > 0 && i < len(seg)-1 && !strings.Contains(seg[i:], "/") {
		return seg[:i]
	}
	return seg
}

// bareName returns a symbol's unqualified name (its final '.'-segment), less a
// file qualifier.
func bareName(name string) string { return trimFileQualifier(lastSeg(name)) }

// overridesUnseen reports whether a method calls its own name on a parent the graph does
// not have: the parent declares it, and dispatches to it.
func overridesUnseen(f *facts.Fact) bool {
	supers := f.PropStrings(facts.PropUnresolvedSuper)
	if len(supers) == 0 {
		return false
	}
	name := bareName(f.Name)
	if i := strings.LastIndex(name, "::"); i >= 0 { // PHP
		name = name[i+2:]
	}
	return slices.Contains(supers, name)
}

// refCandidates returns the forms a reference to sym may take. It is candidateNames
// for every symbol but one kind: a Go package-level function, which is matched by its
// full name and by its package-qualified form (`git.CreateBranch` for
// `modules/git.CreateBranch`), never by its bare name.
//
// The Go extractor resolves a call through the file's import table, so a call to
// that function arrives as its full name, and a handler registered by its package
// (`repo.CreateBranch` in a route) arrives package-qualified. The bare name joined
// it to every same-named thing in the repository instead: two route handlers called
// CreateBranch in other packages, and seven calls to a Repository method called
// GetBranchCommitID, kept two package-level functions alive that nothing calls. Go
// functions handed over as values are recorded as edges too (see
// goextractor/funcvalues.go), which is what makes the narrower match safe.
//
// Every symbol is also matched by its own full name. A Go type is named by its
// package's import path ("example.com/shop/internal/cart.line"), and a reference to
// it from a field, a literal or a signature arrives in exactly that form, which
// collect records under the full name only (isForeignGoType cannot tell the
// module's own import path from another module's).
func refCandidates(sym symInput) []string {
	if sym.QualifiedOnly {
		return []string{sym.Name}
	}
	if sym.Kind != facts.SymbolFunc || !strings.HasSuffix(sym.File, ".go") {
		out := candidateNames(sym.Name, sym.Kind)
		if !slices.Contains(out, sym.Name) {
			out = append(out, sym.Name)
		}
		if sym.ImportName != "" {
			out = append(out, sym.ImportName)
		}
		return out
	}
	out := []string{sym.Name}
	if q := pkgQualified(sym.Name); q != sym.Name && !strings.HasPrefix(q, ".") {
		out = append(out, q)
	}
	if sym.ImportName != "" {
		out = append(out, sym.ImportName)
	}
	return out
}

// isForeignGoType reports a Go type target under another module's import path, the
// form the Go extractor gives a type it does not declare ("github.com/acme/auth.Config").
func isForeignGoType(target string) bool {
	host, _, ok := strings.Cut(target, "/")
	return ok && strings.Contains(host, ".")
}

// goImportName is a Go symbol's name under its module path, the inverse of the
// graph's normalizeExternalTarget: a consumer in another repository keeps the import
// path in its call targets and route handlers, while the library's own facts name the
// package by its directory, "." for the root ("..DefaultConfig").
func goImportName(name, modulePath string) string {
	if rest, ok := strings.CutPrefix(name, ".."); ok {
		return modulePath + "." + rest
	}
	slash := strings.LastIndex(name, "/")
	dot := strings.Index(name[slash+1:], ".")
	if dot <= 0 {
		return ""
	}
	dot += slash + 1
	return modulePath + "/" + name[:dot] + "." + name[dot+1:]
}

// pkgQualified drops the directory of a Go-style name, keeping the package's own
// segment: `routers/web/repo.CreateBranch` becomes `repo.CreateBranch`, which is how
// a reference written in source names it. A name with no directory is returned
// unchanged.
func pkgQualified(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// familyKey is the key a short form of a test reference is recorded under: the
// name, scoped to the test's language family. NUL never occurs in a name.
func familyKey(fam uint16, name string) string {
	return "\x00" + string(rune('A'+bits.TrailingZeros16(fam))) + name
}

// allFamilies is every family bit, the families a symbol of a language with none
// is looked up under.
var allFamilies = facts.LanguageFamilyBits()

// eachCandidate calls fn with the summary of every key a symbol of lang matches
// for cands: each name as it is, then under its own family's familyKey, or every
// family's when lang has none (C and C++ are called from Swift and Objective-C
// tests, Go only from Go). fn gets the unscoped name; it stops the walk by
// returning true, and eachCandidate reports whether it did.
//
// The scoped keys are built in one buffer and never become strings: a map index
// through string(bytes) allocates nothing, and this runs for every symbol, eleven
// times per name for a C repository.
func (r refIndex) eachCandidate(cands []string, lang string, fn func(cand string, s *refSummary) bool) bool {
	for _, c := range cands {
		if fn(c, r[c]) {
			return true
		}
	}
	own := [1]uint16{facts.LanguageFamily(lang)}
	fams := own[:]
	if own[0] == 0 {
		fams = allFamilies
	}
	var buf [96]byte
	for _, c := range cands {
		for _, f := range fams {
			if fn(c, r[string(scopedKey(buf[:0], f, c))]) {
				return true
			}
		}
	}
	return false
}

// scopedKey appends familyKey(fam, name) to buf.
func scopedKey(buf []byte, fam uint16, name string) []byte {
	buf = append(buf, 0, byte('A'+bits.TrailingZeros16(fam)))
	return append(buf, name...)
}

var csharpFamily = facts.LanguageFamily("csharp")

// isBareName reports a reference written without any qualifier.
func isBareName(name string) bool {
	return !strings.ContainsAny(name, "./:\\#")
}

// referencedByOther reports whether any source other than the symbol itself
// references one of the symbol's short forms. Self-references (e.g. recursion)
// do not count as use.
func referencedByOther(sym symInput, refSources refIndex) bool {
	return refSources.eachCandidate(refCandidates(sym), sym.Language, func(_ string, s *refSummary) bool {
		return s.referenced(sym.Name)
	})
}

// referencedInProduction is referencedByOther counting production sources only:
// a test file calling the symbol does not make it used.
func referencedInProduction(sym symInput, refSources refIndex) bool {
	return refSources.eachCandidate(refCandidates(sym), sym.Language, func(_ string, s *refSummary) bool {
		return s.referencedInProduction(sym.Name)
	})
}

// isDataMemberKind reports whether a kind is a data member (struct/union field,
// package-level variable or constant). Few extractors emit their usage as an edge (Go's
// package variables, Java's fields), so in the other languages every one would be flagged
// as an orphan (on large C codebases like the Linux kernel, hundreds of thousands of
// struct fields that swamp the real dead-code signal). They are excluded from the default
// analysis but remain reachable via an explicit kind= filter.
func isDataMemberKind(kind string) bool {
	return kind == facts.SymbolVariable || kind == facts.SymbolConstant
}

// frameworkLoadedSegments mark directory trees that are not shippable application
// code we would ever flag as dead. Their symbols are unreferenced-by-name by
// construction, so each would be a false positive — pure noise in the aggregate,
// exactly like test trees:
//   - migrate / post_migrate: Rails migrations, run once by ActiveRecord by
//     filename and never referenced by name (the single largest dead-code-noise
//     bucket on a Rails app like Discourse — thousands of one-shot classes).
//   - script: standalone scripts / one-off entry points, invoked directly.
//   - vendor: vendored third-party code, not ours to clean up (and only partially
//     covered by the OSS generated-path filter).
//
// They are dropped from the default analysis but stay reachable via an explicit
// package= filter (mirrors the data-member kind= opt-in).
var frameworkLoadedSegments = map[string]bool{
	"migrate": true, "post_migrate": true, // Rails db/migrate, db/post_migrate
	"script": true, "scripts": true,
	"vendor": true,
}

// isFrameworkLoadedPath reports whether a repo-relative file path is in a
// framework-loaded / non-app tree (see frameworkLoadedSegments).
func isFrameworkLoadedPath(p string) bool {
	generators := false
	for _, part := range strings.Split(p, "/") {
		if frameworkLoadedSegments[part] {
			return true
		}
		// A generator's templates/ (Rails, Thor: lib/generators/<name>/templates/)
		// holds files the generator copies into an application. They never run in
		// the repository that holds them, so they have no caller there.
		if generators && part == "templates" {
			return true
		}
		generators = generators || part == "generators"
	}
	return false
}

// isScopePseudoSymbol reports whether a symbol name is a Rails model `scope:<name>`
// pseudo-symbol. The Ruby extractor emits each `scope :foo` as a receiver-less
// `scope:foo` symbol, but scopes are invoked via dynamic class-method dispatch
// (Model.foo, chained), never by that literal name — so, like dunders, they can
// never match a reference and would always be (falsely) reported, polluting the
// high-confidence bucket. Excluded unconditionally.
func isScopePseudoSymbol(name string) bool {
	return strings.HasPrefix(name, "scope:")
}

// rubyImplicitHooks are Ruby class/module/object lifecycle callbacks invoked
// implicitly by the runtime (never by an explicit by-name call): the interpreter
// calls `inherited` when a class is subclassed, `included`/`extended`/`prepended`
// when a module is mixed in, `method_missing`/`respond_to_missing?` on dispatch,
// `initialize` via `.new`, and so on. Like Python dunders they can never match a
// reference and would always be (falsely) reported. Excluded for Ruby symbols.
var rubyImplicitHooks = map[string]bool{
	"inherited": true, "included": true, "extended": true, "prepended": true,
	"method_missing": true, "respond_to_missing?": true,
	"method_added": true, "method_removed": true, "method_undefined": true,
	"singleton_method_added": true, "singleton_method_removed": true, "singleton_method_undefined": true,
	"const_missing": true, "append_features": true, "prepend_features": true, "extend_object": true,
	"initialize": true, "initialize_copy": true, "initialize_dup": true, "initialize_clone": true,
	"coerce": true, "to_proc": true,
}

// rubyFrameworkHooks are convention methods that popular Ruby frameworks invoke by
// reflection on classes that define/override them — never by an explicit call in
// app code, so they carry no call edge and would always be (falsely) reported.
// Unlike the language-level rubyImplicitHooks these are library conventions; the
// list is intentionally curated (specific, low-collision names) and extensible.
var rubyFrameworkHooks = map[string]bool{
	// GraphQL-Ruby: the gem calls these on schema/type/field/mutation/resolver classes.
	"authorized?": true, "authorizes_object?": true,
	"unauthorized_object": true, "unauthorized_field": true,
	"visible?": true, "accessible?": true,
	"coerce_input": true, "coerce_result": true, "scope_items": true,
	// ActionCable channels.
	"subscribed": true, "unsubscribed": true,
	// Rails AbstractController reflection.
	"action_methods": true,
	// Rails ActiveRecord single-table-inheritance reflection (invoked by the ORM).
	"find_sti_class": true, "sti_class_for": true, "sti_name": true,
	"polymorphic_name": true, "discriminate_class_for_record": true,
}

// isRubyImplicitHook reports whether a Ruby (.rb) symbol's bare name is a runtime
// lifecycle hook (rubyImplicitHooks) or a framework-invoked convention method
// (rubyFrameworkHooks). Gated on the file extension so identically named methods in
// other languages are unaffected.
func isRubyImplicitHook(file, bareName string) bool {
	return strings.HasSuffix(file, ".rb") && (rubyImplicitHooks[bareName] || rubyFrameworkHooks[bareName])
}

// insideRubyType reports whether name is typ, one of its members, or declared in a type
// nested in it.
func insideRubyType(name, typ string) bool {
	rest, ok := strings.CutPrefix(name, typ)
	return ok && (rest == "" || rest[0] == '#' || rest[0] == '.' || strings.HasPrefix(rest, "::"))
}

// phpMagicMethods are the methods PHP itself calls.
var phpMagicMethods = map[string]bool{
	"__construct": true, "__destruct": true, "__call": true, "__callStatic": true,
	"__get": true, "__set": true, "__isset": true, "__unset": true,
	"__sleep": true, "__wakeup": true, "__serialize": true, "__unserialize": true,
	"__toString": true, "__invoke": true, "__set_state": true, "__clone": true,
	"__debugInfo": true,
}

// isPHPMagicMethod reports whether a PHP symbol named "Class::method" is a magic
// method. Gated on the file extension, as isRubyImplicitHook is.
func isPHPMagicMethod(file, name string) bool {
	if !strings.HasSuffix(file, ".php") {
		return false
	}
	i := strings.LastIndex(name, "::")
	return i >= 0 && phpMagicMethods[name[i+2:]]
}

// constReceiverRefs returns the constant-receiver short forms implied by a
// "Recv.method" usage target. Extractors record a call on a constant as
// "Foo.bar" / "Ns::Class.method"; the receiver constant ("Foo", "Ns::Class") is
// itself used, but that use never appears as a standalone edge — so a class
// referenced only as a call receiver (e.g. Ruby `PostCreator.create`, with no
// instantiates edge) looks unreferenced. We fold the receiver in as a use. Only
// uppercase-initial receivers (constants/types) qualify, so lowercase variable
// receivers and package qualifiers (Go `json.NewDecoder`) are not mistaken for a
// class reference. This only ever ADDS references, so it can never turn live code
// into a false orphan — consistent with the package's conservative bias.
//
// PHP and C++ write the same call as "Ns\Class::method", with no "." at all, and
// the method is as often the framework's as the class's own (`Order::query()` is
// Eloquent's), so the receiver is the only part of it that names anything declared.
func constReceiverRefs(target string) []string {
	i := strings.LastIndex(target, ".")
	if i <= 0 {
		i = strings.LastIndex(target, "::")
	}
	if i <= 0 {
		return nil
	}
	recv := target[:i]
	if r := rune(recv[0]); r < 'A' || r > 'Z' {
		return moduleTypeReceiver(recv)
	}
	out := []string{recv}
	if j := strings.LastIndex(recv, "::"); j >= 0 {
		if tail := recv[j+2:]; tail != "" {
			out = append(out, tail)
		}
	}
	return out
}

// moduleTypeReceiver folds a receiver that is a type reached through a dotted module
// path, a lowercase module and then a capitalized name: Python's
// `shop.models.Order.STATUS`, a JVM `com.shop.config.Order.copy`. The type is used,
// under its own name and under the slash-separated module path a Python symbol is
// named by (`shop/models.Order`). A receiver whose last but one segment is
// capitalized is a member, not a module (`Holder.Outer` in a C# name), and a path
// with a slash is a Go import path, whose capitalized names are exported functions
// as often as types (`pkg.Open.func2` is a closure of Open): both fold to nothing.
func moduleTypeReceiver(recv string) []string {
	dot := strings.LastIndex(recv, ".")
	if dot <= 0 || dot == len(recv)-1 || strings.Contains(recv, "/") {
		return nil
	}
	mod, typ := recv[:dot], recv[dot+1:]
	if typ[0] < 'A' || typ[0] > 'Z' {
		return nil
	}
	seg := mod[strings.LastIndex(mod, ".")+1:]
	if seg == "" || seg[0] < 'a' || seg[0] > 'z' {
		return nil
	}
	out := []string{recv}
	if strings.Contains(mod, ".") {
		out = append(out, strings.ReplaceAll(mod, ".", "/")+"."+typ)
	}
	return out
}

// selfReceiverRefs returns the bare method name implied by a self-qualified usage
// target. Extractors normally reduce same-object dispatch to a bare method name,
// but as a defense in depth (across languages) we also fold any target shaped
// `self.X`, `self.class.X`, `cls.X`, `this.X`, or `self::X` down to `X` — so a
// method reached only via such a dynamic self-dispatch is not mis-reported as an
// unreferenced orphan. Like constReceiverRefs this only ever ADDS references, so
// it can never turn live code into a false orphan.
func selfReceiverRefs(target string) []string {
	var recv, method string
	if i := strings.LastIndex(target, "."); i > 0 && i < len(target)-1 {
		recv, method = target[:i], target[i+1:]
	} else if i := strings.LastIndex(target, "::"); i > 0 && i < len(target)-2 {
		recv, method = target[:i], target[i+2:]
	} else {
		return nil
	}
	switch recv {
	case "self", "self.class", "self.singleton_class", "cls", "this", "klass":
		return []string{method}
	}
	return nil
}

// androidEntryPointComponents are Android component roles instantiated by the
// framework/runtime (via the manifest, the Compose runtime, WorkManager, or a
// ViewModelProvider) rather than by app code — so they have no incoming call edge
// by construction and must not be reported as orphans, like main/init. Roles that
// ARE ordinary app classes reached through DI (repository, usecase, di_module) are
// deliberately omitted so a genuinely dead one is still surfaced.
var androidEntryPointComponents = map[string]bool{
	"application": true, "activity": true, "fragment": true, "service": true,
	"broadcast_receiver": true, "content_provider": true, "worker": true,
	"composable": true, "viewmodel": true,
}

// iosEntryPointComponents are iOS component roles instantiated by the SwiftUI
// runtime rather than by app code, so they have no incoming call edge by
// construction — like main/init. The Android set above is deliberately NOT
// mirrored: app code constructs a SwiftUI View from its parent's body, a ViewModel
// via @StateObject, and a UIViewController from a coordinator, and those edges ARE
// tracked, so an unreferenced one is real dead code. Measured across
// my-golf-journal-ios and a production iOS app: 0 of 25 viewcontroller symbols are orphans,
// and each of the 6 uiview orphans is genuinely unused — rescuing either role would
// suppress real findings to fix nothing.
var iosEntryPointComponents = map[string]bool{
	"swiftui_app": true,
}

// isTestEntryName reports a test entry point recognised by its name, in the one
// file kind whose runner collects that name: Go's Test/Benchmark/Example/Fuzz
// functions in a _test.go file, and the Test* classes and test_* functions that
// pytest and unittest collect from a test*.py or *_test.py module (unittest's and
// Django's discovery pattern is test*.py, which also covers a Django app's
// tests.py). Python test modules outside a test tree are indexed as production
// (see facts.IsTestPath), so the name is what keeps their tests out of the list.
//
// The prefixes are not a convention anywhere else. Applied to every file they hid
// production symbols in every language: a Kotlin `TestOnlyMarker` annotation, a
// TS `ExampleCard` component, a Java `TestDataFactory`. Other languages' tests are
// excluded by path (test trees, spec files) or never become symbols (Rust #[test]).
func isTestEntryName(file, bn string) bool {
	base := path.Base(file)
	switch {
	case strings.HasSuffix(base, "_test.go"):
		return strings.HasPrefix(bn, "Test") || strings.HasPrefix(bn, "Benchmark") ||
			strings.HasPrefix(bn, "Example") || strings.HasPrefix(bn, "Fuzz")
	case strings.HasSuffix(base, ".py") &&
		(strings.HasPrefix(base, "test") || strings.HasSuffix(base, "_test.py")):
		return strings.HasPrefix(bn, "Test") || strings.HasPrefix(bn, "test_")
	}
	return false
}

// isExcluded reports whether a symbol is dropped before orphan analysis given
// the test/entry-point options.
func isExcluded(sym symInput, opts options) bool {
	// Markdown documents and headings participate in the architectural graph,
	// but an unlinked page is not unused executable code, even in a kind query.
	if sym.Kind == facts.SymbolDocument || sym.Kind == facts.SymbolSection {
		return true
	}
	// A deployment manifest (a Kubernetes object, a Helm chart, resource or CRD) is
	// applied by the deployment tooling and reached only through declares and
	// depends_on edges, which are not usage: it is configuration, not dead code. A
	// Helm value or named template stays a candidate, because every read or include
	// of one is an edge (see confidenceFor).
	if isDeploymentManifest(sym) {
		return true
	}
	// A Swift conformance extension is a record that its base type implements a
	// protocol, named `Base+Proto`. No source spells that name, so nothing can
	// reference it; whether the code is used is its base type's question.
	if sym.Kind == facts.SymbolExtension {
		return true
	}
	// Likewise an unnamed Dart extension: its name is synthetic, and Dart applies it
	// through the extended type, never by name. Its members are still candidates.
	if sym.Anonymous {
		return true
	}
	bn := bareName(sym.Name)
	// Dunders (__init__, __enter__, …) are invoked implicitly, never by name.
	if isDunder(bn) {
		return true
	}
	// Rails model scopes are dynamic-dispatch pseudo-symbols, never referenced by
	// the literal `scope:<name>` — always noise, like dunders.
	if isScopePseudoSymbol(sym.Name) {
		return true
	}
	// Ruby lifecycle hooks (inherited/included/method_missing/initialize/…) are
	// invoked by the runtime, never by name — always noise, like dunders.
	if isRubyImplicitHook(sym.File, bn) {
		return true
	}
	// PHP magic methods (__construct, __invoke, __get, …) likewise: `new`, the
	// container, a call on the object or a property read runs them.
	if isPHPMagicMethod(sym.File, sym.Name) {
		return true
	}
	// Data members have no edge-tracked usage, so they are pure noise in the
	// aggregate view. Drop them unless the caller explicitly asks for that kind.
	if opts.Kind == "" && isDataMemberKind(sym.Kind) {
		return true
	}
	// Framework-loaded / non-app trees (Rails migrations, script/, vendor/) are
	// unreferenced-by-name by construction. Drop them unless the caller has scoped
	// the query to a package (the explicit opt-in to inspect such a tree).
	if opts.Package == "" && isFrameworkLoadedPath(sym.File) {
		return true
	}
	// TS/JS CLI-task trees (e.g. `tasks/`) are dispatched by dynamic-string require
	// (`require(`./tasks/${name}`)`) from a runner, so their entry functions have no
	// resolvable caller — like script/ above. Language-gated so a Go `internal/tasks`
	// package is unaffected; opt back in with package=.
	if opts.Package == "" && isTSLang(sym.Language) && isTSDynamicEntryPath(sym.File) {
		return true
	}
	// Python documentation trees (docs/ — Sphinx conf.py, diagram generators) are
	// run by the docs toolchain, never imported by the app, so their functions have
	// no caller by construction. Language-gated so a non-Python `docs` package is
	// unaffected; opt back in with package=.
	if opts.Package == "" && isPyLang(sym.Language) && isPyNonAppPath(sym.File) {
		return true
	}
	// Codegen output (file carries a "DO NOT EDIT"/"generated by" banner). A
	// generator emits a whole API surface regardless of how much the project calls,
	// so its unreferenced half is guaranteed noise: deleting it does not clean
	// anything up, it just gets regenerated. Language-agnostic — the banner is the
	// signal — and reachable with package= like the trees above.
	// Vendored code (the config's `vendored:` globs) is the same case: a copied
	// library's API, whose half the project does not call is not the project's to
	// delete.
	if opts.Package == "" && sym.Generated {
		return true
	}
	if !opts.IncludeTests {
		if isTestPath(sym.File) && !sym.ProjectSource || sym.TestTarget {
			return true
		}
		if sym.TestSupport {
			return true
		}
		if isTestEntryName(sym.File, bn) {
			return true
		}
	}
	if !opts.IncludeEntrypoints {
		if bn == "main" || bn == "init" || strings.HasPrefix(bn, "init(") || sym.MainHolder {
			return true
		}
		// Framework/DI entry points (Kotlin `override` callbacks — Android lifecycle,
		// interface implementations — Dagger/Hilt @Provides/@Binds methods,
		// manifest/runtime-instantiated Android components: Activities, Fragments,
		// Services, Workers, Composables, …, and the @main SwiftUI App) are dispatched
		// by the runtime/container, never referenced by their own literal name, so they
		// have no incoming call edge by construction. Like main/init, they are not dead
		// code; treat them as entry points and drop them unless the caller opts in.
		// (An override also cannot be deleted in isolation.)
		if sym.Override || sym.DIProvider || sym.FrameworkRoot || androidEntryPointComponents[sym.AndroidComponent] ||
			iosEntryPointComponents[sym.IOSComponent] {
			return true
		}
		// JVM framework-instantiated classes: a Spring stereotype (@Component/@Service/
		// @Configuration/… — a non-empty `component` role) is wired by the Spring
		// container via classpath scanning, and a Dubbo @Activate SPI extension is
		// instantiated by name by the ExtensionLoader from a META-INF/dubbo service
		// file. Neither is referenced by its own name in code, so an unreferenced one
		// has no incoming edge by construction — an entry point, not dead code. (A
		// genuinely-dead bean — defined but never scanned — is thereby also hidden;
		// that is the standard entry-point tradeoff, matching the Android/iOS/route
		// cases above. The untagged plain-SPI impls — registered only in a service
		// file, no @Activate — carry neither prop and are still reported.)
		if sym.SpringComponent != "" || sym.DubboActivate || sym.ScannedPlugin {
			return true
		}
		// Next.js App-Router route handlers (GET/POST/… exports in a route.ts) are
		// invoked by the framework for a matching request, never referenced by name —
		// an entry point like main, not dead code. React components/hooks are NOT
		// excluded here: a genuinely-unreferenced component IS dead code we want
		// surfaced (just at a lower, verify-first confidence — see confidenceFor).
		if sym.WebComponent == "route_handler" {
			return true
		}
		// React class-component lifecycle methods (render, componentDidMount, …) are
		// called by React itself, never by name, so they have no incoming call edge by
		// construction — like Android lifecycle overrides. They dominate the TS/JS
		// method-orphan noise; treat them as framework entry points and drop them
		// unless the caller opts in.
		if sym.Kind == facts.SymbolMethod && isTSLang(sym.Language) && reactLifecycleMethods[bn] {
			return true
		}
		// Python framework hooks (gunicorn server hooks, ASGI lifespan, Airflow
		// cluster policies / settings hooks) are dispatched by name from config or a
		// settings module, never by a static call — entry points, not dead code.
		if isPyLang(sym.Language) && pyFrameworkHookNames[bn] {
			return true
		}
		// click/Typer CLI commands are registered with and dispatched by the CLI
		// framework, never called by name — entry points like main.
		if sym.CLICommand {
			return true
		}
		// Decorator-registered handlers (FastAPI exception handlers/middleware/event
		// hooks, Modal remote functions) are invoked by the framework on a matching
		// event, never by a static call — the same case as the CLI commands above.
		if sym.FrameworkReg {
			return true
		}
		// A tool loads its config file by name and takes the default export (Vite,
		// ESLint, Next.js); no code of the repository names it.
		if sym.ToolConfig {
			return true
		}
	}
	return false
}

// reactLifecycleMethods are React class-component lifecycle methods invoked by the
// React runtime (mount/update/unmount/error phases), never referenced by their own
// name. Includes the legacy and UNSAFE_-prefixed variants and the two static
// getDerived* hooks. `render` is included: on a class in a React/TS codebase it is a
// component's render method, and an unreferenced one is framework-dispatched noise.
var reactLifecycleMethods = map[string]bool{
	"render":                           true,
	"componentDidMount":                true,
	"componentDidUpdate":               true,
	"componentWillUnmount":             true,
	"componentDidCatch":                true,
	"shouldComponentUpdate":            true,
	"getSnapshotBeforeUpdate":          true,
	"getDerivedStateFromProps":         true,
	"getDerivedStateFromError":         true,
	"componentWillMount":               true,
	"componentWillReceiveProps":        true,
	"componentWillUpdate":              true,
	"UNSAFE_componentWillMount":        true,
	"UNSAFE_componentWillReceiveProps": true,
	"UNSAFE_componentWillUpdate":       true,
}

// tsDynamicEntrySegments are path segments of TS/JS trees whose modules are loaded by
// a dynamic-string require/import from a CLI runner rather than a static import, so
// their entry functions have no resolvable caller (like script/ for Ruby/Rails).
var tsDynamicEntrySegments = map[string]bool{
	"tasks": true,
}

// isTSDynamicEntryPath reports whether a repo-relative path is in a TS/JS
// dynamic-entry tree (see tsDynamicEntrySegments).
func isTSDynamicEntryPath(p string) bool {
	for _, part := range strings.Split(p, "/") {
		if tsDynamicEntrySegments[part] {
			return true
		}
	}
	return false
}

// isPyLang reports whether the source language is Python.
func isPyLang(lang string) bool { return lang == "python" }

// pyNonAppSegments mark Python directory trees that are not shippable application
// code: documentation builders (Sphinx conf.py, docs/img/* diagram generators) are
// run by the docs toolchain, never imported by the app, so their functions have no
// call edge by construction — pure noise, like script/ for Ruby. Dropped from the
// default analysis but reachable via an explicit package= filter.
var pyNonAppSegments = map[string]bool{
	"docs": true,
	// Sphinx extension modules (loaded by name via setup(app), never imported by the
	// app), example/tutorial DAGs (loaded by the scheduler's DAG-file scan, their task
	// callables dispatched dynamically), and alembic/django migrations (upgrade/
	// downgrade run by filename). All framework-loaded, never called by name.
	"sphinx_exts": true, "example_dags": true, "migrations": true,
	// Performance/benchmark DAG trees — loaded by the scheduler's DAG-file scan like
	// example_dags, their task callables dispatched dynamically.
	"performance_dags": true, "performance_dag": true,
	// Sample programs, evaluation harnesses and benchmark suites. Each is a leaf by
	// construction: a demo's entry function, a benchmark runner and a notebook cell
	// are invoked by a human or a job runner, never by a static call from app code,
	// so every one of them reads as dead. On one real repo these two trees alone were
	// 16 of 92 high-confidence findings — all of them noise. Reachable with package=
	// when you do want to audit them.
	"examples": true, "evals": true, "benchmarks": true, "notebooks": true,
}

// isPyNonAppPath reports whether a repo-relative path is in a Python non-app tree
// (see pyNonAppSegments), or in a top-level `dev/` developer-tooling tree (build/CI
// tooling like Airflow's breeze, registry, and perf scripts — not shipped app code).
// The dev/ check is a top-level-prefix match (not any-segment) so a nested
// `.../dev/...` application package is unaffected.
func isPyNonAppPath(p string) bool {
	if p == "dev" || strings.HasPrefix(p, "dev/") {
		return true
	}
	for _, part := range strings.Split(p, "/") {
		if pyNonAppSegments[part] {
			return true
		}
	}
	return false
}

// pyFrameworkHookNames are Python functions invoked by name by a framework/server
// (loaded from config or a settings module), never by a static call from app code,
// so they have no incoming call edge by construction — entry points like main, not
// dead code. Covers gunicorn server hooks (configured in a gunicorn config module),
// the ASGI/Starlette `lifespan` handler, and Airflow cluster policies / settings
// hooks (imported by name from the local settings module). Dropped unless the caller
// opts in via include_entrypoints.
var pyFrameworkHookNames = map[string]bool{
	// gunicorn server hooks.
	"post_worker_init": true, "worker_exit": true, "on_starting": true,
	"when_ready": true, "pre_fork": true, "post_fork": true, "worker_int": true,
	"pre_exec": true, "pre_request": true, "post_request": true, "child_exit": true,
	"worker_abort": true, "nworkers_changed": true, "on_reload": true, "on_exit": true,
	// ASGI/Starlette lifespan handler.
	"lifespan": true,
	// Airflow cluster policies / settings hooks, loaded by name from local settings.
	"task_policy": true, "dag_policy": true, "task_instance_mutation_hook": true,
	"pod_mutation_hook": true, "get_airflow_context_vars": true,
	"get_dagbag_import_timeout": true,
}

// confidenceFor returns the confidence tier for a symbol. Only plain functions have
// their incoming usage reliably captured by the call graph (high). Methods are
// frequently reached as method values, via interface dispatch, or by reflection —
// none of which are edges — and type usage (field/param/return) is not edge-tracked
// either, so every other kind is low.
func confidenceFor(sym symInput) string {
	name, kind := sym.Name, sym.Kind
	if sym.CompileTime || len(sym.ReachedDynamically) > 0 || sym.BehindMacro {
		return confLow
	}
	// Operator overloads (Swift `func +`, `func <-`; Ruby `def +`; C++ `operator==`)
	// are invoked via operator syntax, which is largely NOT tracked as a call edge
	// (only custom operators are, in Swift), so an unreferenced one is a lead to
	// verify — never the high-confidence tier a plain function would get.
	if isOperatorName(name) || isCppOperatorName(sym.Language, name) {
		return confLow
	}
	// TS/JS usage is only partially edge-tracked: components render via JSX, pages are
	// wired by data-driven route tables, and dynamic import()/require() and string
	// dispatch have no edge. We DO now synthesize file-scope reference edges for those
	// (see the TS extractor's KindFileRef pass), but the coverage is heuristic, so a
	// TS/JS orphan is a lead to verify, never the "safe to delete" high tier a Go/Rust
	// call-graph orphan earns. React components/hooks (web_component set) are the most
	// dynamically-reached, so they drop a further tier.
	if isTSLang(sym.Language) {
		// React components/hooks and object-literal members are reached through a
		// value (JSX, a registry, an interface) more than by name.
		if sym.WebComponent != "" || sym.ObjectMember {
			return confLow
		}
		if kind == facts.SymbolFunc {
			return confMedium
		}
		return confLow
	}
	// A Helm value is read only by its own chart's templates and the named templates
	// they include, and every such read is a `.Values` path the helm extractor turns
	// into an edge (passing a whole map reads its children too). A value nothing
	// reads does nothing when it is set, which is as certain as an uncalled function.
	if sym.Language == "helm" && kind == facts.SymbolVariable {
		return confHigh
	}
	switch kind {
	case facts.SymbolFunc:
		return confHigh
	case facts.SymbolStruct, facts.SymbolClass, facts.SymbolInterface:
		// Types are marked used via instantiates/injects/implements edges, which
		// ARE tracked — so an unreferenced type is a strong dead-code lead. Not
		// high, because field/param/return type usage is not edge-tracked.
		return confMedium
	default:
		return confLow // method, type, const, var
	}
}

// isDeploymentManifest reports a symbol of a deployment language that no reference
// reaches by construction: everything but a Helm value or named template.
func isDeploymentManifest(sym symInput) bool {
	if !common.IsDeploymentLanguage(sym.Language) {
		return false
	}
	return sym.Language != "helm" || (sym.Kind != facts.SymbolVariable && sym.Kind != facts.SymbolFunc)
}

// isTSLang reports whether a symbol's language is TypeScript/JavaScript. The TS
// extractor labels both TS and JS facts "typescript".
func isTSLang(lang string) bool {
	switch lang {
	case "typescript", "javascript":
		return true
	}
	return false
}

// isOperatorName reports whether the symbol's short name is an operator (e.g. "+",
// "<-", "^=") rather than an identifier — i.e. its first rune is neither a letter
// nor an underscore.
func isOperatorName(name string) bool {
	seg := lastSeg(name)
	if seg == "" {
		return false
	}
	r := []rune(seg)[0]
	return !unicode.IsLetter(r) && r != '_'
}

// isCppOperatorName reports a C/C++ operator function: a name component `operator`
// followed by the operator (`ns::operator==`, `Cls::operator()`, `operator new`,
// `operator bool`, `Cls::operator std::string`, `operator""_km`). A file-local
// function carries an `@<file>` suffix, which is not part of the name; the rest
// never holds a '.', which is what keeps a directory named operator… out.
func isCppOperatorName(lang, name string) bool {
	if lang != "cpp" && lang != "c" {
		return false
	}
	if i := strings.LastIndexByte(name, '@'); i >= 0 {
		name = name[:i]
	}
	for i := strings.LastIndex(name, "operator"); i > 0; i = strings.LastIndex(name[:i], "operator") {
		rest := name[i+len("operator"):]
		if rest == "" || strings.ContainsRune(rest, '.') {
			continue
		}
		if prev := name[i-1]; prev != '.' && prev != ':' && prev != '#' {
			continue
		}
		r := []rune(rest)[0]
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	}
	return false
}

// passesFilters applies the kind/package/repo/visibility filters.
func passesFilters(sym symInput, opts options) bool {
	if opts.Kind != "" && sym.Kind != opts.Kind {
		return false
	}
	if opts.Package != "" && !strings.Contains(sym.Package, opts.Package) {
		return false
	}
	if opts.Repo != "" && sym.Repo != opts.Repo {
		return false
	}
	switch opts.Visibility {
	case "exported":
		if !sym.Exported {
			return false
		}
	case "unexported":
		if sym.Exported {
			return false
		}
	}
	switch opts.Confidence {
	case confHigh:
		if confidenceFor(sym) != confHigh {
			return false
		}
	case confMedium:
		if confidenceFor(sym) != confMedium {
			return false
		}
	case confLow:
		if confidenceFor(sym) != confLow {
			return false
		}
	}
	return true
}

// classify is the pure orphan core. Given the symbols, the reference index, and
// resolved options, it returns the orphans matching the requested mode/filters.
// isCandidate reports whether orphan analysis considered this symbol at all: it was
// not excluded (test code, entry points, framework-loaded paths) and it passed the
// caller's filters. This is the ONE admission gate — classify() and population()
// both go through it, so the set of orphans and the population they were drawn from
// can never disagree. Two hand-copied admission tests is precisely how orphans and
// perf drifted apart (see facts.IsTestPath).
//
// It is also the denominator of every rate this tool reports. It used to be
// implicit, and the handler passed len(syms) — every symbol in the snapshot,
// including the test and entry-point symbols that can never be orphans — so the
// dead-code rate was diluted by symbols the analyzer never looked at.
func isCandidate(sym symInput, opts options) bool {
	return !isExcluded(sym, opts) && passesFilters(sym, opts)
}

// population counts the symbols orphan analysis drew from, under the given options.
// It is the honest denominator for len(classify(...)).
func population(syms []symInput, opts options) int {
	n := 0
	for _, sym := range syms {
		if isCandidate(sym, opts) {
			n++
		}
	}
	return n
}

// A symbol is an orphan when nothing else references it; it is classed
// "isolated" when it also references nothing, else "unreferenced".
// detectFrom returns the dead-code orphans of a collect pass, with the find_orphans
// tool's default options (mode=both, all kinds and visibility, tests and entry points
// excluded). It is what the package's own annotate pass runs to mark orphan symbols
// on the store. Test-only symbols are left out: see options.deadOnly.
func detectFrom(syms []symInput, refSources refIndex) []Orphan {
	orphans := classify(syms, refSources, options{Mode: "both", Visibility: "all", deadOnly: true})
	sortOrphans(orphans)
	return orphans
}

func classify(syms []symInput, refSources refIndex, opts options) []Orphan {
	out := make([]Orphan, 0)
	for _, sym := range syms {
		if sym.Claimed {
			continue // dead-methods already reports it; see symInput.Claimed
		}
		if !isCandidate(sym, opts) {
			continue
		}
		if referencedInProduction(sym, refSources) {
			continue // used by the application → not an orphan
		}
		class := classUnreferenced
		switch {
		case referencedByOther(sym, refSources):
			if sym.Exported && sym.Published {
				continue // a library's public API: its callers are the projects that install it
			}
			class = classTestOnly // referenced, but by tests alone
		case !sym.UsageOut:
			class = classIsolated
		}
		switch opts.Mode {
		case classIsolated, classUnreferenced:
			if class != opts.Mode {
				continue
			}
		case modeTestOnly:
			if class != classTestOnly {
				continue
			}
		default:
			if class == classTestOnly && opts.deadOnly {
				continue
			}
		}
		o := Orphan{
			Name:       sym.Name,
			Kind:       sym.Kind,
			Class:      class,
			Confidence: confidenceFor(sym),
			Package:    sym.Package,
			File:       sym.File,
			Line:       sym.Line,
			Repo:       sym.Repo,
			Exported:   sym.Exported,
		}
		switch {
		case len(sym.ReachedDynamically) > 0:
			o.Note = dynamicLookupNote(sym.ReachedDynamically)
		case class == classTestOnly && sym.Exported:
			o.Note = testOnlyAPINote
		case class == classTestOnly:
			o.Note = testOnlyHelperNote
		case sym.Exported:
			o.Note = "exported — may be used outside this snapshot; verify before removal"
		}
		out = append(out, o)
	}
	return out
}

// The notes on a test-only candidate ask a question rather than prescribe removal.
// Public API with tests and no production caller yet is often kept on purpose: the
// other half of a symmetric API, a library's surface. A non-public member only tests
// reach is more likely a leftover, so it says so.
const (
	testOnlyAPINote    = "public API that only tests call: is it intended API, kept and tested on purpose, or a leftover? Keep it if it is meant to be used; otherwise remove it together with its tests"
	testOnlyHelperNote = "referenced only by test code, and not public: likely a leftover. Remove it together with the tests that call it, or find the production caller they stand in for"
)

// dynamicLookupNote says where a computed namespace lookup may read the symbol.
func dynamicLookupNote(from []string) string {
	note := "may be reached through ns[...] in " + from[0]
	switch n := len(from) - 1; {
	case n == 1:
		note += " and 1 more file"
	case n > 1:
		note += fmt.Sprintf(" and %d more files", n)
	}
	return note + ", a computed lookup on a namespace import whose key is not known statically; verify before removal"
}

// sortOrphans orders orphans by package then name for deterministic output.
func sortOrphans(o []Orphan) {
	sort.SliceStable(o, func(i, j int) bool {
		if o[i].Package != o[j].Package {
			return o[i].Package < o[j].Package
		}
		return o[i].Name < o[j].Name
	})
}

// collect reads the fact store via the public bootstrap API and produces the
// classifier inputs: the per-symbol records and the short-name reference index.
// It never names a facts.* type (module boundary).
func collect(store *facts.Store) ([]symInput, refIndex) {
	claimed := deadmethods.ClaimedSymbols(store)
	symbols := store.ByKind(facts.KindSymbol)
	// In a fixed order, so the fact a name is reported through (its file, line and
	// repository) and the properties taken from the first copy do not follow the
	// store's order, which the members' order and a refresh change.
	facts.SortByLocation(symbols)
	// References are matched by name (see responseNote), so a symbol's identity is
	// its name. Snapshots can carry several facts for one name (re-exports, the
	// same relative path across repos, extractor quirks); collapse them into one
	// record — UsageOut is OR-ed across copies — so a name is reported at most once
	// and classified consistently rather than as both isolated and unreferenced.
	byName := make(map[string]*symInput, len(symbols))
	order := make([]string, 0, len(symbols))
	refSources := make(refIndex)
	rootedOwners := map[string]bool{}
	mainOwners := map[string]bool{}
	// A Go repository's module path, from its root package, so a symbol can be matched
	// under the import path another repository's code uses for it.
	modulePaths := map[string]string{}
	for f := range store.OfKind(facts.KindModule) {
		if f.Name == "." && f.Repo != "" {
			if mp := f.PropString("modulePath"); mp != "" {
				modulePaths[f.Repo] = mp
			}
		}
	}

	swiftNested := swiftNestedTypes(symbols)
	javaFields := javaFieldNames(symbols)
	projects := msbuildProjectsOf(store)
	testTargets := spmTestTargetsOf(store)

	// recordRefs records what symbol f uses, as candidate si's outgoing use when f is
	// one (si is nil for a symbol that is never a candidate).
	recordRefs := func(f facts.Fact, si *symInput) {
		// A symbol declared in test code (when tests are indexed at all) is a test
		// source: what it calls is test use, not production use.
		add := refAdder(refSources, isTestPath(f.File) && !projects.ownSource(&f) || testTargets.contains(f.Repo, f.File) || facts.IsNonProductionCode(&f), f.File)
		// A call to a parent's method that bound to none may run any method of the name.
		for _, m := range f.PropStrings(facts.PropUnresolvedSuper) {
			add(m, f.Name)
		}
		for _, r := range f.Relations {
			switch {
			case r.Kind == facts.RelDeclares && si != nil && si.Package == "":
				si.Package = r.Target
			case isUsageKind(r.Kind):
				if si != nil {
					si.UsageOut = true
				}
				// A member naming its own type (`CreateLogger<Self>()`,
				// `typeof(Self)`) or constructing it (a factory behind a private
				// constructor) is internal use, like a sibling call below. Whoever
				// calls the member uses the type, through foldMemberUseIntoOwner.
				if (r.Kind == facts.RelNames || r.Kind == facts.RelInstantiates) && memberOwner(f.Name, f.PropString(propLanguage)) == r.Target {
					continue
				}
				// A read of a Java field uses that field: not a method of its name, which
				// shares the full name when the type declares both, and no other member of
				// its last name.
				if r.Kind == facts.RelNames {
					if alone, isField := javaFields[r.Target]; isField {
						if alone {
							add(r.Target, f.Name)
						}
						continue
					}
				}
				// A Python name imported from another repository is that repository's
				// symbol, and no local one of its last name.
				if strings.HasSuffix(f.File, ".py") {
					if k, ok := store.TargetAlias(r.Target); ok {
						add(k.Name, f.Name)
						continue
					}
				}
				add(r.Target, f.Name)
				// A Go type another module declares is matched by its import path
				// only: its bare name would mark every same-named type in this
				// repository used ("aws.Config{}" and a local Config).
				if r.Kind == facts.RelInstantiates && strings.HasSuffix(f.File, ".go") && isForeignGoType(r.Target) {
					continue
				}
				// A Swift nested type named in full is that type, not every type of
				// its last name.
				if seg := lastSeg(r.Target); seg != r.Target && !swiftNested[r.Target] {
					add(seg, f.Name)
				}
				if q := pkgQualified(r.Target); q != r.Target {
					add(q, f.Name)
				}
				// Fold the constant receiver of a "Foo.bar" call in as a use of Foo,
				// so a class referenced only via a call (e.g. Ruby PostCreator.create)
				// is not mis-reported as an unreferenced orphan.
				recvs := constReceiverRefs(r.Target)
				// A Ruby type reading its own constant (`Shop::Cart::LIMIT`) uses itself, not
				// every type of its last name.
				if len(recvs) > 1 && f.PropString(propLanguage) == "ruby" && !strings.Contains(r.Target, ".") &&
					insideRubyType(f.Name, recvs[0]) {
					recvs = recvs[:1]
				}
				for _, recv := range recvs {
					// A member calling a sibling through its own type is internal use,
					// the rule foldMemberUseIntoOwner applies. Recorded, the type's
					// full name would count as referenced by its own method, since
					// refSummary only discounts a source equal to the name itself.
					if memberOwner(f.Name, f.PropString(propLanguage)) == recv {
						continue
					}
					add(recv, f.Name)
				}
				// Fold self-qualified dispatch (`self.class.foo`, `cls.foo`) down to
				// the bare method name, so a method reached only via dynamic
				// self-dispatch is not mis-reported as an unreferenced orphan.
				for _, m := range selfReceiverRefs(r.Target) {
					add(m, f.Name)
				}
			}
		}
	}

	for _, f := range symbols {
		if mcputil.IsGeneratedPath(f.File) {
			// A build or generated artifact is never a real source orphan. What it
			// calls is still used: a resolver generated from a schema, or a decoder
			// generated from a contract, is the only caller of the hand-written code
			// behind it.
			recordRefs(f, nil)
			continue
		}
		si := byName[f.Name]
		if si == nil {
			_, isClaimed := claimed[f.Name]
			si = &symInput{Name: f.Name, File: f.File, Line: f.Line, Repo: f.Repo, Claimed: isClaimed,
				ProjectSource: projects.ownSource(&f), TestTarget: testTargets.contains(f.Repo, f.File) || facts.IsNonProductionCode(&f)}
			if mp := modulePaths[f.Repo]; mp != "" && strings.HasSuffix(f.File, ".go") {
				si.ImportName = goImportName(f.Name, mp)
			}
			byName[f.Name] = si
			order = append(order, f.Name)
		}
		if si.Kind == "" {
			if sk, ok := f.PropAny(propSymbolKind).(string); ok {
				si.Kind = sk
			}
		}
		if exp, ok := f.PropAny(propExported).(bool); ok && exp {
			si.Exported = true
		}
		if f.PropBool(facts.PropPrivate) {
			si.Private = true
		}
		if ov, ok := f.PropAny(propOverride).(bool); ok && ov || f.PropBool(propRequirement) || overridesUnseen(&f) {
			si.Override = true
		}
		if di, ok := f.PropAny(propDIProvider).(bool); ok && di {
			si.DIProvider = true
		}
		if ac, ok := f.PropAny(propAndroidComponent).(string); ok && si.AndroidComponent == "" {
			si.AndroidComponent = ac
		}
		if ic, ok := f.PropAny(propIOSComponent).(string); ok && si.IOSComponent == "" {
			si.IOSComponent = ic
		}
		if wc, ok := f.PropAny(propWebComponent).(string); ok && si.WebComponent == "" {
			si.WebComponent = wc
		}
		if lang, ok := f.PropAny(propLanguage).(string); ok && si.Language == "" {
			si.Language = lang
		}
		if cc, ok := f.PropAny(propCLICommand).(bool); ok && cc {
			si.CLICommand = true
		}
		if fr, ok := f.PropAny(propFrameworkRegistered).(bool); ok && fr {
			si.FrameworkReg = true
		}
		if om, ok := f.PropAny(propObjectMember).(bool); ok && om {
			si.ObjectMember = true
		}
		if from := f.PropStrings(propReachedDynamicallyFrom); len(from) > 0 && len(si.ReachedDynamically) == 0 {
			si.ReachedDynamically = from
		}
		if f.PropString(facts.PropToolConfig) != "" {
			si.ToolConfig = true
		}
		if f.PropBool(propBehindMacro) {
			si.BehindMacro = true
		}
		if facts.IsForeignCode(&f) {
			si.Generated = true
		}
		if ct, ok := f.PropAny(propCompileTimeContext).(bool); ok && ct {
			si.CompileTime = true
		}
		if sc, ok := f.PropAny(propSpringComponent).(string); ok && si.SpringComponent == "" {
			si.SpringComponent = sc
		}
		if da, ok := f.PropAny(propDubboActivate).(bool); ok && da {
			si.DubboActivate = true
		}
		if sp, ok := f.PropAny(propScannedPlugin).(bool); ok && sp {
			si.ScannedPlugin = true
		}
		if an, ok := f.PropAny(propAnonymous).(bool); ok && an && f.PropString(propLanguage) == "dart" {
			si.Anonymous = true
		}
		if f.PropString(facts.PropFrameworkRoot) != "" {
			si.FrameworkRoot = true
			rootedOwners[memberOwner(f.Name, f.PropString(propLanguage))] = true
		}
		if f.PropString(propLanguage) == "java" && bareName(f.Name) == "main" && f.PropBool("static") {
			mainOwners[ownerOf(f.Name)] = true
		}
		recordRefs(f, si)
	}

	// A class a framework enters through one of its members is live as a whole.
	for owner := range rootedOwners {
		if si := byName[owner]; si != nil {
			si.FrameworkRoot = true
		}
	}

	// A class whose static main the launcher runs is entered as its main is.
	for owner := range mainOwners {
		if si := byName[owner]; si != nil {
			si.MainHolder = true
		}
	}

	// What Laravel and its libraries call by convention (laravel.go). A class whose
	// hook it calls stays judged by its own references: a mailable nothing sends is
	// still dead, though the mailer would call its envelope.
	fileRefs := store.ByKind(facts.KindFileRef)
	laravelRooted, laravelScopes := laravelRoots(symbols, fileRefs)
	for name := range laravelRooted {
		if si := byName[name]; si != nil {
			si.FrameworkRoot = true
		}
	}

	// Swift protocol witnesses, called through a protocol the repository cannot
	// declare (swiftwitness.go), are dispatched as an override is.
	witnesses, previews := swiftWitnesses(symbols)
	for name := range witnesses {
		if si := byName[name]; si != nil {
			si.Override = true
		}
	}
	for name := range previews {
		if si := byName[name]; si != nil {
			si.FrameworkRoot = true
		}
	}

	published := publishedModules(store)
	if len(published) > 0 {
		// Symbols share their directory with many others, so each (repository,
		// directory) walks up once.
		seen := map[[2]string]bool{}
		for _, si := range byName {
			key := [2]string{si.Repo, si.Package}
			if si.Package == "" {
				key[1] = factpath.Dir(si.File)
			}
			v, ok := seen[key]
			if !ok {
				v = inPublishedModule(published, si)
				seen[key] = v
			}
			si.Published = v
		}
	}

	for name := range swiftNested {
		if si := byName[name]; si != nil {
			si.QualifiedOnly = true
		}
	}
	// A Swift init named by its labels, Type.init(from:), is called through its
	// type, and every call the extractor binds names it in full: by its bare name it
	// would take another type's init(from:) for its own.
	for name, si := range byName {
		if si.Language == "swift" && strings.HasPrefix(bareName(name), "init(") {
			si.QualifiedOnly = true
		}
	}
	syms := make([]symInput, 0, len(order))
	for _, name := range order {
		syms = append(syms, *byName[name])
	}

	// Package facts carry the functions a package's own var and const initializers
	// reference. A dispatch table is usually an unexported package-level var, so it
	// has no symbol of its own and the only honest owner of the edge is the package
	// — see goextractor/funcvalues.go. Without this, every parser reachable only
	// through such a table reads as dead at high confidence. Only usage relations are
	// folded in; a module's `imports` and `declares` say nothing about a symbol.
	for f := range store.OfKind(facts.KindModule) {
		for _, r := range f.Relations {
			if !isUsageKind(r.Kind) {
				continue
			}
			addRef(refSources, r.Target, f.Name)
			if seg := lastSeg(r.Target); seg != r.Target {
				addRef(refSources, seg, f.Name)
			}
			if q := pkgQualified(r.Target); q != r.Target {
				addRef(refSources, q, f.Name)
			}
		}
	}

	// Route facts reference their handler symbol via props["handler"] (e.g.
	// "aiCoachHandler.GetCoachingInsight"). HTTP handlers are registered as method
	// VALUES, so this usage never appears as a "calls" edge — fold it in here so
	// handler methods are not mis-reported as orphans. The route name is the
	// reference source (never equal to a symbol name).
	for f := range store.OfKind(facts.KindRoute) {
		// The resolved handler, where the route is bound to one. For an inherited
		// action it is declared on a parent class or a trait, which the handler
		// prop does not name. A route named by its file (a SvelteKit page or form
		// action) has no handler prop at all, and this is its only binding.
		for _, r := range f.Relations {
			if r.Kind == facts.RelHandledBy {
				addRef(refSources, r.Target, f.Name)
			}
		}
		h, _ := f.PropAny(propHandler).(string)
		if h == "" {
			continue
		}
		addRef(refSources, h, f.Name)
		if seg := lastSeg(h); seg != h {
			addRef(refSources, seg, f.Name)
		}
		if t := f.PropString(facts.PropHandlerTarget); t != "" {
			addRef(refSources, t, f.Name)
		}
		// A handler named "Ns\Controller::action" uses the controller class too:
		// the framework instantiates it to serve the route.
		for _, recv := range constReceiverRefs(h) {
			addRef(refSources, recv, f.Name)
		}
	}

	// Test-reference facts (KindTestRef) carry the production symbols a test/spec
	// file exercises. Test files are excluded from normal indexing, so these are
	// the ONLY visible evidence that a symbol is used by a test — fold them in so a
	// production method called only from a spec is not mis-reported as dead. The
	// fact name is the test file path (never equal to a production symbol name), so
	// this introduces no self-reference. They are recorded as TEST use, which keeps
	// the symbol out of the dead classes but leaves it test-only when nothing else
	// calls it.
	//
	// A short form (a bare name, the last segment, the package-qualified name) is
	// recorded for the test's language family only, under familyKey: a TypeScript
	// test's local `event` is no use of a PHP function `event`, as the graph keeps no
	// edge between families either. A symbol looks its short forms up under its own
	// family (eachCandidate); the full target stays unscoped.
	for f := range store.OfKind(facts.KindTestRef) {
		fam := facts.LanguageFamily(f.PropString("language"))
		short := func(name string) {
			if fam != 0 {
				name = familyKey(fam, name)
			}
			refSources.addTest(name, f.Name)
		}
		for _, r := range f.Relations {
			if r.Kind != facts.RelCalls && r.Kind != facts.RelNames {
				continue
			}
			if isBareName(r.Target) {
				name := r.Target
				if fam != 0 {
					name = familyKey(fam, name)
				}
				refSources.addTestBare(name, f.Name)
			} else {
				refSources.addTest(r.Target, f.Name)
			}
			if seg := lastSeg(r.Target); seg != r.Target {
				short(seg)
			}
			if q := pkgQualified(r.Target); q != r.Target {
				short(q)
			}
			for _, recv := range constReceiverRefs(r.Target) {
				short(recv)
			}
			for _, m := range selfReceiverRefs(r.Target) {
				short(m)
			}
		}
	}

	// File-reference facts (KindFileRef) carry the production symbols referenced by
	// top-level / file-scope calls that have no enclosing symbol — fixtures
	// (db/fixtures/*.rb doing `Badge.foo`), initializers, and plugin
	// `after_initialize do register_x ... end` blocks. Fold them in exactly like
	// KindTestRef so those methods are not mis-reported as dead. The fact name is the
	// source file path (never equal to a symbol name), so no self-reference arises.
	//
	// Always production use, even under a test-looking path: a fixtures tree holds
	// seed data the application loads as often as test data, and calling a symbol
	// test-only on that evidence would invent a finding.
	//
	// A construction there (`new X()` in a view or a bootstrap file's returned array)
	// uses the class as a call uses a function.
	for f := range store.OfKind(facts.KindFileRef) {
		add := refAdder(refSources, false, f.File)
		for _, r := range f.Relations {
			if r.Kind != facts.RelCalls && r.Kind != facts.RelNames && r.Kind != facts.RelInstantiates {
				continue
			}
			add(r.Target, f.Name)
			if seg := lastSeg(r.Target); seg != r.Target {
				add(seg, f.Name)
			}
			if q := pkgQualified(r.Target); q != r.Target {
				add(q, f.Name)
			}
			for _, recv := range constReceiverRefs(r.Target) {
				add(recv, f.Name)
			}
			for _, m := range selfReceiverRefs(r.Target) {
				add(m, f.Name)
			}
		}
	}

	// Module facts carry usage edges that have no enclosing symbol — notably C/C++
	// file-scope registration-macro references (module_init(foo), EXPORT_SYMBOL(foo),
	// DEVICE_ATTR(.., show, store)), which the extractor hangs off the directory
	// module fact. Fold those in so the registered entry points are not mis-reported
	// as orphans. The module name (`<dir>`) is the source — never equal to a symbol
	// name (`<dir>.<name>`), so this introduces no self-reference.
	for f := range store.OfKind(facts.KindModule) {
		for _, r := range f.Relations {
			if !isUsageKind(r.Kind) {
				continue
			}
			addRef(refSources, r.Target, f.Name)
			if seg := lastSeg(r.Target); seg != r.Target {
				addRef(refSources, seg, f.Name)
			}
			if q := pkgQualified(r.Target); q != r.Target {
				addRef(refSources, q, f.Name)
			}
			for _, recv := range constReceiverRefs(r.Target) {
				addRef(refSources, recv, f.Name)
			}
			for _, m := range selfReceiverRefs(r.Target) {
				addRef(refSources, m, f.Name)
			}
		}
	}

	// A TYPE whose member is used is used. The graph records a call to
	// `Extensions.AddSecretsManagerServices` as a reference to the METHOD, and
	// nothing ever names the static class that holds it — so the class read as an
	// isolated orphan while its own method was demonstrably called. The same shape
	// covers a controller reached only through its routed action.
	//
	// 578 of bitwarden-server's 1,145 orphan classes (50%) had at least one used
	// member, which made this the largest remaining false-positive bucket after DI
	// registrations were folded into the graph itself.
	//
	// The USER of the member becomes the user of the type, not the member: crediting
	// the member would make every type its own referent and no type could ever be
	// dead.
	creditScopes(laravelScopes, refSources)
	creditCppLifecycle(symbols, refSources)
	foldMemberUseIntoOwner(order, byName, refSources)

	// Python __init__.py re-exports (`from .x import Y`) surface Y as part of the
	// package's public API. Such names are referenced via the package, not by a
	// call edge, so fold them in as references to avoid mis-reporting public
	// re-exported symbols as orphans. The dependency fact name is the source.
	for f := range store.OfKind(facts.KindDependency) {
		if names, ok := f.Prop(propReexports); ok {
			for _, n := range toStringSlice(names) {
				addRef(refSources, n, f.Name)
			}
		}
		// Ruby mixins (`include`/`extend`/`prepend M`) emit an `implements` edge
		// on the dependency fact, not on a symbol fact, so the mixed-in module
		// would otherwise look unreferenced. Fold those targets in as uses.
		for _, r := range f.Relations {
			if r.Kind != facts.RelImplements {
				continue
			}
			addRef(refSources, r.Target, f.Name)
			if seg := lastSeg(r.Target); seg != r.Target {
				addRef(refSources, seg, f.Name)
			}
			if q := pkgQualified(r.Target); q != r.Target {
				addRef(refSources, q, f.Name)
			}
		}
	}

	// Dynamic-dispatch prefixes: an interpolated symbol like `:"report_#{type}"`
	// implies methods named `report_*` are invoked by computed name
	// (public_send/send), which the graph cannot record as a call edge. Treat any
	// function/method whose bare name starts with such a prefix as referenced, so it
	// is not mis-reported as dead. Evidence-based (only fires when such a symbol
	// exists) and additive — it can only hide a real orphan, never invent one.
	var dynPrefixes []string
	for f := range store.OfKind(facts.KindFileRef) {
		if raw, ok := f.Prop(propDynamicSendPrefixes); ok {
			dynPrefixes = append(dynPrefixes, toStringSlice(raw)...)
		}
	}
	if ps := newPrefixSet(dynPrefixes); len(ps) > 0 {
		for i := range syms {
			if syms[i].Kind != facts.SymbolFunc && syms[i].Kind != facts.SymbolMethod {
				continue
			}
			if bn := bareName(syms[i].Name); ps.matches(bn) {
				addRef(refSources, bn, "\x00dynamic-dispatch")
			}
		}
	}

	markTestSupportFiles(syms, refSources, testSupportHintsOf(store))
	return syms, refSources
}

// markTestSupportFiles marks the symbols of every test-support file: a file whose
// path does not read as test code, but that only tests use and that says it serves
// them (testSupportHints), such as podinfo's mock.go or a test suite's utils.ts
// importing vitest.
//
// Neither half is enough alone. A file name is no proof: go-sqlite3's static_mock.go
// and gitea's mock_actions.go are production code, and production code uses them,
// which the graph half rules out. A file only tests use is no proof either: that is
// what a test-only finding is, production code its tests keep alive.
//
// The graph half: tests name at least one of the file's symbols, or another
// test-support file uses it (a Jest bootstrap's common.js reading factory.ts), and no
// production code outside the file uses its top-level symbols. Its symbols calling
// each other is the file's own business. An entry point (main, a routed handler, a
// framework hook) disqualifies the file, since the runtime is a production caller no
// edge records. So does a production use whose file is unknown, or that comes from
// more files than a summary keeps (see refSummary.prodFileN). A use is read under the symbol's
// qualified names only: a bare `flush` or `root` elsewhere, in any language, is a
// name, not this file's code, and the hint has already said what the file is for.
//
// Files using each other are settled together. A candidate another file uses stays
// one only while that file does; then only the candidates tests reach, directly or
// through the candidates that use them, are marked. Files that only use each other,
// with no test behind them, are dead code and stay findings.
func markTestSupportFiles(syms []symInput, refSources refIndex, hints testSupportHints) {
	type key struct{ repo, file string }
	type tally struct {
		tested, prod bool
		usedBy       map[key]bool // the other files whose production use is all the file has
	}
	files := map[key]*tally{}
	types, names := map[string]bool{}, map[string]bool{}
	for i := range syms {
		names[syms[i].Name] = true
		if isOwnerTypeKind(syms[i].Kind) {
			types[syms[i].Name] = true
		}
	}
	for i := range syms {
		sym := &syms[i]
		if sym.File == "" || isTestPath(sym.File) || sym.TestTarget || sym.Generated || !hints.serves(sym) {
			continue
		}
		k := key{sym.Repo, sym.File}
		t := files[k]
		if t == nil {
			t = &tally{usedBy: map[key]bool{}}
			files[k] = t
		}
		if t.prod {
			continue
		}
		if !t.tested && testedByName(*sym, refSources) {
			t.tested = true
		}
		// A type's use is its members' use (foldMemberUseIntoOwner), and a member is
		// matched by its bare name in any language: a Rust `flush` would keep a
		// TypeScript test helper's class in production. Top-level symbols decide; a
		// member of a function (an object literal's method) is no more top-level.
		if types[sym.Name] || names[memberOwner(sym.Name, sym.Language)] {
			continue
		}
		if isEntryPoint(*sym) {
			t.prod = true
			continue
		}
		refSources.eachCandidate(refCandidates(*sym), sym.Language, func(cand string, s *refSummary) bool {
			if s == nil || isBareName(cand) || s.productionOnlyIn(sym.Name, sym.File) {
				return false
			}
			files := s.prodFiles()
			if files == nil {
				t.prod = true
				return true
			}
			for _, f := range files {
				if f != sym.File {
					t.usedBy[key{sym.Repo, f}] = true
				}
			}
			return false
		})
	}
	// Prune: a file another file uses stays a candidate only while that one does.
	for changed := true; changed; {
		changed = false
		for k, t := range files {
			if t.prod {
				continue
			}
			for u := range t.usedBy {
				if ut := files[u]; ut == nil || ut.prod {
					t.prod, changed = true, true
					files[k] = t
					break
				}
			}
		}
	}
	// Spread: from the files tests name, to the candidates they use.
	support := map[key]bool{}
	for k, t := range files {
		if !t.prod && t.tested {
			support[k] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for k, t := range files {
			if t.prod || support[k] {
				continue
			}
			for u := range t.usedBy {
				if support[u] {
					support[k], changed = true, true
					break
				}
			}
		}
	}
	for i := range syms {
		if support[key{syms[i].Repo, syms[i].File}] {
			syms[i].TestSupport = true
		}
	}
}

// testSupportHints is what a file says about serving tests, apart from its path.
type testSupportHints struct {
	// importsTestFramework: (repo, file) pairs importing a test framework.
	importsTestFramework map[[2]string]bool
	// devOnlyModules: (repo, module) pairs of a workspace package that every
	// in-repository consumer lists in devDependencies alone, such as a Jest config
	// package.
	devOnlyModules map[[2]string]bool
}

// testSupportNameWords mark a file whose name says it holds test doubles or data.
// None is a path rule: mock.go is production code in other repositories.
var testSupportNameWords = []string{"mock", "fake", "stub", "fixture"}

// testFrameworks are imports only test code makes. An entry ending in "/" matches
// a scope or a path prefix.
var testFrameworks = []string{
	"vitest", "jest", "@jest/globals", "mocha", "chai", "sinon", "@playwright/test", "cypress",
	"@testing-library/", "testing", "net/http/httptest", "github.com/stretchr/testify/",
	"pytest", "unittest",
}

func isTestFramework(target string) bool {
	for _, t := range testFrameworks {
		if target == t || strings.HasSuffix(t, "/") && strings.HasPrefix(target, t) {
			return true
		}
	}
	return false
}

// serves reports whether sym's file says it serves tests.
func (h testSupportHints) serves(sym *symInput) bool {
	base := strings.ToLower(path.Base(sym.File))
	for _, w := range testSupportNameWords {
		if strings.Contains(base, w) {
			return true
		}
	}
	return h.importsTestFramework[[2]string{sym.Repo, sym.File}] || h.devOnlyModules[[2]string{sym.Repo, sym.Package}]
}

// testSupportHintsOf reads the hints from the store: dependency facts naming a
// file's imports, and npm dependency facts with their dev flag.
func testSupportHintsOf(store *facts.Store) testSupportHints {
	h := testSupportHints{importsTestFramework: map[[2]string]bool{}, devOnlyModules: map[[2]string]bool{}}
	type uses struct{ dev, prod int }
	npm := map[[2]string]*uses{}
	for f := range store.OfKind(facts.KindDependency) {
		if f.PropString("ecosystem") == "npm" {
			if name := f.PropString("package_name"); name != "" {
				k := [2]string{f.Repo, name}
				u := npm[k]
				if u == nil {
					u = &uses{}
					npm[k] = u
				}
				if f.PropBool("dev") {
					u.dev++
				} else {
					u.prod++
				}
			}
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelImports && isTestFramework(r.Target) {
				h.importsTestFramework[[2]string{f.Repo, f.File}] = true
			}
		}
	}
	for f := range store.OfKind(facts.KindModule) {
		name := f.PropString("package_name")
		if name == "" {
			continue
		}
		if u := npm[[2]string{f.Repo, name}]; u != nil && u.dev > 0 && u.prod == 0 {
			h.devOnlyModules[[2]string{f.Repo, f.Name}] = true
		}
	}
	return h
}

// testedByName reports that a test references sym in a qualified form: its full
// name, or one with a receiver or a package (see refSummary.testQualified). A bare
// call is not enough, because a test's own `session` matches every member of that
// name.
func testedByName(sym symInput, refSources refIndex) bool {
	return refSources.eachCandidate(refCandidates(sym), sym.Language, func(cand string, s *refSummary) bool {
		return s != nil && len(s.testFold) > 0 && (!isBareName(cand) || s.testQualified)
	})
}

// isEntryPoint reports a symbol the entry-point rules of isExcluded leave out: the
// runtime or a framework calls it, and no edge says so.
func isEntryPoint(sym symInput) bool {
	opts := options{Kind: sym.Kind, Visibility: "all", IncludeTests: true}
	if !isExcluded(sym, opts) {
		return false
	}
	opts.IncludeEntrypoints = true
	return !isExcluded(sym, opts)
}

// javaFieldNames returns the full names of the Java fields among symbols, true for one
// no other kind of symbol shares.
func javaFieldNames(symbols []facts.Fact) map[string]bool {
	out := map[string]bool{}
	for i := range symbols {
		if f := &symbols[i]; f.PropString(propLanguage) == "java" {
			if k := f.PropString(propSymbolKind); k == facts.SymbolVariable || k == facts.SymbolConstant {
				out[f.Name] = true
			}
		}
	}
	for i := range symbols {
		f := &symbols[i]
		if _, ok := out[f.Name]; ok {
			if k := f.PropString(propSymbolKind); k != facts.SymbolVariable && k != facts.SymbolConstant {
				out[f.Name] = false
			}
		}
	}
	return out
}

// addRef records that source references the given candidate name.
func addRef(refSources refIndex, name, source string) {
	refSources.add(name, source)
}

// refAdder returns the recorder for one source declared in file: test use when the
// source is test code, production use otherwise. file may be empty when unknown.
func refAdder(refSources refIndex, test bool, file string) func(name, source string) {
	if test {
		return refSources.addTest
	}
	return func(name, source string) { refSources.addIn(name, source, file) }
}

// toStringSlice coerces a fact prop into a []string. Props deserialized from a
// snapshot arrive as []any; in-memory facts may already be []string.
func toStringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, e := range s {
			if str, ok := e.(string); ok && str != "" {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

// --- responses ---

type kindCount struct {
	Kind             string `json:"kind"`
	Isolated         int    `json:"isolated"`
	Unreferenced     int    `json:"unreferenced"`
	TestOnly         int    `json:"test_only"`
	Exported         int    `json:"exported"`
	HighConfidence   int    `json:"high_confidence"`
	MediumConfidence int    `json:"medium_confidence"`
	Total            int    `json:"total"`
}

type summaryResponse struct {
	// TotalSymbols is the population the orphans were drawn from: symbols that orphan
	// analysis actually considered, under the active filters (see isCandidate). It is
	// the denominator of total_orphans. It used to be every symbol in the snapshot —
	// which both ignored the caller's filters AND counted test/entry-point symbols
	// that can never be orphans, so the dead-code rate it implied was wrong in two
	// directions at once.
	TotalSymbols int `json:"total_symbols"`
	// RepoWideSymbols is the whole snapshot's symbol count, kept for context. It is
	// the ONLY unfiltered number in this response, and it is named so it cannot be
	// mistaken for the denominator.
	RepoWideSymbols int         `json:"repo_wide_symbols"`
	TotalOrphans    int         `json:"total_orphans"`
	Isolated        int         `json:"isolated"`
	Unreferenced    int         `json:"unreferenced"`
	TestOnly        int         `json:"test_only"`
	Mode            string      `json:"mode"`
	ByKind          []kindCount `json:"by_kind"`
	Note            string      `json:"note"`
}

type fullResponse struct {
	Orphans  []Orphan `json:"orphans"`
	Total    int      `json:"total"`
	Returned int      `json:"returned"`
	Mode     string   `json:"mode"`
	Note     string   `json:"note"`
}

// noteCore is the part of the response note true of every language.
const noteCore = "References are matched by symbol short-name, so detection is conservative: a symbol is " +
	"treated as used if its name matches any reference, avoiding false 'unused' reports at the cost of " +
	"missing some orphans (common names, generated code). A Go package-level function is the exception: " +
	"its calls and function values are resolved through imports, so it is matched by package path and a " +
	"same-named function or method elsewhere does not keep it alive. CONFIDENCE: 'function' findings are HIGH — plain calls are reliably tracked as " +
	"edges (operator overloads, invoked through operator syntax, are LOW). 'struct'/'class'/'interface' findings are MEDIUM — these are marked used via " +
	"instantiates/injects/implements edges (which ARE tracked), so an unreferenced one is a strong " +
	"dead-code lead, but outside Go, field/param/return type usage is not edge-tracked so verify before removing. " +
	"'method'/'type'/'const'/'var' findings are LOW — methods are often reached as method values " +
	"(e.g. HTTP handler registration — partially rescued via route handler metadata), via interface " +
	"dispatch, or by reflection, and plain type/const/var usage is not edge-tracked. Treat medium/low " +
	"findings as leads to verify, not safe deletions. Exported symbols may be consumed outside this " +
	"snapshot. TEST-ONLY findings are referenced by test code alone (a test_ref from a spec or test file, or " +
	"a symbol declared in a test tree): nothing in the application reaches them, but removing one means " +
	"removing the tests that call it."

// languageNotes are the caveats specific to one extractor's languages. A response
// carries only the ones for languages among the symbols it considered: sent whole, they
// were about 5,000 characters on every call, mostly about languages the graph did not hold.
var languageNotes = []struct {
	langs []string
	text  string
}{
	{[]string{"typescript", "javascript"}, "TYPESCRIPT/JS: usage is only partly edge-tracked (components render through JSX, " +
		"pages are wired by route tables, dynamic import() and string dispatch have no edge), so a function is MEDIUM, " +
		"not HIGH, and React components and hooks, like every other TypeScript symbol, are LOW."},
	{[]string{"python"}, "PYTHON: call edges are now emitted for absolute intra-project imports (from pkg.mod import fn; " +
		"fn()), same-module/relative calls, top-level (module-scope) calls, and decorator applications, " +
		"so most functions are edge-tracked — but still treat findings as leads: registry/dynamic wiring " +
		"(provider.yaml, entry_points, importlib-by-name, getattr dispatch) is not a call edge. Excluded " +
		"as entry points / non-app: framework hooks loaded by name (gunicorn hooks, ASGI lifespan, " +
		"Airflow cluster policies), click/Typer CLI commands, decorator-registered handlers (FastAPI " +
		"exception_handler/middleware/on_event, Modal function/local_entrypoint), codegen output (files " +
		"carrying a DO NOT EDIT / generated-by banner), and the docs/, sphinx_exts/, example_dags/, " +
		"migrations/, examples/, evals/, benchmarks/, notebooks/, scripts/ and top-level dev/ (developer " +
		"tooling) trees; test code (incl. tests_common/test_utils) is excluded by default (pass " +
		"include_tests, or include_entrypoints for CLI/hooks, or package= for a tree). Dunder methods and " +
		"__init__.py re-exports are treated as used; the exported flag follows the leading-underscore " +
		"convention."},
	{[]string{"ruby"}, "RUBY: also an UPPER BOUND — Ruby is public-by-default so most symbols are 'exported' and the " +
		"visibility filter is weak; metaprogramming, dynamic dispatch, view templates, and " +
		"resourceful-route controller actions are not call edges. Bare method calls, Rails " +
		"callback/validation symbol references (before_action :x, validate :y), mixin includes, and the " +
		"constant receiver of Foo.bar calls ARE folded in. Rails migrations (db/migrate, " +
		"db/post_migrate), the script/ and vendor/ trees, and `scope :name` model-scope pseudo-symbols " +
		"are excluded by default (they are loaded/dispatched by the framework, never referenced by name); " +
		"spec/ test trees are excluded too. Scope to one of those trees with package= to inspect it."},
	{[]string{"scala"}, "SCALA: every symbol inside an object or class is a METHOD, so a Scala repository emits few or no " +
		"high-confidence findings and the actionable tier is class/interface (medium) — filtering " +
		"confidence=high there returns almost nothing and reads as a clean bill of health. Test source " +
		"sets (src/test, src/it, src/multi-jvm) are excluded, with their outbound references folded back " +
		"in, so a symbol exercised only by a spec is not reported. Still NOT tracked, so verify before " +
		"deleting: a type used only in a TYPE position (a DTO named solely as `f[Payload]` or a field " +
		"type), a bare identifier passed as a value (a function reference handed to a callback), and a " +
		"generic function reference (`fsm[IO].apply`). Implicit resolution and extension-method dispatch " +
		"are not edges."},
	{[]string{"c", "cpp"}, "C/C++: macros are not expanded. Function-pointer wiring IS tracked — struct ops-table " +
		"initializers (.read = fn), field assignments (obj->cb = fn), in-body compound-literal " +
		"initializers (cfg = (struct X){ .cb = fn }), callback args (register(fn)), file-scope " +
		"registration macros (module_init/*_initcall/EXPORT_SYMBOL/module_*_driver/DEVICE_ATTR, incl. " +
		"qualifier-prefixed `static DEFINE_*_PM_OPS(name, suspend, resume)`), function calls or ops-table " +
		"fields (.set = fn) inside #define bodies, attribute/show macros expanded with the repo's own " +
		"#defines (CONFIGFS_ATTR, DEVICE_ATTR_RO/RW/WO incl. the static single-arg form, BUS_ATTR_*, " +
		"SENSOR_DEVICE_ATTR, DEFINE_SHOW_ATTRIBUTE → name##_show/_store), ALL-CAPS `static inline` " +
		"functions called in C, and callbacks in macro-opened structs (MACHINE_START/DT_MACHINE_START ... " +
		"MACHINE_END). Still NOT tracked: macros defined only in external/system headers (not in the " +
		"analyzed tree), conditional (#ifdef) macro variants (the last definition wins), macro " +
		"invocations nested in an array/struct initializer (e.g. an ioctl table), and callbacks wired in " +
		"a local (in-function) struct/array initializer — verify C/C++ findings before deleting."},
}

// responseNote is noteCore plus the language caveats for the languages among the
// candidate symbols: the population this call's answer was drawn from.
func responseNote(syms []symInput, opts options) string {
	present := map[string]bool{}
	for _, sym := range syms {
		if isCandidate(sym, opts) {
			present[sym.Language] = true
		}
	}
	var b strings.Builder
	b.WriteString(noteCore)
	for _, ln := range languageNotes {
		for _, l := range ln.langs {
			if present[l] {
				b.WriteString(" " + ln.text)
				break
			}
		}
	}
	return b.String()
}

// summarize builds the per-symbol-type summary from the orphan list.
// summarize aggregates the orphan set. `candidates` is the population the orphans
// were drawn from (post-exclusion, post-filter) and is the denominator; `repoWide` is
// the whole snapshot, carried only as context. The argument order is the contract:
// the scoped number comes first, because that is the one every rate is built on.
func summarize(orphans []Orphan, candidates, repoWide int, mode string) summaryResponse {
	resp := summaryResponse{
		TotalSymbols:    candidates,
		RepoWideSymbols: repoWide,
		TotalOrphans:    len(orphans),
		Mode:            mode,
	}
	idx := make(map[string]int)
	for _, o := range orphans {
		switch o.Class {
		case classIsolated:
			resp.Isolated++
		case classTestOnly:
			resp.TestOnly++
		default:
			resp.Unreferenced++
		}
		i, ok := idx[o.Kind]
		if !ok {
			i = len(resp.ByKind)
			idx[o.Kind] = i
			resp.ByKind = append(resp.ByKind, kindCount{Kind: o.Kind})
		}
		kc := &resp.ByKind[i]
		kc.Total++
		switch o.Class {
		case classIsolated:
			kc.Isolated++
		case classTestOnly:
			kc.TestOnly++
		default:
			kc.Unreferenced++
		}
		if o.Exported {
			kc.Exported++
		}
		switch o.Confidence {
		case confHigh:
			kc.HighConfidence++
		case confMedium:
			kc.MediumConfidence++
		}
	}
	sort.SliceStable(resp.ByKind, func(i, j int) bool {
		if resp.ByKind[i].Total != resp.ByKind[j].Total {
			return resp.ByKind[i].Total > resp.ByKind[j].Total
		}
		return resp.ByKind[i].Kind < resp.ByKind[j].Kind
	})
	return resp
}

// renderCompact lists orphans, a page of total candidates. A page cut by the limit
// says so in the header, as full output does with total and returned.
func renderCompact(orphans []Orphan, total int, mode string) string {
	var sb strings.Builder
	if total > len(orphans) {
		fmt.Fprintf(&sb, "Orphan symbols — %d of %d (mode=%s, raise limit for the rest):\n\n", len(orphans), total, mode)
	} else {
		fmt.Fprintf(&sb, "Orphan symbols — %d (mode=%s):\n\n", len(orphans), mode)
	}
	sb.WriteString("| Kind | Name | Class | Conf | Location |\n")
	sb.WriteString("|------|------|-------|------|----------|\n")
	for _, o := range orphans {
		loc := o.File
		if o.Line > 0 {
			loc = fmt.Sprintf("%s:%d", o.File, o.Line)
		}
		fmt.Fprintf(&sb, "| %s | %s | %s | %s | %s |\n", o.Kind, o.Name, o.Class, o.Confidence, loc)
	}
	return sb.String()
}

const toolDescription = "Dead-code candidates: symbols nothing references, read from the loaded snapshot without re-indexing. " +
	"class=isolated (references nothing either), unreferenced (still calls others) or test-only (only tests reference it: dead in production). " +
	"Confidence is high for most functions, medium for types, low for the rest; treat medium and low as leads to verify, not safe deletions. " +
	"Exported symbols are flagged, since they may be used outside this snapshot; confidence=high with " +
	"visibility=unexported is the safest cleanup list. Tests and entry points are excluded by default. " +
	"For one symbol's blast radius use impact_analysis; for package-level health, package_metrics."

// args are the arguments for the find_orphans tool.
type args struct {
	Mode               string `json:"mode,omitempty" jsonschema:"'both' (default: every class), 'isolated' (no references in or out), 'unreferenced' (referenced by nobody, still references others), or 'test_only' (referenced only by test code)."`
	Kind               string `json:"kind,omitempty" jsonschema:"function, method, struct, interface, type, class, constant, or variable. Default: all."`
	Package            string `json:"package,omitempty" jsonschema:"Declaring package substring, e.g. 'internal/app'."`
	Repo               string `json:"repo,omitempty" jsonschema:"Repository label (multi-repo snapshots), e.g. 'go-service'."`
	Visibility         string `json:"visibility,omitempty" jsonschema:"'all' (default), 'exported', or 'unexported' (the safer set to delete)."`
	Confidence         string `json:"confidence,omitempty" jsonschema:"'high' (functions outside TypeScript/JavaScript), 'medium' (structs, classes, interfaces; TypeScript/JavaScript functions), 'low' (everything else), or empty for all (default)."`
	IncludeTests       bool   `json:"include_tests,omitempty" jsonschema:"Include test files, test functions and test-support packages (mocks, fixtures). Off by default: Go _test.go files are not in the snapshot, so test-support code would look dead."`
	IncludeEntrypoints bool   `json:"include_entrypoints,omitempty" jsonschema:"Include entry points, which have no callers by nature: main, init, and symbols a framework invokes (routed actions, jobs). Default false."`
	OutputMode         string `json:"output_mode,omitempty" jsonschema:"'summary' (DEFAULT, counts per symbol kind with isolated, unreferenced, test-only, exported and high-confidence splits), 'compact' (markdown table), or 'full' (per-symbol JSON with file:line)."`
	Limit              int    `json:"limit,omitempty" jsonschema:"Maximum symbols in compact or full output (1-2000). Default 200. Ignored for summary."`
	MaxTokens          int    `json:"max_tokens,omitempty" jsonschema:"Approximate token cap on the output. Default: none."`
}

func norm(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// Register adds the find_orphans tool to the given MCP server. Calls are
// recorded by the OSS value middleware, which is registered once on this shared
// MCP server and so observes the analyzers too.
func Register(srv *mcp.Server, store func() *facts.Store) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "find_orphans",
		Description: toolDescription,
	}, func(_ context.Context, _ *mcp.CallToolRequest, in args) (*mcp.CallToolResult, any, error) {
		if store().Count() == 0 {
			return mcputil.ErrorResult("No facts available. Run generate_snapshot first."), nil, nil
		}

		syms, refSources := collect(store())
		opts := options{
			Mode:               norm(in.Mode, "both"),
			Kind:               in.Kind,
			Package:            in.Package,
			Repo:               in.Repo,
			Visibility:         norm(in.Visibility, "all"),
			Confidence:         in.Confidence,
			IncludeTests:       in.IncludeTests,
			IncludeEntrypoints: in.IncludeEntrypoints,
		}
		orphans := classify(syms, refSources, opts)
		sortOrphans(orphans)

		switch mcputil.ResolveOutputMode(in.OutputMode, mcputil.ModeSummary) {
		case mcputil.ModeFull, mcputil.ModeCompact:
			limit := in.Limit
			if limit <= 0 {
				limit = 200
			}
			if limit > 2000 {
				limit = 2000
			}
			total := len(orphans)
			if len(orphans) > limit {
				orphans = orphans[:limit]
			}
			if mcputil.ResolveOutputMode(in.OutputMode, mcputil.ModeSummary) == mcputil.ModeCompact {
				return mcputil.TextResult(mcputil.CapTokens(renderCompact(orphans, total, opts.Mode), in.MaxTokens, false)), nil, nil
			}
			return mcputil.JSONResultCapped(fullResponse{
				Orphans:  orphans,
				Total:    total,
				Returned: len(orphans),
				Mode:     opts.Mode,
				Note:     responseNote(syms, opts),
			}, in.MaxTokens)
		default:
			sum := summarize(orphans, population(syms, opts), len(syms), opts.Mode)
			sum.Note = responseNote(syms, opts)
			return mcputil.JSONResultCapped(sum, in.MaxTokens)
		}
	})
}

// foldMemberUseIntoOwner marks a type as referenced by whoever references one of
// its members. See the call site for why.
func foldMemberUseIntoOwner(order []string, byName map[string]*symInput, refSources refIndex) {
	shared := sharedMemberNames(order, byName, refSources)
	for _, name := range order {
		m := byName[name]
		if m == nil {
			continue
		}
		dot := strings.LastIndex(name, ".")
		if dot <= 0 {
			continue
		}
		owner := name[:dot]
		o, ok := byName[owner]
		if !ok || !isOwnerTypeKind(o.Kind) {
			continue
		}
		cands := candidateNames(m.Name, m.Kind)
		if m.QualifiedOnly {
			cands = []string{m.Name}
		} else if !slices.Contains(cands, m.Name) {
			// A use resolved to the member itself arrives under its full name only: a
			// route's handled_by names the method it binds, and nothing shortens it.
			cands = append(cands, m.Name)
		}
		refSources.eachCandidate(cands, m.Language, func(cand string, s *refSummary) bool {
			if s == nil {
				return false
			}
			// Production use of a member is production use of the type, and test use
			// is test use: a type whose members only specs call is test-only too.
			// A production use keeps the file of the member's user where it is known,
			// for markTestSupportFiles.
			addProd := func(name, source string) {
				file := ""
				if si := byName[source]; si != nil {
					file = si.File
				}
				refSources.addIn(name, source, file)
			}
			for _, side := range []struct {
				srcs []string
				add  func(name, source string)
				test bool
			}{
				{s.fold, addProd, false},
				{s.testFold, refSources.addTest, true},
			} {
				publishedAPI := o.Exported && o.Published
				if side.test && m.Language == "csharp" && isDataMemberKind(m.Kind) && shared[cand] && !publishedAPI {
					continue
				}
				for _, src := range side.srcs {
					// A private member is out of reach of every other file: a test, or
					// a symbol declared elsewhere, that uses its name uses another one.
					if m.Private && (side.test || byName[src] == nil || byName[src].File != m.File) {
						continue
					}
					// External use only. A member referencing its own type, the type
					// referencing itself, or a SIBLING member of the same type, is all
					// internal: a class whose members only call each other is dead as a
					// unit, and crediting the sibling would make it immortal.
					if src == m.Name || src == owner || ownerOf(src) == owner {
						continue
					}
					side.add(owner, src)
					if seg := lastSeg(owner); seg != owner {
						side.add(seg, src)
					}
				}
			}
			return false
		})
	}
}

// sharedMemberNames returns the bare names test code reads that members of several C#
// types carry. A field or property is matched by that name alone, so a test's
// `args.Reason` is no evidence for any one of the types with a Reason: the type the test
// holds is also constructed or named somewhere, and the others may be dead. A published
// library's API is not judged by its tests at all, so it is left as it was.
func sharedMemberNames(order []string, byName map[string]*symInput, refSources refIndex) map[string]bool {
	ownerWith := map[string]string{}
	shared := map[string]bool{}
	var buf [96]byte
	for _, name := range order {
		dot := strings.LastIndexByte(name, '.')
		if dot <= 0 || shared[name[dot+1:]] || len(refSources.testSources(name[dot+1:]))+len(refSources[string(scopedKey(buf[:0], csharpFamily, name[dot+1:]))].testFoldOrNil()) == 0 {
			continue
		}
		owner, bare := name[:dot], name[dot+1:]
		if o := byName[owner]; o == nil || o.Language != "csharp" || !isOwnerTypeKind(o.Kind) {
			continue
		}
		if first, ok := ownerWith[bare]; !ok {
			ownerWith[bare] = owner
		} else if first != owner {
			shared[bare] = true
		}
	}
	return shared
}

// ownerOf returns a symbol's declaring type, or "" when it has none.
// memberOwner returns the type a member name belongs to, reading a Ruby instance
// member (`Owner#name`) and a PHP member (`Ns\\Owner::name`) as well as the dotted
// form ownerOf reads. Only PHP: elsewhere `::` also joins a namespace and the type
// nested in it (Ruby's `Shop::Order`), which is not a member of its namespace.
func memberOwner(name, language string) string {
	if hash := strings.LastIndex(name, "#"); hash > 0 {
		return name[:hash]
	}
	if language == "php" {
		if col := strings.LastIndex(name, "::"); col > 0 {
			return name[:col]
		}
	}
	return ownerOf(name)
}

func ownerOf(name string) string {
	if dot := strings.LastIndex(name, "."); dot > 0 {
		return name[:dot]
	}
	return ""
}

// swiftNestedTypes returns the Swift types declared inside another type of the
// snapshot (QualifiedOnly).
func swiftNestedTypes(symbols []facts.Fact) map[string]bool {
	types := map[string]bool{}
	for i := range symbols {
		if isOwnerTypeKind(symbols[i].PropString(propSymbolKind)) {
			types[symbols[i].Name] = true
		}
	}
	nested := map[string]bool{}
	for i := range symbols {
		f := &symbols[i]
		if f.PropString(propLanguage) != "swift" || !types[f.Name] {
			continue
		}
		if dot := strings.LastIndex(f.Name, "."); dot > 0 && types[f.Name[:dot]] {
			nested[f.Name] = true
		}
	}
	return nested
}

// isOwnerTypeKind reports whether a kind can OWN members whose use implies its
// own. Deliberately the type kinds only: a method nested under another method is
// a local function, and its use says nothing about the outer one.
func isOwnerTypeKind(kind string) bool {
	switch kind {
	case facts.SymbolClass, facts.SymbolStruct, facts.SymbolInterface, facts.SymbolType:
		return true
	}
	return false
}

// Summary is the dead-code block `enola --explain` prints: the headline counts,
// split by confidence tier and, orthogonally, by class and visibility.
type Summary struct {
	// Total is the number of orphans; Candidates is the population they were drawn
	// from, which is the set the tool actually examines rather than every symbol in
	// the snapshot. Printing the latter as the denominator overstated the rate by
	// counting test and entry-point symbols orphan analysis never looks at.
	Total      int
	Candidates int
	// The confidence tiers partition the set.
	High, Medium, Low int
	// These two pairs re-cut the SAME set rather than adding to it.
	Isolated, Unreferenced int
	Exported               int
}

// Summarize counts orphans over the whole store with the find_orphans tool's own
// defaults (all kinds and visibility), so the two agree on dead code. Test-only
// symbols are not counted: see options.deadOnly.
func Summarize(store *facts.Store) Summary {
	syms, refSources := collect(store)
	opts := options{Mode: "both", Visibility: "all", deadOnly: true}

	s := Summary{Candidates: population(syms, opts)}
	for _, o := range classify(syms, refSources, opts) {
		s.Total++
		if o.Class == classIsolated {
			s.Isolated++
		} else {
			s.Unreferenced++
		}
		switch o.Confidence {
		case confHigh:
			s.High++
		case confMedium:
			s.Medium++
		default:
			s.Low++
		}
		if o.Exported {
			s.Exported++
		}
	}
	return s
}

// publishedModules returns the modules that ship as a package, keyed by repo and
// module name.
func publishedModules(store *facts.Store) map[[2]string]bool {
	out := map[[2]string]bool{}
	for _, f := range store.ByKind(facts.KindModule) {
		if f.PropBool(facts.PropPublished) {
			out[[2]string{f.Repo, f.Name}] = true
		}
	}
	return out
}

// inPublishedModule reports whether the symbol's module, or an ancestor
// directory module, is published. A C# project marks only its project directory,
// so a symbol in a subfolder finds it by walking up. A Go or JVM package answers for
// itself: each has a module fact, and one below a published package may be internal
// to it (Go's internal/, a JVM library's internal or impl package).
// isJVMSourceFile reports whether a file is Java, Kotlin or Scala source.
func isJVMSourceFile(file string) bool {
	switch factpath.Ext(file) {
	case ".java", ".kt", ".kts", ".scala":
		return true
	}
	return false
}

func inPublishedModule(published map[[2]string]bool, si *symInput) bool {
	dir := si.Package
	if dir == "" {
		dir = factpath.Dir(si.File)
	}
	if strings.HasSuffix(si.File, ".go") || isJVMSourceFile(si.File) {
		return published[[2]string{si.Repo, dir}]
	}
	for dir != "" {
		if published[[2]string{si.Repo, dir}] {
			return true
		}
		i := strings.LastIndexByte(dir, '/')
		if i < 0 {
			return dir != "." && published[[2]string{si.Repo, "."}]
		}
		dir = dir[:i]
	}
	return false
}
