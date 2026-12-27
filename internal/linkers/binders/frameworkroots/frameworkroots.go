// Package frameworkroots marks where a framework enters application code, and
// what that entry reaches.
//
// The graph records who calls whom inside the application and nothing about
// the calls a framework makes into it: a router dispatching to an action, a
// queue draining a job, a mailer delivering, a migration running, a class
// body registering one of its own methods as a callback. Without those
// roots every one of them looks unreachable, which is why a dead-code
// verdict was declined twice on the same measurement.
//
// The first pass sets RootProp on the facts that already exist, with the
// mechanism as the value: a route and the action it resolves to, and the
// methods a framework invokes on a class the store can tie to that
// framework (its component, its superclass, or a mixin it declares). The
// table is data and every row names the class-level evidence it requires;
// a method name alone roots nothing, so a service object's call is not a
// root and a job's perform is.
//
// A library is not the only thing that calls into a class by convention. A
// mixin whose `included` hook hands the including class to another constant
// (`Registry.register(base)`) enrols every includer in a registry, and the
// registry later calls the members the mixin declares as its contract. The
// same holds for a base class whose `inherited` hook does it for each
// subclass. Those members are roots with the mechanism registry: the hook's
// call is the class-level evidence, and the contract is read off the
// registering module itself rather than off a list of names.
//
// A class a library loads by its base class roots what the library calls on
// it: a maintenance task's collection and process, an admin resource's fields,
// an MCP tool's singleton call. A module's callbacks root on the classes a
// framework drives that include it.
//
// The second pass walks calls, handled_by, depends_on and instantiates edges
// from every root and sets ReachedFromProp on each symbol reached, naming the
// mechanisms that reach it. A bare call name resolves the way Ruby looks up a
// method on an implicit receiver: the caller's own class, then each
// superclass and the modules each includes. Building an instance reaches its
// initialize, and building a view component reaches the lifecycle its render
// runs. Anything else the walk cannot follow stays unreached and is counted,
// so a reader can tell a dead symbol from one behind an untyped receiver or a
// class named only as a value.
//
// Both passes live in one binder because the second depends on the first,
// and binders may not depend on the order they were registered in.
package frameworkroots

