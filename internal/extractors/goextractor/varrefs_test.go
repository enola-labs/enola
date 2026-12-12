package goextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// namesTargetsOf returns the names edges of the named symbol fact.
func namesTargetsOf(ff []facts.Fact, name string) []string {
	var out []string
	for _, f := range ff {
		if f.Kind != facts.KindSymbol || f.Name != name {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelNames {
				out = append(out, r.Target)
			}
		}
	}
	return out
}

// A package-level variable another package passes as a value is a reference to it:
// the extension a renderer installs as `common.FootnoteExtension` is reached from the
// renderer, so a walk back from the extension's code reaches whoever installs it.
func TestPackageVarOfAnotherPackageIsReferenced(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.22\n",
		"common/footnote.go": `package common

type footnoteExtension struct{}

func (e *footnoteExtension) Extend() {}

var FootnoteExtension = &footnoteExtension{}
`,
		"markdown/markdown.go": `package markdown

import "example.com/app/common"

func with(exts ...any) {}

func specialized() {
	with(common.FootnoteExtension)
}
`})
	got := namesTargetsOf(ff, "markdown.specialized")
	if !slices.Contains(got, "common.FootnoteExtension") {
		t.Errorf("specialized has no reference to common.FootnoteExtension; names %v", got)
	}
}

// A registry the package reads and writes is referenced by both sides, and a local
// of the same name, a parameter and a struct field key are not the variable.
func TestPackageVarReadAndWrittenIsReferenced(t *testing.T) {
	ff := extractAll(t, map[string]string{"log/writer.go": `package log

type Provider func(name string) int

var providers = map[string]Provider{}

var Count = 0

type opts struct{ count int }

func Register(kind string, p Provider) {
	providers[kind] = p
	Count = Count + 1
}

func New(kind string) int {
	if p, ok := providers[kind]; ok {
		return p(kind)
	}
	return 0
}

func shadow(Count int) opts {
	providers := 3
	_ = providers
	return opts{count: Count}
}
`})
	for _, fn := range []string{"log.Register", "log.New"} {
		if got := namesTargetsOf(ff, fn); !slices.Contains(got, "log.providers") {
			t.Errorf("%s has no reference to log.providers; names %v", fn, got)
		}
	}
	if got := namesTargetsOf(ff, "log.Register"); !slices.Contains(got, "log.Count") {
		t.Errorf("a plain assignment writes the package's Count; names %v", got)
	}
	if got := namesTargetsOf(ff, "log.shadow"); len(got) != 0 {
		t.Errorf("a parameter, a local and a field key are not the package's variables; names %v", got)
	}
}

// An unexported variable whose initializer names nothing gets no symbol, and a
// reference to it is dropped rather than left pointing at nothing.
func TestReferenceToUndeclaredVarIsDropped(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/state.go": `package pkg

var ready bool

func mark() { ready = true }
`})
	if got := namesTargetsOf(ff, "pkg.mark"); len(got) != 0 {
		t.Errorf("an edge to a variable with no symbol; names %v", got)
	}
}

// funcFlowsOf returns the func_flows entries of the named symbol fact.
func funcFlowsOf(ff []facts.Fact, name string) []string {
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && f.Name == name {
			var out []string
			for _, e := range stringsOf(f.PropAny(propFuncFlows)) {
				out = append(out, strings.ReplaceAll(e, "testmod/", "")) // props keep the module path
			}
			return out
		}
	}
	return nil
}

// A function value stored in a package-level variable is recorded where it is
// stored, in every shape a registry is filled, and an unexported registry whose
// initializer names nothing gets a symbol to hang what it holds on. A local of the
// same name is not the registry.
func TestFunctionStoredInPackageVarIsAGlobalFlow(t *testing.T) {
	ff := extractAll(t, map[string]string{"log/writer.go": `package log

type Provider func(name string) int

var providers = map[string]func(string) int{}

var hooks []func()

var byKind map[string][]func()

var fallback func(string) int

func Register(kind string, p Provider) { providers[kind] = p }

func AddHook(h func()) { hooks = append(hooks, h) }

func AddKind(k string, h func()) { byKind[k] = append(byKind[k], h) }

func SetFallback() { fallback = defaultProvider }

func local(p Provider) {
	providers := map[string]Provider{}
	providers["x"] = p
}

func defaultProvider(string) int { return 0 }
`})
	for fn, want := range map[string]string{
		"log.Register":    "global log.providers <- @1",
		"log.AddHook":     "global log.hooks <- @0",
		"log.AddKind":     "global log.byKind <- @1",
		"log.SetFallback": "global log.fallback <- log.defaultProvider",
	} {
		if got := funcFlowsOf(ff, fn); !slices.Contains(got, want) {
			t.Errorf("%s: flows %v, want %q", fn, got, want)
		}
	}
	for _, e := range funcFlowsOf(ff, "log.local") {
		if strings.HasPrefix(e, "global ") {
			t.Errorf("a local named like the registry is not it: %q", e)
		}
	}
	for _, v := range []string{"log.providers", "log.hooks", "log.byKind", "log.fallback"} {
		if !slices.ContainsFunc(ff, func(f facts.Fact) bool { return f.Kind == facts.KindSymbol && f.Name == v }) {
			t.Errorf("registry %s has no symbol", v)
		}
	}
}
