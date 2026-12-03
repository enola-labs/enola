package pythonextractor

import (
	"context"
	"os"
	"path/filepath"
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

// A test file and a notebook resolve against the symbols the production pass
// emitted: `app.add()` follows both re-exports to the function, and a method or an
// attribute read through a class re-exported beside its same-named module is the
// class's.
func TestPyTestAndNotebookReferencesResolveAgainstProductionSymbols(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prod := map[string]string{
		"app/__init__.py":         "from .api.add import add\n",
		"app/api/__init__.py":     "",
		"app/api/add/__init__.py": "from .add import add\n",
		"app/api/add/add.py":      "def add(data):\n    return data\n",
		"app/models/__init__.py":  "from .User import User\n",
		"app/models/User.py":      "class User:\n    id = 1\n\n    def rename(self, name):\n        return name\n",
		"notes/report.ipynb":      `{"cells": [{"cell_type": "code", "source": "import app\nfrom app.models import User\napp.add(1)\nprint(User.id)\n"}], "metadata": {}, "nbformat": 4, "nbformat_minor": 5}`,
	}
	var files []string
	for name, src := range prod {
		write(name, src)
		files = append(files, name)
	}
	slices.Sort(files)
	write("tests/test_use.py", "import app\nfrom app.models import User\n\ndef test_add():\n    assert app.add(1) == 1\n    user = User()\n    user.rename('x')\n    assert User.id\n")

	ff, err := New().ExtractWithTests(context.Background(), dir, files, []string{"tests/test_use.py"})
	if err != nil {
		t.Fatal(err)
	}
	targets := func(kind, file string) []string {
		for _, f := range ff {
			if f.Kind == kind && f.File == file {
				return relsByKind(f, facts.RelCalls)
			}
		}
		t.Fatalf("no %s fact for %s", kind, file)
		return nil
	}
	got := targets(facts.KindTestRef, "tests/test_use.py")
	for _, want := range []string{"app/api/add/add.add", "app/models/User.User.rename", "app/models/User.User"} {
		if !slices.Contains(got, want) {
			t.Errorf("test calls %q, want %s", got, want)
		}
	}
	got = targets(facts.KindFileRef, "notes/report.ipynb")
	for _, want := range []string{"app/api/add/add.add", "app/models/User.User"} {
		if !slices.Contains(got, want) {
			t.Errorf("notebook calls %q, want %s", got, want)
		}
	}
}
