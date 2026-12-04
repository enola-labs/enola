package facts

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// An external import of a package the repository's manifests declare carries that
// package fact's id, each ecosystem read the way it spells an import; the target stays
// as written. An import in another language's ecosystem, one of an undeclared package,
// and a stdlib import get none, and an external import no longer lands by name on a
// directory of the repository that shares the package's name.
func TestWriteJSONLExternalImportTargetsItsDeclaredPackage(t *testing.T) {
	s := NewStore()
	pkg := func(eco, name, purl string) Fact {
		return Fact{Kind: KindDependency, Name: purl, File: "manifest", Repo: "r",
			Props: map[string]any{"type": TypePackage, "ecosystem": eco, "package_name": name}}
	}
	imp := func(lang, src, target string) Fact {
		return Fact{Kind: KindDependency, Name: lang + " -> " + target, File: "src/a", Repo: "r",
			Props:     map[string]any{"language": lang, PropSource: src},
			Relations: []Relation{{Kind: RelImports, Target: target}}}
	}
	s.Add(
		pkg(EcosystemPyPI, "fastapi-users", "pkg:pypi/fastapi-users"),
		pkg(EcosystemPyPI, "google-cloud-storage", "pkg:pypi/google-cloud-storage"),
		pkg(EcosystemPyPI, "PyYAML", "pkg:pypi/pyyaml"),
		pkg(EcosystemNPM, "@eslint/eslintrc", "pkg:npm/@eslint/eslintrc"),
		pkg(EcosystemNPM, "lodash", "pkg:npm/lodash"),
		pkg(EcosystemNPM, "svelte", "pkg:npm/svelte"),
		pkg(EcosystemNPM, "uuid", "pkg:npm/uuid"),
		pkg(EcosystemCargo, "aes-gcm", "pkg:cargo/aes-gcm"),
		pkg(EcosystemGo, "gopkg.in/yaml.v3", "pkg:golang/gopkg.in/yaml.v3"),
		pkg(EcosystemRubyGems, "rspec-core", "pkg:gem/rspec-core"),
		pkg(EcosystemPub, "http", "pkg:pub/http"),
		imp("python", DepSourceExternal, "fastapi_users.db"),
		imp("python", DepSourceExternal, "google.cloud.storage"),
		imp("python", DepSourceExternal, "yaml"),
		imp("python", DepSourceExternal, "uuid"),
		imp("python", DepSourceStdlib, "json"),
		imp("typescript", DepSourceExternal, "@eslint/eslintrc"),
		imp("typescript", DepSourceExternal, "lodash/fp"),
		imp("typescript", DepSourceExternal, "svelte"),
		imp("javascript", DepSourceExternal, "undeclared"),
		imp("rust", DepSourceExternal, "aes_gcm::Aes256Gcm"),
		imp("go", DepSourceExternal, "gopkg.in/yaml.v3"),
		imp("ruby", DepSourceExternal, "rspec/core/rake_task"),
		imp("dart", DepSourceExternal, "package:http/http.dart"),
		imp("typescript", DepSourceInternal, "svelte/src/lib"),
		Fact{Kind: KindModule, Name: "svelte", File: "svelte", Repo: "r"},
		Fact{Kind: KindModule, Name: "svelte/src/lib", File: "svelte/src/lib", Repo: "r"},
	)
	var buf bytes.Buffer
	if err := s.WriteJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	idOf := map[string]string{}
	got := map[string]string{} // source fact name -> name of the fact its target_id is
	ids := map[string]string{}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	for _, line := range lines {
		var raw struct {
			Name      string              `json:"name"`
			ID        string              `json:"id"`
			Relations []map[string]string `json:"relations"`
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatal(err)
		}
		idOf[raw.ID] = raw.Name
		for _, r := range raw.Relations {
			ids[raw.Name] = r["target_id"]
			if r["target"] == "" {
				t.Errorf("%s lost its target", raw.Name)
			}
		}
	}
	for name, id := range ids {
		got[name] = idOf[id]
	}
	for source, want := range map[string]string{
		"python -> fastapi_users.db":     "pkg:pypi/fastapi-users",
		"python -> google.cloud.storage": "pkg:pypi/google-cloud-storage",
		"python -> yaml":                 "",
		"python -> uuid":                 "",
		"python -> json":                 "",
		"typescript -> @eslint/eslintrc": "pkg:npm/@eslint/eslintrc",
		"typescript -> lodash/fp":        "pkg:npm/lodash",
		"typescript -> svelte":           "pkg:npm/svelte",
		"javascript -> undeclared":       "",
		"rust -> aes_gcm::Aes256Gcm":     "pkg:cargo/aes-gcm",
		"go -> gopkg.in/yaml.v3":         "pkg:golang/gopkg.in/yaml.v3",
		"ruby -> rspec/core/rake_task":   "pkg:gem/rspec-core",
		"dart -> package:http/http.dart": "pkg:pub/http",
		"typescript -> svelte/src/lib":   "svelte/src/lib",
	} {
		if got[source] != want {
			t.Errorf("%s: target_id names %q, want %q", source, got[source], want)
		}
	}
}

// An external import of a package nothing declares does not land by name on a fact
// of the repository that shares its name: a directory, a table.
func TestWriteJSONLExternalImportIsNotTheSameNamedOwnFact(t *testing.T) {
	s := NewStore()
	s.Add(
		Fact{Kind: KindDependency, Name: "web -> svelte", File: "web/a.ts", Repo: "r",
			Props:     map[string]any{"language": "typescript", PropSource: DepSourceExternal},
			Relations: []Relation{{Kind: RelImports, Target: "svelte"}}},
		Fact{Kind: KindModule, Name: "svelte", File: "svelte", Repo: "r"},
		Fact{Kind: KindDependency, Name: "evals -> datasets", File: "evals/load.py", Repo: "r",
			Props:     map[string]any{"language": "python", PropSource: DepSourceExternal},
			Relations: []Relation{{Kind: RelImports, Target: "datasets"}}},
		Fact{Kind: KindStorage, Name: "datasets", File: "app/models.py", Repo: "r"},
	)
	var buf bytes.Buffer
	if err := s.WriteJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, `"target_id"`) {
		t.Errorf("an external import took an own fact's id:\n%s", out)
	}
	if n := strings.Count(out, `"target_origin":"external"`); n != 2 {
		t.Errorf("%d imports marked external, want both:\n%s", n, out)
	}
}
