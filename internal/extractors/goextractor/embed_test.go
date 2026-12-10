package goextractor

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A package records its //go:embed patterns, as written and from every production
// file, so test selection can tell which changed files are part of its build. (v888)
func TestEmbedPatternsAreRecordedOnThePackage(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"web/web.go":  "package web\n\nimport \"embed\"\n\n//go:embed static templates/*.tmpl\nvar files embed.FS\n",
		"web/more.go": "package web\n\nimport _ \"embed\"\n\n//go:embed \"my file.txt\" all:hidden\nvar s string\n\n// not a directive: //go:embed nothing\nvar t string\n",
	})
	m, ok := moduleFact(ff, "web")
	if !ok {
		t.Fatalf("no module fact for web: %+v", ff)
	}
	want := []string{"all:hidden", "my file.txt", "static", "templates/*.tmpl"}
	if got := m.PropStrings(facts.PropEmbeds); !slices.Equal(got, want) {
		t.Errorf("embeds = %v, want %v", got, want)
	}
}

// A test file's own //go:embed patterns go on its test_ref: they are part of the
// package's test build only. (v888)
func TestEmbedPatternsOfATestFileAreOnItsTestRef(t *testing.T) {
	dir := setupGoProject(t, map[string]string{
		"pkg/svc/svc.go":      "package svc\n\nfunc F() int { return 1 }\n",
		"pkg/svc/svc_test.go": "package svc\n\nimport (\n\t_ \"embed\"\n\t\"testing\"\n)\n\n//go:embed testcases/*.json\nvar cases string\n\nfunc TestF(t *testing.T) { _ = F() }\n",
	})
	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"pkg/svc/svc_test.go"}, nil)
	if err != nil || len(ff) != 1 {
		t.Fatalf("want 1 test_ref, got %d (%v)", len(ff), err)
	}
	if got := ff[0].PropStrings(facts.PropEmbeds); !slices.Equal(got, []string{"testcases/*.json"}) {
		t.Errorf("embeds = %v", got)
	}
}
