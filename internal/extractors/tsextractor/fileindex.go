package tsextractor

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// tsFileIndex finds the repository file an import specifier names when the
// specifier does not say so itself: a framework alias (`$lib/…` in SvelteKit,
// `~/…`, `@/…`, `#…`) or a baseUrl-rooted path (`app/_utils`). resolveImportPath
// classifies those as packages because only tsconfig `paths` tell it otherwise.
//
// A specifier is matched by suffix against the known files, so it names a file only
// when exactly one of them ends in it. Built once per run; read-only afterwards.
type tsFileIndex struct {
	byBase map[string][]string  // last path segment -> file stems (paths without extension) ending in it
	stems  map[string]string    // file stem -> file path
	dirs   map[string]bool      // directories holding a known file directly
	known  map[string]bool      // the known files themselves
	root   string               // the repository on disk, for a path no indexed file holds (onDisk)
	probe  func(relPath string) // records each path onDisk looks for, so the cache key covers it

	// packages maps each directory declaring an npm package to its name. A
	// baseUrl-rooted path names a file of the importing package only.
	packages map[string]string
	// passedOn are the "<folder>.<Name>" a module of the folder re-exports and no
	// file of it declares, for directoryName.
	passedOn map[string]bool
	// defaults are what each file default-exports (defaultexport.go).
	defaults map[string]moduleDefault
}

// diskModuleExts are the extensions a module on disk may carry: the indexed ones and
// those of declaration files and module-format variants.
var diskModuleExts = append(append([]string(nil), tsModuleExts...), ".d.ts", ".mts", ".cts", ".cjs")

// onDisk reports whether anything exists at a resolved import path in the working
// tree, as a file, a directory, or a file with a module extension (a .d.ts among
// them), the .ts behind a .js spelling included. It is asked only of paths no
// indexed file holds: an ignored folder (vendor/), a stylesheet directory, or a
// generated file that is present.
func (ix *tsFileIndex) onDisk(resolved string) bool {
	if ix == nil || ix.root == "" {
		return false
	}
	base := filepath.Join(ix.root, filepath.FromSlash(resolved))
	stat := func(abs string) bool {
		if ix.probe != nil {
			if rel, err := filepath.Rel(ix.root, abs); err == nil {
				ix.probe(filepath.ToSlash(rel))
			}
		}
		_, err := os.Stat(abs)
		return err == nil
	}
	stems := []string{base}
	for _, js := range []string{".js", ".jsx", ".mjs", ".cjs"} {
		if stem, ok := strings.CutSuffix(base, js); ok {
			stems = append(stems, stem)
		}
	}
	if stat(base) {
		return true
	}
	for _, stem := range stems {
		for _, ext := range diskModuleExts {
			if stat(stem + ext) {
				return true
			}
		}
	}
	return false
}

func newTSFileIndex(knownFiles map[string]bool) *tsFileIndex {
	ix := &tsFileIndex{byBase: map[string][]string{}, stems: map[string]string{}, dirs: map[string]bool{}, known: knownFiles}
	for file := range knownFiles {
		stem := strings.TrimSuffix(file, path.Ext(file))
		ix.stems[stem] = file
		ix.dirs[path.Dir(file)] = true
		ix.byBase[path.Base(stem)] = append(ix.byBase[path.Base(stem)], stem)
		if path.Base(stem) == "index" {
			// `import … from "x/y"` names y/index.ts as much as y.ts.
			ix.byBase[path.Base(path.Dir(stem))] = append(ix.byBase[path.Base(path.Dir(stem))], path.Dir(stem))
		}
	}
	return ix
}

