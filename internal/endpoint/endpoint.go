// Package endpoint answers what changing one HTTP endpoint reaches: the route, the
// controller serving it, the models that controller reaches, their associations and
// tables, and the client call sites that hit it.
package endpoint

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// modelSearchDepth is how far past the controller the walk looks for a model.
// Three hops covers controller -> resource -> model and controller -> service ->
// query -> model, which are the shapes this estate has; beyond that the answer
// stops being about the endpoint.
const modelSearchDepth = 3

// maxAssociated caps the association hop. One hop out of a hub is most of the
// schema — Company is pointed at by 185 models on the monolith — and a list
// that long is not an answer to a question about one endpoint.
const maxAssociated = 25

// MaxRoutesLimit is the most matched endpoints one answer follows, whatever maxRoutes
// asks for. The MCP schema documents max_routes as 1-200; a larger value is clamped, as
// the server's other bounded arguments are, and the answer reports MatchedTotal.
const MaxRoutesLimit = 200

// Impact answers the question the route work was pitched on: what does
// changing this HTTP endpoint reach?
//
// Every link in the chain already exists as a fact — a route names a handler,
// a handler names a controller class, a controller's forward dependencies reach
// model classes, and a model's associations name other models — and nothing
// traversed it. Impact analysis takes a symbol, so an endpoint was not a thing
// you could ask about.
//
// Each hop is reported separately, and each may be empty. A route whose
// controller does not resolve still reports the route; a controller that
// reaches no model still reports the controller. Saying which hop ran out is
// the difference between "this endpoint touches nothing" and "I stopped here".
type Impact struct {
	Query string `json:"query"`
	// Routes are the endpoints the query matched, up to the cap.
	Routes []Route `json:"routes"`
	// MatchedTotal is how many endpoints matched when the cap left some out, so a
	// capped answer says what it did not follow. Zero when every match was followed.
	MatchedTotal int `json:"matched_total,omitempty"`
	// Controllers are the classes serving them, where the class resolves.
	Controllers []string `json:"controllers,omitempty"`
	// Models are the model classes those controllers reach.
	Models []string `json:"models,omitempty"`
	// Associated are models reachable in one association hop from Models. A hub
	// makes this most of the schema, so the list is capped and the total is
	// reported beside it.
	Associated      []string `json:"associated_models,omitempty"`
	AssociatedTotal int      `json:"associated_total,omitempty"`
	// Tables are the physical tables behind Models and Associated.
	Tables []string `json:"tables,omitempty"`
	// Callers are the client call sites that hit this endpoint, and the frontend
	// screens they belong to. This is the other half of the blast radius: the
	// models say what the endpoint writes, the callers say who notices.
	Callers []Caller `json:"callers,omitempty"`
	// Screens are the screens of the client applications whose code can send a
	// request to the followed routes, each with the endpoints it depends on: the
	// pages that reach a web call, the nearest screen above a mobile one.
	Screens []Screen `json:"screens,omitempty"`
	// OtherMatches counts the routes that contain the query without being it, left
	// out because one route is it exactly. A query ending in * follows them all.
	OtherMatches int `json:"other_matches,omitempty"`
	// StoppedAt names the first hop that produced nothing, so an empty result
	// reads as a boundary rather than as an answer.
	StoppedAt string `json:"stopped_at,omitempty"`
	Summary   string `json:"summary"`
}