import (
	"context"
	"log"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// RootProp names the mechanism through which a framework invokes a symbol:
// route, job, mailer, hook, task or callback. A route fact carries it too.
const RootProp = facts.PropFrameworkRoot

// ReachedFromProp lists, comma-separated and sorted, the root mechanisms
// whose walk reaches a symbol that is not itself a root.
const ReachedFromProp = "reached_from"

const (
	MechanismRoute    = "route"
	MechanismJob      = "job"
	MechanismMailer   = "mailer"
	MechanismHook     = "hook"
	MechanismTask     = "task"
	MechanismCallback = "callback"
	MechanismRegistry = "registry"
)

var mechanisms = []string{MechanismRoute, MechanismJob, MechanismMailer, MechanismHook, MechanismTask, MechanismCallback, MechanismRegistry}

// mixinRegistrationHooks are the singleton hooks Ruby runs when a module is
// mixed into a class; inheritRegistrationHooks the one it runs when a class is
// subclassed. Each receives the class, which is what a registering hook hands on.
var mixinRegistrationHooks = map[string]bool{"included": true, "extended": true, "prepended": true}

var inheritRegistrationHooks = map[string]bool{"inherited": true}

var jobMixins = map[string]bool{"Sidekiq::Worker": true, "Sidekiq::Job": true}

var jobSuperclasses = map[string]bool{"ApplicationJob": true, "ActiveJob::Base": true}

// mixinHooks names, per mixin, the methods the mixed-in library calls on the
// class that included it. A row applies only to a class whose mixin fact names
// the module, so the evidence is the include itself.
var mixinHooks = map[string]map[string]bool{
	"Sidekiq::Job::Iterable": {"build_enumerator": true, "each_iteration": true, "on_start": true, "on_resume": true, "on_stop": true, "on_complete": true, "on_cancel": true, "around_iteration": true},
	"Pundit::Authorization":  {"pundit_user": true, "pundit_params_for": true, "policy_scope": true, "authorize": true},
	"Pundit":                 {"pundit_user": true, "pundit_params_for": true, "policy_scope": true, "authorize": true},
	// chained_job fans a job out over the argument list the class supplies, in
	// as many parallel chains as it asks for.
	"ChainedJob::Middleware": {"array_of_job_arguments": true, "parallelism": true, "job_arguments_key": true, "handle_retry?": true},
	// Temporal calls an interceptor's intercept_* for each side it includes.
	"Temporalio::Client::Interceptor":           {"intercept_client": true},
	"Temporalio::Worker::Interceptor::Activity": {"intercept_activity": true},
	"Temporalio::Worker::Interceptor::Workflow": {"intercept_workflow": true},
}

var walkedRelations = map[string]bool{facts.RelCalls: true, facts.RelHandledBy: true, facts.RelDependsOn: true, facts.RelInstantiates: true}

// superclassHooks names, per library base class, the methods the library
// calls on a subclass. A row applies through the superclass chain.
var superclassHooks = map[string]map[string]bool{
	"Scimitar::ResourcesController":                   {"storage_class": true, "storage_scope": true},
	"Scimitar::ActiveRecordBackedResourcesController": {"storage_class": true, "storage_scope": true},
	"Avo::BaseResource":                               {"fields": true, "actions": true, "filters": true, "scopes": true, "cards": true},
	"Avo::BaseAction":                                 {"handle": true, "fields": true},
	"Avo::Filters::SelectFilter":                      {"apply": true, "options": true, "default": true},
	"Avo::Filters::MultipleSelectFilter":              {"apply": true, "options": true, "default": true},
	"Avo::Filters::BooleanFilter":                     {"apply": true, "options": true, "default": true},
	"Avo::Filters::TextFilter":                        {"apply": true, "default": true},
	"Avo::Filters::DateTimeFilter":                    {"apply": true, "default": true},
	// Faraday runs a middleware's request and response callbacks around each call.
	"Faraday::Middleware": {"on_request": true, "on_complete": true, "on_error": true, "call": true},
	// Controller hooks a library mixed into ActionController calls by name:
	// CanCanCan's current_ability, PaperTrail's whodunnit and metadata.
	"ActionController::Base": {"current_ability": true, "user_for_paper_trail": true, "info_for_paper_trail": true},
	"ActionController::API":  {"current_ability": true, "user_for_paper_trail": true, "info_for_paper_trail": true},
}

// taskSuperclasses names, per library base class, the methods its runner
// calls on a subclass when an operator starts the task.
var taskSuperclasses = map[string]map[string]bool{
	"MaintenanceTasks::Task": {"collection": true, "process": true, "count": true, "csv_collection": true},
}

// singletonHooks names, per library base class, the class methods the library
// calls on a subclass: an MCP server calls a registered tool's call.
var singletonHooks = map[string]map[string]bool{
	"MCP::Tool": {"call": true},
}

var componentBases = map[string]bool{"ViewComponent::Base": true}

// renderLifecycle is what building and rendering a view component runs, in
// order; a plain instance runs only the first.
var renderLifecycle = []string{"initialize", "before_render", "render?", "call"}

type class struct {
	name       string
	component  string
	superclass string
	mixins     map[string]bool
	extended   map[string]bool // methods of other modules that extend made class methods here
	names      map[string]bool
	includers  []*class
	classes    map[string]*class
}

// lookup finds the class a constant written inside `from` names, the way Ruby
// resolves it: an absolute name as written, else each enclosing namespace of
// `from` outward, then the top level.
func lookup(classes map[string]*class, ref, from string) *class {
	if strings.HasPrefix(ref, "::") {
		return classes[strings.TrimPrefix(ref, "::")]
	}
	for scope := from; scope != ""; {
		i := strings.LastIndex(scope, "::")
		if i < 0 {
			break
		}
		scope = scope[:i]
		if c := classes[scope+"::"+ref]; c != nil {
			return c
		}
	}
	return classes[ref]
}

// ancestry is the class and its superclasses as far as the store declares
// them; what a superclass includes or is, the subclass inherits.
func (c *class) ancestry() []*class {
	out := []*class{c}
	seen := map[string]bool{c.name: true}
	for cur := c; cur.superclass != "" && !seen[cur.superclass]; {
		seen[cur.superclass] = true
		next := c.classes[cur.superclass]
		if next == nil {
			break
		}
		out = append(out, next)
		cur = next
	}
	return out
}

func base(superclass string) string {
	return strings.TrimPrefix(superclass, "::")
}

func (c *class) taskRunBy(method string) bool {
	for _, a := range c.ancestry() {
		if taskSuperclasses[base(a.superclass)][method] {
			return true
		}
	}
	return false
}

func (c *class) singletonHookedBy(method string) bool {
	for _, a := range c.ancestry() {
		if singletonHooks[base(a.superclass)][method] {
			return true
		}
	}
	return c.fastlaneAction() && fastlaneActionHooks[method]
}

// fastlaneActionHooks are the class methods fastlane calls on an action: the
// run itself and the metadata `fastlane action <name>` and its docs read.
var fastlaneActionHooks = map[string]bool{
	"run": true, "is_supported?": true, "description": true, "details": true,
	"available_options": true, "output": true, "return_value": true, "return_type": true,
	"authors": true, "author": true, "example_code": true, "category": true,
	"deprecated_notes": true, "step_text": true, "sample_return_value": true,
}

// fastlaneAction says a class is a fastlane action: declared in
// Fastlane::Actions and inheriting fastlane's Action, which it writes bare
// inside that namespace.
func (c *class) fastlaneAction() bool {
	if !strings.HasPrefix(c.name, "Fastlane::Actions::") {
		return false
	}
	switch base(c.superclass) {
	case "Action", "Fastlane::Action":
		return true
	}
	return false
}

func (c *class) isComponent() bool {
	for _, a := range c.ancestry() {
		if a.component == "component" || componentBases[base(a.superclass)] {
			return true
		}
	}
	return false
}

// includedIntoFramework says a module is mixed into a class a framework drives
// by its kind or its base class, so the callbacks its included block registers
// run on that class.
func (c *class) includedIntoFramework() bool {
	for _, includer := range c.includers {
		for _, a := range includer.ancestry() {
			if a.component != "" || a.superclass != "" {
				return true
			}
		}
	}
	return false
}

func (c *class) frameworkBound() bool {
	return c.component != "" || c.superclass != "" || len(c.mixins) > 0
}

func (c *class) hookedBy(method string) bool {
	for _, a := range c.ancestry() {
		if superclassHooks[base(a.superclass)][method] {
			return true
		}
		for mixin := range a.mixins {
			if mixinHooks[mixin][method] {
				return true
			}
		}
	}
	return false
}

func (c *class) runsJobs() bool {
	for _, a := range c.ancestry() {
		if a.component == "job" || jobSuperclasses[a.superclass] {
			return true
		}
		for mixin := range a.mixins {
			if jobMixins[mixin] {
				return true
			}
		}
	}
	return false
}

type Binder struct{}

func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return "framework-roots" }

