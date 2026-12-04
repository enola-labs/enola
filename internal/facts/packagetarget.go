package facts

import "strings"

// wireIndex is what WriteJSONL reads beside the facts for every line, built once per
// write: the names each repository imports from outside (externalRoots), the
// packages its manifests declare (declaredPackages), and the top-level directories
// its files are in (topDirs).
type wireIndex struct {
	roots    map[string]map[string]string
	packages map[string]map[string]map[string]int
	dirs     map[string]map[string]bool
}

func (s *Store) wireIndexes() *wireIndex {
	return &wireIndex{roots: s.externalRoots(), packages: s.declaredPackages(), dirs: s.topDirs()}
}

// topDirs maps each repository to the first path segments of its facts' files that
// are directories. The caller must hold s.mu.
func (s *Store) topDirs() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for file, idxs := range s.byFile {
		dir, _, ok := strings.Cut(file, "/")
		if !ok || dir == "" {
			continue
		}
		for _, i := range idxs {
			repo := s.facts[i].Repo
			if out[repo] == nil {
				out[repo] = map[string]bool{}
			}
			out[repo][dir] = true
		}
	}
	return out
}

// importEcosystem is the package ecosystem an import written in a language is
// installed from. A language with no manifest ecosystem has no entry.
var importEcosystem = map[string]string{
	"python":     EcosystemPyPI,
	"typescript": EcosystemNPM,
	"javascript": EcosystemNPM,
	"vue":        EcosystemNPM,
	"svelte":     EcosystemNPM,
	"go":         EcosystemGo,
	"rust":       EcosystemCargo,
	"ruby":       EcosystemRubyGems,
	"dart":       EcosystemPub,
}

// declaredPackages maps each repository and ecosystem to its declared packages
// (dependency facts with `type: package`), keyed by packageKey of their
// package_name. The manifests extractor writes one fact per package and repository,
// so a key names one fact. The caller must hold s.mu.
func (s *Store) declaredPackages() map[string]map[string]map[string]int {
	out := map[string]map[string]map[string]int{}
	for _, i := range s.byKind[KindDependency] {
		f := &s.facts[i]
		if f.PropString("type") != TypePackage {
			continue
		}
		eco, name := f.PropString("ecosystem"), f.PropString("package_name")
		if eco == "" || name == "" {
			continue
		}
		byEco := out[f.Repo]
		if byEco == nil {
			byEco = map[string]map[string]int{}
			out[f.Repo] = byEco
		}
		if byEco[eco] == nil {
			byEco[eco] = map[string]int{}
		}
		key := packageKey(eco, name)
		if prev, ok := byEco[eco][key]; ok && !sameIdentity(s.facts[prev], *f) {
			byEco[eco][key] = -1 // two facts for one key: no id rather than a guess
			continue
		}
		byEco[eco][key] = i
	}
	return out
}

// packageKey is the form under which an ecosystem compares package names: PyPI's
// are case- and separator-insensitive (PEP 503), and Cargo's `-` is `_` in code.
func packageKey(eco, name string) string {
	switch eco {
	case EcosystemPyPI:
		var b strings.Builder
		sep := false
		for _, r := range strings.ToLower(name) {
			if r == '-' || r == '_' || r == '.' {
				sep = true
				continue
			}
			if sep && b.Len() > 0 {
				b.WriteByte('-')
			}
			sep = false
			b.WriteRune(r)
		}
		return b.String()
	case EcosystemCargo:
		return strings.ReplaceAll(name, "-", "_")
	}
	return name
}

// packageCandidates are the package names an import target can stand for, most
// specific first. Each is a reading of how the ecosystem spells an import of a
// package, not a guess at a different name: `google.cloud.storage` is the
// distribution google-cloud-storage or a module of google-cloud or of google, and
// `yaml` is never PyYAML.
func packageCandidates(eco, target string) []string {
	switch eco {
	case EcosystemNPM:
		parts := strings.SplitN(target, "/", 3)
		if strings.HasPrefix(target, "@") {
			if len(parts) < 2 {
				return nil
			}
			return []string{parts[0] + "/" + parts[1]}
		}
		return []string{parts[0]}
	case EcosystemPub:
		name, _, _ := strings.Cut(strings.TrimPrefix(target, "package:"), "/")
		return []string{name}
	case EcosystemCargo:
		name, _, _ := strings.Cut(strings.TrimPrefix(target, "::"), "::")
		return []string{name}
	case EcosystemGo:
		return prefixes(target, "/", "/")
	case EcosystemPyPI:
		return prefixes(target, ".", ".")
	case EcosystemRubyGems:
		// `require "rspec/core"` is the gem rspec-core; a gem's own path is under its
		// name.
		return prefixes(target, "/", "-")
	}
	return nil
}

// prefixes are target's leading runs of sep-separated segments, longest first, each
// joined with join.
func prefixes(target, sep, join string) []string {
	parts := strings.Split(target, sep)
	out := make([]string, 0, len(parts))
	for n := len(parts); n > 0; n-- {
		out = append(out, strings.Join(parts[:n], join))
	}
	return out
}

// declaredPackage is the index of the package fact an external import of f names, or
// -1: f is a dependency whose source is external, written in a language whose
// ecosystem its repository's manifests declare, and the target is a spelling of one
// of those packages. The caller must hold s.mu.
func (s *Store) declaredPackage(f *Fact, r Relation, idx *wireIndex) int {
	if idx == nil || f.Kind != KindDependency || r.Kind != RelImports || f.PropString(PropSource) != DepSourceExternal {
		return -1
	}
	eco := importEcosystem[f.PropString("language")]
	declared := idx.packages[f.Repo][eco]
	if len(declared) == 0 {
		return -1
	}
	for _, name := range packageCandidates(eco, r.Target) {
		if i, ok := declared[packageKey(eco, name)]; ok && name != "" {
			return i
		}
	}
	return -1
}

// externalImportOfOwnPath reports an import of f whose source is outside the
// repository landing by name on one of the repository's own facts. The extractor
// classified the import as not the repository's, so such a fact only shares its
// name: `import "svelte"` is the npm package and not the svelte/ directory, `import
// datasets` the PyPI package and not a table called datasets. A fact of another
// loaded repository can still be what the import names.
func externalImportOfOwnPath(f *Fact, r Relation, tf Fact) bool {
	if f.Kind != KindDependency || r.Kind != RelImports || externalSource(f.PropString(PropSource)) == "" {
		return false
	}
	return tf.Repo == f.Repo
}
