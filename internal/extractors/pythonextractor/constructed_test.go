package pythonextractor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const constructedCart = `
class Cart:
    def __init__(self):
        self.x = 1

    def clone(self):
        return Cart()

class NoInit:
    pass

class CartError(Exception):
    pass

def same_file():
    return Cart()
`

func pyFileRef(t *testing.T, ff []facts.Fact, file string) facts.Fact {
	t.Helper()
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == file {
			return f
		}
	}
	t.Fatalf("no file_ref for %s", file)
	return facts.Fact{}
}

func TestPyConstructionNamesTheClass(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":        "from .cart import Cart\n",
		"pkg/cart.py":            constructedCart,
		"pkg/nested/__init__.py": "from .impl import Deep\n",
		"pkg/nested/impl.py":     "class Deep:\n    pass\n",
		"other/__init__.py":      "",
		"other/cart.py":          "class Cart:\n    pass\n",
		"root.py":                "class Root:\n    pass\n\ndef make_root():\n    return Root()\n",
		"outside/__init__.py":    "",
		"outside/star.py":        "import pkg.cart\n\ndef dotted():\n    return pkg.cart.Cart()\n",
		"pkg/use.py": `
from pkg.cart import Cart, NoInit, CartError
from pkg.cart import Cart as C
from .cart import Cart as RelCart
from pkg import Cart as ReCart
from .nested import Deep
from other.cart import Cart as OtherCart

def from_import():
    return Cart()

def alias_import():
    return C()

def rel_import():
    return RelCart()

def reexport():
    return ReCart()

def rel_reexport():
    return Deep()

def other_same_name():
    return OtherCart()

def no_init():
    return NoInit()

def as_argument(xs):
    return list(map(Cart, xs))

def raised():
    raise CartError()

def local_import():
    from other.cart import Cart
    return Cart()

def after_local_import():
    return Cart()

def make(kind=NoInit()):
    return kind

class Holder:
    factory = C()

default = Cart()
table = {"no": NoInit}
`})
	for sym, want := range map[string]string{
		"pkg/cart.Cart.clone":    "pkg/cart.Cart",
		"cart.same_file":         "pkg/cart.Cart",
		"use.from_import":        "pkg/cart.Cart",
		"use.alias_import":       "pkg/cart.Cart",
		"use.rel_import":         "pkg/cart.Cart",
		"use.reexport":           "pkg/cart.Cart",
		"use.rel_reexport":       "pkg/nested/impl.Deep",
		"use.other_same_name":    "other/cart.Cart",
		"use.no_init":            "pkg/cart.NoInit",
		"use.as_argument":        "pkg/cart.Cart",
		"use.raised":             "pkg/cart.CartError",
		"use.local_import":       "other/cart.Cart",
		"use.after_local_import": "pkg/cart.Cart",
		"use.make":               "pkg/cart.NoInit",
		"use.Holder":             "pkg/cart.Cart",
		"root.make_root":         "root.Root",
	} {
		got := relsByKind(pySym(t, ff, sym), facts.RelInstantiates)
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s instantiates %q, want only %s", sym, got, want)
		}
	}
	if !pyCallsTo(pySym(t, ff, "star.dotted"), "pkg/cart.Cart") {
		t.Errorf("dotted = %v, want a call to pkg/cart.Cart", pySym(t, ff, "star.dotted").Relations)
	}
	ref := pyFileRef(t, ff, "pkg/use.py")
	if !ref.HasRelation(facts.RelCalls, "pkg/cart.Cart") {
		t.Errorf("module level = %v, want a call to pkg/cart.Cart", ref.Relations)
	}
	if !ref.HasRelation(facts.RelInstantiates, "pkg/cart.NoInit") {
		t.Errorf("module level = %v, want pkg/cart.NoInit as a table value", ref.Relations)
	}
}

// A parameter or a local hides the class, called or passed as a value.
func TestPyConstructionOfAShadowedNameHasNoEdge(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/cart.py":     constructedCart,
		"pkg/use.py": `
from pkg.cart import Cart

def called(Cart):
    return Cart()

def passed(Cart, xs):
    return list(map(Cart, xs))

def assigned(pick):
    Cart = pick()
    return Cart()
`})
	for _, sym := range []string{"use.called", "use.passed", "use.assigned"} {
		if got := relsByKind(pySym(t, ff, sym), facts.RelInstantiates); len(got) != 0 {
			t.Errorf("%s instantiates %q, want nothing", sym, got)
		}
	}
}

