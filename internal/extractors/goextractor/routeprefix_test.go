package goextractor

import (
	"go/ast"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// routeNames returns the set of route Names (paths) with the given method.
func routeNames(ff []facts.Fact, method string) map[string]bool {
	set := map[string]bool{}
	for _, f := range ff {
		if f.Kind == facts.KindRoute && f.Props["method"] == method {
			set[f.Name] = true
		}
	}
	return set
}

func hasRoute(ff []facts.Fact, path, method string) bool {
	for _, f := range ff {
		if f.Kind == facts.KindRoute && f.Name == path && f.Props["method"] == method {
			return true
		}
	}
	return false
}

// A subrouter created in one function and passed to a registration function in
// the SAME package must carry its prefix into the callee's bare-path routes.
func TestExtractRoutes_Interprocedural_SamePackage(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/gorilla/mux"

func Setup() {
	router := mux.NewRouter()
	apiRouter := router.PathPrefix("/api").Subrouter()
	RegisterCourseRoutes(apiRouter)
	_ = router
}

func RegisterCourseRoutes(r *mux.Router) {
	r.HandleFunc("/courses", listCourses).Methods("GET")
	r.HandleFunc("/courses/{id}", getCourse).Methods("GET")
}

func listCourses() {}
func getCourse()   {}
`,
	})

	if !hasRoute(ff, "/api/courses", "GET") {
		t.Errorf("want /api/courses GET; routes = %v", routeNames(ff, "GET"))
	}
	if !hasRoute(ff, "/api/courses/{id}", "GET") {
		t.Errorf("want /api/courses/{id} GET; routes = %v", routeNames(ff, "GET"))
	}
	// The bare (un-prefixed) forms must NOT appear.
	if hasRoute(ff, "/courses", "GET") {
		t.Errorf("bare /courses GET should have been prefixed away")
	}
}

// Two hops across packages, with the callee itself creating a nested subrouter:
// server → (mounts /api/settings) → courses.Register (mounts /courses under it).
func TestExtractRoutes_Interprocedural_CrossPackage(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/server.go": `package server

import (
	"github.com/gorilla/mux"
	"testmod/internal/courses"
)

func Setup() {
	router := mux.NewRouter()
	apiRouter := router.PathPrefix("/api").Subrouter()
	settingsRouter := apiRouter.PathPrefix("/settings").Subrouter()
	courses.Register(settingsRouter)
	_ = router
}
`,
		"internal/courses/courses.go": `package courses

import "github.com/gorilla/mux"

func Register(r *mux.Router) {
	rulesRouter := r.PathPrefix("/courses").Subrouter()
	rulesRouter.HandleFunc("/{id}/rules", listRules).Methods("GET")
}

func listRules() {}
`,
	})

	if !hasRoute(ff, "/api/settings/courses/{id}/rules", "GET") {
		t.Errorf("want /api/settings/courses/{id}/rules GET; routes = %v", routeNames(ff, "GET"))
	}
}

// A registration function mounted at two different prefixes must emit its routes
// once per mount point.
func TestExtractRoutes_Interprocedural_MultipleMountPoints(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/gorilla/mux"

func Setup() {
	router := mux.NewRouter()
	apiRouter := router.PathPrefix("/api").Subrouter()
	adminRouter := router.PathPrefix("/admin").Subrouter()
	register(apiRouter)
	register(adminRouter)
	_ = router
}

func register(r *mux.Router) {
	r.HandleFunc("/things", listThings).Methods("GET")
}

func listThings() {}
`,
	})

	if !hasRoute(ff, "/api/things", "GET") {
		t.Errorf("want /api/things GET; routes = %v", routeNames(ff, "GET"))
	}
	if !hasRoute(ff, "/admin/things", "GET") {
		t.Errorf("want /admin/things GET; routes = %v", routeNames(ff, "GET"))
	}
}