// Caller is one place that calls the endpoint.
type Caller struct {
	File string `json:"file"`
	// Screen is the frontend route the calling file implements, when the file is
	// a route module and a router declaration matches its name. Empty for a
	// component or a service, which many screens may share.
	Screen string `json:"screen,omitempty"`
	// NeverRuns is set when every call this file makes to the endpoint sits in code
	// the application cannot run (facts.PropClientReachable false): an API method no
	// page reaches. The call is in the source and is never sent.
	NeverRuns bool `json:"never_runs,omitempty"`
	// ReachUnknown is set when no call this file makes to the endpoint is known to run
	// and at least one is a call whose client could not tell (facts.ReachUnjudged): a
	// client the reach pass does not read, or a library its consumers call. It may run;
	// nothing could judge whether it does.
	ReachUnknown bool `json:"reach_unknown,omitempty"`
	// Repo is the repository of the calling file, in a multi-repo snapshot.
	Repo string `json:"repo,omitempty"`
	// Symbols are the functions in the file that make the call.
	Symbols []string `json:"calls_from,omitempty"`
	// Endpoints are the endpoints the calling service serves whose handlers reach
	// one of Symbols: what stops working there when this endpoint changes.
	Endpoints []CallerEndpoint `json:"endpoints,omitempty"`
	// Calls are the followed routes the file calls ("POST /v1/orders"), when the
	// analysis was given a way to tell (CallsOf): with a whole service followed,
	// which of its endpoints each caller uses.
	Calls []string `json:"calls,omitempty"`
}

// CallsOf returns, for the server routes followed, a function naming the ones one
// client call reaches, each as "METHOD path".
type CallsOf func(servers []facts.Fact) func(client facts.Fact) []string

// CallerEndpoint is an endpoint a calling service serves whose handler reaches the
// call. Precision is "call" or "interface", as impact reports it.
type CallerEndpoint struct {
	Method    string `json:"method,omitempty"`
	Path      string `json:"path"`
	Handler   string `json:"handler"`
	Precision string `json:"precision"`
}

// EndpointReach returns the endpoints served in repo whose handlers reach any of
// symbols. nil leaves Caller.Endpoints empty.
type EndpointReach func(repo string, symbols []string) []CallerEndpoint

// Route is one matched endpoint.
type Route struct {
	Method  string `json:"method,omitempty"`
	Path    string `json:"path"`
	Handler string `json:"handler,omitempty"`
	File    string `json:"file,omitempty"`
}

// ControllerKey reduces a controller path and a class name to one spelling, so
// `connect/onboarding_dashboards` and `Connect::OnboardingDashboardsController`
// compare equal.
func ControllerKey(name string) string {
	name = strings.ToLower(name)
	name = strings.ReplaceAll(name, "::", "/")
	name = strings.TrimSuffix(name, "controller")
	name = strings.TrimSuffix(name, "_")
	return strings.ReplaceAll(name, "_", "")
}

// CallerFinder returns the client call sites that reach any of the given server
// routes.
//
// It is a parameter rather than a method on the store because the answer must be the
// one the cross-repo linker gives, and the linker's matching rules (suffixes, format
// extensions, base-relative paths, verbs, parameter matching, service aliases) live
// above this package. This package used to re-derive the join by path suffix, and a
// call the linker had linked could then be missing from an endpoint's callers.
type CallerFinder func(servers []facts.Fact) []facts.Fact

// Analyze walks route -> controller -> model -> associated model.
// maxRoutes caps how many matched endpoints are followed, because a bare prefix
// can match hundreds and following all of them answers a different question.
// findCallers answers who calls the followed routes; nil reports no callers.
func Analyze(s *facts.Store, query string, maxRoutes int, findCallers CallerFinder) Impact {
	return AnalyzeWith(s, query, maxRoutes, findCallers, nil, nil)
}

// standardVerbs are the HTTP methods a query may lead with whatever the store holds.
var standardVerbs = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true}

// leadingVerb splits a query's first word off as its HTTP method, upper-cased, when
// it is one of the standard verbs or a method a route in the store carries.
func leadingVerb(s *facts.Store, needle string) (string, string, bool) {
	verb, rest, found := strings.Cut(needle, " ")
	if !found || (!standardVerbs[strings.ToUpper(verb)] && !routeMethod(s, verb)) {
		return "", needle, false
	}
	return strings.ToUpper(verb), strings.TrimSpace(rest), true
}

