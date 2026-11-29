package cppextractor

import (
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// Keep the directory import used by architecture analysis and record the header it
// lands on in PropImportFile, with a file_ref standing for that header. The including
// file's file_ref relays the import to it for traversal and impact.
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
	relays := map[string]map[string]bool{} // including file -> header files it lands on
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindDependency || f.PropString("include") == "" {
			continue
		}
		file := index.resolve(f.File, f.PropString("include"), f.PropString("include_style"))
		if file == "" {
			continue
		}
		attached := false
		for j := range f.Relations {
			// The relation names the include as written, or its directory module when an
			// earlier pass already resolved it.
			r := &f.Relations[j]
			if r.Kind == facts.RelImports && (r.Target == f.PropString("include") || r.Target == factpath.Dir(file)) {
				r.Target = factpath.Dir(file)
				f.SetProp(facts.PropImportFile, file)
				attached = true
			}
		}
		if !attached {
			continue
		}
		needed[file] = true
		if relays[f.File] == nil {
			relays[f.File] = map[string]bool{}
		}
		relays[f.File][file] = true
		f.SetProp("source", "internal")
	}
	// A file-scope reference may already host calls made by a header initializer.
	refs := map[string]int{}
	for i, f := range all {
		if f.Kind == facts.KindFileRef && f.Name == f.File {
			refs[f.File] = i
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
		refs[file] = len(all)
		all = append(all, facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Props: props})
	}
	// Each including file's file_ref relays its includes to the headers' file_refs,
	// so a header's includers are found, and impact crosses a chain of includes,
	// without the include dependencies themselves becoming dependents.
	includers := make([]string, 0, len(relays))
	for file := range relays {
		includers = append(includers, file)
	}
	sort.Strings(includers)
	for _, file := range includers {
		i, ok := refs[file]
		if !ok {
			i = len(all)
			refs[file] = i
			all = append(all, facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Props: map[string]any{"language": languages[file]}})
		}
		headers := make([]string, 0, len(relays[file]))
		for header := range relays[file] {
			headers = append(headers, header)
		}
		sort.Strings(headers)
		for _, header := range headers {
			if !hasImport(all[i].Relations, header) {
				all[i].Relations = append(all[i].Relations, facts.Relation{Kind: facts.RelImports, Target: header})
			}
		}
	}
	return all
}

func hasImport(rels []facts.Relation, target string) bool {
	for _, r := range rels {
		if r.Kind == facts.RelImports && r.Target == target {
			return true
		}
	}
	return false
}
