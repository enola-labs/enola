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

func extractPyRepo(t *testing.T, files map[string]string) []facts.Fact {
	t.Helper()
	dir := t.TempDir()
	var rel []string
	for name, src := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		rel = append(rel, name)
	}
	slices.Sort(rel)
	ff, err := New().Extract(context.Background(), dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	return ff
}

func pySym(t *testing.T, ff []facts.Fact, suffix string) facts.Fact {
	t.Helper()
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && strings.HasSuffix(f.Name, suffix) {
			return f
		}
	}
	var names []string
	for _, f := range ff {
		if f.Kind == facts.KindSymbol {
			names = append(names, f.Name)
		}
	}
	t.Fatalf("no symbol ending in %s among %v", suffix, names)
	return facts.Fact{}
}

func pyCallsTo(f facts.Fact, suffix string) bool {
	return slices.ContainsFunc(f.Relations, func(r facts.Relation) bool {
		return r.Kind == facts.RelCalls && strings.HasSuffix(r.Target, suffix)
	})
}

func pyIO(f facts.Fact) bool {
	b, _ := f.PropAny("performs_io").(bool)
	return b
}

const pyHookFixture = `class S3Hook:
    def get_conn(self):
        return None

    def load_file(self, path, key):
        client = self.get_conn()
        client.upload_file(path, key)

    def key_name(self, path):
        return path.strip("/")
`

// Every way a class says what it holds in self, and the one that says nothing.
func TestPySelfAttributeCallResolvesByItsDeclaredType(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":       "",
		"pkg/hooks/__init__.py": "",
		"pkg/hooks/s3.py":       pyHookFixture,
		"pkg/ops/__init__.py":   "",
		"pkg/ops/transfer.py": `from functools import cached_property

from pkg.hooks.s3 import S3Hook


class ByConstructor:
    def __init__(self):
        self.hook = S3Hook()

    def run(self, paths):
        for p in paths:
            self.hook.load_file(p, p)


class ByParameter:
    def __init__(self, hook: S3Hook):
        self.hook = hook

    def run(self, p):
        self.hook.load_file(p, p)


class ByAnnotation:
    hook: S3Hook

    def run(self, p):
        self.hook.load_file(p, p)


class ByProperty:
    @cached_property
    def hook(self) -> S3Hook:
        return S3Hook()

    def run(self, p):
        self.hook.load_file(p, p)


class Unknown:
    def __init__(self, hook):
        self.hook = hook

    def run(self, p):
        self.hook.load_file(p, p)


class Reassigned:
    def __init__(self):
        self.hook = S3Hook()

    def swap(self, other: Unknown):
        self.hook = other

    def run(self, p):
        self.hook.load_file(p, p)
`,
	})
	for _, class := range []string{"ByConstructor", "ByParameter", "ByAnnotation", "ByProperty"} {
		f := pySym(t, ff, "transfer."+class+".run")
		if !pyCallsTo(f, "hooks/s3.S3Hook.load_file") {
			t.Errorf("%s.run relations = %v, want a call to S3Hook.load_file", class, f.Relations)
		}
		if !pyIO(f) {
			t.Errorf("%s.run is not flagged: the hook's load_file uploads", class)
		}
	}
	// The in-loop list names the method by its canonical name, like the edge.
	loop := pySym(t, ff, "transfer.ByConstructor.run")
	if inLoop, _ := loop.PropAny("calls_in_loop").([]string); !slices.Contains(inLoop, "pkg/hooks/s3.S3Hook.load_file") {
		t.Errorf("ByConstructor.run calls_in_loop = %v, want the canonical name", inLoop)
	}
	for _, class := range []string{"Unknown", "Reassigned"} {
		if f := pySym(t, ff, "transfer."+class+".run"); pyCallsTo(f, "S3Hook.load_file") {
			t.Errorf("%s.run has an edge to S3Hook.load_file, and nothing declares what self.hook is: %v", class, f.Relations)
		}
	}
}

