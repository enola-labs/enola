package pythonextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A classmethod or staticmethod called through its class in the module that
// declares the class is called, as it is from a module that imports the class. A
// local of the same name hides the class.
func TestPyCallThroughSameModuleClass(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/same.py": `class K:
    @classmethod
    def make(cls):
        return cls()

    def run(self):
        return 1


class Plain:
    def go(self):
        return 2

    @staticmethod
    def st():
        return 3


class config:
    @classmethod
    def _update(cls, v):
        return v

    @classmethod
    def set_value(cls, v):
        return config._update(v)


def same_k():
    x = K.make()
    return x.run()


def same_static():
    return Plain.st()


def same_ctor():
    return Plain().go()


def shadowed(K):
    return K.make()


def rebound():
    Plain = object()
    return Plain.st()
`,
		"app/other.py": `from app.same import K


def imported():
    return K.make()
`,
	})
	calls := func(name string) []string {
		var out []string
		for _, r := range pySym(t, ff, name).Relations {
			if r.Kind == facts.RelCalls {
				out = append(out, r.Target)
			}
		}
		slices.Sort(out)
		return out
	}
	for name, want := range map[string][]string{
		"same.same_k":           {"app/same.K.make", "app/same.K.run"},
		"same.same_static":      {"app/same.Plain.st"},
		"same.same_ctor":        {"app/same.Plain.go"},
		"same.config.set_value": {"app/same.config._update"},
		"same.shadowed":         nil,
		"same.rebound":          nil,
		"other.imported":        {"app/same.K.make"},
	} {
		if got := calls(name); !slices.Equal(got, want) {
			t.Errorf("%s calls %v, want %v", name, got, want)
		}
	}
}
