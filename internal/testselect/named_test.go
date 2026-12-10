package testselect

import (
	"slices"
	"testing"
)

func TestNamerFindsTestsNamingAFile(t *testing.T) {
	src := map[string]string{
		"internal/config/doc_test.go": `package config

import (
	"path/filepath"
	"testing"
)

func TestDoc(t *testing.T) {
	_ = filepath.Join("..", "..", "ARCHITECTURE.md")
	_ = "docs/CLI.md" // from the root, once the test has found it
	_ = filepath.Join(t.TempDir(), "mcp-arch.yaml") // the bare literal still names a path
	_ = "fixtures/cases"
}
`,
		"internal/lint/walk_test.go": `package lint

import "testing"

func TestWalk(t *testing.T) { _ = "../../docs" }
`,
		"pkg/a/a_test.go": `package a

import "testing"

func TestA(t *testing.T) { _ = "../.."; _ = "."; _ = "https://example.com/docs/CLI.md" }
`,
	}
	n := NewNamer([]string{"internal/config/doc_test.go", "internal/lint/walk_test.go", "pkg/a/a_test.go"},
		func(p string) ([]byte, bool) { s, ok := src[p]; return []byte(s), ok })
	for file, want := range map[string][]string{
		"ARCHITECTURE.md":                         {"internal/config/doc_test.go"},
		"docs/CLI.md":                             {"internal/config/doc_test.go", "internal/lint/walk_test.go"},
		"docs/extraction/go.md":                   {"internal/lint/walk_test.go"},
		"internal/config/fixtures/cases/one.json": {"internal/config/doc_test.go"},
		"internal/config/mcp-arch.yaml":           {"internal/config/doc_test.go"}, // a bare literal: a reader, not proof
		"README.md":                               nil,                             // "../.." and "." name the repository root and the package: nothing
	} {
		if got := n.NamedBy(file); !slices.Equal(got, want) {
			t.Errorf("NamedBy(%q) = %v, want %v", file, got, want)
		}
	}
}

func TestSelectRunsNamersButNeverNarrowsOnThem(t *testing.T) {
	store := fixture()
	n := NewNamer([]string{"c/c_test.go"}, func(string) ([]byte, bool) {
		return []byte("package c\n\nimport \"testing\"\n\nfunc TestK(t *testing.T) { _ = \"../docs/guide.md\" }\n"), true
	})
	ignored := Select(store, Change{Files: []File{{Path: "docs/guide.md"}, {Path: "docs/other.md"}}}, Options{Ignore: []string{"docs/**"}, Namer: n})
	if ignored.Full || len(ignored.Packages) != 1 || ignored.Packages[0].Dir != "c" || !ignored.Packages[0].Whole {
		t.Fatalf("an ignored file still runs the package naming it: %+v", ignored)
	}
	if full := Select(store, Change{Files: []File{{Path: "docs/guide.md"}}}, Options{Namer: n}); !full.Full {
		t.Errorf("a named file nothing else places still runs everything: other code may read it: %+v", full)
	}
	td := Select(store, Change{Files: []File{{Path: "b/testdata/x.json"}}}, Options{Namer: NewNamer([]string{"c/c_test.go"},
		func(string) ([]byte, bool) { return []byte("package c\n\nvar p = \"../b/testdata/x.json\"\n"), true })})
	if td.Full || pkgOf(td, "b") == nil || pkgOf(td, "c") == nil {
		t.Errorf("another package naming testdata runs too: %+v", td)
	}
}
