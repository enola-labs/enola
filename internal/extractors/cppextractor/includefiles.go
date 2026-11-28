package cppextractor

import (
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// Keep the directory import used by architecture analysis and add the physical
// header identity for consumers following the exported graph.
func bindIncludeFiles(all []facts.Fact, files []string, languages map[string]string) []facts.Fact {
	index := headerPathIndex{}
	for _, file := range files {
		for suffix := file; suffix != "."; {
			indexUniqueName(index, suffix, file)
			i := strings.IndexByte(suffix, '/')
			if i < 0 {
				break
			}
			suffix = suffix[i+1:]
		}
	}
	needed := map[string]bool{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindDependency || f.PropString("include") == "" {
			continue
		}
		file := index.resolve(f.File, f.PropString("include"), f.PropString("include_style"))
		if file == "" {
			continue
		}
		needed[file] = true
		for j := range f.Relations {
			if f.Relations[j].Kind == facts.RelImports && f.Relations[j].Target == f.PropString("include") {
				f.Relations[j].Target = factpath.Dir(file)
			}
		}
		f.SetProp("source", "internal")
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImports, Target: file})
	}
	// A file-scope reference may already host calls made by a header initializer.
	for _, f := range all {
		if f.Kind == facts.KindFileRef && f.Name == f.File {
			delete(needed, f.File)
		}
	}
	ordered := make([]string, 0, len(needed))
	for file := range needed {
		ordered = append(ordered, file)
	}
	sort.Strings(ordered)
	for _, file := range ordered {
		props := map[string]any{"language": languages[file], "include_target": true}
		if cfamily.IsHeader(file) {
			props["header"] = true
		}
		all = append(all, facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Props: props})
	}
	return all
}