// routeMethod reports whether some route in the store is served for word as its
// method. An extractor records the methods a route lists as written, so an extension
// method (`QUERY`, WebDAV's `PROPFIND`) is a verb exactly where a route carries it,
// and a first word that is part of a path or a label stays in the needle.
func routeMethod(s *facts.Store, word string) bool {
	for _, fact := range s.ByKind(facts.KindRoute) {
		if m, _ := fact.PropAny("method").(string); m != "" && strings.EqualFold(m, word) {
			return true
		}
	}
	return false
}

// AnalyzeWith is Analyze that also reports, for each caller, the endpoints of the
// calling service that reach the call, through reach.
//
// A query may name a repository, "repo:<label>", alone or before a path: every
// route that repository serves is followed (up to maxRoutes, 100 by default), and
// calls says which of them each caller uses.
func AnalyzeWith(s *facts.Store, query string, maxRoutes int, findCallers CallerFinder, reach EndpointReach, calls CallsOf) Impact {
	out := Impact{Query: query}
	needle := strings.ToLower(strings.TrimSpace(query))
	method := ""
	if verb, rest, ok := leadingVerb(s, needle); ok {
		method, needle = verb, rest
	}
	repo := ""
	if rest, ok := strings.CutPrefix(needle, "repo:"); ok {
		repo, needle, _ = strings.Cut(rest, " ")
		needle = strings.TrimSpace(needle)
	}
	if maxRoutes <= 0 {
		maxRoutes = 25
		if repo != "" {
			maxRoutes = 100
		}
	}
	maxRoutes = min(maxRoutes, MaxRoutesLimit)
	// A trailing * asks for every route containing the rest. Without it, a query that
	// names a route exactly follows that route alone.
	prefix := strings.HasSuffix(needle, "*")
	needle = strings.TrimSuffix(needle, "*")

	// Each matched route keeps its fact, so the callers are asked for exactly the routes
	// the answer follows, after sorting and the cap.
	type matchedRoute struct {
		route Route
		fact  facts.Fact
	}
	var matched []matchedRoute
	for _, fact := range s.ByKind(facts.KindRoute) {
		if role, _ := fact.PropAny("role").(string); role == "client" {
			continue
		}
		if isDouble, _ := fact.PropAny("test_double").(bool); isDouble {
			continue
		}
		if repo != "" && !strings.EqualFold(fact.Repo, repo) {
			continue
		}
		factMethod, _ := fact.PropAny("method").(string)
		if method != "" && !strings.EqualFold(factMethod, method) {
			continue
		}
		if !strings.Contains(strings.ToLower(fact.Name), needle) {
			continue
		}
		handler, _ := fact.PropAny("handler").(string)
		matched = append(matched, matchedRoute{
			route: Route{Method: factMethod, Path: fact.Name, Handler: handler, File: fact.File},
			fact:  fact,
		})
	}
	// "/items" also names "/items-facets" and "/items/batched" by substring, and
	// following those answered a question about three endpoints when one was asked.
	broader := 0
	if !prefix && needle != "" {
		exact := matched[:0:0]
		for _, m := range matched {
			if strings.EqualFold(m.route.Path, needle) {
				exact = append(exact, m)
			}
		}
		if len(exact) > 0 {
			broader = len(matched) - len(exact)
			matched = exact
		}
	}
	out.OtherMatches = broader
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].route.Path != matched[j].route.Path {
			return matched[i].route.Path < matched[j].route.Path
		}
		return matched[i].route.Method < matched[j].route.Method
	})
	if len(matched) == 0 {
		out.StoppedAt = "route"
		out.Summary = fmt.Sprintf("No server route matches %q.", query)
		return out
	}
	truncated := false
	if len(matched) > maxRoutes {
		out.MatchedTotal = len(matched)
		matched, truncated = matched[:maxRoutes], true
	}
	servers := make([]facts.Fact, 0, len(matched))
	for _, m := range matched {
		out.Routes = append(out.Routes, m.route)
		servers = append(servers, m.fact)
	}

	// Who calls this is independent of how far the model chain gets. Computing
	// it after the chain meant every endpoint whose controller or model did not
	// resolve reported no callers at all — an answer about the frontend withheld
	// because of a gap in the backend walk.
	if findCallers != nil {
		clients := findCallers(servers)
		var callsOf func(facts.Fact) []string
		if calls != nil {
			callsOf = calls(servers)
		}
		out.Callers = callersFrom(s, clients, reach, callsOf)
		out.Screens = screensFrom(s, clients, servers)
	}

	// Hop 2: the controller class each handler names.
	classes := map[string]string{}
	declared := map[string]bool{}
	// nonMethods are the symbols that are not methods, for the model hop below.
	nonMethods := map[string]bool{}
	// functions are the declared functions, which serve a route with no class around
	// them: a Go package function, a FastAPI or Flask view, an Express handler.
	functions := map[string]bool{}
	for _, fact := range s.ByKind(facts.KindSymbol) {
		kind, _ := fact.PropAny("symbol_kind").(string)
		if kind != facts.SymbolMethod {
			nonMethods[fact.Name] = true
		}
		if kind == facts.SymbolFunc {
			functions[fact.Name] = true
		}
		if kind != facts.SymbolClass {
			continue
		}
		classes[ControllerKey(fact.Name)] = fact.Name
		declared[fact.Name] = true
	}
	controllers := map[string]bool{}
	// handlers are the methods the routes are bound to, and the walk below starts
	// from them: a sibling action's models are not this endpoint's. One a controller
	// inherits is declared on a parent class or a trait.
	handlers := map[string]bool{}
	// wholeClass are the controllers walked from every method they declare, because
	// a route names the class and nothing says which method serves it.
	wholeClass := map[string]bool{}
	graph := s.Graph()
	for _, m := range matched {
		if controller, _, found := strings.Cut(m.route.Handler, "#"); found {
			if resolved, ok := classes[ControllerKey(controller)]; ok && controller != "" {
				controllers[resolved] = true
				wholeClass[resolved] = true
			}
			continue
		}
		// `Namespace\Class::method` names its class outright, so it is matched
		// exactly: the Rails spelling rules above do not apply to it.
		named := ownerOf(m.route.Handler)
		bound := false
		for _, rel := range m.fact.Relations {
			if rel.Kind != facts.RelHandledBy {
				continue
			}
			// A Grape route is served by the API class itself: handled_by names the
			// class and no method, so the whole class is what serves it.
			if declared[rel.Target] {
				if !declared[named] {
					controllers[rel.Target] = true
					wholeClass[rel.Target] = true
				}
				continue
			}
			// `Class#method` and `Class::method` split here; every other spelling,
			// `<owner>.<method>` above all (TypeScript, Java, C#), is asked of the
			// graph, which owns the rule that wires a method to its type.
			class := ownerOf(rel.Target)
			if !declared[class] && graph != nil {
				class = graph.MethodOwner(rel.Target)
			}
			if class != "" {
				handlers[rel.Target] = true
				bound = true
				if !declared[named] {
					controllers[class] = true
				}
				continue
			}
			// A function no class owns still names what it calls, so the walk starts
			// from it. It is not a controller: Controllers lists types.
			if functions[rel.Target] {
				handlers[rel.Target] = true
			}
		}
		if declared[named] {
			controllers[named] = true
			if !bound {
				wholeClass[named] = true
			}
		}
	}
	out.Controllers = sortedKeys(controllers)
	if len(out.Controllers) == 0 && len(handlers) == 0 {
		out.StoppedAt = "controller"
		out.Summary = summarize(out, truncated)
		return out
	}

	// Hop 3: the model classes those controllers reach. A model is a class with
	// a storage fact, which is how this graph already says "this is a model".
	models := map[string]string{}
	for _, fact := range s.ByKind(facts.KindStorage) {
		if kind, _ := fact.PropAny("storage_kind").(string); kind != "model" {
			continue
		}
		table, _ := fact.PropAny("table").(string)
		models[fact.Name] = table
	}
	// A controller rarely names a model directly. A JSONAPI controller is a
	// three-line subclass and the model is reached through its resource class; a
	// plain Rails controller often goes through a service or a query object. One
	// hop found nothing at all on the monolith, which is the traversal working
	// and the depth being wrong.
	reached := map[string]bool{}
	if graph != nil {
		// The call edges hang off the controller's METHODS, not off the class: a
		// class fact carries only `declares` and `implements`, while
		// `Controller#index` carries everything it calls. Walking from the class
		// alone found nothing on the monolith.
		seen := map[string]bool{}
		var frontier []string
		for _, controller := range out.Controllers {
			if wholeClass[controller] {
				frontier = append(frontier, controller)
				frontier = append(frontier, methodsOf(s, controller)...)
			}
		}
		frontier = append(frontier, sortedKeys(handlers)...)
		// A JSONAPI controller declares no methods at all — it inherits them — and
		// its model is reached through the resource class. The class is located by
		// name and only used when it exists, so this is a convention checked
		// rather than a convention assumed.
		for _, resource := range resourceClassesFor(s, out.Routes, classes) {
			frontier = append(frontier, resource)
			frontier = append(frontier, methodsOf(s, resource)...)
		}
		for depth := 0; depth < modelSearchDepth && len(frontier) > 0; depth++ {
			var next []string
			for _, node := range frontier {
				for _, edge := range graph.ForwardEdges(node) {
					if seen[edge.Target] {
						continue
					}
					seen[edge.Target] = true
					if _, isModel := models[edge.Target]; isModel {
						reached[edge.Target] = true
						continue
					}
					// A call to a model's method reaches the model, declared or not:
					// `Order::where` is the framework's, and no symbol answers to it.
					// A class or constant nested in a model is its own thing.
					if owner := ownerOf(edge.Target); !nonMethods[edge.Target] {
						if _, isModel := models[owner]; isModel {
							reached[owner] = true
							continue
						}
					}
					next = append(next, edge.Target)
				}
			}
			frontier = next
		}
	}
	out.Models = sortedKeys(reached)
	if len(out.Models) == 0 {
		out.StoppedAt = "model"
		out.Summary = summarize(out, truncated)
		return out
	}

	// Hop 4: one association hop out from those models.
	associated := map[string]bool{}
	for _, fact := range s.ByKind(facts.KindAssociation) {
		owner, _ := fact.PropAny("model").(string)
		target, _ := fact.PropAny("target").(string)
		if target == "" || !reached[owner] || reached[target] {
			continue
		}
		associated[target] = true
	}
	out.Associated = sortedKeys(associated)
	out.AssociatedTotal = len(out.Associated)
	if len(out.Associated) > maxAssociated {
		out.Associated = out.Associated[:maxAssociated]
	}

	tables := map[string]bool{}
	for name := range reached {
		if table := models[name]; table != "" {
			tables[table] = true
		}
	}
	for name := range associated {
		if table := models[name]; table != "" {
			tables[table] = true
		}
	}
	out.Tables = sortedKeys(tables)
	out.Summary = summarize(out, truncated)
	return out
}