// resolve returns the repository file the specifier, imported from fromFile, names,
// or false when it names none or cannot tell several apart. A framework alias's first
// segment stands for a directory the file path spells differently (`$lib` is
// `src/lib`), so it is dropped before matching. An unprefixed specifier must have two
// segments: one bare word is how every npm package is imported, and a local file
// sharing that word is no evidence.
//
// An unprefixed specifier is a baseUrl path only within the importing file's own
// package: tsconfig roots it there. A file of another workspace package that happens
// to end in it (`next/navigation` against apps/studio/compat/next/navigation.ts,
// imported from apps/www) is a different program's file, and the import is the
// package of that name.
//
// Several matches are told apart by nearness: an alias or a baseUrl is rooted in the
// importing project, so the file sharing the longest directory prefix with fromFile
// is the one it names (`$lib/utils` from web/src/lib/x.ts is web/src/lib/utils.ts,
// not server/src/utils.ts). A tie is no answer, and neither is the importing file:
// ee/app/form.js importing `~/form` extends the app/form.js it overlays.
func (ix *tsFileIndex) resolve(spec, fromFile string) (string, bool) {
	if ix == nil || spec == "" {
		return "", false
	}
	rest, unprefixed := spec, false
	switch {
	case strings.HasPrefix(spec, "$"), strings.HasPrefix(spec, "~"), strings.HasPrefix(spec, "#"), strings.HasPrefix(spec, "@/"):
		i := strings.IndexByte(spec, '/')
		if i < 0 {
			return "", false
		}
		rest = spec[i+1:]
	case strings.HasPrefix(spec, "@"), !strings.Contains(spec, "/"):
		return "", false // a scoped or bare package name
	default:
		unprefixed = true
	}
	rest = strings.TrimSuffix(rest, path.Ext(rest))
	if rest == "" {
		return "", false
	}
	found, best, tied := "", -1, false
	for _, stem := range ix.byBase[path.Base(rest)] {
		if stem != rest && !strings.HasSuffix(stem, "/"+rest) {
			continue
		}
		file, ok := ix.stems[stem]
		if !ok {
			file, ok = ix.stems[stem+"/index"]
		}
		if !ok || file == found || file == fromFile {
			continue
		}
		if unprefixed && !ix.samePackage(file, fromFile) {
			continue
		}
		switch near := sharedDirs(file, fromFile); {
		case near > best:
			found, best, tied = file, near, false
		case near == best:
			tied = true
		}
	}
	if tied {
		return "", false
	}
	return found, found != ""
}

// samePackage reports whether two repository files belong to the same npm package,
// the nearest ancestor directory declaring one. Files under no package share one.
func (ix *tsFileIndex) samePackage(a, b string) bool {
	if len(ix.packages) == 0 {
		return true
	}
	pa, _ := nearestPackageDir(ix.packages, path.Dir(a))
	pb, _ := nearestPackageDir(ix.packages, path.Dir(b))
	return pa == pb
}

// sharedDirs counts the leading directories two repository paths have in common.
func sharedDirs(a, b string) int {
	da, db := strings.Split(path.Dir(a), "/"), strings.Split(path.Dir(b), "/")
	n := 0
	for n < len(da) && n < len(db) && da[n] == db[n] {
		n++
	}
	return n
}

// fileBesideDir returns the file a resolved import stem names when a directory of
// the same name holds code too: `@/components/Footer` with both Footer.tsx and
// Footer/ present. TypeScript resolves the stem to the file before the folder's
// index, but the stem is also the folder's module name, so as an import target it
// read as an edge to the folder. The file path keeps it on the file's own module.
func (ix *tsFileIndex) fileBesideDir(stem string) (string, bool) {
	if ix == nil || !ix.dirs[stem] {
		return "", false
	}
	file, ok := ix.stems[stem]
	return file, ok
}

// knownFiles is the set the index was built from, nil for a nil index.
func (ix *tsFileIndex) knownFiles() map[string]bool {
	if ix == nil {
		return nil
	}
	return ix.known
}

// directoryName qualifies a name a file neither imports nor binds by its directory.
// That names a declaration of the file itself, or of a script beside it that shares
// its globals; a name the directory only passes on from another module is in scope
// nowhere without an import, so the name is a global's and stands for nothing, as is
// one the language, the browser, Node or a test runner provides (jsGlobals) that the
// file does not declare. values are the names the file declares (moduleValues).
func (ix *tsFileIndex) directoryName(dir, name string, values map[string]string) string {
	if values[name] != "" {
		return dir + "." + name
	}
	if jsGlobals[name] {
		return ""
	}
	target := dir + "." + name
	if ix != nil && ix.passedOn[target] {
		return ""
	}
	return target
}
