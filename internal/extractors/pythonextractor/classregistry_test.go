package pythonextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func relTargetsOf(f facts.Fact, kind string) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == kind {
			out = append(out, r.Target)
		}
	}
	return out
}

// A class picked from a dict of classes and called constructs each class the dict
// holds, and a method called on the instance reaches each class's method (an
// inherited one through the class, for the inherited-calls binder). A dict with one
// value that is no class, a spread, a constant, a single value, or a local in the
// chain assigned twice binds nothing.
func TestClassRegistryCalls(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/base.py": `class Base:
    def run(self):
        return self.work()
`,
		"app/impls.py": `from app.base import Base


class AImpl(Base):
    def work(self):
        return 1


class BImpl(Base):
    def work(self):
        return 2


def helper():
    return 3


LIMIT = 3
`,
		"app/user.py": `from app.impls import AImpl, BImpl, helper, LIMIT

TABLE = {"a": AImpl, "b": BImpl}


def local_get(kind, **args):
    table = {"a": AImpl, "b": BImpl}
    ctor = table.get(kind, None)
    obj = ctor(**args)
    return obj.run()


def module_subscript(kind):
    return TABLE[kind]().work()


def module_get_called(kind):
    obj = TABLE.get(kind)()
    return obj.run()


def mixed(kind):
    table = {"a": AImpl, "h": helper}
    obj = table[kind]()
    return obj.run()


def constant(kind):
    table = {"a": AImpl, "l": LIMIT}
    return table[kind]().run()


def spread(kind, extra):
    table = {"a": AImpl, "b": BImpl, **extra}
    return table[kind]().run()


def single(kind):
    table = {"a": AImpl}
    return table[kind]().run()


def reassigned(kind, other):
    ctor = TABLE[kind]
    ctor = other
    return ctor().run()


def shadowed(TABLE, kind):
    return TABLE[kind]().run()
`,
	})
	a, b := "app/impls.AImpl", "app/impls.BImpl"

	f := pySym(t, ff, "app/user.local_get")
	for _, want := range []string{a, b} {
		if !hasRel(f, facts.RelInstantiates, want) {
			t.Errorf("local_get instantiates %v, want %s", relTargetsOf(f, facts.RelInstantiates), want)
		}
		if !hasCall(f, want+".run") {
			t.Errorf("local_get calls %v, want %s.run", callTargets(f), want)
		}
	}
	f = pySym(t, ff, "app/user.module_subscript")
	for _, want := range []string{a, b} {
		if !hasRel(f, facts.RelInstantiates, want) || !hasCall(f, want+".work") {
			t.Errorf("module_subscript: instantiates %v calls %v, want %s and %s.work", relTargetsOf(f, facts.RelInstantiates), callTargets(f), want, want)
		}
	}
	f = pySym(t, ff, "app/user.module_get_called")
	for _, want := range []string{a, b} {
		if !hasRel(f, facts.RelInstantiates, want) || !hasCall(f, want+".run") {
			t.Errorf("module_get_called: instantiates %v calls %v, want %s and %s.run", relTargetsOf(f, facts.RelInstantiates), callTargets(f), want, want)
		}
	}
	for _, name := range []string{"mixed", "constant", "spread", "single", "reassigned", "shadowed"} {
		f := pySym(t, ff, "app/user."+name)
		for _, c := range callTargets(f) {
			if c == a+".run" || c == b+".run" {
				t.Errorf("%s calls %v, want no registry binding", name, callTargets(f))
			}
		}
	}
}

// A package's `from .mod import *` hands on mod's public names: a class imported
// through the package binds to its definition. A private name is not handed on, a
// name two star sources define is dropped, and an explicit import of the package
// keeps its binding.
func TestStarReexport(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": `from .a import *
from .b import *
from .c import Shared
from .router import Router
`,
		"pkg/router.py": `class Router:
    def run(self):
        return 1
`,
		"pkg/a.py": `class Alpha:
    def go(self):
        return 1


class Twice:
    pass


class Shared:
    pass


def _private():
    return 0


def run():
    return 2
`,
		"pkg/b.py": `class Twice:
    pass
`,
		"pkg/c.py": `class Shared:
    pass
`,
		"use.py": `from pkg import Alpha, Twice, Shared
from pkg.router import Router


def typed(r: Router):
    return r.run()


def build():
    x = Alpha()
    x.go()
    Twice()
    Shared()
`,
	})
	f := pySym(t, ff, "use.build")
	if !hasRel(f, facts.RelInstantiates, "pkg/a.Alpha") || !hasCall(f, "pkg/a.Alpha.go") {
		t.Errorf("build: instantiates %v calls %v, want pkg/a.Alpha and pkg/a.Alpha.go", relTargetsOf(f, facts.RelInstantiates), callTargets(f))
	}
	// The package re-exports a function named like the class's method: a member of
	// pkg.router.Router is not the package's name.
	if f := pySym(t, ff, "use.typed"); !hasCall(f, "pkg/router.Router.run") || hasCall(f, "pkg/a.run") {
		t.Errorf("typed calls %v, want pkg/router.Router.run only", callTargets(f))
	}
	if !hasRel(f, facts.RelInstantiates, "pkg/c.Shared") || hasRel(f, facts.RelInstantiates, "pkg/a.Shared") {
		t.Errorf("build instantiates %v, want the explicit pkg/c.Shared only", relTargetsOf(f, facts.RelInstantiates))
	}
	if hasRel(f, facts.RelInstantiates, "pkg/a.Twice") || hasRel(f, facts.RelInstantiates, "pkg/b.Twice") {
		t.Errorf("build instantiates %v, want no binding for a name two star sources define", relTargetsOf(f, facts.RelInstantiates))
	}
}

// A dotted prefix that names a module the package installs at runtime (a
// deprecation shim's, with no file) reaches the package's re-export; one that
// names a directory, which is a subpackage and not the package, does not.
func TestReexportThroughDroppedModule(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": `from .a import Alpha, Beta
`,
		"pkg/a.py": `class Alpha:
    pass


class Beta:
    pass
`,
		"pkg/data/readme.txt": "",
		"use.py": `from pkg.shim import Alpha
from pkg.data import Beta


def build():
    Alpha()
    Beta()
`,
	})
	f := pySym(t, ff, "use.build")
	if !hasRel(f, facts.RelInstantiates, "pkg/a.Alpha") {
		t.Errorf("build instantiates %v, want pkg/a.Alpha through the runtime module", relTargetsOf(f, facts.RelInstantiates))
	}
	if hasRel(f, facts.RelInstantiates, "pkg/a.Beta") {
		t.Errorf("build instantiates %v, want no pkg/a.Beta through a directory", relTargetsOf(f, facts.RelInstantiates))
	}
}
