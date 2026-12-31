package pythonextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestExtract_ACallThroughAClassAliasReachesTheClass(t *testing.T) {
	got := extractTree(t, map[string]string{
		"money/errors.py": "from otherlib import Alien\n\n\nclass MoneyError(Exception):\n    @classmethod\n    def make(cls):\n        return cls()\n\n\n" +
			"LocalError = MoneyError\nAlienError = Alien\n\n\ndef here():\n    raise LocalError()\n",
		"money/__init__.py": "from .errors import LocalError, MoneyError\n\nOldError = MoneyError\n",
		"money/wrap.py":     "from .errors import MoneyError\n\nWrapped = MoneyError\n",
		"money/pay.py": "from money import OldError\nfrom money.errors import AlienError\nfrom money.wrap import Wrapped\nfrom money import LocalError\n\n\n" +
			"class SubError(OldError):\n    pass\n\n\ndef pay():\n    raise OldError()\n\n\ndef made():\n    return OldError.make()\n\n\n" +
			"def wrapped():\n    raise Wrapped()\n\n\ndef handed_on():\n    raise LocalError()\n\n\ndef alien():\n    raise AlienError()\n\n\ndef hidden(OldError):\n    raise OldError()\n",
		"money/rel.py": "from . import OldError\n\n\ndef rel():\n    raise OldError()\n",
	})
	const class = "money/errors.MoneyError"
	for name, rel := range map[string]string{
		"money/errors.here": facts.RelInstantiates, "money/pay.pay": facts.RelInstantiates, "money/pay.wrapped": facts.RelInstantiates,
		"money/pay.handed_on": facts.RelInstantiates, "money/rel.rel": facts.RelInstantiates, "money/pay.SubError": facts.RelImplements,
	} {
		if f := got["symbol "+name]; !hasRel(f, rel, class) {
			t.Errorf("%s: %v, want %s %s", name, f.Relations, rel, class)
		}
	}
	if f := got["symbol money/pay.made"]; !hasRel(f, facts.RelCalls, class+".make") {
		t.Errorf("made: %v, want calls %s.make", f.Relations, class)
	}
	for _, name := range []string{"money/pay.alien", "money/pay.hidden"} {
		for _, r := range got["symbol "+name].Relations {
			if strings.HasPrefix(r.Target, class) {
				t.Errorf("%s links the class: %v", name, r)
			}
		}
	}
}
