package cppextractor

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/extractors/spmmanifest"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// A SwiftPM C target is one module: SwiftPM compiles the C sources under the
// target's directory into it, and exposes the headers of its include/ directory as
// that module's interface. The walk names a module by its directory, which would
// make the target's include/ a module of its own, so a function declared in the
// header and defined in the .c file would be two symbols in two modules. The pass
// below folds every directory under a target into the target's module, merges what
// the fold makes share a name, and carries the target's SwiftPM identity.
//
// The manifest is not a file this extractor owns, so it is read from disk; AffectsKey
// keeps the cache sound when it changes.

const spmManifestName = "Package.swift"

// AffectsKey implements plugin.KeyDependent: a Package.swift decides which
// directories form one C module, and an Objective-C source which headers are shared
// with Metal.
func (e *CppExtractor) AffectsKey(relFile string) bool {
	return isHostSource(relFile) || path.Base(filepath.ToSlash(relFile)) == spmManifestName
}

// spmTarget is a SwiftPM target that holds C-family sources.
type spmTarget struct {
	pkg    string
	target spmmanifest.Target
}

// spmCTargets finds the SwiftPM targets the C-family files sit in, keyed by target
// directory. A manifest is looked for in every ancestor directory of a file, as
// SwiftPM finds a package root; most repositories have none, and pay one stat per
// directory.
func spmCTargets(repoPath string, files []string) map[string]spmTarget {
	manifests := map[string]*spmmanifest.Manifest{} // dir -> parsed manifest, nil when none
	manifestAt := func(dir string) *spmmanifest.Manifest {
		if m, ok := manifests[dir]; ok {
			return m
		}
		manifests[dir] = nil
		rel := factpath.Join(dir, spmManifestName)
		src, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(rel)))
		if err != nil {
			return nil
		}
		if m, ok := spmmanifest.Parse(src, rel); ok {
			manifests[dir] = &m
		}
		return manifests[dir]
	}
	out := map[string]spmTarget{}
	for _, f := range files {
		for d := factpath.Dir(f); ; d = factpath.Dir(d) {
			if m := manifestAt(d); m != nil {
				for _, t := range m.Targets {
					if f == t.Dir || strings.HasPrefix(f, t.Dir+"/") {
						out[t.Dir] = spmTarget{pkg: m.Package, target: t}
					}
				}
			}
			if d == "." || d == "" || d == factpath.Dir(d) {
				break
			}
		}
	}
	return out
}

// foldSPMTargets renames every fact under a SwiftPM C target's subdirectories into
// the target's module and gives the target one module fact.
func foldSPMTargets(allFacts []facts.Fact, targets map[string]spmTarget) []facts.Fact {
	if len(targets) == 0 {
		return allFacts
	}
	// Every module directory under a target folds into it.
	fold := map[string]string{}
	for i := range allFacts {
		if allFacts[i].Kind != facts.KindModule {
			continue
		}
		if t := enclosingTarget(allFacts[i].Name, targets); t != "" {
			fold[allFacts[i].Name] = t
		}
	}
	if len(fold) == 0 {
		return allFacts
	}
	// Longest directory first, so a nested directory is not renamed by its parent's
	// shorter prefix.
	dirs := make([]string, 0, len(fold))
	for d := range fold {
		dirs = append(dirs, d)
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	rename := func(name string) string {
		for _, d := range dirs {
			if name == d {
				return fold[d]
			}
			if strings.HasPrefix(name, d+".") {
				return fold[d] + name[len(d):]
			}
		}
		return name
	}

	merged := map[string]*facts.Fact{} // target dir -> its one module fact
	var order []string
	out := allFacts[:0]
	for _, f := range allFacts {
		if f.Kind == facts.KindModule {
			if t, ok := fold[f.Name]; ok {
				m := merged[t]
				if m == nil {
					st := targets[t]
					role := facts.ModuleRoleProduction
					if st.target.IsTest() {
						role = facts.ModuleRoleTest
					}
					m = &facts.Fact{Kind: facts.KindModule, Name: t, File: t, Props: map[string]any{
						"language":    langC,
						"spm_target":  st.target.Name,
						"spm_package": st.pkg,
						"module_role": role,
					}}
					merged[t] = m
					order = append(order, t)
				}
				if f.PropString("language") == langCpp {
					m.SetProp("language", langCpp)
				}
				for _, r := range f.Relations {
					r.Target = rename(r.Target)
					m.Relations = append(m.Relations, r)
				}
				continue
			}
		}
		f.Name = renameDependency(f, rename)
		rels := f.Relations[:0]
		for _, r := range f.Relations {
			r.Target = rename(r.Target)
			rels = append(rels, r)
		}
		f.Relations = rels
		for k, v := range f.Props {
			switch v := v.(type) {
			case string:
				if n := rename(v); n != v {
					f.SetProp(k, n)
				}
			case []string:
				for i := range v {
					v[i] = rename(v[i])
				}
			}
		}
		// An #include between two files of the target is now inside one module.
		if f.Kind == facts.KindDependency && selfInclude(f, fold) {
			continue
		}
		out = append(out, f)
	}
	for _, t := range order {
		out = append(out, *merged[t])
	}
	// No macro table here: this folds the files of one C target, as it did before
	// dedupeSymbols took one.
	return dedupeSymbols(out, func(string) bool { return false })
}

// enclosingTarget returns the directory of the target dir belongs to, or "". A
// directory the target's `sources:` or `exclude:` leaves out stays its own module:
// folded, its same-named file-local definitions would merge with the target's.
func enclosingTarget(dir string, targets map[string]spmTarget) string {
	best := ""
	for t, st := range targets {
		if st.target.Contains(dir) && len(t) > len(best) {
			best = t
		}
	}
	return best
}

// renameDependency renames both ends of a dependency fact's "a -> b" name.
func renameDependency(f facts.Fact, rename func(string) string) string {
	if f.Kind != facts.KindDependency {
		return rename(f.Name)
	}
	from, to, ok := strings.Cut(f.Name, " -> ")
	if !ok {
		return f.Name
	}
	return rename(from) + " -> " + rename(to)
}

// selfInclude reports an include dependency whose file and target both fold into
// the same target module.
func selfInclude(f facts.Fact, fold map[string]string) bool {
	from, ok := fold[factpath.Dir(f.File)]
	if !ok {
		return false
	}
	for _, r := range f.Relations {
		if r.Kind != facts.RelImports || r.Target == from {
			continue
		}
		// The header file an include lands on is inside the target when the
		// directory holding it folds into the same module.
		if cfamily.IsHeader(r.Target) && fold[factpath.Dir(r.Target)] == from {
			continue
		}
		return false
	}
	return true
}