// The chi router interface variant must compose across functions too.
func TestExtractRoutes_Interprocedural_Chi(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/go-chi/chi/v5"

func Setup() {
	router := chi.NewRouter()
	router.Route("/api", func(r chi.Router) {})
	registerChi(router)
	_ = router
}

func registerChi(r chi.Router) {
	r.Get("/widgets", listWidgets)
}

func listWidgets() {}
`,
	})

	// registerChi is called with the root router (prefix ""), so /widgets is bare —
	// but the point is the cross-function seed path works for a chi.Router param
	// without panicking and the route is still emitted.
	if !hasRoute(ff, "/widgets", "GET") {
		t.Errorf("want /widgets GET; routes = %v", routeNames(ff, "GET"))
	}
}

// A registration function never reached from any root keeps today's bare-path
// behavior (graceful degradation) rather than being dropped.
func TestExtractRoutes_Interprocedural_Unreached_KeepsBarePath(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/gorilla/mux"

// Never called from a NewRouter root.
func RegisterOrphan(r *mux.Router) {
	r.HandleFunc("/orphan", h).Methods("GET")
}

func h() {}
`,
	})

	if !hasRoute(ff, "/orphan", "GET") {
		t.Errorf("want bare /orphan GET (graceful degradation); routes = %v", routeNames(ff, "GET"))
	}
}

// The dominant real-world pattern: routes registered by a METHOD on a handler
// struct (`func (h *Handler) RegisterRoutes(r *mux.Router)`), called via a local
// variable receiver. Resolving it requires the receiver's type, which the shared
// resolveChain resolver recovers from the constructor convention.
func TestExtractRoutes_Interprocedural_MethodLocalReceiver(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/courses/handler.go": `package courses

import "github.com/gorilla/mux"

type Handler struct{}

func NewHandler() *Handler { return &Handler{} }

func (h *Handler) RegisterRoutes(r *mux.Router) {
	r.HandleFunc("/courses/{id}", h.get).Methods("GET")
}

func (h *Handler) get() {}
`,
		"internal/server/server.go": `package server

import (
	"github.com/gorilla/mux"
	"testmod/internal/courses"
)

func Setup() {
	router := mux.NewRouter()
	api := router.PathPrefix("/api/settings").Subrouter()
	h := courses.NewHandler()
	h.RegisterRoutes(api)
	_ = router
}
`,
	})

	if !hasRoute(ff, "/api/settings/courses/{id}", "GET") {
		t.Errorf("want /api/settings/courses/{id} GET (method via local receiver); routes = %v", routeNames(ff, "GET"))
	}
}

// The golf pattern exactly: a registration method reached through a FIELD of the
// caller's receiver (`h.sub.RegisterRoutes(subrouter)`), resolved via fieldTypes.
func TestExtractRoutes_Interprocedural_MethodFieldReceiver(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/courses/handler.go": `package courses

import "github.com/gorilla/mux"

type Handler struct{}

func (h *Handler) RegisterRoutes(r *mux.Router) {
	r.HandleFunc("/rules/{id}", h.get).Methods("GET")
}

func (h *Handler) get() {}
`,
		"internal/server/server.go": `package server

import (
	"github.com/gorilla/mux"
	"testmod/internal/courses"
)

type App struct {
	coursesHandler *courses.Handler
}

func (a *App) Setup() {
	router := mux.NewRouter()
	api := router.PathPrefix("/api/settings").Subrouter()
	a.coursesHandler.RegisterRoutes(api)
	_ = router
}
`,
	})

	if !hasRoute(ff, "/api/settings/rules/{id}", "GET") {
		t.Errorf("want /api/settings/rules/{id} GET (method via field receiver); routes = %v", routeNames(ff, "GET"))
	}
}

// Mutually-recursive registration functions must terminate (the fixpoint's
// visited-set guards the cycle) and still compose the reachable prefix.
func TestExtractRoutes_Interprocedural_Cycle(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/gorilla/mux"

func Setup() {
	router := mux.NewRouter()
	apiRouter := router.PathPrefix("/api").Subrouter()
	a(apiRouter)
	_ = router
}

func a(r *mux.Router) {
	r.HandleFunc("/a", h).Methods("GET")
	b(r)
}

func b(r *mux.Router) {
	r.HandleFunc("/b", h).Methods("GET")
	a(r)
}

func h() {}
`,
	})

	if !hasRoute(ff, "/api/a", "GET") || !hasRoute(ff, "/api/b", "GET") {
		t.Errorf("want /api/a and /api/b GET; routes = %v", routeNames(ff, "GET"))
	}
}

