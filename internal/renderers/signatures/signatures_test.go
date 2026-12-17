package signatures

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symbol(repo, name, file, kind string, line, end int) facts.Fact {
	return facts.Fact{Kind: facts.KindSymbol, Repo: repo, Name: name, File: file, Line: line, EndLine: end,
		Props: map[string]any{"symbol_kind": kind}}
}

func render(t *testing.T, store *facts.Store, repoPaths map[string]string) ([]byte, []Line) {
	t.Helper()
	artifacts, err := New().RenderSource(context.Background(), &facts.Snapshot{}, store, repoPaths)
	if err != nil || len(artifacts) != 1 {
		t.Fatalf("artifacts = %v, err = %v", artifacts, err)
	}
	if artifacts[0].Name != ArtifactName {
		t.Errorf("artifact name = %q", artifacts[0].Name)
	}
	var lines []Line
	sc := bufio.NewScanner(bytes.NewReader(artifacts[0].Content))
	for sc.Scan() {
		var l Line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("each line must be one JSON object: %v\n%s", err, sc.Bytes())
		}
		lines = append(lines, l)
	}
	return artifacts[0].Content, lines
}

// A callable or a type gets its declaration; a variable, a symbol whose file is gone
// or whose declaration line no longer names it, and a repository with no path get
// nothing. Lines are sorted by id and an exact repeat is written once.
func TestRenderSource_WritesTheDeclarationsOnDisk(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "shop/order.go", strings.Join([]string{
		"package shop",
		"",
		"// Place takes an order.",
		"func Place(id string,",
		"\tqty int) (*Order, error) {",
		"\treturn nil, nil",
		"}",
		"",
		"var Default = 3",
		"",
		"type Order struct{ ID string }",
		"",
	}, "\n"))
	writeFile(t, root, "tools/gen.py", "def gen(a: int) -> list[int]:\n    return [a]\n")

	place := symbol("app", "shop.Place", "shop/order.go", facts.SymbolFunc, 4, 7)
	store := facts.NewStore()
	store.Add(
		place, place,
		symbol("app", "shop.Default", "shop/order.go", "variable", 9, 9),
		symbol("app", "shop.Order", "shop/order.go", facts.SymbolStruct, 11, 11),
		symbol("app", "shop.Moved", "shop/order.go", facts.SymbolFunc, 11, 11),
		symbol("app", "shop.Gone", "shop/gone.go", facts.SymbolFunc, 1, 3),
		symbol("app", "tools/gen.gen", "tools/gen.py", facts.SymbolFunc, 1, 2),
		symbol("other", "lib.Elsewhere", "lib/x.go", facts.SymbolFunc, 1, 1),
	)

	content, lines := render(t, store, map[string]string{"app": root})

	got := map[string]Line{}
	for i, l := range lines {
		if _, dup := got[l.Name]; dup {
			t.Errorf("%s written twice", l.Name)
		}
		got[l.Name] = l
		if i > 0 && lines[i-1].ID > l.ID {
			t.Errorf("lines not sorted by id at %d", i)
		}
	}
	for _, name := range []string{"shop.Default", "shop.Moved", "shop.Gone", "lib.Elsewhere"} {
		if _, ok := got[name]; ok {
			t.Errorf("%s should have no line", name)
		}
	}
	if l := got["shop.Place"]; l.Signature == "" || !strings.HasPrefix(l.Signature, "func Place(id string,") ||
		strings.Contains(l.Signature, "return") || l.ID != place.Identity() || l.Repo != "app" || l.Line != 4 || l.Kind != facts.KindSymbol {
		t.Errorf("shop.Place = %+v", l)
	}
	if l := got["shop.Order"]; !strings.Contains(l.Signature, "type Order struct") {
		t.Errorf("shop.Order = %+v", l)
	}
	if l := got["tools/gen.gen"]; !strings.HasPrefix(l.Signature, "def gen(a: int) -> list[int]") || strings.Contains(l.Signature, "return") {
		t.Errorf("tools/gen.gen = %+v", l)
	}
	if !bytes.Contains(content, []byte(`"def gen(a: int) -> list[int]"`)) {
		t.Errorf("signatures are written without HTML escaping:\n%s", content)
	}
}

// A multi-repo snapshot prefixes a fact's file with its repository; the file is read
// at the path inside the repository, and the line keeps the prefixed name.
func TestRenderSource_ReadsRepoPrefixedFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "pkg/a.go", "package pkg\n\nfunc A() {}\n")
	f := symbol("api", "pkg.A", "api/pkg/a.go", facts.SymbolFunc, 3, 3)
	f.RepoPrefixed = true
	store := facts.NewStore()
	store.Add(f)

	_, lines := render(t, store, map[string]string{"api": root})
	if len(lines) != 1 || lines[0].File != "api/pkg/a.go" || lines[0].Signature != "func A()" {
		t.Fatalf("lines = %+v", lines)
	}
}

// With no symbol to describe, the file is still written, empty, so a consumer can
// tell "none" from "not run".
func TestRenderSource_WritesEmptyWhenNothingQualifies(t *testing.T) {
	content, lines := render(t, facts.NewStore(), nil)
	if len(content) != 0 || len(lines) != 0 {
		t.Fatalf("content = %q", content)
	}
}
