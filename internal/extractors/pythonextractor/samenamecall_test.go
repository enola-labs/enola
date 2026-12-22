package pythonextractor

import (
	"slices"
	"testing"
)

// A method body does not see its class's scope: a bare `refresh(token)` inside
// TokenView.refresh is the function the module binds (an import, a module def, a
// method-local import), not the method. The method is reached as `self.refresh()` or
// `cls.refresh()`. The class body itself does see the class's names.
func TestPyBareCallInSameNamedMethod(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/helpers.py": `def refresh(token):
    return token


def lazy(x):
    return x
`,
		"pkg/view.py": `from .helpers import refresh


def local(x):
    return x


def outer(x):
    return local(x)


class TokenView:
    def refresh(self, token):
        return refresh(token)

    def local(self, x):
        return local(x)

    def lazy(self, x):
        from .helpers import lazy

        return lazy(x)

    def again(self, token):
        return self.refresh(token)

    @classmethod
    def again_cls(cls, token):
        return cls.refresh(token)

    def orphan(self):
        return orphan()

    def nested(self, x):
        def inner():
            return local(x)

        return inner()


class Guarded:
    def _check(f):
        return f

    value = _check(len)
`,
	})
	cases := []struct {
		sym, want, not string
	}{
		{"pkg/view.TokenView.refresh", "pkg/helpers.refresh", "pkg/view.TokenView.refresh"},
		{"pkg/view.TokenView.local", "pkg/view.local", "pkg/view.TokenView.local"},
		{"pkg/view.TokenView.lazy", "pkg/helpers.lazy", "pkg/view.TokenView.lazy"},
		{"pkg/view.TokenView.nested", "pkg/view.local", "pkg/view.TokenView.local"},
		// Controls: a recursive call through self or cls keeps binding to the method,
		// and a bare call in a module-level function is unchanged.
		{"pkg/view.TokenView.again", "pkg/view.TokenView.refresh", ""},
		{"pkg/view.TokenView.again_cls", "pkg/view.TokenView.refresh", ""},
		{"pkg/view.outer", "pkg/view.local", ""},
		// The class body is class scope: a bare name there is the class's member.
		{"pkg/view.Guarded", "pkg/view.Guarded._check", ""},
	}
	for _, c := range cases {
		got := callTargets(pySym(t, ff, c.sym))
		if !slices.Contains(got, c.want) {
			t.Errorf("%s calls %v, want %s", c.sym, got, c.want)
		}
		if c.not != "" && slices.Contains(got, c.not) {
			t.Errorf("%s calls %v, must not call %s", c.sym, got, c.not)
		}
	}
	// A bare name only the class declares is unbound in a method (a NameError at
	// run time), not the method.
	if got := callTargets(pySym(t, ff, "pkg/view.TokenView.orphan")); len(got) != 0 {
		t.Errorf("TokenView.orphan calls %v, want none", got)
	}
	// A delegating method is not recursive.
	if pySym(t, ff, "pkg/view.TokenView.refresh").Props["recursive_self"] == true {
		t.Errorf("TokenView.refresh is flagged recursive_self; refresh(token) is the import")
	}
}
