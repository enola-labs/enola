package bootstrap_test

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/enola-labs/enola/pkg/bootstrap"
	"github.com/enola-labs/enola/pkg/plugin"
)

// fuzzSlots are the file names a fuzzed input is written under. The index is part
// of each corpus entry, so the list only grows at the end: reordering it would
// re-aim every committed entry at another language.
var fuzzSlots = []string{
	"src/a.go", "go.mod",
	"src/a.ts", "src/a.tsx", "src/a.js", "package.json",
	"src/a.py", "pyproject.toml",
	"src/A.java", "src/a.kt", "src/a.vue", "src/a.scala",
	"src/a.swift", "Package.swift",
	"src/a.rs", "Cargo.toml",
	"src/a.rb", "Gemfile",
	"src/a.php", "src/a.svelte",
	"lib/a.dart", "pubspec.yaml",
	"src/A.cs", "src/a.csproj",
	"src/a.c", "src/a.h", "src/a.cpp",
	"api/a.proto", "infra/main.tf", "api/openapi.yaml",
	"app/views/a.html.erb", "schemas/a.avsc", "policy/a.rego", "chart/templates/d.yaml",
	"models/a.sql", "views/a.view.lkml", "src/a.metal", "api/asyncapi.yaml",
	"schemas/a.sd", "src/a.gts", "chart/Chart.yaml", "k8s/deploy.yaml",
	"roles/x/tasks/main.yml", "app/a.hbs", "a.graphql",
}

// slotFor picks the slot a fixture file seeds: the one with the same base name,
// else the same extension.
func slotFor(rel string) (int, bool) {
	base, ext := path.Base(rel), path.Ext(rel)
	for i, s := range fuzzSlots {
		if path.Base(s) == base {
			return i, true
		}
	}
	for i, s := range fuzzSlots {
		if ext != "" && path.Ext(s) == ext && !strings.Contains(path.Base(s), ".json") {
			return i, true
		}
	}
	return 0, false
}

// FuzzExtract feeds one file to every extractor that owns its name, and to every
// extractor that owns no file names and finds its inputs itself (OpenAPI, Helm,
// Kubernetes, Ansible and the like), over a repository holding only that file.
// Extractors parse whatever source a user points them at; none may panic on any of
// it. The engine records a panic as a parse error rather than dying (internal/engine's
// recoverPlugin), but that is the backstop: a panic still loses the extractor's whole
// output for the repository.
//
// The seed corpus is every fixture repository's files, so plain `go test` runs the
// extractors over all of them once. Fuzz with:
//
//	go test ./pkg/bootstrap -run '^$' -fuzz FuzzExtract -fuzztime 5m
func FuzzExtract(f *testing.F) {
	root := filepath.Join("..", "..", "internal", "engine", "testdata", "repos")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		slot, ok := slotFor(filepath.ToSlash(p))
		if !ok {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 64<<10 {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		f.Add(uint8(slot), data)
		return nil
	})
	if err != nil {
		f.Fatal(err)
	}

	eng, _, err := bootstrap.NewEngine(bootstrap.Options{
		ConfigPath: filepath.Join(f.TempDir(), "no-such-config.yaml"),
	})
	if err != nil {
		f.Fatal(err)
	}
	exts := eng.Extractors()

	f.Fuzz(func(t *testing.T, slot uint8, data []byte) {
		rel := fuzzSlots[int(slot)%len(fuzzSlots)]
		dir := t.TempDir()
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, data, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, ext := range exts {
			if owner, ok := ext.(plugin.FileOwner); ok && !owner.OwnsFile(rel) {
				continue
			}
			func() {
				defer func() {
					if v := recover(); v != nil {
						t.Fatalf("extractor %s panicked on %s: %v\n%s", ext.Name(), rel, v, debug.Stack())
					}
				}()
				_, _ = ext.Extract(context.Background(), dir, []string{rel})
			}()
		}
	})
}
