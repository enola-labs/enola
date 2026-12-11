package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func loadIgnoreYAML(t *testing.T, body string) *Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mcp-arch.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

// A config that ignored one directory of its own replaced the built-in list, so
// .next/, dist/ and every other build directory were indexed again. The docs have
// always said to "add" a glob to ignore:, and now that is what happens.
func TestLoad_OwnIgnoreAddsToTheBuiltInList(t *testing.T) {
	cfg := loadIgnoreYAML(t, "repo: \".\"\nignore:\n  - \"data/**\"\n")
	if !slices.Contains(cfg.Ignore, "data/**") {
		t.Errorf("the file's own glob is missing from %v", cfg.Ignore)
	}
	for _, g := range Default().Ignore {
		if !slices.Contains(cfg.Ignore, g) {
			t.Errorf("built-in glob %q was dropped", g)
		}
	}
}

func TestLoad_BangRemovesABuiltInGlob(t *testing.T) {
	if !slices.Contains(Default().Ignore, "**/.next/**") {
		t.Fatal("fixture assumption: **/.next/** is a built-in glob")
	}
	cfg := loadIgnoreYAML(t, "repo: \".\"\nignore:\n  - \"!**/.next/**\"\n")
	if slices.Contains(cfg.Ignore, "**/.next/**") {
		t.Error("!**/.next/** should have removed the built-in glob")
	}
	for _, g := range cfg.Ignore {
		if g[0] == '!' {
			t.Errorf("a removal entry %q leaked into the list", g)
		}
	}
}

// A config written as a full copy of the built-in list, as enola's own is, adds no
// second copy of any glob. (The built-in list repeats **/build/** itself; that is left
// alone, as removing it would change every existing snapshot's config hash.)
func TestLoad_ListMirroringTheDefaultsAddsNoDuplicates(t *testing.T) {
	body := "repo: \".\"\nignore:\n"
	for _, g := range Default().Ignore {
		body += "  - \"" + g + "\"\n"
	}
	count := func(list []string) map[string]int {
		m := map[string]int{}
		for _, g := range list {
			m[g]++
		}
		return m
	}
	builtin := count(Default().Ignore)
	for g, n := range count(loadIgnoreYAML(t, body).Ignore) {
		if n > builtin[g] {
			t.Errorf("glob %q appears %d times, %d in the built-in list", g, n, builtin[g])
		}
	}
}

func TestLoad_RespectGitignoreDefaultsOn(t *testing.T) {
	if !loadIgnoreYAML(t, "repo: \".\"\n").GitignoreEnabled() {
		t.Error("respect_gitignore should default to on")
	}
	if loadIgnoreYAML(t, "repo: \".\"\nrespect_gitignore: false\n").GitignoreEnabled() {
		t.Error("respect_gitignore: false should turn it off")
	}
}
