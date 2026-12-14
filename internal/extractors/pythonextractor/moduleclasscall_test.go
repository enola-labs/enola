package pythonextractor

import "testing"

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
