package pythonextractor

import (
	"slices"
	"testing"
)

const localTypesBase = `from typing import Self
import typing_extensions


class Base:
    def save(self):
        return 1

    def only_base(self):
        return 1

    @classmethod
    def from_session(cls, s) -> Self:
        return cls()

    @classmethod
    def from_ext(cls, s) -> typing_extensions.Self:
        return cls()

    @classmethod
    def from_quoted(cls, s) -> "Self":
        return cls()

    @classmethod
    def from_untyped(cls, s):
        obj = cls()
        return obj

    @classmethod
    def as_base(cls) -> "Base":
        return Base()


class Repo(Base):
    def save(self):
        return 2

    def get_one(self):
        return 2


class Client:
    def fetch(self):
        return 3

    def __enter__(self) -> "Client":
        return self

    def __exit__(self, *a):
        return False


class SelfManager:
    def fetch(self):
        return 3

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *a):
        return False


class Sub(SelfManager):
    def fetch(self):
        return 4


class Plain:
    def fetch(self):
        return 3

    def __enter__(self):
        return self

    def __exit__(self, *a):
        return False


class Other:
    def fetch(self):
        return 3

    def __enter__(self):
        return self.conn

    def __exit__(self, *a):
        return False


class NoEnter:
    def fetch(self):
        return 3


class Pool:
    def fetch(self):
        return 3

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(self, *a):
        return False
`

const localTypesUse = `from app.base import Base, Client, NoEnter, Other, Plain, Pool, Repo, SelfManager, Sub


def self_local(s):
    repo = Repo.from_session(s)
    return repo.get_one()


def self_override(s):
    repo = Repo.from_session(s)
    return repo.save()


def self_ext(s):
    repo = Repo.from_ext(s)
    return repo.get_one()


def self_quoted(s):
    repo = Repo.from_quoted(s)
    return repo.get_one()


def self_untyped(s):
    repo = Repo.from_untyped(s)
    return repo.get_one()


def self_on_base(s):
    b = Base.from_session(s)
    return b.only_base()


def declared_base():
    b = Repo.as_base()
    return b.save()


def with_annotated():
    with Client() as c:
        return c.fetch()


def with_self():
    with Sub() as c:
        return c.fetch()


def with_plain():
    with Plain() as c:
        return c.fetch()


def with_other():
    with Other() as c:
        return c.fetch()


def with_no_enter():
    with NoEnter() as c:
        return c.fetch()


def make():
    return Client()


def with_function():
    with make() as c:
        return c.fetch()


async def with_async():
    async with Pool() as p:
        return p.fetch()


async def with_async_sync_only():
    async with Client() as c:
        return c.fetch()


def loop_list():
    for r in [Repo(), Repo()]:
        r.get_one()


def loop_tuple():
    for r in (Repo(), Repo(1)):
        r.get_one()


def loop_local():
    rs = [Repo(), Repo()]
    for r in rs:
        r.get_one()


def comp_literal():
    return [r.get_one() for r in {Repo(), Repo()}]


def comp_local():
    rs = (Repo(), Repo())
    return [r.get_one() for r in rs]


def loop_mixed():
    for r in [Repo(), Client()]:
        r.get_one()


def loop_mutated(extra):
    rs = [Repo()]
    rs.append(extra)
    for r in rs:
        r.get_one()


def loop_beside_untyped_comp(items: list[Repo], others):
    names = {r.name for r in others}
    for r in items:
        r.get_one()
    return names


def comp_declared(items: list[Repo]):
    return [r.get_one() for r in items]


def comp_disagree(items: list[Repo], others):
    a = [r.get_one() for r in items]
    b = [r.get_one() for r in others]
    return a, b


def loop_beside_typed_comp(items: list[Repo], clients: list[Client]):
    names = [r.fetch() for r in clients]
    for r in items:
        r.get_one()
    return names


def comp_param(r):
    xs = [r for r in [Repo()]]
    return r.get_one()
`

func extractLocalTypes(t *testing.T) func(string) []string {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/base.py":     localTypesBase,
		"app/use.py":      localTypesUse,
	})
	return func(name string) []string {
		var out []string
		for _, r := range pySym(t, ff, "app/use."+name).Relations {
			if r.Kind == "calls" {
				out = append(out, r.Target)
			}
		}
		return out
	}
}