// callersFrom turns the client call sites a CallerFinder returned into callers: one per
// file, mocks excluded, each with the frontend screen it belongs to where the file is a
// route module.
//
// A mock server calling an endpoint is not a caller that notices a change, whatever the
// matching says. The screen comes from the Ember convention that app/routes/<name>
// implements the route declared as <name>, checked against the router's own
// declarations rather than assumed.
func callersFrom(s *facts.Store, clients []facts.Fact, reach EndpointReach, callsOf func(facts.Fact) []string) []Caller {
	// Ember route NAMES are what the file layout mirrors, and they are not the
	// URL: `this.route("admin-company-linking", { path: "/admin/company-linking" })`
	// is served at one and implemented at app/routes/admin-company-linking.
	// Matching on the path's last segment finds nothing whenever a route
	// overrides its path, which is most of the interesting ones.
	screens := map[string]string{}
	for _, fact := range s.ByKind(facts.KindRoute) {
		if framework, _ := fact.PropAny("framework").(string); framework != "ember" {
			continue
		}
		name, _ := fact.PropAny("ember_route_name").(string)
		if name == "" {
			continue
		}
		screens[strings.ReplaceAll(name, ".", "/")] = fact.Name
	}

	at := map[string]int{}
	known, unjudged := map[string]bool{}, map[string]bool{}
	var out []Caller
	for _, fact := range clients {
		if role, _ := fact.PropAny("role").(string); role != "client" {
			continue
		}
		if isDouble, _ := fact.PropAny("test_double").(bool); isDouble {
			continue
		}
		reach := facts.ClientReach(fact)
		runs := reach != facts.ReachNeverRuns
		known[fact.File] = known[fact.File] || reach == facts.ReachRuns
		unjudged[fact.File] = unjudged[fact.File] || reach == facts.ReachUnjudged
		caller := fact.PropString(facts.PropCaller)
		if caller == "" {
			caller = enclosingSymbol(s, fact.File, fact.Line)
		}
		var called []string
		if callsOf != nil {
			called = callsOf(fact)
		}
		if i, ok := at[fact.File]; ok {
			// One call in the file that runs is enough for the file to call it.
			out[i].NeverRuns = out[i].NeverRuns && !runs
			if caller != "" && !slices.Contains(out[i].Symbols, caller) {
				out[i].Symbols = append(out[i].Symbols, caller)
			}
			for _, r := range called {
				if !slices.Contains(out[i].Calls, r) {
					out[i].Calls = append(out[i].Calls, r)
				}
			}
			continue
		}
		at[fact.File] = len(out)
		c := Caller{File: fact.File, Screen: screenFor(fact.File, screens), NeverRuns: !runs, Repo: fact.Repo, Calls: called}
		if caller != "" {
			c.Symbols = []string{caller}
		}
		out = append(out, c)
	}
	for i := range out {
		sort.Strings(out[i].Calls)
		out[i].ReachUnknown = unjudged[out[i].File] && !known[out[i].File]
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	if reach != nil {
		for i := range out {
			if len(out[i].Symbols) > 0 {
				sort.Strings(out[i].Symbols)
				out[i].Endpoints = reach(out[i].Repo, out[i].Symbols)
			}
		}
	}
	return out
}

// enclosingSymbol is the innermost function or method of file whose lines hold line,
// for a call site its extractor did not attribute to the symbol making it.
func enclosingSymbol(s *facts.Store, file string, line int) string {
	if line <= 0 {
		return ""
	}
	best, span := "", 0
	for _, f := range s.ByFile(file) {
		if f.Kind != facts.KindSymbol || f.Line > line || f.EndLine < line {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolFunc, facts.SymbolMethod:
		default:
			continue
		}
		if n := f.EndLine - f.Line; best == "" || n < span {
			best, span = f.Name, n
		}
	}
	return best
}

// maxReachedInSummary caps the calling services' endpoints named in the summary;
// every one is listed under its caller.
const maxReachedInSummary = 8

func firstN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(s[:n:n], fmt.Sprintf("and %d more", len(s)-n))
}

