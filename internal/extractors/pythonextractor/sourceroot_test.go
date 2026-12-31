package pythonextractor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func extractTree(t *testing.T, files map[string]string) map[string]facts.Fact {
	t.Helper()
	dir := t.TempDir()
	var rel []string
	for name, content := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		rel = append(rel, name)
	}
	all, err := New().Extract(context.Background(), dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]facts.Fact{}
	for _, f := range all {
		out[f.Kind+" "+f.Name] = f
	}
	return out
}

func TestExtract_SrcWithAnInitFileIsStillWhereImportsStart(t *testing.T) {
	files := map[string]string{
		"pyproject.toml":        "[project]\nname = \"shop\"\ndependencies = [\"redis>=4\"]\n",
		"src/__init__.py":       "",
		"src/shop/__init__.py":  "",
		"src/shop/pay.py":       "class Pay:\n    pass\n",
		"src/shop/front.py":     "from .pay import Pay\n",
		"src/shop/third.py":     "from shop.front import Pay\nimport redis\n\ndef go2():\n    redis.connect()\n    return Pay()\n",
		"src/redis/__init__.py": "def connect():\n    pass\n",
		"a/contract.yaml":       "name: pay\ncontract_version: {major: 1, minor: 0, patch: 0}\nnode_type: EFFECT_GENERIC\nhandler:\n  module: shop.pay\n  class: Pay\n",
	}
	got := extractTree(t, files)
	if f := got["symbol src/shop/third.go2"]; !hasRel(f, facts.RelInstantiates, "src/shop/pay.Pay") {
		t.Errorf("go2: %v, want instantiates src/shop/pay.Pay", f.Relations)
	} else if hasRel(f, facts.RelCalls, "src/redis/__init__.connect") {
		t.Errorf("go2 calls the project's own redis, which it declares as a library: %v", f.Relations)
	}
	if f := got["file_ref a/contract.yaml"]; !hasRel(f, facts.RelCalls, "src/shop/pay.Pay") {
		t.Errorf("contract: %v, want its handler", f.Relations)
	}
	if m := got["module src/shop"]; m.PropString(facts.PropImportPackage) != "shop" {
		t.Errorf("src/shop is imported as %q, want shop", m.PropString(facts.PropImportPackage))
	}

	// A project that imports `src` has it as its package, and pay is no import root.
	files["src/shop/front.py"] = "from src.shop.pay import Pay\n"
	got = extractTree(t, files)
	if f := got["symbol src/shop/third.go2"]; hasRel(f, facts.RelInstantiates, "src/shop/pay.Pay") {
		t.Errorf("go2 resolves shop where src is the package: %v", f.Relations)
	}
}

func TestRequires(t *testing.T) {
	for text, want := range map[string]bool{
		"redis>=4": true, "redis": true, "  \"redis[hiredis]>=4\",": true, "redis = \"^4\"": true,
		"dependencies = [\"a\", \"redis\"]": true, "install_requires=['Redis']": true,
		"name = \"redis\"": false, "packages = [\"redis\"]": false, "redis = \"redis.cli:main\"": false,
		"aioredis==2": false, "redis-py==1": false, "": false,
	} {
		if requires(text, "redis") != want {
			t.Errorf("requires(%q) = %v", text, !want)
		}
	}
	if !requires("my-lib==1", "my_lib") {
		t.Error("my-lib is imported as my_lib")
	}
}
