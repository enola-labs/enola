package phpextractor

import (
	"context"
	"sort"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A Composer package others install publishes its autoload directories: one typed
// library, and one a monorepo root lists under replace whatever its type. An
// application, a package with no type nobody replaces and a test fixture publish
// nothing.
func TestComposerPackagesMarkPublishedModules(t *testing.T) {
	php := "<?php\nnamespace X;\nclass A {}\n"
	files := map[string]string{
		"composer.json": `{"name": "acme/monorepo", "replace": {"acme/core": "self.version", "acme/ext": "self.version"},
			"autoload": {"psr-4": {"Acme\\": "core/src", "Acme\\Ext\\": "ext/src"}}}`,
		"core/composer.json":             `{"name": "acme/core", "autoload": {"psr-4": {"Acme\\": "src/"}}}`,
		"core/src/Extend/A.php":          php,
		"core/src/Root.php":              php,
		"core/bin/tool.php":              php,
		"ext/composer.json":              `{"name": "acme/ext", "type": "acme-extension", "autoload": {"psr-4": {"Acme\\Ext\\": ["src/"]}}}`,
		"ext/src/A.php":                  php,
		"lib/composer.json":              `{"name": "acme/lib", "type": "library", "autoload": {"psr-4": {"Lib\\": ""}}}`,
		"lib/Util/A.php":                 php,
		"app/composer.json":              `{"name": "acme/site", "type": "project", "autoload": {"psr-4": {"App\\": "app/"}}}`,
		"app/app/A.php":                  php,
		"plugin/composer.json":           `{"name": "acme/plugin", "autoload": {"psr-4": {"Plugin\\": "lib/"}}}`,
		"plugin/lib/A.php":               php,
		"tests/fixtures/p/composer.json": `{"name": "acme/fixture", "type": "library", "autoload": {"psr-4": {"F\\": "src/"}}}`,
		"tests/fixtures/p/src/A.php":     php,
	}
	dir := writeRepo(t, files)
	var rels []string
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	result, err := New().Extract(context.Background(), dir, rels)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	got := map[string]bool{}
	for _, f := range result {
		if f.Kind == facts.KindModule {
			got[f.Name] = f.PropBool(facts.PropPublished)
		}
	}
	want := map[string]bool{
		"core/src/Extend":      true,
		"core/src":             true,
		"core/bin":             false, // outside the package's autoload roots
		"ext/src":              true,
		"lib/Util":             true,
		"app/app":              false,
		"plugin/lib":           false,
		"tests/fixtures/p/src": false,
	}
	for mod, published := range want {
		have, ok := got[mod]
		if !ok {
			t.Errorf("no module %s; have %v", mod, got)
			continue
		}
		if have != published {
			t.Errorf("module %s published = %v, want %v", mod, have, published)
		}
	}
}