func (b *Binder) Stage() plugin.BindStage { return plugin.StagePostLink }

// Bind finds the roots and walks them in each repository on its own. Ruby names
// are a repository's: two Rails applications in one cluster both have a User and a
// Avatarable, and a lookup across repositories kept whichever was read last, so a
// method's verdict depended on the other members and on their order in the store,
// and a refresh, which moves the re-read member to the end, changed it. Every run
// also clears what an earlier one set on the facts it governs, so a restored graph
// bound again ends where a fresh one does.
func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	repoSet := map[string]bool{}
	for _, f := range store.ByKind(facts.KindSymbol) {
		if f.PropString("language") == "ruby" {
			repoSet[f.Repo] = true
		}
	}
	if len(repoSet) == 0 {
		return nil
	}
	repos := sortedKeys(repoSet)
	split := splitByRepo(store, repoSet)
	results := map[string]*repoRoots{}
	perMechanism := map[string]int{}
	var rootCount, unresolvedRoutes, reachedCount, unreached int
	for _, repo := range repos {
		r := bindRepo(split[repo])
		if r == nil {
			continue
		}
		results[repo] = r
		rootCount += len(r.roots)
		unresolvedRoutes += r.unresolvedRoutes
		reachedCount += len(r.reached)
		unreached += r.unreached
	}

	store.UpdateWhere(func(f *facts.Fact) {
		r := results[f.Repo]
		switch f.Kind {
		case facts.KindRoute:
			if f.PropString("framework") != "rails" || !repoSet[f.Repo] {
				return
			}
			clearProp(f, RootProp)
			if r == nil {
				return
			}
			target, ok := r.routeTargets[routeKey(*f)]
			if !ok {
				return
			}
			setProp(f, RootProp, MechanismRoute)
			if !f.HasRelation(facts.RelHandledBy, target) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelHandledBy, Target: target})
			}
		case facts.KindSymbol:
			if f.PropString("language") != "ruby" {
				return
			}
			clearProp(f, RootProp)
			clearProp(f, ReachedFromProp)
			if r == nil {
				return
			}
			if mechanism, ok := r.roots[f.Name]; ok {
				setProp(f, RootProp, mechanism)
				perMechanism[mechanism]++
				return
			}
			if by, ok := r.reached[f.Name]; ok {
				setProp(f, ReachedFromProp, joinSorted(by))
			}
		}
	})

	if rootCount > 0 {
		log.Printf("[framework-roots] %d root(s) (route %d, job %d, mailer %d, hook %d, task %d, callback %d, registry %d); %d route handler(s) name no known action; %d symbol(s) reached, %d method(s) unreached",
			rootCount, perMechanism[MechanismRoute], perMechanism[MechanismJob], perMechanism[MechanismMailer], perMechanism[MechanismHook], perMechanism[MechanismTask], perMechanism[MechanismCallback], perMechanism[MechanismRegistry],
			unresolvedRoutes, reachedCount, unreached)
	}
	return nil
}