// The in-loop lists are resolved with the relations, under a source root too:
// the dotted path and the file path differ there, and the analyzer looks a callee
// up by the file's.
func TestPyInLoopCalleesResolveUnderASourceRoot(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"providers/aws/src/acme/__init__.py":       "",
		"providers/aws/src/acme/hooks/__init__.py": "",
		"providers/aws/src/acme/hooks/s3.py":       pyHookFixture,
		"providers/aws/src/acme/ops/__init__.py":   "",
		"providers/aws/src/acme/ops/copy.py": `from acme.hooks.s3 import S3Hook


def copy_all(paths):
    hook = S3Hook()
    for p in paths:
        hook.load_file(p, hook.key_name(p))
`,
	})
	f := pySym(t, ff, "ops/copy.copy_all")
	inLoop, _ := f.PropAny("calls_in_loop").([]string)
	for _, want := range []string{"providers/aws/src/acme/hooks/s3.S3Hook.load_file", "providers/aws/src/acme/hooks/s3.S3Hook.key_name"} {
		if !slices.Contains(inLoop, want) {
			t.Errorf("copy_all calls_in_loop = %v, want %s", inLoop, want)
		}
	}
}

// A fallback written as a conditional expression is read like the `or` form:
// each branch by itself, never the condition.
func TestPySelfAttributeFromConditionalFallback(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":       "",
		"pkg/hooks/__init__.py": "",
		"pkg/hooks/s3.py":       pyHookFixture,
		"pkg/hooks/gcs.py": `class GCSHook:
    def load_file(self, path, key):
        return None
`,
		"pkg/ops/__init__.py": "",
		"pkg/ops/transfer.py": `from pkg.hooks.gcs import GCSHook
from pkg.hooks.s3 import S3Hook


class ElseConstructor:
    def __init__(self, hook=None):
        self.hook = hook if hook is not None else S3Hook()

    def run(self, p):
        self.hook.load_file(p, p)


class IfConstructor:
    def __init__(self, hook=None):
        self.hook = S3Hook() if hook is None else hook

    def run(self, p):
        self.hook.load_file(p, p)


class AnnotatedBranch:
    def __init__(self, hook: S3Hook = None, enabled=True):
        self.hook = hook if enabled else None

    def run(self, p):
        self.hook.load_file(p, p)


class OnlyNone:
    def __init__(self, hook=None, enabled=True):
        self.hook = hook if enabled else None

    def run(self, p):
        self.hook.load_file(p, p)


class Conflicting:
    def __init__(self, cloud):
        self.hook = S3Hook() if cloud == "aws" else GCSHook()

    def run(self, p):
        self.hook.load_file(p, p)


class OtherBranch:
    def __init__(self, registry, hook=None):
        self.hook = hook if hook is not None else registry.hook

    def run(self, p):
        self.hook.load_file(p, p)


class OrFallback:
    def __init__(self, hook=None):
        self.hook = hook or S3Hook()

    def run(self, p):
        self.hook.load_file(p, p)


class OrAnnotated:
    def __init__(self, hook: S3Hook = None):
        self.hook = hook or GCSHook()

    def run(self, p):
        self.hook.load_file(p, p)
`,
	})
	for _, class := range []string{"ElseConstructor", "IfConstructor", "AnnotatedBranch", "OrFallback", "OrAnnotated"} {
		if f := pySym(t, ff, "transfer."+class+".run"); !pyCallsTo(f, "hooks/s3.S3Hook.load_file") {
			t.Errorf("%s.run relations = %v, want a call to S3Hook.load_file", class, f.Relations)
		}
	}
	// The `or` form takes the annotated parameter and never reads the constructor.
	if f := pySym(t, ff, "transfer.OrAnnotated.run"); pyCallsTo(f, "GCSHook.load_file") {
		t.Errorf("OrAnnotated.run calls GCSHook.load_file: %v", f.Relations)
	}
	for _, class := range []string{"OnlyNone", "Conflicting", "OtherBranch"} {
		f := pySym(t, ff, "transfer."+class+".run")
		if pyCallsTo(f, "S3Hook.load_file") || pyCallsTo(f, "GCSHook.load_file") {
			t.Errorf("%s.run has a load_file edge, and no single type is declared: %v", class, f.Relations)
		}
	}
}

