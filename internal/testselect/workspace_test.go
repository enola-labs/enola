package testselect

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWorkspaceModulesReadsTheUseDirectives(t *testing.T) {
	repo := t.TempDir()
	if got := workspaceModules(repo); got != nil {
		t.Fatalf("no go.work uses nothing: %q", got)
	}
	work := "go 1.22\n\n// a comment\nuse ./single\nuse (\n\t. // skip:lint\n\t./apps/a\n\t\"./quoted\"\n\t../outside\n\t/abs/path\n)\n"
	if err := os.WriteFile(filepath.Join(repo, "go.work"), []byte(work), 0o644); err != nil {
		t.Fatal(err)
	}
	want := []string{"single", ".", "apps/a", "quoted"}
	if got := workspaceModules(repo); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A full run with no Go module holding the change has no go test command: at a root
// that is no module it fails, and a nested module elsewhere is not what changed.
func TestPlaceModulesNamesNoCommandWithoutAGoModule(t *testing.T) {
	py := []File{{Path: "src/app/service.py"}}

	repo := t.TempDir()
	sel := Selection{Full: true}
	placeModules(&sel, repo, nil, py)
	if sel.NoCommand == "" || len(sel.Commands) != 0 {
		t.Errorf("no module: no_command %q, commands %q", sel.NoCommand, sel.Commands)
	}

	nested := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nested, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "tools", "go.mod"), []byte("module tools\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sel = Selection{Full: true}
	placeModules(&sel, nested, []string{"tools"}, py)
	if sel.NoCommand == "" || len(sel.Commands) != 0 {
		t.Errorf("nested module only: no_command %q, commands %q", sel.NoCommand, sel.Commands)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sel = Selection{Full: true}
	placeModules(&sel, root, []string{"."}, py)
	if sel.NoCommand != "" || !slices.Equal(sel.Commands, []string{"go test ./..."}) {
		t.Errorf("root module: no_command %q, commands %q", sel.NoCommand, sel.Commands)
	}

	// Not a full run: nothing to say, even with no module.
	sel = Selection{}
	placeModules(&sel, repo, nil, py)
	if sel.NoCommand != "" {
		t.Errorf("not full: no_command %q", sel.NoCommand)
	}
}