// repoRoots is what Bind found in one repository: each root symbol's mechanism, the
// mechanisms that reach each other symbol, and the action each route resolves to.
type repoRoots struct {
	roots        map[string]string
	reached      map[string]map[string]bool
	routeTargets map[string]string

	unresolvedRoutes, unreached int
}

// repoFacts is one repository's symbols, dependencies and routes, in store order.
type repoFacts struct {
	symbols, deps, routes []facts.Fact
}

// splitByRepo reads the store once for every repository in repos: a pass over the
// whole store per repository grew with repositories times facts.
func splitByRepo(store *facts.Store, repos map[string]bool) map[string]*repoFacts {
	out := make(map[string]*repoFacts, len(repos))
	for r := range repos {
		out[r] = &repoFacts{}
	}
	for f := range store.OfKind(facts.KindSymbol) {
		if rf := out[f.Repo]; rf != nil {
			rf.symbols = append(rf.symbols, f)
		}
	}
	for f := range store.OfKind(facts.KindDependency) {
		if rf := out[f.Repo]; rf != nil {
			rf.deps = append(rf.deps, f)
		}
	}
	for f := range store.OfKind(facts.KindRoute) {
		if rf := out[f.Repo]; rf != nil {
			rf.routes = append(rf.routes, f)
		}
	}
	return out
}