func localCalls(calls []string, target string) bool {
	return slices.Contains(calls, target)
}

// A classmethod annotated `-> Self`, or returning `cls(…)`, returns the class it
// is called on, not the class that declares it.
func TestLocalFromSelfReturningClassmethodIsTheCalledClass(t *testing.T) {
	calls := extractLocalTypes(t)
	for _, name := range []string{"self_local", "self_ext", "self_quoted", "self_untyped"} {
		if got := calls(name); !localCalls(got, "app/base.Repo.get_one") {
			t.Errorf("%s: want a call to Repo.get_one; calls %v", name, got)
		}
	}
	if got := calls("self_override"); !localCalls(got, "app/base.Repo.save") || localCalls(got, "app/base.Base.save") {
		t.Errorf("self_override: the local is a Repo, never a Base; calls %v", got)
	}
	if got := calls("self_on_base"); !localCalls(got, "app/base.Base.only_base") {
		t.Errorf("self_on_base: want Base.only_base; calls %v", got)
	}
	// A return annotation that names the class is that class, wherever it is called
	// (a Base receiver also reaches the subclasses' overrides, as any typed one does).
	if got := calls("declared_base"); !localCalls(got, "app/base.Base.save") {
		t.Errorf("declared_base: `-> Base` is a Base; calls %v", got)
	}
}

// The target of `with X() as x` is what X.__enter__ (or __aenter__) returns.
func TestWithTargetIsWhatEnterReturns(t *testing.T) {
	calls := extractLocalTypes(t)
	for name, want := range map[string]string{
		"with_annotated": "app/base.Client.fetch",
		"with_self":      "app/base.Sub.fetch",
		"with_plain":     "app/base.Plain.fetch",
		"with_async":     "app/base.Pool.fetch",
	} {
		if got := calls(name); !localCalls(got, want) {
			t.Errorf("%s: want a call to %s; calls %v", name, want, got)
		}
	}
	if got := calls("with_self"); localCalls(got, "app/base.SelfManager.fetch") {
		t.Errorf("with_self: an inherited `-> Self` __enter__ returns the subclass; calls %v", got)
	}
	// __enter__ returns something else, there is none, a plain function opens the
	// manager, or `async with` on a class with only __enter__: no type.
	for name, never := range map[string]string{
		"with_other":           "app/base.Other.fetch",
		"with_no_enter":        "app/base.NoEnter.fetch",
		"with_function":        "app/base.Client.fetch",
		"with_async_sync_only": "app/base.Client.fetch",
	} {
		if got := calls(name); localCalls(got, never) {
			t.Errorf("%s: the target has no known type and must not call %s; calls %v", name, never, got)
		}
	}
}

// A loop or comprehension over a literal of instances of one class, or over a
// local bound once to one, yields that class.
func TestLoopOverLiteralOfInstances(t *testing.T) {
	calls := extractLocalTypes(t)
	// A comprehension variable with no type says nothing of a like-named loop
	// variable over a declared list.
	for _, name := range []string{"loop_list", "loop_tuple", "loop_local", "comp_literal", "comp_local", "loop_beside_untyped_comp", "loop_beside_typed_comp"} {
		if got := calls(name); !localCalls(got, "app/base.Repo.get_one") {
			t.Errorf("%s: want a call to Repo.get_one; calls %v", name, got)
		}
	}
	// Mixed elements, a literal something else is added to, and a parameter that
	// shares a comprehension variable's name: no type.
	if got := calls("comp_declared"); !localCalls(got, "app/base.Repo.get_one") {
		t.Errorf("comp_declared: want a call to Repo.get_one; calls %v", got)
	}
	// The same comprehension variable over a declared list and over an untyped
	// iterable is not typed by either.
	for _, name := range []string{"loop_mixed", "loop_mutated", "comp_param", "comp_disagree"} {
		if got := calls(name); localCalls(got, "app/base.Repo.get_one") {
			t.Errorf("%s: must not call Repo.get_one; calls %v", name, got)
		}
	}
}