// A name nothing binds is not guessed from its short name, and a class from outside the
// repository keeps the bare edge it had, under the name it is written with.
func TestPyConstructionThatResolvesToNothingStaysBare(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/cart.py":     constructedCart,
		"pkg/use.py": `
from pkg.cart import *
from pathlib import Path
from vendored.paths import Other as Alias
from pkg.cart import Missing

def star():
    return Cart()

def undeclared():
    return NoInit()

def third_party():
    return Path("x")

def aliased():
    return Alias()

def missing():
    return Missing()

at_import = Path("y")
limits = LIMIT
`})
	for sym, want := range map[string]string{
		"use.star": "Cart", "use.undeclared": "NoInit", "use.third_party": "Path", "use.aliased": "Alias", "use.missing": "Missing",
	} {
		got := relsByKind(pySym(t, ff, sym), facts.RelInstantiates)
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s instantiates %q, want the bare %s", sym, got, want)
		}
	}
	if ref := pyFileRef(t, ff, "pkg/use.py"); !ref.HasRelation(facts.RelCalls, "Path") {
		t.Errorf("module level = %v, want the bare Path", ref.Relations)
	}
	for _, f := range ff {
		for _, r := range f.Relations {
			if strings.Contains(r.Target, pyConstructedMark) {
				t.Errorf("%s keeps an unresolved target %q", f.Name, r.Target)
			}
		}
	}
}

// A test that constructs a class references it; one it cannot resolve is dropped.
func TestPyTestReferenceToAConstructedClass(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"pkg/__init__.py":    "",
		"pkg/cart.py":        constructedCart,
		"tests/test_cart.py": "from pathlib import Path\nfrom pkg.cart import Cart as C\n\ndef test_cart():\n    C()\n    Path('x')\n    Undeclared()\n",
	} {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"tests/test_cart.py"}, []string{"pkg/__init__.py", "pkg/cart.py"})
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, f := range ff {
		for _, r := range f.Relations {
			targets = append(targets, r.Target)
		}
	}
	if !slices.Equal(targets, []string{"pkg/cart.Cart"}) {
		t.Errorf("test references %q, want only pkg/cart.Cart", targets)
	}
}

// A path in a string is a reference where it leads to a symbol itself, and is not
// followed through re-exports: a span named like one is no call.
func TestPyLiteralPathIsNotFollowedThroughReexports(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":        "from pkg.api import improve\n",
		"pkg/api/__init__.py":    "from .v1 import improve\n",
		"pkg/api/v1/__init__.py": "from .run import improve\n",
		"pkg/api/v1/run.py": `
def improve():
    pass

def span():
    start("pkg.api.improve")

def direct():
    start("pkg.api.v1.run.improve")

def both():
    start("pkg.api.v1.run.improve")
    improve()
`})
	for fn, want := range map[string]bool{"run.span": false, "run.direct": true, "run.both": true} {
		if got := pyCallsTo(pySym(t, ff, fn), "pkg/api/v1/run.improve"); got != want {
			t.Errorf("%s calls improve = %v, want %v (%v)", fn, got, want, pySym(t, ff, fn).Relations)
		}
	}
	for _, f := range ff {
		for _, r := range f.Relations {
			if strings.Contains(r.Target, pyLiteralMark) {
				t.Errorf("%s keeps the mark in %q", f.Name, r.Target)
			}
		}
	}
}

// A package that re-exports a class from a submodule of the same name hands out the
// class: once `from .Entry import Entry` has run, `pkg.models.Entry` is the class.
func TestPyClassInASameNamedSubmodule(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":          "",
		"pkg/models/__init__.py":   "from .Entry import Entry\nfrom .helper import helper\n",
		"pkg/models/Entry.py":      "class Entry:\n    pass\n",
		"pkg/models/helper.py":     "def helper():\n    pass\n",
		"pkg/models/Unexported.py": "class Unexported:\n    pass\n",
		"pkg/use.py": `
from .models import Entry, helper
from pkg.models import Entry as AbsEntry
from .models import Unexported

def relative():
    return Entry()

def absolute():
    return AbsEntry()

def as_value(xs):
    return list(map(Entry, xs))

def plain_call():
    helper()

def not_reexported():
    return Unexported()
`})
	for sym, want := range map[string]string{
		"use.relative": "pkg/models/Entry.Entry",
		"use.absolute": "pkg/models/Entry.Entry",
		"use.as_value": "pkg/models/Entry.Entry",
	} {
		got := relsByKind(pySym(t, ff, sym), facts.RelInstantiates)
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s instantiates %q, want only %s", sym, got, want)
		}
	}
	if !pyCallsTo(pySym(t, ff, "use.plain_call"), "pkg/models/helper.helper") {
		t.Errorf("plain_call = %v, want a call to pkg/models/helper.helper", pySym(t, ff, "use.plain_call").Relations)
	}
	// The package does not re-export it, so the name is the submodule, not the class.
	if got := relsByKind(pySym(t, ff, "use.not_reexported"), facts.RelInstantiates); len(got) != 1 || got[0] != "Unexported" {
		t.Errorf("not_reexported instantiates %q, want only the bare name", got)
	}
}