func bindRepo(in *repoFacts) *repoRoots {
	symbols := map[string]facts.Fact{}
	classes := map[string]*class{}
	for _, f := range in.symbols {
		if f.PropString("language") != "ruby" {
			continue
		}
		symbols[f.Name] = f
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolInterface:
			// A class reopened in another file (an app's extensions, gitlab's EE
			// modules) is one class with every part's names. Kept as the last part
			// read, it lost the rest: a reopening that does not repeat the superclass
			// left the class unbound, and a callback the other part declares unseen.
			c := classes[f.Name]
			if c == nil {
				c = &class{name: f.Name, mixins: map[string]bool{}, extended: map[string]bool{}, names: map[string]bool{}, classes: classes}
				classes[f.Name] = c
			}
			if c.component == "" {
				c.component = f.PropString("rails_component")
			}
			if c.superclass == "" {
				c.superclass = f.PropString("superclass")
			}
			// The mixin-owner binder, which runs before this one, wrote these.
			mixed, _ := f.PropAny(facts.PropMixinMembers).(map[string]any)
			for member, kind := range mixed {
				if kind == "extend" {
					c.extended[member] = true
				}
			}
			for _, r := range f.Relations {
				if r.Kind == facts.RelNames {
					c.names[r.Target] = true
				}
			}
		}
	}
	if len(symbols) == 0 {
		return nil
	}
	resolveSuperclasses(classes)
	for _, dep := range in.deps {
		if dep.PropString("mixin_kind") == "" {
			continue
		}
		includer, module, ok := strings.Cut(dep.Name, " -> ")
		if c := classes[includer]; ok && c != nil {
			c.mixins[module] = true
			if m := lookup(classes, module, includer); m != nil {
				m.includers = append(m.includers, c)
			}
		}
	}

	roots := map[string]string{}
	routeTargets := map[string]string{}
	unresolvedRoutes := 0
	for _, route := range in.routes {
		if route.PropString("framework") != "rails" {
			continue
		}
		// The route's handled_by target is the action as the Rails extractor resolved
		// it, inside an engine's isolated namespace too; the handler string alone
		// (`shelves#create`) does not carry that namespace.
		target := handledBy(route)
		if _, ok := symbols[target]; !ok {
			target = actionFor(route.PropString("handler"))
		}
		if target == "" {
			continue
		}
		if _, ok := symbols[target]; !ok {
			unresolvedRoutes++
			continue
		}
		roots[target] = MechanismRoute
		routeTargets[routeKey(route)] = target
	}
	for name, f := range symbols {
		kind := f.PropString("symbol_kind")
		if kind != facts.SymbolMethod && kind != facts.SymbolFunc {
			continue
		}
		if _, already := roots[name]; already {
			continue
		}
		owner, method, singleton := splitMember(name)
		c := classes[owner]
		if c == nil {
			continue
		}
		if kind == facts.SymbolFunc {
			if singleton && c.singletonHookedBy(method) {
				roots[name] = MechanismHook
			}
			continue
		}
		if mechanism := mechanismFor(c, f, method, singleton); mechanism != "" {
			roots[name] = mechanism
		}
	}
	rootFrameworkLoaded(symbols, classes, roots)
	rootRegistryContracts(symbols, classes, roots)

	adjacency := edges(in, symbols, classes)
	reached := map[string]map[string]bool{}
	for _, mechanism := range mechanisms {
		frontier := []string{}
		for name, m := range roots {
			if m == mechanism {
				frontier = append(frontier, name)
			}
		}
		seen := map[string]bool{}
		for len(frontier) > 0 {
			next := []string{}
			for _, name := range frontier {
				for _, target := range adjacency[name] {
					if seen[target] {
						continue
					}
					seen[target] = true
					if _, isRoot := roots[target]; !isRoot {
						if reached[target] == nil {
							reached[target] = map[string]bool{}
						}
						reached[target][mechanism] = true
					}
					next = append(next, target)
				}
			}
			frontier = next
		}
	}

	unreached := 0
	for name, f := range symbols {
		if f.PropString("symbol_kind") != facts.SymbolMethod {
			continue
		}
		if _, isRoot := roots[name]; isRoot {
			continue
		}
		if _, ok := reached[name]; !ok {
			unreached++
		}
	}
	return &repoRoots{roots: roots, reached: reached, routeTargets: routeTargets, unresolvedRoutes: unresolvedRoutes, unreached: unreached}
}

func mechanismFor(c *class, f facts.Fact, method string, singleton bool) string {
	switch {
	case !singleton && method == "perform" && c.runsJobs():
		return MechanismJob
	case !singleton && c.component == "mailer" && f.PropBool("exported"):
		return MechanismMailer
	case !singleton && c.component == "channel" && (method == "subscribed" || method == "unsubscribed"):
		return MechanismHook
	case !singleton && c.hookedBy(method):
		return MechanismHook
	case !singleton && isMigration(f.File) && (method == "change" || method == "up" || method == "down"):
		return MechanismTask
	case !singleton && c.taskRunBy(method):
		return MechanismTask
	case (c.frameworkBound() || c.includedIntoFramework()) && c.names[method]:
		return MechanismCallback
	}
	return ""
}

