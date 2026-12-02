package pythonextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// The module a from-import names is not one of the names it binds.
func TestPyFromImportDoesNotBindItsModule(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "from pkg.cart import helper\n",
		"pkg/cart.py":     "def helper():\n    pass\n",
		"app/__init__.py": "",
		"app/use.py": `
from pkg.cart import helper

def unbound():
    pkg.cart.helper()
`})
	if rels := relsByKind(pySym(t, ff, "use.unbound"), facts.RelCalls); len(rels) != 0 {
		t.Errorf("unbound calls %v, want none: pkg is not imported", rels)
	}
	for _, f := range ff {
		for _, name := range stringSliceProp(f.Props, "reexports") {
			if name != "helper" {
				t.Errorf("%s re-exports %q", f.Name, name)
			}
		}
	}
}

func TestPyModuleImportedUnderItsFullName(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":  "",
		"pkg/cart/deep.py": "",
		"pkg/cart/__init__.py": `
class Cart:
    @classmethod
    def make(cls):
        return cls()

def helper():
    pass
`,
		"app/__init__.py": "",
		"app/use.py": `
import pkg.cart.deep

def function():
    pkg.cart.helper()

def method():
    pkg.cart.Cart.make()

def shadowed(pkg):
    pkg.cart.helper()
`})
	if !pyCallsTo(pySym(t, ff, "use.function"), "pkg/cart/__init__.helper") {
		t.Errorf("function = %v, want a call to the package's helper", pySym(t, ff, "use.function").Relations)
	}
	if !pyCallsTo(pySym(t, ff, "use.method"), "pkg/cart/__init__.Cart.make") {
		t.Errorf("method = %v, want a call to the package's Cart.make", pySym(t, ff, "use.method").Relations)
	}
	if rels := relsByKind(pySym(t, ff, "use.shadowed"), facts.RelCalls); len(rels) != 0 {
		t.Errorf("shadowed calls %v, want none", rels)
	}
}

// An import inside a function binds its name there only.
func TestPyFunctionImportStaysInItsFunction(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/a.py":        "def helper():\n    pass\n",
		"pkg/b.py":        "def helper():\n    pass\n\ndef only_b():\n    pass\n",
		"pkg/use.py": `
from pkg.a import helper

def local():
    from pkg.b import helper, only_b
    helper()
    only_b()

def module_level():
    helper()

def outer():
    def inner():
        from pkg.b import helper
        helper()
    helper()

def nested_reads_outer():
    from pkg.b import helper
    def inner():
        helper()

class Job:
    def lazy(self):
        from pkg.b import helper
        helper()

    def plain(self):
        helper()
`})
	calls := func(suffix string) []string { return relsByKind(pySym(t, ff, suffix), facts.RelCalls) }
	has := func(list []string, want string) bool {
		for _, s := range list {
			if s == want {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		sym        string
		want, deny string
	}{
		{"use.local", "pkg/b.helper", "pkg/a.helper"},
		{"use.module_level", "pkg/a.helper", "pkg/b.helper"},
		{"use.outer", "pkg/a.helper", ""},
		{"use.outer", "pkg/b.helper", ""},
		{"use.nested_reads_outer", "pkg/b.helper", "pkg/a.helper"},
		{"Job.lazy", "pkg/b.helper", "pkg/a.helper"},
		{"Job.plain", "pkg/a.helper", "pkg/b.helper"},
	} {
		got := calls(c.sym)
		if !has(got, c.want) || c.deny != "" && has(got, c.deny) {
			t.Errorf("%s calls %v, want %s and not %q", c.sym, got, c.want, c.deny)
		}
	}
}

// A name no scope binds is a module-level one a function installs. It resolves to what
// the functions import under it only when they agree, and never over a definition.
func TestPyNameInstalledByAFunctionImport(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/a.py":        "def lazy():\n    pass\n\ndef torn():\n    pass\n\ndef gate():\n    pass\n",
		"pkg/b.py":        "def torn():\n    pass\n",
		"pkg/use.py": `
def load():
    global lazy, torn
    from pkg.a import lazy, torn

def load_other():
    from pkg.b import torn

def gate():
    from pkg.a import gate
    return gate()

def installed():
    lazy()

def ambiguous():
    torn()

def own():
    gate()

def local(lazy):
    lazy()
`})
	for sym, want := range map[string]string{"use.installed": "pkg/a.lazy", "use.own": "pkg/use.gate", "use.ambiguous": "", "use.local": ""} {
		got := relsByKind(pySym(t, ff, sym), facts.RelCalls)
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || got[0] != want) {
			t.Errorf("%s calls %v, want %q", sym, got, want)
		}
	}
}

