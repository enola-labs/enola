package goextractor

import (
	"sort"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// TestPublishedLibraryModules pins which packages carry facts.PropPublished: those a
// project outside the repository can import, of a module with a host name in a
// repository that builds no program.
func TestPublishedLibraryModules(t *testing.T) {
	const lib = "package lib\n\nfunc Do() {}\n"
	const prog = "package main\n\nfunc main() {}\n"
	root := func(p string) string { return "module " + p + "\n\ngo 1.22\n" }

	cases := []struct {
		name  string
		files map[string]string
		want  string // the published packages, sorted and joined with a space
	}{
		{"a library, and its packages another project cannot import", map[string]string{
			"go.mod": root("github.com/acme/lib"), "lib.go": lib, "render/r.go": lib,
			"internal/x/x.go": lib, "render/internal/y.go": lib, "internals/z.go": lib,
			"_attic/a.go": lib, ".gen/g.go": lib, "examples/shared/s.go": lib, "testutil/h.go": lib,
			"vendor/github.com/x/y/y.go": lib,
		}, "github.com/acme/lib github.com/acme/lib/internals github.com/acme/lib/render"},
		{"a one-element path with a host name", map[string]string{"go.mod": root("acme.dev"), "lib.go": lib}, "acme.dev"},
		{"no host name", map[string]string{"go.mod": root("acme/lib"), "lib.go": lib}, ""},
		{"a host reserved for documentation", map[string]string{"go.mod": root("example.com/lib"), "lib.go": lib}, ""},
		{"a name reserved for local use", map[string]string{"go.mod": root("svc.local/lib"), "lib.go": lib}, ""},
		{"a program", map[string]string{"go.mod": root("github.com/acme/app"), "lib/l.go": lib, "cmd/app/main.go": prog}, ""},
		{"a program behind a platform's constraint", map[string]string{
			"go.mod": root("github.com/acme/app"), "lib/l.go": lib, "cmd/app/main.go": "//go:build linux && !ignore\n\n" + prog}, ""},
		{"mains that are not the program", map[string]string{
			"go.mod": root("github.com/acme/lib"), "lib.go": lib,
			"examples/a/main.go": prog, "_examples/b/main.go": prog, "chat-example/main.go": prog, "tools/gen/main.go": prog,
			"hack/h.go": prog, "scripts/s.go": prog, "testdata/p/main.go": prog, "test/e2e/main.go": prog,
			"vendor/github.com/x/cmd/main.go": prog,
		}, "github.com/acme/lib"},
		{"a generator no build includes", map[string]string{
			"go.mod": root("github.com/acme/lib"), "gen.go": "//go:build ignore\n\n" + prog, "lib.go": lib,
			"old/gen.go": "// +build ignore\n\n" + prog, "old/lib.go": lib,
			"magefile.go": "//go:build mage\n\npackage main\n\nfunc Build() {}\n",
		}, "github.com/acme/lib github.com/acme/lib/old"},
		{"a library beside an untagged and an ignored main", map[string]string{
			"go.mod": root("github.com/acme/lib"), "lib.go": lib, "x/gen.go": "//go:build ignore || linux\n\n" + prog}, ""},

		// Several modules. A module without a main in a repository that builds a program
		// is that program's, wherever it sits: its callers are in the repository.
		{"a tooling module under a program's", map[string]string{
			"go.mod": root("github.com/acme/app"), "main.go": prog,
			"hack/go.mod": root("github.com/acme/app/hack"), "hack/h.go": lib}, ""},
		{"a library module under a program's", map[string]string{
			"go.mod": root("github.com/acme/app"), "main.go": prog,
			"staging/api/go.mod": root("acme.dev/api"), "staging/api/a.go": lib}, ""},
		{"sibling modules with a program and no root", map[string]string{
			"api/go.mod": root("acme.dev/api"), "api/main.go": prog,
			"common/go.mod": root("acme.dev/common"), "common/c.go": lib}, ""},
		{"a repository of libraries", map[string]string{
			"go.mod": root("acme.dev/lib"), "lib.go": lib,
			"extra/go.mod": root("acme.dev/lib/extra") + "\nrequire acme.dev/lib v1.2.0\n\nreplace acme.dev/lib => ../\n", "extra/e.go": lib,
			"examples/go.mod": root("acme.dev/lib/examples") + "\nrequire acme.dev/lib v0.0.0\n\nreplace acme.dev/lib => ../\n", "examples/a/main.go": prog,
		}, "acme.dev/lib acme.dev/lib/extra"},
		{"a module its siblings require at no release", map[string]string{
			"a/go.mod": root("acme.dev/a") + "\nrequire (\n\tacme.dev/b v0.0.0-00010101000000-000000000000 // indirect\n\tacme.dev/c v0.0.0\n)\n\nreplace acme.dev/b => ../b\n", "a/a.go": lib,
			"b/go.mod": root("acme.dev/b"), "b/b.go": lib,
			"c/go.mod": root("acme.dev/c"), "c/c.go": lib}, "acme.dev/a"},

		// The directory a path is judged from is the outermost module's, so a program
		// whose whole repository is named after an example is still a program.
		{"a program in a directory named example", map[string]string{
			"web-example/go.mod": root("github.com/acme/web-example"), "web-example/main.go": prog, "web-example/api/a.go": lib}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, f := range extractRaw(t, c.files) {
				if f.Kind == facts.KindModule && f.PropBool(facts.PropPublished) {
					got = append(got, f.Name)
				}
			}
			sort.Strings(got)
			if g := strings.Join(got, " "); g != c.want {
				t.Errorf("published = %q, want %q", g, c.want)
			}
		})
	}
}
