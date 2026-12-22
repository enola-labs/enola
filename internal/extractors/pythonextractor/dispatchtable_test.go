package pythonextractor

import (
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func dispatchSitesOf(t *testing.T, f facts.Fact) []map[string]any {
	t.Helper()
	v := f.PropAny(facts.PropDispatchSites)
	if v == nil {
		return nil
	}
	sites, ok := v.([]map[string]any)
	if !ok {
		t.Fatalf("%s dispatch_sites is %T, want []map[string]any", f.Name, v)
	}
	return sites
}

// A call through a dict of functions picked from by key calls every function the
// dict holds, and the caller records the call site. A dict with one value that is
// no function of the repository (a class, a library function), a spread, or a dict
// or local assigned twice binds nothing.
func TestDispatchTableCalls(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/handlers.py": `def on_a(payload):
    return payload


def on_b(payload):
    return payload


class AImpl:
    def run(self):
        return 1


class BImpl:
    def run(self):
        return 2
`,
		"app/user.py": `import json

from app import handlers
from app.handlers import AImpl, BImpl, on_a, on_b


def _local(payload):
    return payload


HANDLERS = {"a": on_a, "b": handlers.on_b}
CLASSES = {"a": AImpl, "b": BImpl}
TWICE = {"a": on_a}
TWICE = {"b": on_b}
MIXED = {"a": on_a, "c": AImpl}
LIBRARY = {"a": on_a, "j": json.dumps}
SPREAD = {"a": on_a, **HANDLERS}


def module_get_local(kind, payload):
    handler = HANDLERS.get(kind)
    if handler is not None:
        return handler(payload)
    return None


def module_get_called(kind, payload):
    return HANDLERS.get(kind)(payload)


def module_subscript(kind, payload):
    return HANDLERS[kind](payload)


def module_key_guard(kind, payload):
    if kind in HANDLERS:
        return HANDLERS[kind](payload)


def function_local(kind, payload):
    table = {"a": on_a, "l": _local}
    fn = table[kind]
    return fn(payload)


def get_default(kind, payload):
    return HANDLERS.get(kind, _local)(payload)


def mixed(kind, payload):
    return MIXED[kind](payload)


def library(kind, payload):
    return LIBRARY[kind](payload)


def spread(kind, payload):
    return SPREAD[kind](payload)


class Service:
    def _on_x(self, payload):
        return payload

    def _on_y(self, payload):
        return payload

    def handle(self, kind, payload):
        table = {"x": self._on_x, "y": self._on_y}
        return table[kind](payload)


def reassigned_dict(kind, payload):
    return TWICE[kind](payload)


def reassigned_local(kind, payload, other):
    fn = HANDLERS[kind]
    fn = other
    return fn(payload)


def shadowed(HANDLERS, kind, payload):
    return HANDLERS[kind](payload)


def classes(kind):
    return CLASSES[kind]().run()
`,
	})
	a, b, local := "app/handlers.on_a", "app/handlers.on_b", "app/user._local"

	type want struct {
		calls    []string
		guarded  bool
		resolved bool
	}
	for name, w := range map[string]want{
		"module_get_local":  {[]string{a, b}, true, true},
		"module_get_called": {[]string{a, b}, false, true},
		"module_subscript":  {[]string{a, b}, false, true},
		"module_key_guard":  {[]string{a, b}, true, true},
		"function_local":    {[]string{a, local}, false, true},
		"get_default":       {[]string{a, b, local}, false, true},
		"Service.handle":    {[]string{"app/user.Service._on_x", "app/user.Service._on_y"}, false, true},
	} {
		f := pySym(t, ff, "app/user."+name)
		for _, c := range w.calls {
			if !hasCall(f, c) {
				t.Errorf("%s calls %v, want %s", name, callTargets(f), c)
			}
		}
		sites := dispatchSitesOf(t, f)
		if len(sites) != 1 {
			t.Errorf("%s dispatch_sites = %v, want one site", name, sites)
			continue
		}
		if sites[0]["guarded"] != w.guarded || (sites[0]["resolution"] == dispatchResolved) != w.resolved {
			t.Errorf("%s site = %v, want guarded %v resolved %v", name, sites[0], w.guarded, w.resolved)
		}
	}

	// The record of the fixture's form, in full.
	got := dispatchSitesOf(t, pySym(t, ff, "app/user.module_get_local"))
	wantSite := []map[string]any{{
		"line": 23, "registry": "HANDLERS", "key": "kind", "guarded": true, "resolution": dispatchResolved,
		"targets": []map[string]any{
			{"key": `"a"`, "value": "on_a", "target": a},
			{"key": `"b"`, "value": "handlers.on_b", "target": b},
		},
	}}
	if !reflect.DeepEqual(got, wantSite) {
		t.Errorf("module_get_local dispatch_sites = %v, want %v", got, wantSite)
	}
	got = dispatchSitesOf(t, pySym(t, ff, "app/user.get_default"))
	if targets := got[0]["targets"].([]map[string]any); len(targets) != 3 || targets[2]["default"] != true || targets[2]["target"] != local {
		t.Errorf("get_default targets = %v, want the default last", targets)
	}

	// A table the rule refuses is recorded, unresolved, and binds nothing. Its dict is
	// a module-level one here, since a dict literal in the function names its values
	// where it is written.
	for _, name := range []string{"mixed", "library", "spread"} {
		f := pySym(t, ff, "app/user."+name)
		if hasCall(f, a) {
			t.Errorf("%s calls %v, want no dispatch binding", name, callTargets(f))
		}
		sites := dispatchSitesOf(t, f)
		if len(sites) != 1 || sites[0]["resolution"] != dispatchUnresolved {
			t.Errorf("%s dispatch_sites = %v, want one unresolved site", name, sites)
		}
	}
	// No table at all: neither edge nor record.
	for _, name := range []string{"reassigned_dict", "reassigned_local", "shadowed"} {
		f := pySym(t, ff, "app/user."+name)
		if hasCall(f, a) || hasCall(f, b) || dispatchSitesOf(t, f) != nil {
			t.Errorf("%s calls %v sites %v, want neither", name, callTargets(f), dispatchSitesOf(t, f))
		}
	}
	// The class registry binds as before and is not recorded.
	f := pySym(t, ff, "app/user.classes")
	for _, c := range []string{"app/handlers.AImpl", "app/handlers.BImpl"} {
		if !hasRel(f, facts.RelInstantiates, c) || !hasCall(f, c+".run") {
			t.Errorf("classes instantiates %v calls %v, want %s and %s.run", relTargetsOf(f, facts.RelInstantiates), callTargets(f), c, c)
		}
	}
	if dispatchSitesOf(t, f) != nil {
		t.Errorf("classes dispatch_sites = %v, want none for a class registry", dispatchSitesOf(t, f))
	}
	// The pending record never reaches the facts.
	for _, f := range ff {
		if f.PropAny(propDispatchPending) != nil {
			t.Errorf("%s keeps %s", f.Name, propDispatchPending)
		}
	}
}

// A guard is a test of the picked value around the call: an `if` branch (the else
// of one too), a conditional expression, the right of an `and`, or an earlier `if`
// of the same or an enclosing block that tests it and leaves. A test of something
// else, an `if` that does not leave, or the call in the test itself is not one.
func TestDispatchTableGuard(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"m.py": `def f(x):
    return x


T = {"f": f}


def if_truthy(k, x):
    h = T.get(k)
    if h:
        h(x)


def else_branch(k, x):
    h = T.get(k)
    if h is None:
        return None
    else:
        return h(x)


def ternary(k, x):
    h = T.get(k)
    return h(x) if h else None


def and_guard(k, x):
    h = T.get(k)
    return h and h(x)


def other_test(k, x, y):
    h = T.get(k)
    if y:
        h(x)


def early_return(k, x):
    h = T.get(k)
    if h is None:
        return None
    return h(x)


def early_raise(k, x):
    h = T.get(k)
    if not h:
        raise ValueError(k)
    for _ in range(2):
        h(x)


def no_exit(k, x):
    h = T.get(k)
    if h is None:
        print(k)
    return h(x)


def in_condition(k, x):
    h = T.get(k)
    if h(x):
        return 1
`,
	})
	for name, want := range map[string]bool{
		"if_truthy": true, "else_branch": true, "ternary": true, "and_guard": true,
		"early_return": true, "early_raise": true,
		"other_test": false, "no_exit": false, "in_condition": false,
	} {
		f := pySym(t, ff, "m."+name)
		sites := dispatchSitesOf(t, f)
		if len(sites) != 1 || sites[0]["guarded"] != want || !hasCall(f, "m.f") {
			t.Errorf("%s: sites %v calls %v, want one bound site guarded %v", name, sites, callTargets(f), want)
		}
	}
}

// A dict literal in parentheses is the same dispatch table, at module level and in
// a function.
func TestDispatchTableParenthesized(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/d.py": `def on_a(p):
    return p


def on_b(p):
    return p


HANDLERS = ({"a": on_a})


def module_table(kind, p):
    return HANDLERS[kind](p)


def local_table(kind, p):
    table = (
        {"b": on_b}
    )
    h = table.get(kind)
    if h is None:
        return p
    return h(p)
`,
	})
	for name, want := range map[string]string{"module_table": "app/d.on_a", "local_table": "app/d.on_b"} {
		f := pySym(t, ff, "d."+name)
		if !pyCallsTo(f, want) {
			t.Errorf("%s relations = %v, want a call to %s", name, f.Relations, want)
		}
		if sites := dispatchSitesOf(t, f); len(sites) != 1 || sites[0]["resolution"] != "resolved" {
			t.Errorf("%s dispatch_sites = %v, want one resolved site", name, sites)
		}
	}
}

// A dict of functions `__init__` assigns once to an attribute of self is a dispatch
// table in every method of the class, unless something in the class binds or
// changes it again.
func TestDispatchTableOnInstance(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/h.py": `def on_mod(x):
    return x
`,
		"app/p.py": `from app.h import on_mod


def helper(x):
    return x


class Classifier:
    def __init__(self, fallback=None):
        self.table = {"sample": self.sample, "mod": on_mod}
        self.bad = {"sample": self.sample, "fb": fallback}

    def sample(self, x):
        return x + 1

    def by_attribute(self, kind, x):
        f = self.table.get(kind)
        if f is None:
            return x
        return f(x)

    def by_subscript(self, kind, x):
        return self.table[kind](x)

    def by_membership(self, kind, x):
        if kind in self.table:
            return self.table[kind](x)
        return x

    def by_param_value(self, kind, x):
        return self.bad[kind](x)


class Registered:
    def __init__(self):
        self.table = {"sample": self.sample}

    def sample(self, x):
        return x

    def register(self, k, f):
        self.table[k] = f

    def run(self, kind, x):
        return self.table[kind](x)


class Updated:
    def __init__(self):
        self.table = {"sample": self.sample}

    def sample(self, x):
        return x

    def extend(self, more):
        self.table.update(more)

    def run(self, kind, x):
        return self.table[kind](x)


class Rebound:
    def __init__(self):
        self.table = {"sample": self.sample}

    def sample(self, x):
        return x

    def reset(self):
        self.table = {"helper": helper}

    def run(self, kind, x):
        return self.table[kind](x)


class ClassLevel:
    table = {}

    def __init__(self):
        self.table = {"sample": self.sample}

    def sample(self, x):
        return x

    def run(self, kind, x):
        return self.table[kind](x)


class NotInInit:
    def setup(self):
        self.table = {"sample": self.sample}

    def sample(self, x):
        return x

    def run(self, kind, x):
        return self.table[kind](x)
`,
	})
	for _, name := range []string{"by_attribute", "by_subscript", "by_membership"} {
		f := pySym(t, ff, "p.Classifier."+name)
		if !pyCallsTo(f, "app/p.Classifier.sample") || !pyCallsTo(f, "app/h.on_mod") {
			t.Errorf("%s relations = %v, want calls to Classifier.sample and on_mod", name, f.Relations)
		}
		sites := dispatchSitesOf(t, f)
		if len(sites) != 1 || sites[0]["registry"] != "self.table" || sites[0]["resolution"] != "resolved" {
			t.Fatalf("%s dispatch_sites = %v, want one resolved site through self.table", name, sites)
		}
		if guarded := sites[0]["guarded"] == true; guarded != (name != "by_subscript") {
			t.Errorf("%s guarded = %v", name, sites[0]["guarded"])
		}
	}
	// A value naming a parameter of __init__ binds nothing; the site is still recorded.
	f := pySym(t, ff, "p.Classifier.by_param_value")
	if sites := dispatchSitesOf(t, f); len(sites) != 1 || sites[0]["resolution"] != "unresolved" {
		t.Errorf("by_param_value dispatch_sites = %v, want one unresolved site", sites)
	}
	if pyCallsTo(f, "Classifier.sample") {
		t.Errorf("by_param_value calls Classifier.sample through a table with an unknown value: %v", f.Relations)
	}
	for _, class := range []string{"Registered", "Updated", "Rebound", "ClassLevel", "NotInInit"} {
		f := pySym(t, ff, "p."+class+".run")
		if sites := dispatchSitesOf(t, f); len(sites) != 0 || pyCallsTo(f, ".sample") || pyCallsTo(f, ".helper") {
			t.Errorf("%s.run reads a table something else changes: sites %v, relations %v", class, sites, f.Relations)
		}
	}
}
