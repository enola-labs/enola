package engine_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/enola-labs/enola/internal/extractors/pythonextractor"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/renderers/docsjsonl"
)

// A file's own doc reaches docs.jsonl as a line of its module, joined by the module's
// id and naming the file, and never facts.jsonl: on a cold run, on a warm one served
// from the extractor cache, and after another repository is appended.
func TestFileDocs_ReachDocsJSONLOnly(t *testing.T) {
	eng := freezeTestEngine(t)
	eng.RegisterExtractor(pythonextractor.New())
	eng.RegisterRenderer(docsjsonl.New())
	repo := freezeTestRepo(t)
	writeFile(t, filepath.Join(repo, "shop", "__init__.py"), "\"\"\"Orders and payments.\"\"\"\n")
	writeFile(t, filepath.Join(repo, "shop", "cart.py"), "\"\"\"What a customer holds.\n\nMore detail.\n\"\"\"\nclass Cart:\n    pass\n")
	other := freezeTestRepo(t)
	label := filepath.Base(repo)
	key := facts.FactKey{Repo: label, Kind: facts.KindModule, Name: "shop", File: "shop"}
	want := "What a customer holds.\n\nMore detail."

	for run := 0; run < 2; run++ {
		if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
			t.Fatalf("generate: %v", err)
		}
		if err := eng.WriteArtifacts(repo); err != nil {
			t.Fatalf("write artifacts: %v", err)
		}
		if got := eng.Store().FileDocs(key)["cart.py"]; got != want {
			t.Errorf("run %d: file doc = %q, want %q", run, got, want)
		}
		b, err := os.ReadFile(filepath.Join(repo, ".enola", "facts.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(facts.PropFileDocs)) {
			t.Errorf("run %d: facts.jsonl carries file_docs", run)
		}
		var moduleID string
		for _, f := range eng.Store().ByName("shop") {
			if f.Kind == facts.KindModule {
				moduleID = f.Identity()
				if _, has := f.Prop(facts.PropFileDocs); has {
					t.Errorf("run %d: the stored module still carries file_docs", run)
				}
			}
		}
		lines := docsLines(t, filepath.Join(repo, ".enola", docsjsonl.ArtifactName))
		var own, file *docsjsonl.Line
		for i := range lines {
			if lines[i].ID != moduleID {
				continue
			}
			if lines[i].FileDoc {
				file = &lines[i]
			} else {
				own = &lines[i]
			}
		}
		if own == nil || own.Doc != "Orders and payments." || own.File != "shop" {
			t.Errorf("run %d: the package's own line = %+v", run, own)
		}
		if file == nil || file.Doc != want || file.File != "shop/cart.py" || file.Kind != facts.KindModule || file.Name != "shop" {
			t.Errorf("run %d: the file's line = %+v", run, file)
		}
	}

	if _, err := eng.GenerateSnapshot(context.Background(), other, true); err != nil {
		t.Fatalf("append: %v", err)
	}
	appended := key
	appended.File = label + "/" + key.File
	if eng.Store().FileDocs(appended)["cart.py"] != want {
		t.Error("appending another repository dropped the first one's file docs")
	}
}

func docsLines(t *testing.T, p string) []docsjsonl.Line {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []docsjsonl.Line
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l docsjsonl.Line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return out
}
