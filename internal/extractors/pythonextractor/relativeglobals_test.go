package pythonextractor

import (
	"slices"
	"strings"
	"testing"
)

const relativeGlobalsBase = `import requests


class Shared:
    def shared(self):
        return 1


class Repo(Shared):
    LIMIT = 5

    def get_one(self):
        return 2

    def pull(self):
        return requests.get("https://example.com")


class Other:
    def get_one(self):
        return 3


def make(flag):
    return Repo() if flag else Other()


repo = Repo()
typed: Repo = make(True)
CONFIG = Repo()
factory = make(True)
rebound = Repo()
rebound = Other()
http: requests.Session = requests.Session()
`

const relativeGlobalsUse = `from BASE import repo, typed, CONFIG, factory, rebound, http
from BASE import repo as aliased
from PKG import pkrepo
from SVC import shared


def direct():
    return repo.get_one()


def alias():
    return aliased.get_one()


def annotated():
    return typed.get_one()


def constant():
    return CONFIG.get_one()


def package_name():
    return pkrepo.get_one()


def reexported():
    return shared.get_one()


def local_import():
    from BASE import repo as mine
    return mine.get_one()


def local_import_or_none():
    try:
        from BASE import repo as maybe
    except ImportError:
        maybe = None
    return maybe.get_one()


def loop(ids):
    for i in ids:
        repo.pull()


def library():
    return http.get("https://example.com")


def from_factory():
    return factory.get_one()


def two_types():
    return rebound.get_one()


def inherited():
    return repo.shared()


def inherited_loop(ids):
    for i in ids:
        repo.shared()


def missing():
    return repo.nothing()


def value_read():
    return print(repo.LIMIT)


class View:
    def repo(self):
        return repo.get_one()


class Checked:
    def direct(self):
        return direct()


def param_hides(repo):
    return repo.get_one()


def local_hides(items):
    repo = items[0]
    return repo.get_one()


def loop_hides(items):
    for repo in items:
        repo.get_one()


def comprehension_hides(items):
    return [repo.get_one() for repo in items]


def lambda_hides(items):
    return sorted(items, key=lambda repo: repo.get_one())


def closure_hides(repo):
    def inner():
        return repo.get_one()
    return inner


def handed_on(holder):
    repo = holder.meta.repo
    return repo.get_one()


def by_getattr(holder):
    repo = getattr(holder, "repo")
    return repo.get_one()


def given(repo):
    return repo.get_one()


def gives():
    return given(repo)


def given_another(repo):
    return repo.get_one()


def gives_another(items):
    repo = items[0]
    return given_another(repo)


def gives_each(items):
    return [given_another(repo) for repo in items]


class Defaults:
    def limit(self, repo=None, first=repo.get_one()):
        return first
`

// A call on an instance another module creates binds the same way whether that module
// is imported by its full path or relative to the caller's package.
func TestCallOnModuleGlobalImportedRelatively(t *testing.T) {
	use := func(base, pkg, svc string) string {
		return strings.NewReplacer("BASE", base, "PKG", pkg, "SVC", svc).Replace(relativeGlobalsUse)
	}
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py":          "",
		"app/pk/__init__.py":       "from app.svc.base import Repo\n\npkrepo = Repo()\n",
		"app/svc/__init__.py":      "from .shared_mod import shared\n",
		"app/svc/shared_mod.py":    "from .base import Repo\n\nshared = Repo()\n",
		"app/svc/base.py":          relativeGlobalsBase,
		"app/svc/absolute.py":      use("app.svc.base", "app.pk", "app.svc"),
		"app/svc/relative.py":      use(".base", "..pk", "."),
		"app/svc/deep/__init__.py": "",
		"app/svc/deep/up.py":       use("..base", "...pk", ".."),
	})
	const getOne = "app/svc/base.Repo.get_one"
	for _, mod := range []string{"app/svc/absolute", "app/svc/relative", "app/svc/deep/up"} {
		for _, name := range []string{"direct", "alias", "annotated", "constant", "package_name", "reexported", "local_import", "local_import_or_none", "handed_on", "by_getattr", "given", "Defaults"} {
			if f := pySym(t, ff, mod+"."+name); !slices.Equal(pyCallTargets(f), []string{getOne}) {
				t.Errorf("%s must call %s only; calls: %v", f.Name, getOne, pyCallTargets(f))
			}
		}
		unbound := []string{"from_factory", "two_types", "missing", "value_read",
			"param_hides", "local_hides", "loop_hides", "comprehension_hides", "lambda_hides", "closure_hides", "given_another"}
		for _, name := range unbound {
			f := pySym(t, ff, mod+"."+name)
			if slices.ContainsFunc(pyCallTargets(f), func(c string) bool {
				return strings.Contains(c, ".Repo.") || strings.Contains(c, ".Other.")
			}) {
				t.Errorf("%s must bind no method; calls: %v", f.Name, pyCallTargets(f))
			}
		}
		// An inherited method is named on the type; the inherited-calls binder finds it.
		if f := pySym(t, ff, mod+".inherited"); !slices.Equal(pyCallTargets(f), []string{"app/svc/base.Repo.shared"}) {
			t.Errorf("%s must call shared on Repo; calls: %v", f.Name, pyCallTargets(f))
		}
		if in := stringSliceProp(pySym(t, ff, mod+".inherited_loop").Props, "calls_in_loop"); !slices.Equal(in, []string{"app/svc/base.Repo.shared"}) {
			t.Errorf("%s.inherited_loop calls_in_loop = %v", mod, in)
		}
		// A method's name does not hide the import in its own body.
		for _, name := range []string{"View", "View.repo"} {
			if f := pySym(t, ff, mod+"."+name); !pyCallsTo(f, getOne) {
				t.Errorf("%s must call %s; calls: %v", f.Name, getOne, pyCallTargets(f))
			}
		}
		if f := pySym(t, ff, mod+".Checked"); pyCallsTo(f, "Checked.direct") {
			t.Errorf("%s calls the module's function, not its own method; calls: %v", f.Name, pyCallTargets(f))
		}
		f := pySym(t, ff, mod+".loop")
		if !pyCallsTo(f, "base.Repo.pull") {
			t.Errorf("%s must call Repo.pull; calls: %v", f.Name, pyCallTargets(f))
		}
		if in := stringSliceProp(f.Props, "calls_in_loop"); !slices.Equal(in, []string{"app/svc/base.Repo.pull"}) {
			t.Errorf("%s calls_in_loop = %v", f.Name, in)
		}
		// The library's own method: the call leaves the repository.
		if f := pySym(t, ff, mod+".library"); len(pyCallTargets(f)) != 0 || !pyIO(f) {
			t.Errorf("%s must keep no edge and do I/O; calls: %v, props: %v", f.Name, pyCallTargets(f), f.Props)
		}
	}
}
