package engine_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/extractors/goextractor"
	"github.com/enola-labs/enola/internal/extractors/pythonextractor"
	"github.com/enola-labs/enola/internal/renderers/signatures"
)

// With the renderer on, every function and type gets its declaration in
// signatures.jsonl, read from the source of its own repository, and facts.jsonl is what
// it is without the renderer.
func TestSignatures_ReadFromEachRepository(t *testing.T) {
	cfg := config.Default()
	cfg.Renderers = append(cfg.Renderers, signatures.Name)
	eng, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExtractor(pythonextractor.New())
	eng.RegisterRenderer(signatures.New())

	repo := freezeTestRepo(t)
	writeFile(t, filepath.Join(repo, "shop", "cart.py"),
		"class Cart:\n    @property\n    def total(self) -> int:\n        return 0\n\n    def add(\n        self,\n        item: str,\n    ) -> None:\n        pass\n")
	other := freezeTestRepo(t)
	writeFile(t, filepath.Join(other, "pkg", "c", "c.go"), "package c\n\n// C places.\nfunc C(n int) (int, error) {\n\treturn n, nil\n}\n")

	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatalf("generate: %v", err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(repo, ".enola", signatures.ArtifactName))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"name":"shop/cart.Cart","file":"shop/cart.py","line":1,"signature":"class Cart"`,
		`"file":"shop/cart.py","line":6,"signature":"def add(self, item: str) -> None"`,
		`"signature":"def total(self) -> int"`,
		`"name":"testmod/pkg/a.A","file":"pkg/a/a.go","line":5,"signature":"func A()"`,
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("signatures.jsonl lacks %s:\n%s", want, b)
		}
	}
	f, err := os.ReadFile(filepath.Join(repo, ".enola", "facts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(f, []byte("signature")) {
		t.Error("facts.jsonl carries a signature")
	}

	if _, err := eng.GenerateSnapshot(context.Background(), other, true); err != nil {
		t.Fatalf("append: %v", err)
	}
	var found bool
	for _, a := range eng.Snapshot().Artifacts {
		if a.Name != signatures.ArtifactName {
			continue
		}
		found = true
		label := filepath.Base(other)
		want := `"file":"` + label + `/pkg/c/c.go","line":4,"signature":"func C(n int) (int, error)"`
		if !bytes.Contains(a.Content, []byte(want)) {
			t.Errorf("the appended repository's signature is missing, want %s:\n%s", want, a.Content)
		}
		if !bytes.Contains(a.Content, []byte(`"signature":"class Cart"`)) {
			t.Error("the first repository's signatures are missing after the append")
		}
	}
	if !found {
		t.Error("no signatures.jsonl after the append")
	}
}
