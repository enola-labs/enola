package tsextractor

import "github.com/enola-labs/enola/internal/facts"

// bindImportFiles records, on each internal import of a module stem or folder, the
// one source file it resolves to. Target stays the stem every module-level consumer
// matches by; TargetFile names the file, and the file_ref that stands for it is made
// here so the exported relation can point at it.
//
// It runs after every pass that reads the stem. A specifier the indexed set cannot
// resolve to a file is left as it was.
func bindImportFiles(all []facts.Fact, known map[string]bool) []facts.Fact {
	if len(known) == 0 {
		return all
	}
	have := map[string]bool{}
	for _, f := range all {
		if f.Kind == facts.KindFileRef && f.Name == f.File {
			have[f.File] = true
		}
	}
	n := len(all)
	for i := 0; i < n; i++ {
		d := &all[i]
		if d.Kind != facts.KindDependency || d.PropString("source") != "internal" {
			continue
		}
		for j := range d.Relations {
			rel := &d.Relations[j]
			if rel.Kind != facts.RelImports || rel.TargetFile != "" {
				continue
			}
			// An import already written as a file path names its file as it is.
			file := rel.Target
			if !known[file] {
				var ok bool
				if file, _, ok = resolveModuleFile(rel.Target, known); !ok {
					continue
				}
			}
			rel.TargetFile = file
			if !have[file] {
				have[file] = true
				all = append(all, facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Line: 1, Props: map[string]any{"language": "typescript"}})
			}
		}
	}
	return all
}
