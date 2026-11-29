package pythonextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

type pyImportFiles struct {
	index suffixIndex
	files map[string][]string
}

func newPyImportFiles(fileModules map[string]bool, layout *pyLayout) pyImportFiles {
	origins := map[string]bool{}
	files := map[string][]string{}
	for stem := range fileModules {
		origin := stem
		if isInitFile(stem + ".py") {
			origin = fileDir(stem)
		}
		origins[origin] = true
		files[origin] = append(files[origin], stem+".py")
	}
	return pyImportFiles{index: buildSuffixIndex(origins, layout), files: files}
}

func (p pyImportFiles) resolve(raw, importerDir string) string {
	var candidates []string
	if strings.HasPrefix(raw, ".") {
		if origin, ok := resolveRelative(raw, importerDir); ok {
			candidates = p.files[origin]
		}
	} else if !pyStdlib[firstSeg(raw)] {
		// A root that holds the importer has the module for it, however many other
		// roots have one too.
		if own := p.files[p.index.enclosing(raw, importerDir)]; len(own) == 1 && !isInitFile(own[0]) {
			return own[0]
		}
		for _, origin := range p.index.mods[raw] {
			if p.index.layout.reachable(origin, raw, importerDir) {
				candidates = append(candidates, p.files[origin]...)
			}
		}
	}
	// Source-root order is not Python's runtime sys.path order. Past the importer's own
	// roots, a unique exact origin is evidence; a shorter prefix or the first of several
	// roots is not.
	if len(candidates) == 1 {
		return candidates[0]
	}
	return ""
}

// Finish after the symbol/re-export passes, which consume extension-less module
// paths. A file_ref supplies an endpoint even for an empty __init__.py and relays
// its imports so file impact can cross more than one import boundary.
func bindPythonImportFiles(all []facts.Fact) []facts.Fact {
	refs := map[string]int{}
	occupied := map[string]bool{}
	for i, f := range all {
		if f.Kind == facts.KindFileRef {
			refs[f.File] = i
		} else {
			occupied[f.Name] = true
		}
	}
	ensure := func(file string) int {
		if i, ok := refs[file]; ok {
			return i
		}
		i := len(all)
		refs[file] = i
		all = append(all, facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Line: 1, Props: map[string]any{"language": "python"}})
		return i
	}
	for i := range all {
		if all[i].Kind != facts.KindDependency {
			continue
		}
		file := all[i].PropString(facts.PropTargetFile)
		// A function named py in db.py is itself named db.py. Keep that
		// symbol separate from the reference-only file node and its imports.
		if file == "" || occupied[file] {
			continue
		}
		ensure(file)
		src := -1
		if !occupied[all[i].File] {
			src = ensure(all[i].File)
		}
		for j := range all[i].Relations {
			if all[i].Relations[j].Kind != facts.RelImports {
				continue
			}
			// Target stays the module the import names, which module coupling
			// matches by name; PropImportFile is the file endpoint it lands on.
			all[i].SetProp(facts.PropImportFile, file)
			rel := all[i].Relations[j]
			rel.Target = file
			if src >= 0 && !hasPythonImport(all[src].Relations, file) {
				all[src].Relations = append(all[src].Relations, rel)
			}
		}
	}
	return all
}

func hasPythonImport(rels []facts.Relation, target string) bool {
	for _, r := range rels {
		if r.Kind == facts.RelImports && r.Target == target {
			return true
		}
	}
	return false
}