// Extraction must be deterministic: the multiset of route names is identical
// across runs (guards against map-iteration nondeterminism feeding the goldens).
func TestExtractRoutes_Interprocedural_Deterministic(t *testing.T) {
	files := map[string]string{
		"internal/server/routes.go": `package server

import "github.com/gorilla/mux"

func Setup() {
	router := mux.NewRouter()
	apiRouter := router.PathPrefix("/api").Subrouter()
	adminRouter := router.PathPrefix("/admin").Subrouter()
	register(apiRouter)
	register(adminRouter)
	_ = router
}

func register(r *mux.Router) {
	r.HandleFunc("/things", h).Methods("GET")
	r.HandleFunc("/things/{id}", h).Methods("GET")
}

func h() {}
`,
	}
	first := routeNames(extractAll(t, files), "GET")
	for i := 0; i < 5; i++ {
		got := routeNames(extractAll(t, files), "GET")
		if len(got) != len(first) {
			t.Fatalf("run %d: route count %d != %d", i, len(got), len(first))
		}
		for name := range first {
			if !got[name] {
				t.Fatalf("run %d: missing route %q", i, name)
			}
		}
	}
	// Sanity: both mount points present.
	for _, want := range []string{"/api/things", "/admin/things", "/api/things/{id}", "/admin/things/{id}"} {
		if !first[want] {
			t.Errorf("want %s in %v", want, first)
		}
	}
}

// chi mounts a subrouter with Route and hands it to a function literal. The
// routes inside it are served under the mount, however deep it nests.
func TestExtractRoutes_FuncLitMount_ChiRoute(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/go-chi/chi/v5"

func Setup() {
	r := chi.NewRouter()
	r.Get("/health", health)
	r.Route("/api", func(r chi.Router) {
		r.Get("/users", listUsers)
		r.Route("/admin", func(sub chi.Router) {
			sub.Post("/keys", createKey)
		})
		r.Group(func(guarded chi.Router) {
			guarded.Delete("/users/{id}", deleteUser)
		})
	})
	r.Get("/after", after)
}

func health()     {}
func listUsers()  {}
func createKey()  {}
func deleteUser() {}
func after()      {}
`,
	})
	for _, want := range [][2]string{
		{"/health", "GET"}, {"/api/users", "GET"}, {"/api/admin/keys", "POST"},
		{"/api/users/{id}", "DELETE"}, {"/after", "GET"},
	} {
		if !hasRoute(ff, want[0], want[1]) {
			t.Errorf("want %s %s; GET %v POST %v DELETE %v", want[1], want[0],
				routeNames(ff, "GET"), routeNames(ff, "POST"), routeNames(ff, "DELETE"))
		}
	}
	// The mount ends with its literal: a route after it is not under /api.
	if hasRoute(ff, "/api/after", "GET") {
		t.Errorf("the /api prefix leaked past the end of its Route")
	}
}

// A router whose Group takes a path and a literal with no parameter registers
// on the receiver itself, so the receiver carries the prefix inside the literal.
func TestExtractRoutes_FuncLitMount_GroupOnTheReceiver(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/go-chi/chi/v5"

type router struct{ chi.Router }

func (r *router) Group(pattern string, fn func(), mw ...any) {}
func (r *router) Post(pattern string, h ...any)             {}
func (r *router) Get(pattern string, h ...any)              {}

func Setup(m *router) {
	m.Group("/user", func() {
		m.Post("/login", bind(), signIn)
		m.Group("/settings", func() {
			m.Get("", settings)
		}, reqSignIn)
		m.Group("", func() {
			m.Get("/logout", signOut)
		})
	}, reqSignOut)
	m.Get("/explore", explore)
}

func bind() any   { return nil }
func reqSignIn()  {}
func reqSignOut() {}
func signIn()     {}
func signOut()    {}
func settings()   {}
func explore()    {}
`,
	})
	for _, want := range [][2]string{
		{"/user/login", "POST"}, {"/user/settings", "GET"}, {"/user/logout", "GET"}, {"/explore", "GET"},
	} {
		if !hasRoute(ff, want[0], want[1]) {
			t.Errorf("want %s %s; GET %v POST %v", want[1], want[0], routeNames(ff, "GET"), routeNames(ff, "POST"))
		}
	}
}

