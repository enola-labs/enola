package pythonextractor

import (
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// What code imports from outside its repository is listed with the relation it would
// have, the name a class's relation keeps after it. The standard library, pytest, the
// repository's own code and a name nothing imports are not.
func TestPyOutsideRefs(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"src/shop/__init__.py": "",
		"src/shop/local.py":    "def helper():\n    return 1\n",
		"src/shop/pay.py": `import json

import pytest

import money.fees
from money import round_up as nearest
from money.amounts import Currency, Receipt
from shop.local import helper


def call(x):
    return nearest(x), money.fees.add(x)


def build(lines):
    r = Receipt(lines)
    return r.total(Currency.EUR)


def own(x):
    json.dumps(x)
    pytest.skip("no")
    return helper(), unknown(x)


class ShopReceipt(Receipt):
    pass
`,
	})
	for name, want := range map[string][]string{
		"shop/pay.call":        {"calls money.fees.add", "calls money.round_up"},
		"shop/pay.build":       {"calls money.amounts.Currency.EUR", "calls money.amounts.Receipt.total", "instantiates money.amounts.Receipt Receipt"},
		"shop/pay.own":         nil,
		"shop/pay.ShopReceipt": {"implements money.amounts.Receipt Receipt"},
	} {
		if got := pySym(t, ff, name).PropStrings(facts.PropOutsideRefs); !reflect.DeepEqual(got, want) {
			t.Errorf("%s outside_refs = %q, want %q", name, got, want)
		}
	}
}

// The package a project installs is named on its module: in the project's directory or
// its src, not inside another package, and not one a repository keeps for itself.
func TestPyImportPackage(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pyproject.toml":            "",
		"src/shop/__init__.py":      "",
		"src/shop/sub/__init__.py":  "",
		"flat/__init__.py":          "",
		"tests/__init__.py":         "",
		"notes/deep/in/__init__.py": "",
		"scripts/run.py":            "x = 1\n",
		"libs/a/pyproject.toml":     "",
		"libs/a/src/a/__init__.py":  "",
	})
	got := map[string]string{}
	for _, f := range ff {
		if n := f.PropString(facts.PropImportPackage); n != "" {
			got[f.Name] = n
		}
	}
	if want := map[string]string{"src/shop": "shop", "flat": "flat", "libs/a/src/a": "a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("import packages = %v, want %v", got, want)
	}
}

// A test file that calls only another repository's code still has its fact, for the
// binder to link.
func TestExtractTestRefs_KeepsATestOfAnotherRepository(t *testing.T) {
	repo := t.TempDir()
	writePy(t, repo, "pkg/service.py", "def run():\n    return 1\n")
	writePy(t, repo, "tests/test_money.py", "from money import Receipt, round_up\n\n\ndef test_it():\n    assert round_up(Receipt())\n")
	ff := testRefs(t, repo, []string{"tests/test_money.py"}, []string{"pkg/service.py"})
	if len(ff) != 1 || !reflect.DeepEqual(ff[0].PropStrings(facts.PropOutsideRefs), []string{"calls money.Receipt", "calls money.round_up"}) || len(ff[0].Relations) != 0 {
		t.Errorf("test refs = %+v, want one without relations listing both, no name kept", ff)
	}
}

// A module's fact lists its class aliases, of its own classes and imported ones, and of
// an `if TYPE_CHECKING:` block. A name bound twice, a function's, a constant and a dotted
// class are none.
func TestPyClassAliasesOfAModule(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"money/__init__.py": "from typing import TYPE_CHECKING\n\nif TYPE_CHECKING:\n    from .errors import MoneyError\n\n    OldError = MoneyError\n",
		"money/errors.py": `import other
from .base import Base


class MoneyError(Base):
    pass


Own = MoneyError
Imported = Base
Twice = MoneyError
Twice = Base
Dotted = other.Thing
LIMIT = 3


def f():
    Local = MoneyError
    return Local
`,
		"money/base.py": "class Base:\n    pass\n",
	})
	for _, f := range ff {
		if f.Kind != facts.KindModule {
			continue
		}
		want := map[string]string{"__init__.OldError": "MoneyError", "errors.Own": "MoneyError", "errors.Imported": "Base"}
		if got := f.PropAny(facts.PropClassAliases); !reflect.DeepEqual(got, want) {
			t.Errorf("%s class_aliases = %v, want %v", f.Name, got, want)
		}
	}
}
