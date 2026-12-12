package phpextractor

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// composerManifest is the part of a composer.json that says whether the package
// is installed by others and where its classes live.
type composerManifest struct {
	Name     string           `json:"name"`
	Type     string           `json:"type"`
	Replace  map[string]any   `json:"replace"`
	Autoload composerAutoload `json:"autoload"`
}

type composerAutoload struct {
	PSR4     map[string]any `json:"psr-4"`
	PSR0     map[string]any `json:"psr-0"`
	Classmap []string       `json:"classmap"`
}

// publishedRoots returns the directories, relative to the repository, whose code
// ships in a Composer package other projects install. A package counts when its
// manifest says "type": "library", or when another manifest in the repository
// lists it under "replace", which is how a monorepo splits the packages it
// publishes (its core package and its extensions). A missing type is Composer's
// default of library, but applications leave it out too (a platform's app, a site),
// so it does not count on its own. A project, a manifest under a test
// path and one under vendor/ never count. The roots are the package's autoload
// directories.
func publishedRoots(repoPath string, files []string) []string {
	type manifest struct {
		dir string
		m   composerManifest
	}
	var manifests []manifest
	replaced := map[string]bool{}
	for _, rel := range files {
		if filepath.Base(rel) != "composer.json" || facts.IsTestPath(rel) || underVendor(rel) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(repoPath, rel))
		if err != nil {
			continue
		}
		var m composerManifest
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		for name := range m.Replace {
			replaced[name] = true
		}
		manifests = append(manifests, manifest{dir: factpath.Dir(rel), m: m})
	}
	seen := map[string]bool{}
	var roots []string
	for _, mf := range manifests {
		m := mf.m
		if m.Name == "" || m.Type == "project" || m.Type == "metapackage" {
			continue
		}
		if m.Type != "library" && !replaced[m.Name] {
			continue
		}
		for _, d := range m.Autoload.dirs() {
			root := joinRel(mf.dir, d)
			if !seen[root] {
				seen[root] = true
				roots = append(roots, root)
			}
		}
	}
	sort.Strings(roots)
	return roots
}

// dirs returns the autoload directories, as the manifest writes them.
func (a composerAutoload) dirs() []string {
	var out []string
	for _, m := range []map[string]any{a.PSR4, a.PSR0} {
		for _, v := range m {
			switch v := v.(type) {
			case string:
				out = append(out, v)
			case []any:
				for _, s := range v {
					if s, ok := s.(string); ok {
						out = append(out, s)
					}
				}
			}
		}
	}
	for _, c := range a.Classmap {
		if !strings.HasSuffix(c, ".php") {
			out = append(out, c)
		}
	}
	return out
}

// joinRel joins an autoload directory to its manifest's directory, as a path
// relative to the repository ("." for its root).
func joinRel(dir, sub string) string {
	return path.Join(dir, factpath.Slash(sub))
}

func underVendor(rel string) bool {
	return rel == "vendor" || strings.HasPrefix(rel, "vendor/") || strings.Contains(rel, "/vendor/")
}

// markPublished sets facts.PropPublished on every module at or below a published
// root. A module is a directory of PHP files, so a package's namespace tree is
// marked directory by directory.
func markPublished(all []facts.Fact, roots []string) {
	if len(roots) == 0 {
		return
	}
	for i := range all {
		if all[i].Kind != facts.KindModule {
			continue
		}
		for _, root := range roots {
			if within(all[i].Name, root) {
				all[i].SetProp(facts.PropPublished, true)
				break
			}
		}
	}
}

func within(dir, root string) bool {
	return root == "." || dir == root || strings.HasPrefix(dir, root+"/")
}