// resolveSuperclasses qualifies a superclass written relative to the class's own
// namespace (`class PresenceValidator < Base` inside Grape::Validations::Validators)
// the way Ruby's lexical lookup does: the innermost enclosing namespace that
// declares it wins. A name the store declares as written, or one it declares
// nowhere (a library's class), is left as written.
func resolveSuperclasses(classes map[string]*class) {
	for _, c := range classes {
		super := strings.TrimPrefix(c.superclass, "::")
		if super == "" || classes[super] != nil {
			c.superclass = super
			continue
		}
		c.superclass = super
		parts := strings.Split(c.name, "::")
		for i := len(parts) - 1; i >= 1; i-- {
			if cand := strings.Join(parts[:i], "::") + "::" + super; classes[cand] != nil {
				c.superclass = cand
				break
			}
		}
	}
}

// frameworkLoadedBases are library base classes whose own inherited hook
// registers every subclass with the framework, which then loads or runs it: Rails
// collects railties, engines and generators this way. A subclass is a root without
// any call naming it. The value says whether its public instance methods are
// roots too: Thor invokes each one of a generator's, in order, as a step.
var frameworkLoadedBases = map[string]bool{
	"Rails::Railtie":               false,
	"Rails::Engine":                false,
	"Rails::Application":           false,
	"Rails::Generators::Base":      true,
	"Rails::Generators::NamedBase": true,
	"Rails::Generators::AppBase":   true,
	"Thor::Group":                  true,
}

// rootFrameworkLoaded roots every class whose superclass chain reaches a
// frameworkLoadedBases entry, and, where the entry says so, its public instance
// methods.
func rootFrameworkLoaded(symbols map[string]facts.Fact, classes map[string]*class, roots map[string]string) {
	steps := map[string]bool{}
	for name, c := range classes {
		for _, a := range c.ancestry() {
			withSteps, ok := frameworkLoadedBases[a.superclass]
			if !ok {
				continue
			}
			if _, already := roots[name]; !already {
				roots[name] = MechanismRegistry
			}
			if withSteps {
				steps[name] = true
			}
			break
		}
	}
	if len(steps) == 0 {
		return
	}
	for name, f := range symbols {
		if _, already := roots[name]; already {
			continue
		}
		owner, _, singleton := splitMember(name)
		if !singleton && steps[owner] && f.PropString("symbol_kind") == facts.SymbolMethod && f.PropBool("exported") {
			roots[name] = MechanismRegistry
		}
	}
}

// rootRegistryContracts roots, on every class a registering module or base
// class enrols, the members that module declares.
//
// A member is matched by name across both forms, `Owner.name` (a singleton
// method; the extractor may record it as a method or a function) and
// `Owner#name`. Ruby does not copy a module's own `def self.run` onto an
// includer, so a contract written that way is nominal: the module declares
// the name to say what the registry will call, and the includer must define
// it in whichever form the registry calls it on. Rooting only the matching
// form would demand that the two agree, which the source does not promise.
func rootRegistryContracts(symbols map[string]facts.Fact, classes map[string]*class, roots map[string]string) {
	mixinContracts := map[string]map[string]bool{}
	inheritContracts := map[string]map[string]bool{}
	members := map[string]map[string]bool{}
	for name, f := range symbols {
		owner, member, singleton := splitMember(name)
		if owner == "" {
			continue
		}
		if members[owner] == nil {
			members[owner] = map[string]bool{}
		}
		members[owner][member] = true
		if !singleton || !registersCaller(owner, f, classes) {
			continue
		}
		switch {
		case mixinRegistrationHooks[member]:
			mixinContracts[owner] = map[string]bool{}
		case inheritRegistrationHooks[member]:
			inheritContracts[owner] = map[string]bool{}
		}
	}
	for _, contracts := range []map[string]map[string]bool{mixinContracts, inheritContracts} {
		for owner, contract := range contracts {
			for member := range members[owner] {
				if !mixinRegistrationHooks[member] && !inheritRegistrationHooks[member] {
					contract[member] = true
				}
			}
		}
	}
	if len(mixinContracts) == 0 && len(inheritContracts) == 0 {
		return
	}

	for name, f := range symbols {
		if _, already := roots[name]; already {
			continue
		}
		if kind := f.PropString("symbol_kind"); kind != facts.SymbolMethod && kind != facts.SymbolFunc {
			continue
		}
		owner, member, _ := splitMember(name)
		c := classes[owner]
		if c == nil || mixinContracts[owner] != nil || inheritContracts[owner] != nil {
			continue // the registering module's own declaration is the contract, not an implementation
		}
		if enrolledFor(c, member, mixinContracts, inheritContracts) {
			roots[name] = MechanismRegistry
		}
	}
}

