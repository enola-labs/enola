package pythonextractor

import (
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A call through super() in a method is listed for the inherited-calls binder,
// which walks the class's bases: zero-argument super(), and super(Cls, self) naming
// the method's own class. super() naming another class, in the class body, in a
// module-level function, or a local named super, lists nothing. A recursive call
// written self.save() still binds to the method itself.
func TestPySuperCallsListed(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/base.py": `class Base:
    def save(self):
        return 1


class Repo(Base):
    def save(self):
        return super().save()

    def init(self):
        super(Repo, self).__init__()

    def other(self):
        return super(Base, self).save()

    def again(self, n):
        return self.again(n - 1)

    def shadow(self, super):
        return super().save()

    flag = super().save()


def free():
    return super().save()
`,
	})
	for name, want := range map[string][]string{
		"app/base.Repo.save":   {"save"},
		"app/base.Repo.init":   {"__init__"},
		"app/base.Repo.other":  nil,
		"app/base.Repo.again":  nil,
		"app/base.Repo.shadow": nil,
		"app/base.Repo":        nil,
		"app/base.free":        nil,
	} {
		if got := pySym(t, ff, name).PropStrings(facts.PropSuperCalls); !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s = %v, want %v", name, facts.PropSuperCalls, got, want)
		}
	}
	if got := callTargets(pySym(t, ff, "app/base.Repo.again")); !reflect.DeepEqual(got, []string{"app/base.Repo.again"}) {
		t.Errorf("Repo.again calls %v, want itself", got)
	}
}

// super(type(self), self) and super(self.__class__, self) name the method's own class
// as super(Cls, self) does. Another object's type, type(cls) in a classmethod (the
// metaclass) and a local named type list nothing.
func TestPySuperTypeSelfCallsListed(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/base.py": `class Base:
    def save(self):
        return 1


class Repo(Base):
    def typed(self):
        return super(type(self), self).save()

    def classed(self):
        return super(self.__class__, self).save()

    def other(self, o):
        return super(type(o), self).save()

    def mixed(self, o):
        return super(type(self), o).save()

    def shadow(self, type):
        return super(type(self), self).save()

    @classmethod
    def meta(cls):
        return super(type(cls), cls).save()
`,
	})
	for name, want := range map[string][]string{
		"app/base.Repo.typed":   {"save"},
		"app/base.Repo.classed": {"save"},
		"app/base.Repo.other":   nil,
		"app/base.Repo.mixed":   nil,
		"app/base.Repo.shadow":  nil,
		"app/base.Repo.meta":    nil,
	} {
		if got := pySym(t, ff, name).PropStrings(facts.PropSuperCalls); !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s = %v, want %v", name, facts.PropSuperCalls, got, want)
		}
	}
}

// A class with several bases records them in declared order, resolved as its
// implements relations are, for the super() lookup; one with a single base does not.
func TestPyBaseOrderRecorded(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/mixins.py": `class Mixin:
    pass
`,
		"app/models.py": `from flask_appbuilder import Model

from app.mixins import Mixin


class Base:
    pass


class Multi(Mixin, Base, Model):
    pass


class Single(Base):
    pass
`,
	})
	want := []string{"app/mixins.Mixin", "app/models.Base", "Model"}
	if got := pySym(t, ff, "app/models.Multi").PropStrings(facts.PropBaseOrder); !reflect.DeepEqual(got, want) {
		t.Errorf("Multi %s = %v, want %v", facts.PropBaseOrder, got, want)
	}
	if _, ok := pySym(t, ff, "app/models.Single").Prop(facts.PropBaseOrder); ok {
		t.Errorf("Single has %s", facts.PropBaseOrder)
	}
}