// A closure that registers routes registers them where it is called. Called
// under two mounts, its routes exist under both; never called, under neither.
func TestExtractRoutes_FuncLitMount_LocalClosureCalledUnderEachMount(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/go-chi/chi/v5"

type router struct{ chi.Router }

func (r *router) Group(pattern string, fn func(), mw ...any) {}
func (r *router) Get(pattern string, h ...any)              {}

func Setup(m *router) {
	addSecrets := func() {
		m.Get("/secrets", listSecrets)
	}
	neverCalled := func() {
		m.Get("/ghost", listSecrets)
	}
	m.Group("/org", func() {
		addSecrets()
	})
	m.Group("/repo", func() {
		addSecrets()
	})
	_ = neverCalled
}

func listSecrets() {}
`,
	})
	got := routeNames(ff, "GET")
	if !hasRoute(ff, "/org/secrets", "GET") || !hasRoute(ff, "/repo/secrets", "GET") {
		t.Errorf("want /org/secrets and /repo/secrets; got %v", got)
	}
	for _, name := range []string{"/secrets", "/ghost", "/org/ghost", "/repo/ghost"} {
		if got[name] {
			t.Errorf("%s was registered by a closure where it was defined, not where it was called; got %v", name, got)
		}
	}
}

// A registration function called inside a mount's literal receives the mounted
// router, so its routes are under the mount too.
func TestExtractRoutes_FuncLitMount_ReachesACalledFunction(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/go-chi/chi/v5"

func Setup() {
	router := chi.NewRouter()
	router.Route("/api", func(r chi.Router) {
		registerWidgets(r)
	})
}

func registerWidgets(r chi.Router) {
	r.Get("/widgets", listWidgets)
}

func listWidgets() {}
`,
	})
	if !hasRoute(ff, "/api/widgets", "GET") {
		t.Errorf("want /api/widgets GET; routes = %v", routeNames(ff, "GET"))
	}
}

