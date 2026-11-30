package phpextractor

import "testing"

const closureScopeTypes = `<?php
namespace App;
class User { public function title() {} public function posts(): Post { return new Post(); } }
class Post { public function title() {} }
`

// TestClosureParameterHidesTheOuterVariable: a closure's or arrow function's parameter
// is a variable of its own, so a call on it is read by its own written type and never
// by the type of the enclosing method's parameter or local of that name. What a
// closure captures, and what an arrow function reads, is the outer variable.
func TestClosureParameterHidesTheOuterVariable(t *testing.T) {
	user, post := `App\User::title`, `App\Post::title`
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"untyped arrow parameter":     {`public function m(User $u, $p) { return array_map(fn($u) => $u->title(), $p); }`, []string{"array_map"}},
		"untyped closure parameter":   {`public function m(User $u, $p) { return array_map(function ($u) { return $u->title(); }, $p); }`, []string{"array_map"}},
		"typed closure parameter":     {`public function m(User $u, $p) { return array_map(function (Post $u) { return $u->title(); }, $p); }`, []string{"array_map", post}},
		"typed arrow parameter":       {`public function m(User $u, $p) { return array_map(fn(Post $u) => $u->title(), $p); }`, []string{"array_map", post}},
		"over a local":                {`public function m($p) { $u = new User(); return array_map(fn($u) => $u->title(), $p); }`, []string{"array_map"}},
		"typed over a local":          {`public function m($p) { $u = new User(); return array_map(fn(Post $u) => $u->title(), $p); }`, []string{"array_map", post}},
		"default value parameter":     {`public function m(User $u) { return (fn($u = null) => $u->title()); }`, nil},
		"variadic parameter":          {`public function m(User $u) { return (fn(...$u) => $u->title()); }`, nil},
		"reference parameter":         {`public function m(User $u) { return (function (&$u) { $u->title(); }); }`, nil},
		"outside the closure":         {`public function m(User $u, $p) { array_map(fn(Post $u) => 1, $p); return $u->title(); }`, []string{"array_map", user}},
		"captured parameter":          {`public function m(User $u) { return function () use ($u) { return $u->title(); }; }`, []string{user}},
		"captured by reference":       {`public function m(User $u) { return function () use (&$u) { return $u->title(); }; }`, []string{user}},
		"captured local":              {`public function m() { $u = new User(); return function () use ($u) { return $u->title(); }; }`, []string{user}},
		"not captured":                {`public function m(User $u) { return function () { return $u->title(); }; }`, nil},
		"captured local reassigned":   {`public function m($f) { $u = new User(); return function () use ($u, $f) { $u = $f; return $u->title(); }; }`, nil},
		"arrow reads outer":           {`public function m(User $u) { return fn($x) => $u->title(); }`, []string{user}},
		"arrow reads outer local":     {`public function m() { $u = new User(); return fn($x) => $u->title(); }`, []string{user}},
		"closure's own local":         {`public function m(User $u) { return function () { $u = new Post(); return $u->title(); }; }`, []string{post}},
		"nested arrow in closure":     {`public function m(User $u) { return function (Post $u) { return fn($x) => $u->title(); }; }`, []string{post}},
		"nested closure not captured": {`public function m(User $u) { return function () use ($u) { return function () { return $u->title(); }; }; }`, nil},
		"nested closure captured":     {`public function m(User $u) { return function () use ($u) { return function () use ($u) { return $u->title(); }; }; }`, []string{user}},
		"nested hides again":          {`public function m(User $u) { return fn(Post $u) => fn(User $u) => $u->title(); }`, []string{user}},
		"two closures of one name":    {`public function m($p) { array_map(fn(User $x) => $x->title(), $p); array_map(fn(Post $x) => $x->title(), $p); }`, []string{"array_map", post, user}},
		"foreach beside a closure":    {`public function m($p) { $q = array_filter($p, fn(Post $u) => true); foreach ($q as $u) { $u->title(); } }`, []string{"array_filter", post}},
		"foreach beside two types":    {`public function m($p) { array_map(fn(Post $u) => 1, $p); array_map(fn(User $u) => 1, $p); foreach ($p as $u) { $u->title(); } }`, []string{"array_map"}},
		"catch beside a closure":      {`public function m($p) { array_map(fn(Post $u) => 1, $p); try {} catch (\Error $u) { $u->title(); } }`, []string{"array_map"}},
		"this inside a closure":       {`public function title() {} public function m($p) { return fn($u) => $this->title(); }`, []string{`App\C::title`}},
	} {
		t.Run(name, func(t *testing.T) {
			got := boundCalls(t, `App\C::m`, closureScopeTypes, "<?php\nnamespace App;\nclass C { "+tc.body+" }\n")
			if len(got) == 0 || got[len(got)-1] != "title" {
				t.Fatalf("calls = %q, want the bare name title last", got)
			}
			wantCalls(t, got[:len(got)-1], tc.want...)
		})
	}
}