// A constructor imported inside the method is resolved through that import, not
// read as a class of the file: the standard library's StringIO names nothing in
// the repository, and a repository class imported there types the attribute.
func TestPySelfAttributeConstructorImportedInsideTheMethod(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"pkg/__init__.py":       "",
		"pkg/hooks/__init__.py": "",
		"pkg/hooks/s3.py":       pyHookFixture,
		"pkg/ops/__init__.py":   "",
		"pkg/ops/capture.py": `class Local:
    def getvalue(self):
        return ""


class Capture:
    def __init__(self, enabled=True):
        from io import StringIO
        self.buf = StringIO() if enabled else None

    def text(self):
        return self.buf.getvalue()


class Absolute:
    def __init__(self):
        from pkg.hooks.s3 import S3Hook
        self.hook = S3Hook()

    def run(self, p):
        self.hook.load_file(p, p)


class Relative:
    def __init__(self):
        from ..hooks.s3 import S3Hook as Hook
        self.hook = Hook()

    def run(self, p):
        self.hook.load_file(p, p)


class OwnClass:
    def __init__(self):
        from io import StringIO
        self.out = StringIO()
        self.buf = Local()

    def text(self):
        return self.buf.getvalue()
`,
	})
	capture := pySym(t, ff, "capture.Capture.text")
	if slices.ContainsFunc(capture.Relations, func(r facts.Relation) bool { return r.Kind == facts.RelCalls }) {
		t.Errorf("Capture.text calls %v; StringIO is the standard library's", capture.Relations)
	}
	for _, class := range []string{"Absolute", "Relative"} {
		if f := pySym(t, ff, "capture."+class+".run"); !pyCallsTo(f, "hooks/s3.S3Hook.load_file") {
			t.Errorf("%s.run relations = %v, want a call to S3Hook.load_file", class, f.Relations)
		}
	}
	if f := pySym(t, ff, "capture.OwnClass.text"); !pyCallsTo(f, "ops/capture.Local.getvalue") {
		t.Errorf("OwnClass.text relations = %v, want a call to the file's own Local.getvalue", f.Relations)
	}
}

// Parentheses around a value change nothing: Black wraps a long right-hand side in
// them, and the name must keep the type the bare value gives it.
func TestPyParenthesizedValueKeepsItsType(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/v.py": `class Classifier:
    def sample(self, x):
        return x + 1


def local_grouped(x):
    c = (Classifier())
    return c.sample(x)


def local_commented(x):
    c = (  # the default
        Classifier()
    )
    return c.sample(x)


class Grouped:
    def __init__(self, c: Classifier | None = None):
        self.c = (c if c is not None else Classifier())

    def run(self, x):
        return self.c.sample(x)


class GroupedBranch:
    def __init__(self, c=None):
        self.c = c if c is not None else (Classifier())

    def run(self, x):
        return self.c.sample(x)


class OrGrouped:
    def __init__(self, c=None):
        self.c = (c or Classifier())

    def run(self, x):
        return self.c.sample(x)


class OrGroupedOperand:
    def __init__(self, c: Classifier = None):
        self.c = (c) or (Classifier())

    def run(self, x):
        return self.c.sample(x)


class Constructed:
    def __init__(self):
        self.c = ((Classifier()))

    def run(self, x):
        return self.c.sample(x)


async def make():
    return Classifier()


async def awaited(x):
    c = (await make())
    return c.sample(x)
`,
	})
	for _, name := range []string{"local_grouped", "local_commented", "Grouped.run", "GroupedBranch.run", "OrGrouped.run", "OrGroupedOperand.run", "Constructed.run"} {
		if f := pySym(t, ff, "v."+name); !pyCallsTo(f, "v.Classifier.sample") {
			t.Errorf("%s relations = %v, want a call to Classifier.sample", name, f.Relations)
		}
	}
	// An awaited call is no constructed instance, and make has no return annotation.
	if f := pySym(t, ff, "v.awaited"); pyCallsTo(f, "Classifier.sample") {
		t.Errorf("awaited calls Classifier.sample: %v", f.Relations)
	}
}