// enrolledFor reports whether a registering module mixed into the class, or a
// registering base class above it, declares member as part of its contract.
func enrolledFor(c *class, member string, mixinContracts, inheritContracts map[string]map[string]bool) bool {
	for i, a := range c.ancestry() {
		for mixin := range a.mixins {
			if mixinContracts[mixin][member] {
				return true
			}
		}
		// A class is enrolled by its superclasses' inherited hooks, never by its
		// own: the hook runs when something subclasses the class that defines it.
		if i == 0 {
			continue
		}
		if inheritContracts[a.name][member] {
			return true
		}
	}
	if inheritContracts[c.superclass][member] {
		return true // the direct superclass, also when the store does not declare it as a class
	}
	return false
}

// registersCaller reports whether a hook body hands its argument to another
// constant: it calls a method whose receiver is a constant other than the
// hook's own module (`Registry.register(base)`). A call on a lower-case
// receiver (`base.extend(ClassMethods)`) configures the class instead and
// registers nothing. The method may come from a module the constant extends
// (`Validations.register` is Registry#register), which names no constant itself:
// it counts when a constant the hook calls has it as a class method.
func registersCaller(owner string, f facts.Fact, classes map[string]*class) bool {
	for _, r := range f.Relations {
		if r.Kind != facts.RelCalls {
			continue
		}
		receiver, _, singleton := splitMember(r.Target)
		if receiver != "" && !singleton && extendsACalledConstant(owner, r.Target, f, classes) {
			return true
		}
		if !singleton || receiver == "" || receiver == owner {
			continue
		}
		if first := strings.TrimPrefix(receiver, "::"); first != "" && first[0] >= 'A' && first[0] <= 'Z' {
			return true
		}
	}
	return false
}

// extendsACalledConstant reports whether method is a class method, through extend, of a
// constant other than owner that the hook f calls.
func extendsACalledConstant(owner, method string, f facts.Fact, classes map[string]*class) bool {
	for _, r := range f.Relations {
		if r.Kind != facts.RelCalls || r.Target == owner {
			continue
		}
		c := classes[r.Target]
		if c == nil {
			continue
		}
		for _, a := range c.ancestry() {
			if a.extended[method] {
				return true
			}
		}
	}
	return false
}

func isMigration(file string) bool {
	return strings.Contains(file, "db/migrate/")
}

// handledBy is the target of a route's handled_by relation, or "".
func handledBy(route facts.Fact) string {
	for _, r := range route.Relations {
		if r.Kind == facts.RelHandledBy {
			return r.Target
		}
	}
	return ""
}

// actionFor turns a Rails handler such as `admin/accounts#show` into the
// symbol the graph names, `Admin::AccountsController#show`.
func actionFor(handler string) string {
	path, action, ok := strings.Cut(handler, "#")
	if !ok || path == "" || action == "" || strings.Contains(path, "://") || strings.ContainsAny(path, " :") {
		return ""
	}
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		parts := strings.Split(segment, "_")
		for j, part := range parts {
			if part != "" {
				parts[j] = strings.ToUpper(part[:1]) + part[1:]
			}
		}
		segments[i] = strings.Join(parts, "")
	}
	return strings.Join(segments, "::") + "Controller#" + action
}

func routeKey(f facts.Fact) string {
	return f.Repo + "\x00" + f.File + "\x00" + f.Name + "\x00" + f.PropString("method") + "\x00" + f.PropString("handler")
}

func splitMember(name string) (owner, method string, singleton bool) {
	if hash := strings.LastIndex(name, "#"); hash > 0 {
		return name[:hash], name[hash+1:], false
	}
	if dot := strings.LastIndex(name, "."); dot > 0 && !strings.Contains(name[dot:], "::") {
		return name[:dot], name[dot+1:], true
	}
	return "", "", false
}

