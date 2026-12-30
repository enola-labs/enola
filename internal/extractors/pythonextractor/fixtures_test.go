package pythonextractor

import (
	"reflect"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func injected(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelInjects {
			out = append(out, r.Target)
		}
	}
	return out
}

// A test or fixture injects the fixtures it takes, from where pytest finds them: its
// class, its file, then the conftest.py nearest to it.
func TestPyFixtures(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"conftest.py":        "import pytest\n\n\n@pytest.fixture\ndef db():\n    return 1\n\n\n@pytest.fixture\ndef clock():\n    return 1\n",
		"checks/conftest.py": "import pytest\n\n\n@pytest.fixture\ndef db(db):\n    return db\n",
		"other/conftest.py":  "import pytest\n\n\n@pytest.fixture\ndef far():\n    return 1\n",
		"src/shop/plain.py":  "def handler(db):\n    return db\n",
		"checks/test_till.py": `import pytest


@pytest.fixture
def closed(clock):
    return clock


@pytest.fixture(name="till")
def make_till():
    return 1


@pytest.fixture
async def later():
    return 1


def test_own(closed, db: int, later):
    pass


def test_renamed(till, make_till):
    pass


def test_none(tmp_path, far, closed=None):
    pass


@pytest.mark.usefixtures("closed", "clock")
def test_marked():
    pass


@pytest.mark.parametrize("closed, n", [(1, 2)])
def test_given(closed, n, db):
    pass


@pytest.mark.parametrize("closed", [1], indirect=True)
def test_indirect(closed):
    pass


class TestTill:
    @pytest.fixture
    def closed(self):
        return 2

    def test_inner(self, closed, clock):
        pass


def helper(closed):
    pass
`,
	})
	for name, want := range map[string][]string{
		"checks/conftest.db":                   {"conftest.db"},
		"checks/test_till.closed":              {"conftest.clock"},
		"checks/test_till.test_own":            {"checks/test_till.closed", "checks/conftest.db", "checks/test_till.later"},
		"checks/test_till.test_renamed":        {"checks/test_till.make_till"},
		"checks/test_till.test_none":           nil,
		"checks/test_till.test_marked":         {"checks/test_till.closed", "conftest.clock"},
		"checks/test_till.test_given":          {"checks/conftest.db"},
		"checks/test_till.test_indirect":       {"checks/test_till.closed"},
		"checks/test_till.TestTill.test_inner": {"checks/test_till.TestTill.closed", "conftest.clock"},
		"checks/test_till.helper":              nil,
		"src/shop/plain.handler":               nil,
	} {
		f := pySym(t, ff, name)
		if got := injected(f); !reflect.DeepEqual(got, want) {
			t.Errorf("%s injects %v, want %v", name, got, want)
		}
		for _, p := range []string{propFixtureName, propFixtureWants} {
			if _, left := f.Prop(p); left {
				t.Errorf("%s keeps the working prop %s", name, p)
			}
		}
	}
}

// What patch or monkeypatch replaces by its path is named. Another call given such a
// path (importlib-style loaders) keeps its call.
func TestPyPatchedPathsAreNamed(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"shop/__init__.py": "",
		"shop/till.py":     "def close():\n    return 1\n",
		"shop/use.py": `from unittest import mock
from unittest.mock import patch


@patch("shop.till.close")
def decorated(m):
    pass


def with_block():
    with mock.patch("shop.till.close"):
        pass


def setattr_(monkeypatch):
    monkeypatch.setattr("shop.till.close", None)


def loaded(load):
    load("shop.till.close")
`,
	})
	for name, want := range map[string]string{
		"shop/use.with_block": facts.RelNames,
		"shop/use.setattr_":   facts.RelNames,
		"shop/use.loaded":     facts.RelCalls,
	} {
		f := pySym(t, ff, name)
		if !f.HasRelation(want, "shop/till.close") {
			t.Errorf("%s relations = %+v, want %s shop/till.close", name, f.Relations, want)
		}
		if other := map[string]string{facts.RelNames: facts.RelCalls, facts.RelCalls: facts.RelNames}[want]; f.HasRelation(other, "shop/till.close") {
			t.Errorf("%s also %s shop/till.close", name, other)
		}
	}
	for _, f := range ff {
		if f.HasRelation(facts.RelCalls, "shop/till.close") && f.Name != "shop/use.loaded" {
			t.Errorf("%s %s calls the patched function", f.Kind, f.Name)
		}
	}
}

// A contract's handler module may only import the class. One imported inside a function
// is no name of the module,
// and one the module assigns too may not be the imported one.
func TestContractHandlerImportedByItsModule(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"src/shop/__init__.py": "",
		"src/shop/pay.py":      "class Pay:\n    pass\n",
		"src/shop/front.py":    "from .pay import Pay as Till\n",
		"src/shop/outer.py":    "from shop.front import Till\n",
		"src/shop/hidden.py":   "def f():\n    from .pay import Pay\n    return Pay\n",
		"a/contract.yaml":      "name: a\nnode_type: EFFECT\nhandler: {module: shop.front, class: Till}\n",
		"b/contract.yaml":      "name: b\nnode_type: EFFECT\nhandler: {module: shop.outer, class: Till}\n",
		"src/shop/both.py":     "from .pay import Pay\n\nPay = None\n",
		"d/contract.yaml":      "name: d\nnode_type: EFFECT\nhandler: {module: shop.both, class: Pay}\n",
		"c/contract.yaml":      "name: c\nnode_type: EFFECT\nhandler: {module: shop.hidden, class: Pay}\n",
	})
	got := map[string][]string{}
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.PropString("contract_name") != "" {
			got[f.Name] = callTargets(f)
		}
	}
	want := map[string][]string{"a/contract.yaml": {"src/shop/pay.Pay"}, "b/contract.yaml": {"src/shop/pay.Pay"}, "c/contract.yaml": nil, "d/contract.yaml": nil}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("contract calls = %v, want %v", got, want)
	}
}