// A name an ordinary module imports at module level is that module's attribute, so
// importing it from there is the definition, through any number of modules. A name
// the module imports only inside a function, or only for the type checker, is not.
func TestPyNameReexportedByAnOrdinaryModule(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/turn.py":     "class Turn:\n    pass\n\ndef prepare():\n    pass\n",
		"pkg/manager.py":  "from pkg.turn import Turn, prepare\nfrom .turn import Turn as Renamed\n",
		"pkg/facade.py":   "from pkg.manager import Turn\n",
		"pkg/lazy.py":     "def load():\n    from pkg.turn import Turn\n    return Turn\n",
		"pkg/typed.py":    "from typing import TYPE_CHECKING\nif TYPE_CHECKING:\n    from pkg.turn import Turn\n",
		"pkg/a.py":        "from pkg.b import Loop\n",
		"pkg/b.py":        "from pkg.a import Loop\n",
		"pkg/use.py": `
from pkg.manager import Turn, prepare, Renamed
from pkg.facade import Turn as Far
from pkg.lazy import Turn as Lazy
from pkg.typed import Turn as Typed
from pkg.a import Loop

def module_level():
    return Turn()

def local_alias():
    from pkg.manager import Turn as T
    return T()

def renamed():
    return Renamed()

def chain():
    return Far()

def plain_call():
    prepare()

def from_function():
    return Lazy()

def type_checking():
    return Typed()

def cycle():
    return Loop()
`})
	for sym, want := range map[string]string{
		"use.module_level":  "pkg/turn.Turn",
		"use.local_alias":   "pkg/turn.Turn",
		"use.renamed":       "pkg/turn.Turn",
		"use.chain":         "pkg/turn.Turn",
		"use.from_function": "Lazy",
		"use.type_checking": "Typed",
		"use.cycle":         "Loop",
	} {
		got := relsByKind(pySym(t, ff, sym), facts.RelInstantiates)
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s instantiates %q, want only %s", sym, got, want)
		}
	}
	if !pyCallsTo(pySym(t, ff, "use.plain_call"), "pkg/turn.prepare") {
		t.Errorf("plain_call = %v, want a call to pkg/turn.prepare", pySym(t, ff, "use.plain_call").Relations)
	}
}

// A base class imported through a re-export is the class it re-exports, as a
// constructed one is.
func TestPyBaseClassThroughAReexport(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":        "",
		"pkg/base.py":            "class Base:\n    pass\n",
		"pkg/turn.py":            "class Turn:\n    pass\n",
		"pkg/manager.py":         "from pkg.turn import Turn\n",
		"pkg/models/__init__.py": "from .Entry import Entry\nfrom pkg.base import Base\n",
		"pkg/models/Entry.py":    "class Entry:\n    pass\n",
		"other/__init__.py":      "",
		"other/names.py":         "class Base:\n    pass\n\nclass Entry:\n    pass\n\nclass Turn:\n    pass\n",
		"pkg/base_use.py":        "from .models import Base\n\nclass FromPackage(Base):\n    pass\n",
		"pkg/use.py": `
from .models import Entry
from pkg.manager import Turn

class SameNamedSubmodule(Entry):
    pass

class FromModule(Turn):
    pass
`})
	for sym, want := range map[string]string{
		"base_use.FromPackage":   "pkg/base.Base",
		"use.SameNamedSubmodule": "pkg/models/Entry.Entry",
		"use.FromModule":         "pkg/turn.Turn",
	} {
		got := relsByKind(pySym(t, ff, sym), facts.RelImplements)
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s implements %q, want only %s", sym, got, want)
		}
	}
}