// edges collects, per symbol, the symbols its walked relations resolve to. A
// target that is already a symbol name resolves as written; a bare name
// resolves the way Ruby looks up a method on an implicit receiver: the
// caller's own class, the modules it includes and its superclasses, and
// nowhere else. Building an instance runs its initialize, and building a view
// component runs the lifecycle its render calls.
func edges(in *repoFacts, symbols map[string]facts.Fact, classes map[string]*class) map[string][]string {
	out := map[string][]string{}
	add := func(source, target string) {
		if resolved := resolve(source, target, symbols, classes); resolved != "" && resolved != source {
			out[source] = append(out[source], resolved)
		}
	}
	walk := func(source string, r facts.Relation) {
		if !walkedRelations[r.Kind] {
			return
		}
		add(source, r.Target)
		if r.Kind != facts.RelInstantiates {
			return
		}
		owner, _, _ := splitMember(source)
		if owner == "" {
			owner = source
		}
		built := classes[r.Target]
		if built == nil {
			built = lookup(classes, r.Target, owner)
		}
		if built == nil {
			return
		}
		hooks := renderLifecycle[:1]
		if built.isComponent() {
			hooks = renderLifecycle
		}
		for _, hook := range hooks {
			for _, a := range built.ancestry() {
				if _, ok := symbols[a.name+"#"+hook]; ok {
					out[source] = append(out[source], a.name+"#"+hook)
					break
				}
			}
		}
	}
	for _, f := range in.symbols {
		if _, ok := symbols[f.Name]; !ok {
			continue
		}
		for _, r := range f.Relations {
			walk(f.Name, r)
		}
	}
	for _, f := range in.deps {
		source, _, ok := strings.Cut(f.Name, " -> ")
		if !ok {
			continue
		}
		if _, prefixed, hasPrefix := strings.Cut(source, ": "); hasPrefix {
			source = prefixed
		}
		if _, known := symbols[source]; !known {
			continue
		}
		for _, r := range f.Relations {
			walk(source, r)
		}
	}
	return out
}

func resolve(source, target string, symbols map[string]facts.Fact, classes map[string]*class) string {
	owner, _, _ := splitMember(source)
	if owner == "" {
		owner = source
	}
	if namespaced := lexical(owner, target, symbols); namespaced != "" {
		return namespaced
	}
	if _, ok := symbols[target]; ok {
		return target
	}
	if strings.ContainsAny(target, "#.:") {
		return ""
	}
	for _, candidate := range []string{owner + "#" + target, owner + "." + target} {
		if _, ok := symbols[candidate]; ok {
			return candidate
		}
	}
	c := classes[owner]
	if c == nil {
		return ""
	}
	for _, a := range c.ancestry() {
		if _, ok := symbols[a.name+"#"+target]; ok && a != c {
			return a.name + "#" + target
		}
		for _, module := range sortedKeys(a.mixins) {
			if m := lookup(classes, module, a.name); m != nil {
				if _, ok := symbols[m.name+"#"+target]; ok {
					return m.name + "#" + target
				}
			}
		}
	}
	return ""
}

// lexical finds a constant-led target the way Ruby finds a constant written
// inside owner: each enclosing namespace of owner outward, before the name as
// written. A target starting with :: or naming a method on self is left alone.
func lexical(owner, target string, symbols map[string]facts.Fact) string {
	if strings.HasPrefix(target, "::") || strings.Contains(target, "#") || target == "" || target[0] < 'A' || target[0] > 'Z' {
		return ""
	}
	for scope := owner; ; {
		if _, ok := symbols[scope+"::"+target]; ok {
			return scope + "::" + target
		}
		i := strings.LastIndex(scope, "::")
		if i < 0 {
			return ""
		}
		scope = scope[:i]
	}
}

func clearProp(f *facts.Fact, key string) {
	if f.Props != nil {
		delete(f.Props, key)
	}
}

func setProp(f *facts.Fact, key, value string) {
	if f.Props == nil {
		f.Props = map[string]any{}
	}
	f.SetProp(key, value)
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func joinSorted(set map[string]bool) string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}
