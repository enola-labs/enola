package pythonextractor

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestPythonImportsLandOnSourceFiles(t *testing.T) {
	files := []string{"src/app/__init__.py", "src/app/api.py", "src/app/db.py", "src/app/shared/__init__.py"}
	modules := modSet("src/app", "src/app/shared")
	fileModules := modSet("src/app/__init__", "src/app/api", "src/app/db", "src/app/shared/__init__")
	for _, tc := range []struct{ raw, want string }{
		{"app.db", "src/app/db.py"},
		{".db", "src/app/db.py"},
		{"app.shared", "src/app/shared/__init__.py"},
		{"app", "src/app/__init__.py"},
		{".", "src/app/__init__.py"},
		{"app.missing", ""},
		{".missing", ""},
		{"requests", ""},
		{"os", ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			ff := []facts.Fact{depFact("src/app/api.py", tc.raw)}
			resolveImports(ff, modules, fileModules, packageDirs(files))
			if got := ff[0].PropString(facts.PropTargetFile); got != tc.want {
				t.Fatalf("target_file = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPythonImportFilesRefuseAmbiguousRootsAndNamespacePackages(t *testing.T) {
	files := []string{"one/pkg/__init__.py", "one/pkg/db.py", "two/pkg/__init__.py", "two/pkg/db.py", "ns/child.py"}
	ff := []facts.Fact{depFact("api.py", "pkg.db"), depFact("api.py", "ns")}
	resolveImports(ff, modSet("one/pkg", "two/pkg", "ns"), modSet("one/pkg/__init__", "one/pkg/db", "two/pkg/__init__", "two/pkg/db", "ns/child"), packageDirs(files))
	for _, f := range ff {
		if got := f.PropString(facts.PropTargetFile); got != "" {
			t.Errorf("%s: fabricated physical target %q", f.Name, got)
		}
	}
}

func TestPythonImportFileEndpointsExportAndCarryTransitiveImpact(t *testing.T) {
	repo := t.TempDir()
	files := []string{"app/__init__.py", "app/api.py", "app/service.py", "app/db.py", "app/unused.py"}
	for file, src := range map[string]string{
		files[0]: "",
		files[1]: "from app.service import run\nimport app\ndef main():\n    run()\n",
		files[2]: "from .db import load\ndef run():\n    load()\n",
		files[3]: "def load(): pass\n",
		files[4]: "def unused(): pass\n",
	} {
		writePy(t, repo, file, src)
	}
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	s := facts.NewStore()
	s.Add(ff...)
	var output bytes.Buffer
	if err := s.WriteJSONL(&output); err != nil {
		t.Fatal(err)
	}
	type wireFact struct {
		ID, Kind, File string
		Relations      []struct {
			Kind, Target string
			TargetFile   string `json:"target_file"`
			TargetID     string `json:"target_id"`
		}
	}
	var rows []wireFact
	dec := json.NewDecoder(&output)
	for dec.More() {
		var row wireFact
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	byID := map[string]string{}
	for _, row := range rows {
		byID[row.ID] = row.File
	}
	imports := 0
	for _, row := range rows {
		if row.Kind != facts.KindDependency {
			continue
		}
		for _, rel := range row.Relations {
			if rel.Kind != facts.RelImports {
				continue
			}
			imports++
			want := map[string]string{"app/api.py": "app/service.py", "app/service.py": "app/db.py"}[row.File]
			if row.File == "app/api.py" && rel.TargetFile == "app/__init__.py" {
				want = "app/__init__.py"
			}
			if want == "" || rel.TargetFile != want || byID[rel.TargetID] != want {
				t.Errorf("%s import %s: target_file %q lands at %q, want %q", row.File, rel.Target, rel.TargetFile, byID[rel.TargetID], want)
			}
			if rel.Target == want {
				t.Errorf("%s import target was rewritten to the file %q; module coupling matches the module name", row.File, want)
			}
		}
	}
	if imports != 3 {
		t.Fatalf("got %d dependency imports, want 3", imports)
	}
	g := facts.NewGraph(ff)
	impact := g.Traverse("app/db.py", "reverse", []string{facts.RelImports}, nil, 5, 100)
	seen := map[string]bool{}
	for _, n := range impact.Nodes {
		seen[n.Name] = true
	}
	if !seen["app/service.py"] || !seen["app/api.py"] || seen["app/unused.py"] {
		t.Errorf("reverse import chain = %v", seen)
	}
	if f := byName(ff)["app/api.main"]; !hasCallTo(f, "app/service.run") {
		t.Error("import file binding lost the function call")
	}
}

func TestPythonRepeatedImportsKeepSitesAndShareOneFileEdge(t *testing.T) {
	repo := t.TempDir()
	files := []string{"app/api.py", "app/db.py"}
	writePy(t, repo, files[0], "from app.db import first\nfrom app.db import second as other\n")
	writePy(t, repo, files[1], "def first(): pass\ndef second(): pass\n")
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	sites := map[int]bool{}
	refs := 0
	for _, f := range ff {
		if f.File != files[0] {
			continue
		}
		if f.Kind == facts.KindDependency {
			sites[f.Line] = true
			if f.PropString(facts.PropTargetFile) != files[1] || importTargetFile(f) != files[1] {
				t.Errorf("line %d: target_file = %q", f.Line, importTargetFile(f))
			}
		}
		if f.Kind == facts.KindFileRef {
			refs++
			imports := 0
			for _, r := range f.Relations {
				if r.Kind == facts.RelImports && r.Target == files[1] {
					imports++
				}
			}
			if imports != 1 {
				t.Errorf("file relay has %d imports to %s, want 1", imports, files[1])
			}
		}
	}
	if len(sites) != 2 || !sites[1] || !sites[2] || refs != 1 {
		t.Fatalf("sites = %v, file refs = %d", sites, refs)
	}
}

func TestPythonImportEndpointsDoNotCollideWithSymbols(t *testing.T) {
	repo := t.TempDir()
	files := []string{"app/api.py", "app/db.py", "app/model.py"}
	writePy(t, repo, files[0], "import app.db\n")
	writePy(t, repo, files[1], "import app.model\ndef py(): pass\n")
	writePy(t, repo, files[2], "class Model: pass\n")
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	foundSymbol, foundImport := false, false
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && f.Name == files[1] {
			foundSymbol = true
		}
		if f.Kind == facts.KindFileRef && f.Name == files[1] {
			t.Error("file endpoint collides with the py function")
		}
		if f.Kind == facts.KindDependency && f.File == files[0] {
			foundImport = true
			if importTarget(f) == files[1] || importTargetFile(f) == files[1] {
				t.Error("import bound to the py function instead of its module")
			}
		}
	}
	if !foundSymbol || !foundImport {
		t.Fatal("missing collision fixture symbol or import")
	}
}

func importTargetFile(f facts.Fact) string {
	for _, r := range f.Relations {
		if r.Kind == facts.RelImports {
			return r.TargetFile
		}
	}
	return ""
}