// screenFor maps a route-module file to the router declaration it implements.
func screenFor(file string, screens map[string]string) string {
	slash := strings.ReplaceAll(file, "\\", "/")
	idx := strings.Index(slash, "/routes/")
	if idx < 0 {
		return ""
	}
	name := slash[idx+len("/routes/"):]
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		name = name[:dot]
	}
	if declared, ok := screens[name]; ok {
		return declared
	}
	return ""
}

func summarize(out Impact, truncated bool) string {
	var b strings.Builder
	if truncated {
		fmt.Fprintf(&b, "%d of %d route(s) (capped)", len(out.Routes), out.MatchedTotal)
	} else {
		fmt.Fprintf(&b, "%d route(s)", len(out.Routes))
	}
	if out.OtherMatches > 0 {
		fmt.Fprintf(&b, " named exactly; %d other route(s) contain the query, end it with * to follow them too,", out.OtherMatches)
	}
	fmt.Fprintf(&b, " -> %d controller(s)", len(out.Controllers))
	if len(out.Controllers) == 0 && out.StoppedAt != "controller" && out.StoppedAt != "route" {
		b.WriteString(" (the handlers are functions, walked directly)")
	}
	fmt.Fprintf(&b, " -> %d model(s)", len(out.Models))
	if out.AssociatedTotal > 0 {
		fmt.Fprintf(&b, " -> %d associated model(s)", out.AssociatedTotal)
		if out.AssociatedTotal > len(out.Associated) {
			fmt.Fprintf(&b, " (%d shown)", len(out.Associated))
		}
	}
	if len(out.Tables) > 0 {
		fmt.Fprintf(&b, ", touching %d table(s)", len(out.Tables))
	}
	b.WriteString(".")
	if len(out.Callers) > 0 {
		screens := 0
		for _, caller := range out.Callers {
			if caller.Screen != "" {
				screens++
			}
		}
		fmt.Fprintf(&b, " Called from %d file(s)", len(out.Callers))
		byRepo := map[string]int{}
		for _, caller := range out.Callers {
			if caller.Repo != "" {
				byRepo[caller.Repo]++
			}
		}
		if len(byRepo) > 1 {
			repos := make([]string, 0, len(byRepo))
			for r := range byRepo {
				repos = append(repos, r)
			}
			sort.Slice(repos, func(i, j int) bool {
				if byRepo[repos[i]] != byRepo[repos[j]] {
					return byRepo[repos[i]] > byRepo[repos[j]]
				}
				return repos[i] < repos[j]
			})
			parts := make([]string, len(repos))
			for i, r := range repos {
				parts[i] = fmt.Sprintf("%s %d", r, byRepo[r])
			}
			fmt.Fprintf(&b, " in %d repositories (%s)", len(repos), strings.Join(parts, ", "))
		}
		if screens > 0 {
			fmt.Fprintf(&b, ", %d of them a frontend screen", screens)
		}
		b.WriteString(".")
		never := 0
		for _, caller := range out.Callers {
			if caller.NeverRuns {
				never++
			}
		}
		if len(out.Screens) > 0 {
			fmt.Fprintf(&b, " Felt on %d screen(s) of the client applications, listed under screens with the endpoints each depends on.", len(out.Screens))
		}
		var reached []string
		for _, caller := range out.Callers {
			for _, e := range caller.Endpoints {
				reached = append(reached, strings.TrimSpace(caller.Repo+" "+e.Method+" "+e.Path))
			}
		}
		if len(reached) > 0 {
			sort.Strings(reached)
			reached = slices.Compact(reached)
			fmt.Fprintf(&b, " Through those calls %d endpoint(s) of the calling services depend on it, listed under each caller: %s.", len(reached), strings.Join(firstN(reached, maxReachedInSummary), ", "))
		}
		if never == len(out.Callers) {
			b.WriteString(" None of those calls runs: each sits in client code no page or component reaches.")
		} else if never > 0 {
			fmt.Fprintf(&b, " In %d of those files the call sits in client code no page or component reaches.", never)
		}
		unknown := 0
		for _, caller := range out.Callers {
			if caller.ReachUnknown {
				unknown++
			}
		}
		if unknown == len(out.Callers) {
			b.WriteString(" Whether any of those calls runs is unknown: no extractor could judge the client code that makes them (a client whose reach enola does not trace, or a library its consumers call).")
		} else if unknown > 0 {
			fmt.Fprintf(&b, " In %d of those files nothing could judge whether the call runs (reach_unknown).", unknown)
		}
	}
	if out.AssociatedTotal > maxAssociated {
		b.WriteString(" That association count is dominated by a hub model that most of the schema points" +
			" at, so read it as reach rather than as a list of things this endpoint changes.")
	}
	switch out.StoppedAt {
	case "controller":
		b.WriteString(" The chain stops at the controller: no class in this repository answers to the" +
			" handler these routes name, so what they reach is unknown rather than nothing.")
	case "model":
		hop := "the controller's dependencies"
		if len(out.Controllers) == 0 {
			hop = "the handler functions' dependencies"
		}
		b.WriteString(" The chain stops at " + hop + ": it reaches no class carrying a" +
			" storage fact, so either it touches no model directly or the call is one this extractor" +
			" does not resolve.")
	}
	return b.String()
}

