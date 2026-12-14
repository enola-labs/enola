package phpextractor

import (
	"sort"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// serverRoutes filters the route facts that represent server (inbound) endpoints.
func serverRoutes(ff []facts.Fact) []facts.Fact {
	var out []facts.Fact
	for _, f := range ff {
		if f.Kind == facts.KindRoute && f.Props["role"] == "server" {
			out = append(out, f)
		}
	}
	return out
}

// routeByMethodPath finds a server route fact by method + path.
func routeByMethodPath(t *testing.T, ff []facts.Fact, method, path string) facts.Fact {
	t.Helper()
	for _, f := range serverRoutes(ff) {
		if f.Props["method"] == method && f.Name == path {
			return f
		}
	}
	t.Fatalf("no %s %s route; got %s", method, path, routeSummary(ff))
	return facts.Fact{}
}

func routeSummary(ff []facts.Fact) string {
	s := ""
	for _, f := range serverRoutes(ff) {
		s += "\n  " + f.Props["method"].(string) + " " + f.Name
		if h, ok := f.Props["handler"]; ok {
			s += " -> " + h.(string)
		}
	}
	return s
}

func TestLaravelRoutes_VerbsAndHandler(t *testing.T) {
	src := `<?php
Route::get('/users', [UserController::class, 'index']);
Route::post('/users', 'UserController@store');
Route::delete('/users/{id}', [UserController::class, 'destroy']);
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	if got := len(serverRoutes(ff)); got != 3 {
		t.Fatalf("got %d routes, want 3: %s", got, routeSummary(ff))
	}
	get := routeByMethodPath(t, ff, "GET", "/users")
	if get.Props["handler"] != "UserController::index" {
		t.Errorf("GET handler = %v, want UserController::index", get.Props["handler"])
	}
	post := routeByMethodPath(t, ff, "POST", "/users")
	if post.Props["handler"] != "UserController::store" {
		t.Errorf("POST handler = %v, want UserController::store", post.Props["handler"])
	}
	routeByMethodPath(t, ff, "DELETE", "/users/{id}")
}

func TestLaravelRoutes_GroupArrayPrefix(t *testing.T) {
	src := `<?php
Route::group(['prefix' => 'api'], function () {
    Route::get('/users', [UserController::class, 'index']);
});
`
	ff := extractLaravelRoutes([]byte(src), "routes/api.php")
	routeByMethodPath(t, ff, "GET", "/api/users")
}

func TestLaravelRoutes_FluentPrefixGroup(t *testing.T) {
	src := `<?php
Route::prefix('admin')->name('admin.')->group(function () {
    Route::get('/dash', [DashController::class, 'index'])->name('dash');
});
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	f := routeByMethodPath(t, ff, "GET", "/admin/dash")
	if f.Props["name"] != "admin.dash" {
		t.Errorf("name = %v, want admin.dash", f.Props["name"])
	}
}

func TestLaravelRoutes_NestedGroups(t *testing.T) {
	src := `<?php
Route::prefix('api')->group(function () {
    Route::prefix('v1')->group(function () {
        Route::get('/ping', 'HealthController@ping');
    });
});
`
	ff := extractLaravelRoutes([]byte(src), "routes/api.php")
	routeByMethodPath(t, ff, "GET", "/api/v1/ping")
}

func TestLaravelRoutes_Resource(t *testing.T) {
	src := `<?php
Route::resource('photos', PhotoController::class);
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	// Seven actions; update answers to PUT and PATCH.
	if got := len(serverRoutes(ff)); got != 8 {
		t.Fatalf("got %d resource routes, want 8: %s", got, routeSummary(ff))
	}
	idx := routeByMethodPath(t, ff, "GET", "/photos")
	if idx.Props["handler"] != "PhotoController::index" {
		t.Errorf("index handler = %v, want PhotoController::index", idx.Props["handler"])
	}
	routeByMethodPath(t, ff, "POST", "/photos")
	routeByMethodPath(t, ff, "GET", "/photos/create")
	routeByMethodPath(t, ff, "GET", "/photos/{photo}")
	routeByMethodPath(t, ff, "GET", "/photos/{photo}/edit")
	routeByMethodPath(t, ff, "DELETE", "/photos/{photo}")
	for _, verb := range []string{"PUT", "PATCH"} {
		if got := routeByMethodPath(t, ff, verb, "/photos/{photo}").Props["handler"]; got != "PhotoController::update" {
			t.Errorf("%s handler = %v, want PhotoController::update", verb, got)
		}
	}
}

func TestLaravelRoutes_ApiResource(t *testing.T) {
	src := `<?php
Route::apiResource('books', BookController::class);
`
	ff := extractLaravelRoutes([]byte(src), "routes/api.php")
	if got := len(serverRoutes(ff)); got != 6 {
		t.Fatalf("got %d apiResource routes, want 6: %s", got, routeSummary(ff))
	}
	// No HTML form endpoints.
	for _, f := range serverRoutes(ff) {
		if f.Name == "/books/create" || f.Name == "/books/{book}/edit" {
			t.Errorf("apiResource should not emit %s", f.Name)
		}
	}
}

// routeSet lists the server routes as "METHOD path -> handler", sorted.
func routeSet(ff []facts.Fact) []string {
	var out []string
	for _, f := range serverRoutes(ff) {
		line := f.Props["method"].(string) + " " + f.Name
		if h, ok := f.Props["handler"]; ok {
			line += " -> " + h.(string)
		}
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

func wantRoutes(t *testing.T, ff []facts.Fact, want ...string) {
	t.Helper()
	got := routeSet(ff)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("routes =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("routes =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
}

// TestLaravelRoutes_ResourceOnlyAndExcept: a route for an action the application did
// not register is a route it does not serve.
func TestLaravelRoutes_ResourceOnlyAndExcept(t *testing.T) {
	src := `<?php
Route::apiResource('applications', ApplicationController::class)->only([
    'index',
    'show',
    'store',
]);
Route::resource('tags', TagController::class)->except('create', 'edit', 'update', 'destroy');
Route::resource('notes', NoteController::class, ['only' => ['destroy']]);
Route::apiResource('logs', LogController::class, ['except' => 'store'])->only(['index', 'store']);
`
	wantRoutes(t, extractLaravelRoutes([]byte(src), "routes/api.php"),
		"GET /applications -> ApplicationController::index",
		"GET /applications/{application} -> ApplicationController::show",
		"POST /applications -> ApplicationController::store",
		"GET /tags -> TagController::index",
		"POST /tags -> TagController::store",
		"GET /tags/{tag} -> TagController::show",
		"DELETE /notes/{note} -> NoteController::destroy",
		"GET /logs -> LogController::index",
	)
}

// TestLaravelRoutes_NestedAndPrefixedResources: a dot nests a resource under one
// record of its parent, and a slash is a path prefix.
func TestLaravelRoutes_NestedAndPrefixedResources(t *testing.T) {
	src := `<?php
Route::apiResource('albums.songs', AlbumSongController::class)->only(['index', 'show']);
Route::apiResource('admin/user-profiles', ProfileController::class)->only('show');
Route::apiResource('photos.comments', CommentController::class)->shallow()->only(['index', 'show']);
Route::apiResource('users', UserController::class)->parameters(['users' => 'member'])->only('destroy');
Route::apiResource('categories', CategoryController::class)->only('show');
Route::apiResource('media', MediaController::class)->only('show');
`
	wantRoutes(t, extractLaravelRoutes([]byte(src), "routes/api.php"),
		"GET /albums/{album}/songs -> AlbumSongController::index",
		"GET /albums/{album}/songs/{song} -> AlbumSongController::show",
		"GET /admin/user-profiles/{user_profile} -> ProfileController::show",
		"GET /photos/{photo}/comments -> CommentController::index",
		"GET /comments/{comment} -> CommentController::show",
		"DELETE /users/{member} -> UserController::destroy",
		"GET /categories/{category} -> CategoryController::show",
		// An irregular plural keeps the name it was written with.
		"GET /media/{media} -> MediaController::show",
	)
}

func TestLaravelRoutes_PluralRegistrars(t *testing.T) {
	src := `<?php
Route::prefix('v1')->group(function () {
    Route::apiResources([
        'photos' => PhotoController::class,
        'posts' => PostController::class,
    ], ['only' => ['index']]);
});
`
	wantRoutes(t, extractLaravelRoutes([]byte(src), "routes/api.php"),
		"GET /v1/photos -> PhotoController::index",
		"GET /v1/posts -> PostController::index",
	)
}

func TestLaravelRoutes_Match(t *testing.T) {
	src := `<?php
Route::match(['get', 'post'], '/contact', 'ContactController@handle');
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	if got := len(serverRoutes(ff)); got != 2 {
		t.Fatalf("got %d match routes, want 2: %s", got, routeSummary(ff))
	}
	routeByMethodPath(t, ff, "GET", "/contact")
	routeByMethodPath(t, ff, "POST", "/contact")
}

func TestLaravelRoutes_HandlerClassIsExpandedThroughImports(t *testing.T) {
	src := `<?php
use App\Http\Controllers\OrderController;
use App\Http\Controllers\{PingController, ReportController as Reports};

Route::get('/orders/{id}', [OrderController::class, 'show']);
Route::get('/ping', PingController::class);
Route::get('/reports', [Reports::class, 'index']);
Route::get('/absolute', [\Vendor\ThingController::class, 'go']);
Route::get('/closure', function () { return 1; });
`
	ff := extractLaravelRoutes([]byte(src), "routes/api.php")
	for path, want := range map[string]string{
		"/orders/{id}": `App\Http\Controllers\OrderController::show`,
		"/ping":        `App\Http\Controllers\PingController::__invoke`,
		"/reports":     `App\Http\Controllers\ReportController::index`,
		"/absolute":    `Vendor\ThingController::go`,
	} {
		if got := routeByMethodPath(t, ff, "GET", path).Props["handler"]; got != want {
			t.Errorf("GET %s handler = %v, want %s", path, got, want)
		}
	}
	if h, ok := routeByMethodPath(t, ff, "GET", "/closure").Props["handler"]; ok {
		t.Errorf("a closure route names no handler, got %v", h)
	}
}

func TestLaravelRoutes_ControllerAndNamespaceGroups(t *testing.T) {
	src := `<?php
use App\Http\Controllers\OrderController;

Route::controller(OrderController::class)->prefix('orders')->group(function () {
    Route::get('/', 'index');
    Route::post('/', 'store');
});
Route::group(['controller' => OrderController::class], function () {
    Route::get('/latest', 'latest');
});
Route::namespace('Admin')->group(function () {
    Route::get('/users', 'UserController@index');
    Route::get('/root', '\App\RootController@index');
});
Route::get('/view', 'welcome');
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	for route, want := range map[[2]string]string{
		{"GET", "/orders"}:  `App\Http\Controllers\OrderController::index`,
		{"POST", "/orders"}: `App\Http\Controllers\OrderController::store`,
		{"GET", "/latest"}:  `App\Http\Controllers\OrderController::latest`,
		{"GET", "/users"}:   `Admin\UserController::index`,
		{"GET", "/root"}:    `App\RootController::index`,
	} {
		if got := routeByMethodPath(t, ff, route[0], route[1]).Props["handler"]; got != want {
			t.Errorf("%s %s handler = %v, want %s", route[0], route[1], got, want)
		}
	}
	if h, ok := routeByMethodPath(t, ff, "GET", "/view").Props["handler"]; ok {
		t.Errorf("a bare string outside a controller group names no handler, got %v", h)
	}
}

// TestLaravelRoutes_ActionArray: the action array names its handler under 'uses' and
// its route name under 'as'. A class already written under the group's namespace is
// not placed under it a second time.
func TestLaravelRoutes_ActionArray(t *testing.T) {
	src := `<?php
Route::group(['namespace' => 'Acme\Http\Controllers', 'prefix' => 'profile'], static function (): void {
    Route::get('/', ['uses' => 'ProfileController@index', 'as' => 'profile.index']);
    Route::post('/tokens', ['uses' => 'Acme\Http\Controllers\Profile\TokenController@store', 'as' => 'tokens.store']);
    Route::get('/passport', ['uses' => '\Vendor\Passport\TokenController@show']);
    Route::get('/inline', ['as' => 'inline', function () { return 1; }]);
});
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	for route, want := range map[[2]string]string{
		{"GET", "/profile"}:          `Acme\Http\Controllers\ProfileController::index`,
		{"POST", "/profile/tokens"}:  `Acme\Http\Controllers\Profile\TokenController::store`,
		{"GET", "/profile/passport"}: `Vendor\Passport\TokenController::show`,
	} {
		if got := routeByMethodPath(t, ff, route[0], route[1]).Props["handler"]; got != want {
			t.Errorf("%s %s handler = %v, want %s", route[0], route[1], got, want)
		}
	}
	if got := routeByMethodPath(t, ff, "GET", "/profile").Props["name"]; got != "profile.index" {
		t.Errorf("route name = %v, want the action array's 'as'", got)
	}
	if h, ok := routeByMethodPath(t, ff, "GET", "/profile/inline").Props["handler"]; ok {
		t.Errorf("an action array holding a closure names no handler, got %v", h)
	}
}

// A path or group prefix computed at runtime (`config('horizon.path')`) is not "/":
// the route keeps its literal segments and is marked partial, so it never reads as a
// second registration of the root. Literal paths stay whole.
func TestLaravelRoutes_RuntimePathIsPartial(t *testing.T) {
	src := `<?php
Route::get(config('horizon.path'), [HomeController::class, 'index']);
Route::get("{$base}/feed", [StreamController::class, 'index']);
Route::get('/', [SiteController::class, 'home']);
Route::prefix(config('portfolio.path'))->group(function () {
    Route::get('settings', [PortfolioController::class, 'settings']);
});
Route::group(['prefix' => config('admin.path')], function () {
    Route::get('users', [AdminController::class, 'users']);
});
Route::prefix('api')->group(function () {
    Route::get('feed', [FeedController::class, 'index']);
});
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	partial := map[string]bool{}
	for _, f := range serverRoutes(ff) {
		partial[f.Props["handler"].(string)] = f.PropBool(facts.PropPathPartial)
	}
	want := map[string]bool{"HomeController::index": true, "StreamController::index": true,
		"SiteController::home": false, "PortfolioController::settings": true, "AdminController::users": true}
	for h, p := range want {
		if got, ok := partial[h]; !ok || got != p {
			t.Errorf("%s: partial = %v (found %v), want %v%s", h, got, ok, p, routeSummary(ff))
		}
	}
	if f := routeByMethodPath(t, ff, "GET", "/api/feed"); f.PropBool(facts.PropPathPartial) {
		t.Errorf("a literal path is not partial")
	}
}

// TestLaravelRoutes_GroupNamePrefix: a route's name joins the name prefixes of
// every group around it, outermost first, however each group states its prefix
// (the array 'as', fluent ->name() before ->group(), or ->as()). A route with
// no name of its own stays unnamed inside a named group.
func TestLaravelRoutes_GroupNamePrefix(t *testing.T) {
	src := `<?php
Route::group(['as' => 'passport.', 'prefix' => 'oauth'], function () {
    Route::get('/authorize', 'AuthorizeController@show')->name('authorizations.authorize');
    Route::post('/authorize', 'AuthorizeController@approve');
});
Route::name('admin.')->group(function () {
    Route::get('/dash', 'DashController@index')->name('dash');
});
Route::as('reports.')->group(function () {
    Route::get('/sales', 'SalesController@index')->name('sales');
});
Route::name('outer.')->group(function () {
    Route::group(['as' => 'inner.'], function () {
        Route::get('/x', 'XController@index')->name('x');
    });
});
`
	ff := extractLaravelRoutes([]byte(src), "routes/web.php")
	for route, want := range map[[2]string]string{
		{"GET", "/oauth/authorize"}: "passport.authorizations.authorize",
		{"GET", "/dash"}:            "admin.dash",
		{"GET", "/sales"}:           "reports.sales",
		{"GET", "/x"}:               "outer.inner.x",
	} {
		if got := routeByMethodPath(t, ff, route[0], route[1]).Props["name"]; got != want {
			t.Errorf("%s %s name = %v, want %s", route[0], route[1], got, want)
		}
	}
	if name, ok := routeByMethodPath(t, ff, "POST", "/oauth/authorize").Props["name"]; ok {
		t.Errorf("an unnamed route in a named group stays unnamed, got %v", name)
	}
}