// `import pkg` and `from pkg.cart import x` make pkg.cart a name that can be written.
func TestPyModuleLoadedByAFromImport(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/cart.py":     "def helper():\n    pass\n\ndef other():\n    pass\n",
		"app/__init__.py": "",
		"app/use.py":      "import pkg\nfrom pkg.cart import other\n\ndef run():\n    pkg.cart.helper()\n",
	})
	if !pyCallsTo(pySym(t, ff, "use.run"), "pkg/cart.helper") {
		t.Errorf("run = %v, want a call to pkg/cart.helper", pySym(t, ff, "use.run").Relations)
	}
}

// A relative import of a name a package re-exports reaches the definition, through
// more than one package.
func TestPyRelativeImportFollowsReexports(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"top/__init__.py":       "",
		"top/a/__init__.py":     "from .sub import helper\n",
		"top/a/sub/__init__.py": "from .impl import helper\n",
		"top/a/sub/impl.py":     "def helper():\n    pass\n",
		"top/a/use.py":          "from .sub import helper\n\ndef one():\n    helper()\n\ndef looped(xs):\n    for x in xs:\n        helper()\n",
		"top/use.py":            "from .a import helper\n\ndef two():\n    helper()\n",
	})
	for _, sym := range []string{"use.one", "use.two"} {
		if !pyCallsTo(pySym(t, ff, sym), "top/a/sub/impl.helper") {
			t.Errorf("%s = %v, want a call to top/a/sub/impl.helper", sym, pySym(t, ff, sym).Relations)
		}
	}
	looped := pySym(t, ff, "use.looped")
	if list := stringSliceProp(looped.Props, "calls_in_loop"); len(list) != 1 || list[0] != "top/a/sub/impl.helper" {
		t.Errorf("looped calls_in_loop = %v", list)
	}
}

// A class imported lazily types what a method keeps in self, as it did when function
// imports were visible to the whole file.
func TestPyLazyImportTypesASelfAttribute(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/store.py":    "class Store:\n    def put(self):\n        pass\n",
		"pkg/use.py": `
def first():
    from pkg.store import Store
    Store()

class Job:
    def __init__(self):
        from pkg.store import Store
        self.store = Store()

    def run(self):
        self.store.put()
`})
	if !pyCallsTo(pySym(t, ff, "Job.run"), "pkg/store.Store.put") {
		t.Errorf("run = %v, want a call to pkg/store.Store.put", pySym(t, ff, "Job.run").Relations)
	}
}

// An annotation writes the module out as a call does, and a parameter of the same name
// as its first segment does not hide it.
func TestPyAnnotationNamesAModuleInFull(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":      "from pkg.core.cart import Cart\n",
		"pkg/core/__init__.py": "",
		"pkg/core/cart.py":     "class Cart:\n    pass\n",
		"app/__init__.py":      "",
		"app/use.py": `
import pkg.core.cart
from pkg import Cart

def plain(c: pkg.core.cart.Cart):
    pass

def quoted(c: "pkg.core.cart.Cart"):
    pass

def hidden(pkg: pkg.core.cart.Cart):
    pass
`})
	for _, fn := range []string{"use.plain", "use.quoted", "use.hidden"} {
		got := relsByKind(pySym(t, ff, fn), facts.RelNames)
		if len(got) != 1 || got[0] != "pkg/core/cart.Cart" {
			t.Errorf("%s names %v, want the class", fn, got)
		}
	}
}
