package swiftextractor

import (
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/extractors/detectnames"
	"github.com/enola-labs/enola/internal/facts"
)

// propDeclaredOnly marks a dependency a manifest (Package.swift, project.yml)
// declares and no source file of the depending module imports. It is real build
// coupling, as the build orders and links the targets, but no code in the module
// names the other, so it is told apart from an import.
const propDeclaredOnly = "declared_only"

// isDeclaredDep reports a dependency fact read from a manifest rather than from
// source: a Package.swift edge (spm) or a project.yml one (xcode).
func isDeclaredDep(f *facts.Fact) bool {
	spm, _ := f.PropAny("spm").(bool)
	xcode, _ := f.PropAny("xcode").(bool)
	return spm || xcode
}

// isImportDep reports a dependency fact an `import X` statement made. The
// type-reference pass marks its own facts internal=true.
func isImportDep(f *facts.Fact) bool {
	if f.Kind != facts.KindDependency || isDeclaredDep(f) {
		return false
	}
	internal, _ := f.PropAny("internal").(bool)
	return !internal
}

// importTarget returns a dependency fact's imported target.
func importTarget(f *facts.Fact) string {
	for _, r := range f.Relations {
		if r.Kind == facts.RelImports {
			return r.Target
		}
	}
	return ""
}

// mergeDeclaredImports makes an `import X` that a manifest also declares one
// dependency: the import fact keeps its file and line, takes the manifest's props
// and the canonical "<module> -> <target>" name, and the manifest's fact is dropped.
// A declared dependency no file of the module imports is kept, marked
// declared_only. Runs after resolveImports, so both ends are module directories.
func mergeDeclaredImports(all []facts.Fact) []facts.Fact {
	type key struct{ from, to string }
	declared := map[key]int{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindDependency || !isDeclaredDep(f) {
			continue
		}
		from, _, ok := strings.Cut(f.Name, " -> ")
		if !ok {
			continue
		}
		k := key{from, importTarget(f)}
		if _, dup := declared[k]; !dup {
			declared[k] = i
		}
	}
	if len(declared) == 0 {
		return all
	}
	merged := map[int]bool{}     // declared facts an import replaced
	fromImport := map[int]bool{} // import facts that took a declared fact's props
	// A per-directory package of a subdivided app target imports for its target:
	// the declared edge from the target root is used, though it stays a fact of its
	// own, since the import's module is not the declaring one.
	usedBySub := map[int]bool{}
	for i := range all {
		f := &all[i]
		if !isImportDep(f) {
			continue
		}
		from, _, ok := strings.Cut(f.Name, " -> ")
		if !ok {
			continue
		}
		to := importTarget(f)
		if d, ok := declared[key{from, to}]; ok {
			src := &all[d]
			for _, p := range []string{"spm", "xcode", "manifest", "manifest_line"} {
				if v := src.PropAny(p); v != nil {
					f.SetProp(p, v)
				}
			}
			f.Name = from + " -> " + to
			merged[d] = true
			fromImport[i] = true
			continue
		}
		for dir := path.Dir(from); dir != "." && dir != "/" && dir != ""; dir = path.Dir(dir) {
			if d, ok := declared[key{dir, to}]; ok {
				usedBySub[d] = true
				break
			}
		}
	}
	out := all[:0]
	for i := range all {
		if merged[i] {
			continue
		}
		if all[i].Kind == facts.KindDependency && isDeclaredDep(&all[i]) && !usedBySub[i] && !fromImport[i] {
			all[i].SetProp(propDeclaredOnly, true)
		}
		out = append(out, all[i])
	}
	return out
}

// AffectsKey implements plugin.KeyDependent: whether a SwiftPM target has its module
// from the C/C++ extractor depends on the C files in it, and, for a target of
// headers alone, on whether that extractor runs. Whether Swift is read for shader
// names depends on there being shaders.
func (e *SwiftExtractor) AffectsKey(relFile string) bool {
	return cfamily.IsMetal(relFile) || cfamily.IsC(relFile) || cfamily.IsCpp(relFile) || cfamily.IsBareHeader(relFile) ||
		cfamily.IsBuildFile(path.Base(relFile))
}

// cFamilyTargets returns the SwiftPM target directories that hold no indexed Swift
// source and that the C/C++ extractor gives a module: those with a C or C++ file,
// and those with only bare headers when that extractor runs on the repository. An
// Objective-C target it reads nothing of keeps the module the manifest declares.
func cFamilyTargets(repoPath string, spmRoots map[string]string, dirToFile map[string]string) map[string]bool {
	out := map[string]bool{}
	var headerOnly []string
	for _, dir := range spmRoots {
		if _, swift := dirToFile[dir]; swift {
			continue
		}
		source, header := false, false
		_ = filepath.WalkDir(filepath.Join(repoPath, filepath.FromSlash(dir)), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return fs.SkipDir
			}
			switch {
			case d.IsDir():
			case cfamily.IsC(p) || cfamily.IsCpp(p):
				source = true
				return fs.SkipAll
			case cfamily.IsBareHeader(p):
				header = true
			}
			return nil
		})
		switch {
		case source:
			out[dir] = true
		case header:
			headerOnly = append(headerOnly, dir)
		}
	}
	if len(headerOnly) > 0 && cfamily.Detect(detectnames.Walk(repoPath)) {
		for _, dir := range headerOnly {
			out[dir] = true
		}
	}
	return out
}
