package pythonextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A classmethod called through the module that holds the class
// (`chart.ChartDAO.find_all()` after `from app.daos import chart`) is the same
// call as through the class imported by name, including a member the class
// inherits. Only the exact `mod.Cls` receiver is: a longer chain through the
// class, a receiver nothing binds, or a local hiding the module's name records
// no edge.
func TestModuleClassMethodCall(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py":      "",
		"app/daos/__init__.py": "",
		"app/daos/base.py": `class BaseDAO:
    @classmethod
    def find_by_id(cls, value):
        return value
`,
		"app/daos/chart.py": `from app.daos.base import BaseDAO


def helper():
    return 1


class ChartDAO(BaseDAO):
    @classmethod
    def find_all(cls):
        return []
`,
		"app/user.py": `import sys

from app.daos import chart
from app.daos import chart as charts
from app.daos.chart import ChartDAO


def via_module():
    return chart.ChartDAO.find_all()


def via_module_alias():
    return charts.ChartDAO.find_all()


def via_class():
    return ChartDAO.find_all()


def via_module_inherited():
    return chart.ChartDAO.find_by_id(1)


def via_module_func():
    return chart.helper()


def unknown(thing):
    return thing.ChartDAO.find_all()


def shadowed(chart):
    return chart.ChartDAO.find_all()


def stream():
    return sys.stdout.flush()


def via_module_longer_chain():
    return chart.ChartDAO.objects.filter()


def via_class_nested():
    return ChartDAO.Nested.method()


def via_class_const():
    return ChartDAO.Config.VALUE.format()
`,
	})
	for _, name := range []string{"via_module", "via_module_alias", "via_class"} {
		f := pySym(t, ff, "app/user."+name)
		if !hasCall(f, "app/daos/chart.ChartDAO.find_all") {
			t.Errorf("%s calls %v, want app/daos/chart.ChartDAO.find_all", name, callTargets(f))
		}
	}
	if f := pySym(t, ff, "app/user.via_module_inherited"); !hasCall(f, "app/daos/chart.ChartDAO.find_by_id") {
		t.Errorf("via_module_inherited calls %v, want app/daos/chart.ChartDAO.find_by_id for the binder", callTargets(f))
	}
	if f := pySym(t, ff, "app/user.via_module_func"); !hasCall(f, "app/daos/chart.helper") {
		t.Errorf("via_module_func calls %v, want app/daos/chart.helper", callTargets(f))
	}
	// An attribute of a module is not a class in it.
	if f := pySym(t, ff, "app/user.stream"); len(callTargets(f)) != 0 {
		t.Errorf("stream calls %v, want none", callTargets(f))
	}
	// A longer chain names a member of the class, not the class: binding it
	// would invent a target that does not exist.
	for _, name := range []string{"via_module_longer_chain", "via_class_nested", "via_class_const"} {
		if f := pySym(t, ff, "app/user."+name); len(callTargets(f)) != 0 {
			t.Errorf("%s calls %v, want none", name, callTargets(f))
		}
	}
	for _, name := range []string{"unknown", "shadowed"} {
		f := pySym(t, ff, "app/user."+name)
		if hasCall(f, "app/daos/chart.ChartDAO.find_all") {
			t.Errorf("%s calls %v, want no edge to ChartDAO.find_all", name, callTargets(f))
		}
	}
}

// TestModuleConstantReceiver pins that a CONSTANT_CASE name after a module is a
// constant unless the module defines a class by that name: a method called on it is
// its value's type's, so the call records nothing, while a module-level name with a
// declared type records that type's method. A star import can supply a class the
// module does not define, so a capitalized name that is no constant still reads as a
// class.
func TestModuleConstantReceiver(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"src/app/__init__.py": "",
		"src/app/comms.py": `class Decoder:
    def send(self, msg):
        return msg
`,
		"src/app/daos/__init__.py": `from .impl import *


class BaseDAO:
    @classmethod
    def find(cls):
        return 1


class URL:
    @classmethod
    def build(cls):
        return 1
`,
		"src/app/daos/impl.py": `class StarDAO:
    @classmethod
    def find(cls):
        return 1
`,
		"src/app/settings.py": `from app.comms import Decoder

SQL_CONN: str | None = None
PRIORITY = {"a": 1}
COMMS: Decoder = Decoder()
`,
		"src/app/boot.py": `from app import settings

PREFIX = settings.SQL_CONN.lower()
`,
		"src/app/user.py": `from app import settings
from app import daos


def lower_conn():
    return settings.SQL_CONN.lower()


def priority():
    return settings.PRIORITY.get("a")


def typed_global():
    return settings.COMMS.send(1)


def package_class():
    return daos.BaseDAO.find()


def capitals_class():
    return daos.URL.build()


def star_class():
    return daos.StarDAO.find()
`,
	})
	for _, name := range []string{"lower_conn", "priority"} {
		if f := pySym(t, ff, "src/app/user."+name); len(callTargets(f)) != 0 {
			t.Errorf("%s calls %v, want none", name, callTargets(f))
		}
	}
	if f := pySym(t, ff, "src/app/user.typed_global"); !hasCall(f, "src/app/comms.Decoder.send") {
		t.Errorf("typed_global calls %v, want src/app/comms.Decoder.send", callTargets(f))
	}
	for name, want := range map[string]string{
		"package_class":  "src/app/daos/__init__.BaseDAO.find",
		"capitals_class": "src/app/daos/__init__.URL.build",
	} {
		if f := pySym(t, ff, "src/app/user."+name); !hasCall(f, want) {
			t.Errorf("%s calls %v, want %s", name, callTargets(f), want)
		}
	}
	// Bound or not, the call through a star-imported class is kept.
	if f := pySym(t, ff, "src/app/user.star_class"); len(callTargets(f)) == 0 {
		t.Errorf("star_class calls nothing, want the call through daos.StarDAO")
	}
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == "src/app/boot.py" && len(callTargets(f)) != 0 {
			t.Errorf("module-level code calls %v, want none", callTargets(f))
		}
		if f.PropAny(propCallsThroughModule) != nil {
			t.Errorf("%s keeps the working prop %s", f.Name, propCallsThroughModule)
		}
	}
}
