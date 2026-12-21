package pythonextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const receiverBase = `class Repo:
    def get_one(self):
        return 2


class Client:
    def fetch(self):
        return 3


class Other:
    def get_one(self):
        return 4


class Holder:
    def __init__(self, flag):
        self.client = Client()
        self.mixed = Client()
        if flag:
            self.mixed = Other()

    @property
    def repo(self) -> Repo:
        return Repo()


class Outer:
    def __init__(self):
        self.holder = Holder(True)


def make_repo():
    return Repo()


def MakeRepo():
    return Repo()


def MakeAny(flag):
    if flag:
        return Repo()
    return Other()


def get_repos(session):
    return Holder(session)


def MakeTyped() -> Client:
    return Client()


registry = Repo()
holder = Holder(True)
untyped = make_repo()
CONFIG = Repo()

reassigned = Repo()
reassigned_in_block = Repo()
if untyped:
    reassigned_in_block = Other()
declared_global = Repo()


def rebind():
    global declared_global
    declared_global = Other()


annotated_global: Repo = Repo()
read_global = Repo()


def touch():
    global annotated_global, read_global
    annotated_global = Repo()
    return read_global


def own_module():
    return registry.get_one()


def own_module_shadowed(registry):
    return registry.get_one()


def own_module_local():
    registry = Other()
    return registry.get_one()


def reassign():
    return reassigned.get_one()


reassigned = Other()
`

func extractReceiverFixture(t *testing.T, use string) []facts.Fact {
	t.Helper()
	return extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/base.py":     receiverBase,
		"app/use.py":      use,
	})
}

func pyCallTargets(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls {
			out = append(out, r.Target)
		}
	}
	return out
}

func pyCallsAny(f facts.Fact, suffix string) bool {
	for _, t := range pyCallTargets(f) {
		if strings.Contains(t, pyAttrMark) || strings.Contains(t, pyCallMark) {
			return true
		}
		// A dotted target is one nothing bound, as written.
		if strings.HasSuffix(t, suffix) && strings.Contains(t, "/") {
			return true
		}
	}
	return false
}

// A module global assigned once from a constructor has that type, in its own
// module, imported by name, and reached through its module.
func TestCallOnModuleGlobalInstance(t *testing.T) {
	ff := extractReceiverFixture(t, `from app.base import registry, untyped, reassigned, reassigned_in_block, declared_global
from app.base import annotated_global, read_global
from app import base


def annotated_rebound():
    return annotated_global.get_one()


def global_only_read():
    return read_global.get_one()


def value_read():
    return print(registry.size)


def imported():
    return registry.get_one()


def through_module():
    return base.registry.get_one()


def through_module_constant():
    return base.CONFIG.get_one()


def factory_global():
    return untyped.get_one()


def reassigned_global():
    return reassigned.get_one()


def reassigned_in_a_block():
    return reassigned_in_block.get_one()


def reassigned_by_a_function():
    return declared_global.get_one()


def shadowed(base):
    return base.registry.get_one()
`)
	for _, name := range []string{"use.imported", "use.through_module", "use.through_module_constant", "base.own_module",
		"use.annotated_rebound", "use.global_only_read",
	} {
		if f := pySym(t, ff, name); !pyCallsTo(f, "app/base.Repo.get_one") {
			t.Errorf("%s must call Repo.get_one; calls: %v", name, pyCallTargets(f))
		}
	}
	for _, name := range []string{
		"use.factory_global", "use.reassigned_global", "use.reassigned_in_a_block",
		"use.reassigned_by_a_function", "use.shadowed",
		"base.own_module_shadowed", "base.reassign",
	} {
		if f := pySym(t, ff, name); pyCallsAny(f, ".get_one") {
			t.Errorf("%s must bind nothing; calls: %v", name, pyCallTargets(f))
		}
	}
	if f := pySym(t, ff, "use.value_read"); pyCallsTo(f, "Repo.size") {
		t.Errorf("a value read through a global is no call; calls: %v", pyCallTargets(f))
	}
	if f := pySym(t, ff, "base.own_module_local"); pyCallsTo(f, "Repo.get_one") {
		t.Errorf("a local hides the global; calls: %v", pyCallTargets(f))
	}
}

// A call through an attribute or a property of a typed value binds by the type
// the value's class declares there.
func TestCallThroughAttributeChain(t *testing.T) {
	ff := extractReceiverFixture(t, `from app.base import Holder, Outer, holder


def attr_chain(h: Holder):
    return h.client.fetch()


def property_chain(h: Holder):
    return h.repo.get_one()


def two_steps(o: Outer):
    return o.holder.client.fetch()


def global_chain():
    return holder.client.fetch()


class Svc:
    def __init__(self):
        self.outer = Outer()

    def self_chain(self):
        return self.outer.holder.client.fetch()


def two_types(h: Holder):
    return h.mixed.get_one()


def untyped(h):
    return h.client.fetch()


def through_class():
    return Holder.client.fetch()
`)
	for name, want := range map[string]string{
		"use.attr_chain":     "app/base.Client.fetch",
		"use.property_chain": "app/base.Repo.get_one",
		"use.two_steps":      "app/base.Client.fetch",
		"use.global_chain":   "app/base.Client.fetch",
		"use.Svc.self_chain": "app/base.Client.fetch",
	} {
		if f := pySym(t, ff, name); !pyCallsTo(f, want) {
			t.Errorf("%s must call %s; calls: %v", name, want, pyCallTargets(f))
		}
	}
	for _, name := range []string{"use.two_types", "use.untyped", "use.through_class"} {
		if f := pySym(t, ff, name); pyCallsAny(f, ".fetch") || pyCallsAny(f, ".get_one") {
			t.Errorf("%s must bind nothing; calls: %v", name, pyCallTargets(f))
		}
	}
}
