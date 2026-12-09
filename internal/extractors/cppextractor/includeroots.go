package cppextractor

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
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
	// declared holds the include directories the build declares (buildincludes.go).
	declared declaredIncludes
	// evidence holds, per including file, the include roots its other includes
	// were found under (learnEvidence).
	evidence map[string][]string
}

// buildHeaderPathIndex indexes the C-family files among files: the headers, and
// the sources too, because a source file may be included (a boot wrapper's
// `#include "../../../lib/decompress_inflate.c"`). Thus
// "jemalloc/internal/mutex.h" cannot be stolen by re2's mutex.h, while a
// genuinely unambiguous local "other.h" remains resolvable.
func buildHeaderPathIndex(files []string) *headerPathIndex {
	return newPathIndex(files, func(file string) bool {
		return cfamily.IsHeader(file) || cfamily.IsMetal(file) || cfamily.IsC(file) || cfamily.IsCpp(file)
	})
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
// first, then the one file that ends with the include's path, then the file under
// an include directory the build declares for the includer's directory, then the
// one under a root the includer's other includes use, then the one under a
// directory a build target declares, then the one under the nearest include root
// (for a quoted bare name too).
func (index *headerPathIndex) resolve(sourceFile, include, style string) string {
	include = path.Clean(filepath.ToSlash(include))
	if include == "." || include == "" {
		return ""
	}
	// A bare <assert.h> or <stdint.h> denotes the toolchain even when a vendored
	// library happens to contain a file with that basename. One that names a
	// project header is found through an -I path: the build's declared include
	// directories place it, and nothing else does, because a sibling library may
	// hold the same name.
	if style == "angle" && !strings.ContainsRune(include, '/') {
		if file := index.underDeclared(sourceFile, include, false); file != "" {
			return file
		}
		return index.underDeclared(sourceFile, include, true)
	}
	if relative := path.Clean(path.Join(factpath.Dir(sourceFile), include)); index.unique[relative] != "" {
		return index.unique[relative]
	}
	// A path that climbs out of the includer's directory and lands nowhere there
	// is found through an include path, and names what ends with the rest of it.
	declaredAs := include
	include = unclimbed(include)
	if file := index.unique[include]; file != "" {
		return file
	}
	if file := index.underDeclared(sourceFile, declaredAs, false); file != "" {
		return file
	}
	several := index.several[include]
	if !strings.ContainsRune(include, '/') {
		several = index.byName[include]
	}
	if file := index.underEvidence(sourceFile, include, several); file != "" {
		return file
	}
	if file := index.underDeclared(sourceFile, declaredAs, true); file != "" {
		return file
	}
	// A quoted "catch.hpp" found through an -I path names the copy under the
	// nearest root (test/include for a file under test/), as a path does.
	return onlyOne(nearestRoots(sourceFile, include, several))
}

// underEvidence is the one of files (each ending with include) that lies under
// an include root the includer's other includes were found under: a file whose
// "mtmd-helper.h" is found only in tools/mtmd has tools/mtmd on its include
// path, and its "models/models.h" is tools/mtmd's, not src's.
func (index *headerPathIndex) underEvidence(sourceFile, include string, files []string) string {
	roots := index.evidence[sourceFile]
	if len(roots) == 0 || len(files) < 2 {
		return ""
	}
	found := ""
	for _, file := range files {
		root, ok := strings.CutSuffix(file, include)
		if !ok || (root != "" && !strings.HasSuffix(root, "/")) {
			continue
		}
		root = strings.TrimSuffix(root, "/")
		if root == "" {
			root = "."
		}
		if !slices.Contains(roots, root) {
			continue
		}
		if found != "" {
			return ""
		}
		found = file
	}
	return found
}

// learnEvidence records, for each including file, the include roots of the
// includes it makes that one file alone answers and that are not beside it: the
// compiler found that file through an include directory that is its root.
func (index *headerPathIndex) learnEvidence(all []facts.Fact) {
	index.evidence = map[string][]string{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindDependency || f.File == "" {
			continue
		}
		include := path.Clean(filepath.ToSlash(f.PropString("include")))
		if include == "." || include == "" || strings.HasPrefix(include, "../") {
			continue
		}
		if index.unique[path.Join(factpath.Dir(f.File), include)] != "" {
			continue
		}
		file := index.unique[include]
		if file == "" {
			continue
		}
		root := strings.TrimSuffix(strings.TrimSuffix(file, include), "/")
		if root == "" {
			root = "."
		}
		if !slices.Contains(index.evidence[f.File], root) {
			index.evidence[f.File] = append(index.evidence[f.File], root)
		}
	}
}

// underDeclared is the file include names under the first include directory the
// build declares for sourceFile that holds it, as the compiler searches them, or
// "" when none does or a directory the build configures (lib/crypto/$(SRCARCH))
// holds it for several architectures.
func (index *headerPathIndex) underDeclared(sourceFile, include string, targets bool) string {
	return onlyOne(index.declaredMatches(sourceFile, include, targets))
}

// declaredMatches is the files include names under the first include directory
// the build declares for sourceFile that holds any: one, or one per
// architecture for a directory with a `*` the build configures.
func (index *headerPathIndex) declaredMatches(sourceFile, include string, targets bool) []string {
	roots := index.declared.rootsFor(factpath.Dir(sourceFile), targets)
	for i, root := range roots {
		out := index.underRoot(root, include)
		if len(out) == 0 {
			continue
		}
		// A directory declared under if() is one of the alternatives: every other
		// one that holds the include is a candidate too.
		if strings.HasPrefix(root, conditionalRoot) {
			for _, other := range roots[i+1:] {
				if strings.HasPrefix(other, conditionalRoot) {
					for _, file := range index.underRoot(other, include) {
						if !slices.Contains(out, file) {
							out = append(out, file)
						}
					}
				}
			}
		}
		return out
	}
	return nil
}

// underRoot is the file include names under a declared include directory, or
// every one under a configured one (lib/crypto/*).
func (index *headerPathIndex) underRoot(root, include string) []string {
	root = strings.TrimPrefix(root, conditionalRoot)
	if !strings.Contains(root, "*") {
		if file := path.Join(root, include); index.unique[file] == file {
			return []string{file}
		}
		return nil
	}
	var out []string
	pattern := path.Join(root, include)
	for _, file := range index.byName[path.Base(include)] {
		if ok, _ := path.Match(pattern, file); ok {
			out = append(out, file)
		}
	}
	return out
}

func onlyOne(files []string) string {
	if len(files) == 1 {
		return files[0]
	}
	return ""
}

// candidates are the files an include resolve does not place may name: those
// under an include directory the build configures per architecture, else those
// under the nearest include roots, else every file that ends with its path, else
// every file of its name. unsure reports a path several files end with, so that
// one of the candidates is the file (only which one is not known).
func (index *headerPathIndex) candidates(sourceFile, include string) (files []string, unsure bool) {
	include = path.Clean(filepath.ToSlash(include))
	if declared := index.declaredMatches(sourceFile, include, false); len(declared) > 0 {
		return declared, true
	}
	include = unclimbed(include)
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

// elsewhere reports candidates of an include that all lie in another tree than
// sourceFile's (rankRoot): a BPF program's vmlinux.h, whose only copies are
// another tool's and an architecture's. The build generates the program's own.
func (index *headerPathIndex) elsewhere(sourceFile, include string, candidates []string) bool {
	include = path.Clean(filepath.ToSlash(include))
	if len(candidates) == 0 || len(index.declaredMatches(sourceFile, include, false)) > 0 {
		return false
	}
	if switchedDirectory(candidates) {
		return false // one per architecture (asm/xen/hypervisor.h): a configured include
	}
	include = unclimbed(include)
	dir := factpath.Dir(sourceFile)
	for _, file := range candidates {
		root, ok := strings.CutSuffix(file, include)
		if !ok || (root != "" && !strings.HasSuffix(root, "/")) {
			return false
		}
		if _, near := rankRoot(dir, strings.TrimSuffix(root, "/")); near {
			return false
		}
	}
	return true
}

// switchedDirectory reports whether two of files are one path with one directory
// switched (arch/arm64/include/asm/x.h and arch/x86/include/asm/x.h): the
// alternatives of an include the build configures.
func switchedDirectory(files []string) bool {
	split := make([][]string, len(files))
	for i, f := range files {
		split[i] = strings.Split(f, "/")
	}
	for i := range split {
		for j := i + 1; j < len(split); j++ {
			if len(split[i]) != len(split[j]) {
				continue
			}
			differ := 0
			for k := range split[i] {
				if split[i][k] != split[j][k] {
					differ++
				}
			}
			if differ == 1 {
				return true
			}
		}
	}
	return false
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