// A Route whose path is not a literal mounts under something that cannot be
// read. Its routes keep their own path rather than gaining a guessed one.
func TestExtractRoutes_FuncLitMount_DynamicPathIsNotGuessed(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import "github.com/go-chi/chi/v5"

func Setup(base string) {
	r := chi.NewRouter()
	r.Route(base, func(r chi.Router) {
		r.Get("/users", listUsers)
	})
}

func listUsers() {}
`,
	})
	if !hasRoute(ff, "/users", "GET") {
		t.Errorf("want the bare /users GET; routes = %v", routeNames(ff, "GET"))
	}
}

// wrapperFiles is an application that wraps its router: a package importing chi
// that declares the verbs, and route files that only ever import the wrapper.
func wrapperFiles(routes map[string]string) map[string]string {
	files := map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.21\n",
		"modules/web/router.go": `package web

import "github.com/go-chi/chi/v5"

type Router struct{ chi chi.Router }

type Combo struct{}

func NewRouter() *Router                                     { return &Router{chi: chi.NewRouter()} }
func (r *Router) Get(pattern string, h ...any)               {}
func (r *Router) Post(pattern string, h ...any)              {}
func (r *Router) Group(pattern string, fn func(), mw ...any) {}
func (r *Router) Mount(pattern string, sub *Router)          {}
func (r *Router) Combo(pattern string, h ...any) *Combo      { return &Combo{} }
func (c *Combo) Get(h ...any) *Combo                         { return c }
func (c *Combo) Post(h ...any) *Combo                        { return c }
`,
	}
	for name, src := range routes {
		files[name] = src
	}
	return files
}

// A file that registers through the application's own router package imports no
// framework by name. The package's verbs are what make it a router package.
func TestExtractRoutes_OwnRouterPackage(t *testing.T) {
	ff := extractAll(t, wrapperFiles(map[string]string{
		"routers/private/internal.go": `package private

import "example.com/shop/modules/web"

func Routes() *web.Router {
	r := web.NewRouter()
	r.Post("/hook/post-receive", bind(), HookPostReceive)
	r.Group("/repo", func() {
		r.Get("/branches", ListBranches)
	})
	return r
}

func bind() any        { return nil }
func HookPostReceive() {}
func ListBranches()    {}
`,
		// Imports chi to build one handler and declares no verb: not a router package.
		"modules/metrics/metrics.go": `package metrics

import "github.com/go-chi/chi/v5"

func Handler() chi.Router { return chi.NewRouter() }
`,
		"routers/other/other.go": `package other

import "example.com/shop/modules/metrics"

type store struct{}

func (s store) Get(key string, fallback any) any { return fallback }

func Use(s store) {
	_ = metrics.Handler()
	s.Get("/looks/like/a/path", nil)
}
`,
	}))
	if !hasRoute(ff, "/hook/post-receive", "POST") || !hasRoute(ff, "/repo/branches", "GET") {
		t.Errorf("want the wrapper's routes; POST %v GET %v", routeNames(ff, "POST"), routeNames(ff, "GET"))
	}
	if hasRoute(ff, "/looks/like/a/path", "GET") {
		t.Errorf("a package that imports chi and declares no verb was taken for a router package")
	}
}

// A path named once with its verbs chained after it is one route per verb.
func TestExtractRoutes_ComboChain(t *testing.T) {
	ff := extractAll(t, wrapperFiles(map[string]string{
		"routers/web/web.go": `package web

import "example.com/shop/modules/web"

func register(m *web.Router) {
	m.Group("/issues", func() {
		m.Combo("/new").Get(NewIssue).
			Post(bind(), NewIssuePost)
		m.Combo("").Get(ListIssues)
	})
}

func bind() any     { return nil }
func NewIssue()     {}
func NewIssuePost() {}
func ListIssues()   {}
`,
	}))
	want := map[[2]string]string{
		{"/issues/new", "GET"}:  "NewIssue",
		{"/issues/new", "POST"}: "NewIssuePost",
		{"/issues", "GET"}:      "ListIssues",
	}
	seen := 0
	for _, f := range ff {
		if f.Kind != facts.KindRoute {
			continue
		}
		method, _ := f.Props["method"].(string)
		handler, ok := want[[2]string{f.Name, method}]
		if !ok {
			t.Errorf("unexpected route %s %s", method, f.Name)
			continue
		}
		seen++
		if got := f.PropString("handler"); got != handler {
			t.Errorf("%s %s: handler = %q, want %q", method, f.Name, got, handler)
		}
	}
	if seen != len(want) {
		t.Errorf("saw %d of %d routes; GET %v POST %v", seen, len(want), routeNames(ff, "GET"), routeNames(ff, "POST"))
	}
}

// A router built by one function and attached by another is served under the
// path it is attached at, and so is everything the builder passes it to. It is
// not also served bare.
func TestExtractRoutes_MountedBuilder(t *testing.T) {
	ff := extractAll(t, wrapperFiles(map[string]string{
		"routers/init.go": `package routers

import (
	"example.com/shop/modules/web"
	apiv1 "example.com/shop/routers/api/v1"
	"example.com/shop/routers/site"
)

func NormalRoutes(prefix string) *web.Router {
	r := web.NewRouter()
	r.Mount("/", site.Routes())
	r.Mount("/api/v1", apiv1.Routes())
	r.Mount(prefix, apiv1.Dynamic())
	return r
}
`,
		"routers/api/v1/api.go": `package v1

import "example.com/shop/modules/web"

func Routes() *web.Router {
	m := web.NewRouter()
	m.Get("/version", Version)
	m.Group("/repos", func() {
		m.Post("/migrate", Migrate)
	})
	addAdmin(m)
	return m
}

func addAdmin(m *web.Router) {
	m.Get("/admin/users", ListUsers)
}

func Dynamic() *web.Router {
	m := web.NewRouter()
	m.Get("/dynamic", Version)
	return m
}

func Version()   {}
func Migrate()   {}
func ListUsers() {}
`,
		"routers/site/site.go": `package site

import "example.com/shop/modules/web"

func Routes() *web.Router {
	m := web.NewRouter()
	m.Get("/explore", Explore)
	return m
}

func Explore() {}
`,
	}))
	get, post := routeNames(ff, "GET"), routeNames(ff, "POST")
	for _, want := range []string{"/api/v1/version", "/api/v1/admin/users", "/explore", "/dynamic"} {
		if !get[want] {
			t.Errorf("want GET %s; got %v", want, get)
		}
	}
	if !post["/api/v1/repos/migrate"] {
		t.Errorf("want POST /api/v1/repos/migrate; got %v", post)
	}
	for _, bare := range []string{"/version", "/admin/users", "//explore"} {
		if get[bare] {
			t.Errorf("%s is served under its mount only; got %v", bare, get)
		}
	}
}

// A verb with a path and nothing to serve it is a lookup that shares the verb's
// name, not a registration.
func TestExtractRoutes_ChiVerbNeedsAHandler(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func Setup(req *http.Request) {
	r := chi.NewRouter()
	r.Get("/users", listUsers)
	token := req.Header.Get("Authorization")
	req.URL.Query().Get("expires")
	_ = token
}

func listUsers(w http.ResponseWriter, r *http.Request) {}
`,
	})
	if got := routeNames(ff, "GET"); len(got) != 1 || !got["/users"] {
		t.Errorf("want only /users; got %v", got)
	}
}

