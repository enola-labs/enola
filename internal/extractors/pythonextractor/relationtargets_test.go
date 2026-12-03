package pythonextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A package that re-exports a class from a submodule of the same name binds the
// name to the class, so a method call on an instance and an attribute read through
// the class are the class's, not the submodule's. An attribute the class body
// assigns, which has no symbol, links to the class.
func TestPyMembersOfAClassInASameNamedSubmodule(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py":        "",
		"app/models/__init__.py": "from .User import User\nfrom .account import Account\nfrom . import Plain\n",
		"app/models/User.py":     "class User:\n    id = 1\n    name: str = 'x'\n\n    def rename(self, name):\n        return name\n",
		"app/models/account.py":  "class Account:\n    id = 1\n\n    def close(self):\n        pass\n",
		"app/models/Plain.py":    "VALUE = 1\n\ndef helper():\n    pass\n",
		"app/use.py": `
from app.models import User, Account
import app.models.Plain

def same_named():
    user = User()
    user.rename("x")
    print(User.id, User.name)

def renamed():
    acct = Account()
    acct.close()
    print(Account.id)

def module_handed_on():
    app.models.Plain.helper()
`})
	calls := func(sym string) []string { return relsByKind(pySym(t, ff, sym), facts.RelCalls) }
	for sym, want := range map[string][]string{
		"use.same_named": {"app/models/User.User", "app/models/User.User.rename"},
		"use.renamed":    {"app/models/account.Account", "app/models/account.Account.close"},
	} {
		got := calls(sym)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s calls %q, want %q", sym, got, want)
		}
	}
	// `from . import Plain` hands on the submodule, which stays the module.
	if got := calls("use.module_handed_on"); !slices.Contains(got, "app/models/Plain.helper") {
		t.Errorf("module_handed_on calls %q, want app/models/Plain.helper", got)
	}
	for _, f := range ff {
		if f.PropAny(propClassAttrs) != nil {
			t.Errorf("%s keeps the working prop %s", f.Name, propClassAttrs)
		}
	}
}

// A member a class inherits is left as written, for the inherited-calls binder: only
// what the class body itself assigns links to the class.
func TestPyInheritedAttributeIsNotTheSubclass(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/models.py":   "class Base:\n    query = None\n\nclass User(Base):\n    id = 1\n",
		"app/use.py":      "from app.models import User\n\ndef run():\n    print(User.query, User.id)\n",
	})
	got := relsByKind(pySym(t, ff, "use.run"), facts.RelCalls)
	if len(got) != 2 || !slices.Contains(got, "app/models.User") {
		t.Errorf("run calls %q, want the class for User.id and User.query left to the binder", got)
	}
}