// resourceClassesFor finds the JSONAPI resource class a route's declaration
// implies, when such a class exists.
func resourceClassesFor(s *facts.Store, routes []Route, classes map[string]string) []string {
	found := map[string]bool{}
	for _, route := range routes {
		controller, _, ok := strings.Cut(route.Handler, "#")
		if !ok || controller == "" {
			continue
		}
		namespace, last := "", controller
		if idx := strings.LastIndex(controller, "/"); idx >= 0 {
			namespace, last = controller[:idx+1], controller[idx+1:]
		}
		for _, singular := range singularCandidates(last) {
			key := ControllerKey(namespace + singular + "_resource")
			if resolved, ok := classes[key]; ok {
				found[resolved] = true
				break
			}
		}
	}
	return sortedKeys(found)
}

// singularCandidates offers the spellings a plural controller name might
// singularize to. Only one is ever used, and only if a class answers to it —
// this repository does not grow an English inflector, it checks.
func singularCandidates(plural string) []string {
	out := []string{plural}
	switch {
	case strings.HasSuffix(plural, "ies"):
		out = append(out, strings.TrimSuffix(plural, "ies")+"y")
	case strings.HasSuffix(plural, "sses"), strings.HasSuffix(plural, "shes"), strings.HasSuffix(plural, "ches"):
		out = append(out, strings.TrimSuffix(plural, "es"))
	case strings.HasSuffix(plural, "s") && !strings.HasSuffix(plural, "ss"):
		out = append(out, strings.TrimSuffix(plural, "s"))
	}
	return out
}