// A path that is only a version segment names its package by that segment; before,
// the fallback to the segment before it sliced with -1 and the extractor panicked.
func TestImportAlias_BareVersionSegment(t *testing.T) {
	for path, want := range map[string]string{
		"v2":                       "v2",
		"github.com/go-chi/chi/v5": "chi",
		"net/http":                 "http",
	} {
		if got := importAlias(&ast.ImportSpec{}, path); got != want {
			t.Errorf("importAlias(%q) = %q, want %q", path, got, want)
		}
	}
}

// A router built in a local variable, handed to registration functions and then
// mounted, serves what those functions register under the mount: directly, through
// a Group, beside routes the function registers on it itself, and inside a Route.
func TestExtractRoutes_MountOfALocalRouterFilledByFunctions(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func Direct() http.Handler {
	r := chi.NewRouter()
	v1 := chi.NewRouter()
	v1.Get("/health", health)
	mountProducts(v1)
	r.Mount("/api/v1", v1)
	return r
}

func Grouped() http.Handler {
	r := chi.NewRouter()
	v2 := chi.NewRouter()
	v2.Group(func(g chi.Router) {
		g.Use(auth)
		mountOrders(g)
	})
	r.Mount("/api/v2", v2)
	return r
}

func Nested() http.Handler {
	r := chi.NewRouter()
	r.Route("/api", func(api chi.Router) {
		v3 := chi.NewRouter()
		v3.Get("/status", health)
		mountCarts(v3)
		api.Mount("/v3", v3)
	})
	return r
}

func mountProducts(r chi.Router) { r.Get("/products", health) }
func mountOrders(r chi.Router)   { r.Post("/orders", health) }
func mountCarts(r chi.Router)    { r.Get("/carts", health) }

func health(w http.ResponseWriter, req *http.Request) {}
func auth(next http.Handler) http.Handler            { return next }
`,
	})
	get, post := routeNames(ff, "GET"), routeNames(ff, "POST")
	for _, want := range []string{"/api/v1/health", "/api/v1/products", "/api/v3/status", "/api/v3/carts"} {
		if !get[want] {
			t.Errorf("want GET %s; got %v", want, get)
		}
	}
	if !post["/api/v2/orders"] {
		t.Errorf("want POST /api/v2/orders; got %v", post)
	}
	for _, bare := range []string{"/products", "/carts", "/v3/status", "/v3/carts", "/health"} {
		if get[bare] {
			t.Errorf("GET %s is served under its mount only; got %v", bare, get)
		}
	}
	if post["/orders"] {
		t.Errorf("POST /orders is served under its mount only; got %v", post)
	}
	if use := routeNames(ff, "USE"); !use["/api/v2"] || len(use) != 1 {
		t.Errorf("want the group's middleware at /api/v2 only; got %v", use)
	}
}

// A local router mounted under a path that cannot be read, or mounted twice,
// keeps the routes its functions register at their own path rather than a guess.
func TestExtractRoutes_MountOfALocalRouter_UnreadablePathIsNotGuessed(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"internal/server/routes.go": `package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func Dynamic(base string) http.Handler {
	r := chi.NewRouter()
	v1 := chi.NewRouter()
	mountProducts(v1)
	r.Mount(base+"/v1", v1)
	return r
}

func Twice() http.Handler {
	r := chi.NewRouter()
	v2 := chi.NewRouter()
	mountOrders(v2)
	r.Mount("/a", v2)
	r.Mount("/b", v2)
	return r
}

func mountProducts(r chi.Router) { r.Get("/products", health) }
func mountOrders(r chi.Router)   { r.Get("/orders", health) }

func health(w http.ResponseWriter, req *http.Request) {}
`,
	})
	get := routeNames(ff, "GET")
	for _, want := range []string{"/products", "/orders"} {
		if !get[want] {
			t.Errorf("want GET %s; got %v", want, get)
		}
	}
	if len(get) != 2 {
		t.Errorf("want only the bare paths; got %v", get)
	}
}
