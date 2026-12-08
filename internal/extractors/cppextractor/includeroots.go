package cppextractor

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
)

// headerPathIndex finds the file an include names. A path suffix one file ends
// with names that file. A path several files end with (`linux/kernel.h` under
// include/, tools/include/ and a test tree's stubs) names the one under the
// include root nearest the including file (nearestRoot), and none when that is
// not one root.
type headerPathIndex struct {
	unique map[string]string
	// several holds, for a suffix with a directory that several files end with,
	// every one of them in file order.
	several map[string][]string
	// byName holds every file of a file name, for an include no suffix matches
	// (an installed <pkg/name.h>, a bare <name.h> found through an -I path).
	byName map[string][]string
}

// buildHeaderPathIndex indexes the headers among files. Thus
// "jemalloc/internal/mutex.h" cannot be stolen by re2's mutex.h, while a
// genuinely unambiguous local "other.h" remains resolvable.
func buildHeaderPathIndex(files []string) *headerPathIndex {
	return newPathIndex(files, func(file string) bool { return cfamily.IsHeader(file) || cfamily.IsMetal(file) })
}

// newPathIndex indexes the files keep accepts, every file when keep is nil.
func newPathIndex(files []string, keep func(string) bool) *headerPathIndex {
	index := &headerPathIndex{unique: map[string]string{}, several: map[string][]string{}, byName: map[string][]string{}}
	var kept []string
	for _, file := range files {
		if keep != nil && !keep(file) {
			continue
		}
		file = path.Clean(filepath.ToSlash(file))
		kept = append(kept, file)
		index.byName[path.Base(file)] = append(index.byName[path.Base(file)], file)
		for suffix := file; suffix != "."; {
			indexUniqueName(index.unique, suffix, file)
			i := strings.IndexByte(suffix, '/')
			if i < 0 {
				break
			}
			suffix = suffix[i+1:]
		}
	}
	for _, file := range kept {
		for suffix := file; ; {
			i := strings.IndexByte(suffix, '/')
			if i < 0 {
				break
			}
			if index.unique[suffix] == "" {
				index.several[suffix] = append(index.several[suffix], file)
			}
			suffix = suffix[i+1:]
		}
	}
	return index
}

// resolve returns the file an include names, or "": the file beside the includer
// first, then the one file that ends with the include's path, then the one under
// the nearest include root (for a quoted bare name too).
func (index *headerPathIndex) resolve(sourceFile, include, style string) string {
	include = path.Clean(filepath.ToSlash(include))
	if include == "." || include == "" {
		return ""
	}
	// A bare <assert.h> or <stdint.h> denotes the toolchain even when a vendored
	// library happens to contain a file with that basename. One that names a
	// project header through an -I path is not placed either: which directory the
	// build adds is not known, and a sibling library may hold the same name.
	if style == "angle" && !strings.ContainsRune(include, '/') {
		return ""
	}
	if relative := path.Clean(path.Join(factpath.Dir(sourceFile), include)); index.unique[relative] != "" {
		return index.unique[relative]
	}
	// A path that climbs out of the includer's directory and lands nowhere there
	// is found through an include path, and names what ends with the rest of it.
	include = unclimbed(include)
	if file := index.unique[include]; file != "" {
		return file
	}
	if file := onlyOne(nearestRoots(sourceFile, include, index.several[include])); file != "" {
		return file
	}
	// A quoted "catch.hpp" found through an -I path names the copy under the
	// nearest root (test/include for a file under test/), as a path does.
	if !strings.ContainsRune(include, '/') {
		return onlyOne(nearestRoots(sourceFile, include, index.byName[include]))
	}
	return ""
}

func onlyOne(files []string) string {
	if len(files) == 1 {
		return files[0]
	}
	return ""
}

// candidates are the files an include resolve does not place may name: those
// under the nearest include roots, else every file that ends with its path, else
// every file of its name. unsure reports a path several files end with, so that
// one of the candidates is the file (only which one is not known).
func (index *headerPathIndex) candidates(sourceFile, include string) (files []string, unsure bool) {
	include = unclimbed(path.Clean(filepath.ToSlash(include)))
	if include == "." || include == "" || include == ".." {
		return nil, false
	}
	if several := index.several[include]; len(several) > 0 {
		if near := nearestRoots(sourceFile, include, several); len(near) > 0 {
			return near, true
		}
		return several, true
	}
	return index.byName[path.Base(include)], false
}

// unclimbed is a cleaned include path without its leading "../" steps.
func unclimbed(include string) string {
	for strings.HasPrefix(include, "../") {
		include = include[3:]
	}
	return include
}

// nearestRoots picks, among the files ending with include, those under the
// include root nearest the including file. The nearest root shares the most
// directories with the includer (tools/include/uapi for a file under tools/perf,
// arch/x86/include for one under arch/x86), then lies the fewest directories
// below what they share, then is named include. A root more than one directory
// below what it shares counts only through an include directory there
// (include/uapi, tools/include/uapi), not through another tree (tools/include for
// a file under drivers/, arch/mips/include for one under arch/arc): which of those
// a build configures (an architecture's asm/ headers) is not known.
func nearestRoots(sourceFile, include string, files []string) []string {
	dir := factpath.Dir(sourceFile)
	best := rootRank{shared: -1}
	var near []string
	for _, file := range files {
		root, ok := strings.CutSuffix(file, include)
		if !ok || (root != "" && !strings.HasSuffix(root, "/")) {
			continue
		}
		rank, ok := rankRoot(dir, strings.TrimSuffix(root, "/"))
		if !ok {
			continue
		}
		switch {
		case rank.better(best):
			best, near = rank, []string{file}
		case rank == best:
			near = append(near, file)
		}
	}
	return near
}

// rootRank scores an include root for a file: the directories the two share,
// how many more the root lies below them, and whether the root is named include.
type rootRank struct {
	shared, below int
	named         bool
}

func (r rootRank) better(than rootRank) bool {
	if r.shared != than.shared {
		return r.shared > than.shared
	}
	if r.below != than.below {
		return r.below < than.below
	}
	return r.named && !than.named
}

// rankRoot ranks root for a file in dir, and reports false for a root in
// another tree than dir's.
func rankRoot(dir, root string) (rootRank, bool) {
	rootParts := splitDir(root)
	dirParts := splitDir(dir)
	shared := 0
	for shared < len(rootParts) && shared < len(dirParts) && rootParts[shared] == dirParts[shared] {
		shared++
	}
	below := len(rootParts) - shared
	if below > 1 && rootParts[shared] != "include" {
		return rootRank{}, false
	}
	return rootRank{shared: shared, below: below, named: path.Base(root) == "include"}, true
}

// splitDir is a directory's components, none for the repository root.
func splitDir(dir string) []string {
	if dir == "" || dir == "." {
		return nil
	}
	return strings.Split(dir, "/")
}