// ownerOf returns the class of a `Class::method` or `Class#method` name, "" when it
// is neither.
func ownerOf(name string) string {
	if class, _, found := strings.Cut(name, "#"); found {
		return class
	}
	if i := strings.LastIndex(name, "::"); i > 0 {
		return name[:i]
	}
	return ""
}

// methodsOf returns the method symbols declared on a class: `Class#method` as Ruby
// names them, `Class::method` as PHP does. The second form is held to method symbols
// because `Class::` also prefixes every constant and class nested in a Ruby class.
func methodsOf(s *facts.Store, class string) []string {
	prefix, scoped := class+"#", class+"::"
	var out []string
	for _, fact := range s.ByKind(facts.KindSymbol) {
		switch {
		case strings.HasPrefix(fact.Name, prefix):
			out = append(out, fact.Name)
		case strings.HasPrefix(fact.Name, scoped) && fact.PropString("symbol_kind") == facts.SymbolMethod:
			out = append(out, fact.Name)
		}
	}
	return out
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// Callers turns client call sites, as a CallerFinder returns them, into callers: one
// per file, with the functions making the calls. impact lists them for the endpoints
// a change reaches.
func Callers(s *facts.Store, clients []facts.Fact) []Caller {
	return callersFrom(s, clients, nil, nil)
}
