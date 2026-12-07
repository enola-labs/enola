package cppextractor

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
)

// The include directories a build declares. A bare <meshing.hpp>, or a header
// reached from another tree (a vendored library's header that includes the
// project's "duckdb/common/optional.hpp"), is found by the compiler through an
// -I directory the build adds. Two kinds of build file scope such a directory to
// a part of the tree, and only those are read:
//
//   - CMake: include_directories, for the CMakeLists.txt's directory and
//     everything below it; target_include_directories, for the target's
//     sources, which are not followed: a target's directory counts for the
//     files under the CMakeLists.txt's directory, after what their own
//     includes show (headerPathIndex.resolve);
//   - Kbuild: ccflags-y, subdir-ccflags-y, CFLAGS_<object>, EXTRA_CFLAGS (and
//     their -$(CONFIG_...) forms) in a Makefile or Kbuild file, for that
//     directory (subdir-ccflags-y for everything below it too).
//
// A plain Makefile's CFLAGS or CPPFLAGS is not read: which files a make
// invocation compiles with it is not known from where it sits (a kernel's top
// Makefile adds include/ for the kernel, not for tools/ beside it).
//
// Conditions (if(ENABLE_NETGEN), ccflags-$(CONFIG_X)) are not evaluated: a
// directory a build may add is a place its headers are found from.

// buildFileNames are the build files read for include directories.
var buildFileNames = []string{"CMakeLists.txt", "Kbuild", "Makefile"}

// isIncludeBuildFile reports whether relFile is one of buildFileNames, or a
// .cmake file (cmakeConfigured).
func isIncludeBuildFile(relFile string) bool {
	base := path.Base(filepath.ToSlash(relFile))
	if strings.HasSuffix(base, ".cmake") {
		return true
	}
	for _, name := range buildFileNames {
		if base == name {
			return true
		}
	}
	return false
}

// declaredIncludes maps a directory to the include directories its build files
// declare, repository-relative.
type declaredIncludes map[string]declaredDirs

type declaredDirs struct {
	// here applies to the files of the directory, below to those of every
	// directory under it as well. target is a target's, for the files under the
	// directory too, but known to apply to only some of them.
	here, below, target []string
}

// readDeclaredIncludes reads the build files of every directory that holds one
// of files, or is an ancestor of one.
func readDeclaredIncludes(repoPath string, files []string) declaredIncludes {
	sources := map[string]map[string][]byte{} // dir -> build file name -> contents
	var dirs []string
	for _, f := range files {
		for d := factpath.Dir(f); ; d = factpath.Dir(d) {
			if _, ok := sources[d]; ok {
				break
			}
			sources[d] = map[string][]byte{}
			dirs = append(dirs, d)
			for _, name := range buildFileNames {
				if src, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(factpath.Join(d, name)))); err == nil {
					sources[d][name] = src
				}
			}
			if d == "." || d == factpath.Dir(d) {
				break
			}
		}
	}
	// ${PROJECT_SOURCE_DIR} is the nearest directory up whose CMakeLists.txt
	// calls project(), the top when none does.
	projectDir := func(dir string) string {
		for d := dir; ; d = factpath.Dir(d) {
			if cmakeProject.Match(sources[d]["CMakeLists.txt"]) {
				return d
			}
			if d == "." || d == factpath.Dir(d) {
				return "."
			}
		}
	}
	var configured map[string]bool
	for _, d := range dirs {
		if sources[d]["CMakeLists.txt"] != nil {
			configured = cmakeConfigured(repoPath)
			break
		}
	}
	varsCache := map[string]map[string]string{}
	var varsOf func(d string) map[string]string
	varsOf = func(d string) map[string]string {
		if v, ok := varsCache[d]; ok {
			return v
		}
		var parent map[string]string
		if d != "." && d != factpath.Dir(d) {
			parent = varsOf(factpath.Dir(d))
		}
		v := cmakeVars(parent, sources[d]["CMakeLists.txt"], d, projectDir(d), configured)
		varsCache[d] = v
		return v
	}
	found := map[string]*declaredDirs{}
	exported := map[string][]string{} // CMake target -> its INTERFACE/PUBLIC include directories
	for _, d := range dirs {
		found[d] = &declaredDirs{}
		if src := sources[d]["CMakeLists.txt"]; src != nil {
			dirs, target, ex := cmakeIncludeDirs(src, d, varsOf(d))
			found[d].below = append(found[d].below, dirs...)
			found[d].target = append(found[d].target, target...)
			for name, dirs := range ex {
				exported[name] = append(exported[name], dirs...)
			}
		}
	}
	// A target that links one exporting include directories compiles with them
	// too: metadata's target_link_libraries(... eglib_api) puts eglib's
	// directory, where <glib.h> is, on metadata's include path. The target is
	// known by name in the CMakeLists.txt that links it.
	if len(exported) > 0 {
		for _, d := range dirs {
			src := sources[d]["CMakeLists.txt"]
			if src == nil {
				continue
			}
			for _, word := range cmakeWords(src) {
				for _, dir := range exported[word] {
					if !slices.Contains(found[d].target, dir) {
						found[d].target = append(found[d].target, dir)
					}
				}
			}
		}
	}
	out := declaredIncludes{}
	for _, d := range dirs {
		found := found[d]
		for _, name := range []string{"Kbuild", "Makefile"} {
			if src := sources[d][name]; src != nil {
				here, below := kbuildIncludeDirs(src, d)
				found.here = append(found.here, here...)
				found.below = append(found.below, below...)
			}
		}
		if len(found.here)+len(found.below)+len(found.target) > 0 {
			out[d] = *found
		}
	}
	return out
}

// rootsFor is the include directories declared for a file in dir: its own
// directory's first, then each ancestor's, nearest first. With targets, it is
// those target_include_directories declares instead.
func (d declaredIncludes) rootsFor(dir string, targets bool) []string {
	if len(d) == 0 {
		return nil
	}
	var out []string
	for cur, first := dir, true; ; cur, first = factpath.Dir(cur), false {
		if dirs, ok := d[cur]; ok {
			switch {
			case targets:
				out = append(out, dirs.target...)
			case first:
				out = append(out, dirs.here...)
				fallthrough
			default:
				out = append(out, dirs.below...)
			}
		}
		if cur == "" || cur == "." || cur == factpath.Dir(cur) {
			break
		}
	}
	return out
}

var (
	cmakeIncludeCall = regexp.MustCompile(`(?is)\b(target_include_directories|include_directories)\s*\(([^)]*)\)`)
	cmakeComment     = regexp.MustCompile(`(?m)#.*$`)
	cmakeBuildIface  = regexp.MustCompile(`\$<BUILD_INTERFACE:([^>]*)>`)
	cmakeProject     = regexp.MustCompile(`(?im)^\s*project\s*\(`)
	cmakeIfLine      = regexp.MustCompile(`(?im)^\s*(if|endif)\s*\(`)
	cmakeVarRef      = regexp.MustCompile(`\$\{(\w+)\}`)
	cmakeSet         = regexp.MustCompile(`(?im)^\s*set\s*\(\s*(\w+)\s+("[^"\s]*"|[^\s)"]+)\s*\)`)
)

// cmakeIncludeDirs reads the include directories a CMakeLists.txt in dir adds,
// for the directory and for a target; vars holds the directories the variables
// in scope there name (cmakeVars). exported maps a target to the directories
// it declares INTERFACE or PUBLIC, which every target linking it compiles with.
func cmakeIncludeDirs(src []byte, dir string, vars map[string]string) (dirs, targets []string, exported map[string][]string) {
	text := cmakeComment.ReplaceAllString(string(src), "")
	for _, at := range cmakeIncludeCall.FindAllStringSubmatchIndex(text, -1) {
		m := []string{text[at[0]:at[1]], text[at[2]:at[3]], text[at[4]:at[5]]}
		// Under if(), the directory is one the build may add: if(WIN32) adds
		// windows/ and else() unix/, and only one of their NativeContext.h is the
		// file (declaredMatches).
		mark := ""
		if cmakeDepth(text[:at[0]]) > 0 {
			mark = conditionalRoot
		}
		args := strings.Fields(cmakeBuildIface.ReplaceAllString(m[2], "$1"))
		out, target, scope := &dirs, "", ""
		if strings.EqualFold(m[1], "target_include_directories") && len(args) > 0 {
			target, args, out = args[0], args[1:], &targets
		}
		for _, arg := range args {
			switch strings.ToUpper(arg) {
			case "PUBLIC", "PRIVATE", "INTERFACE":
				scope = strings.ToUpper(arg)
				continue
			case "SYSTEM", "BEFORE", "AFTER":
				continue
			}
			d := cmakeDir(strings.Trim(arg, `"`), dir, vars)
			if d == "" {
				continue
			}
			*out = append(*out, mark+d)
			if target != "" && scope != "PRIVATE" && scope != "" {
				if exported == nil {
					exported = map[string][]string{}
				}
				exported[target] = append(exported[target], mark+d)
			}
		}
	}
	return dirs, targets, exported
}

// cmakeDir is the repository directory a CMake path argument names in dir, or
// "": a path relative to dir, or one that starts with a variable vars knows. A
// variable it does not know in a later component is a directory the build
// configures (${VM_DIR}/${ARCH_SOURCES_DIR} is one per architecture), matched
// as a pattern; one that starts the path (a build directory) names nothing in
// the tree.
func cmakeDir(arg, dir string, vars map[string]string) string {
	base := dir
	if m := cmakeVarRef.FindStringSubmatchIndex(arg); m != nil && m[0] == 0 {
		known, ok := vars[arg[m[2]:m[3]]]
		switch {
		case !ok:
			return ""
		case known == configuredDir:
			arg = "*" + arg[m[1]:] // one per configuration, relative to dir
		default:
			arg, base = "./"+strings.TrimPrefix(arg[m[1]:], "/"), known
		}
	}
	parts := strings.Split(arg, "/")
	for i, part := range parts {
		if cmakeVarRef.MatchString(part) && cmakeVarRef.FindString(part) == part {
			parts[i] = "*"
		}
	}
	return repoDir(base, strings.Join(parts, "/"))
}

// cmakeVars is the variables in scope in dir that name directories: those its
// parent's has (at the top, the configured ones, as configuredDir), then its own
// set(NAME ${KNOWN}/path) in order, with CMAKE_CURRENT_SOURCE_DIR and
// CMAKE_CURRENT_LIST_DIR its own and PROJECT_SOURCE_DIR project.
func cmakeVars(parent map[string]string, src []byte, dir, project string, configured map[string]bool) map[string]string {
	vars := make(map[string]string, len(parent)+4)
	for k, v := range parent {
		vars[k] = v
	}
	if parent == nil {
		for name := range configured {
			vars[name] = configuredDir
		}
	}
	vars["CMAKE_SOURCE_DIR"] = "."
	vars["CMAKE_CURRENT_SOURCE_DIR"] = dir
	vars["CMAKE_CURRENT_LIST_DIR"] = dir
	vars["PROJECT_SOURCE_DIR"] = project
	if src == nil {
		return vars
	}
	text := cmakeComment.ReplaceAllString(string(src), "")
	for _, m := range cmakeSet.FindAllStringSubmatch(text, -1) {
		value := strings.Trim(m[2], `"`)
		ref := cmakeVarRef.FindStringSubmatchIndex(value)
		if ref == nil || ref[0] != 0 {
			delete(vars, m[1]) // not a directory known here
			continue
		}
		if d := cmakeDir(value, dir, vars); d != "" && !strings.Contains(d, "*") {
			vars[m[1]] = d
		} else {
			delete(vars, m[1])
		}
	}
	return vars
}

// conditionalRoot prefixes an include directory a CMakeLists.txt declares under
// if().
const conditionalRoot = "?"

// cmakeDepth is how deep in if() blocks the end of text is.
func cmakeDepth(text string) int {
	depth := 0
	for _, m := range cmakeIfLine.FindAllStringSubmatch(text, -1) {
		switch strings.ToLower(m[1]) {
		case "if":
			depth++
		case "endif":
			if depth > 0 {
				depth--
			}
		}
	}
	return depth
}

// configuredDir marks a variable cmakeConfigured found.
const configuredDir = "\x00configured"

// cmakeConfigured is the variables the repository's .cmake files set to two or
// more single directory names, under conditions the build evaluates:
// set(ARCH_SOURCES_DIR amd64) and set(ARCH_SOURCES_DIR arm64) make
// include_directories(${ARCH_SOURCES_DIR}) one directory per architecture.
func cmakeConfigured(repoPath string) map[string]bool {
	values := map[string]map[string]bool{}
	_ = filepath.WalkDir(repoPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if name := d.Name(); p != repoPath && (strings.HasPrefix(name, ".") || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".cmake") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		text := cmakeComment.ReplaceAllString(string(src), "")
		for _, m := range cmakeSet.FindAllStringSubmatch(text, -1) {
			value := strings.Trim(m[2], `"`)
			if value == "" || strings.ContainsAny(value, "/$.") {
				continue
			}
			if values[m[1]] == nil {
				values[m[1]] = map[string]bool{}
			}
			values[m[1]][value] = true
		}
		return nil
	})
	out := map[string]bool{}
	for name, vals := range values {
		if len(vals) >= 2 {
			out[name] = true
		}
	}
	return out
}

// cmakeWords is the bare words of a CMakeLists.txt: the target names it may
// link (target_link_libraries(x PRIVATE eglib_api), or a list it appends them
// to first).
func cmakeWords(src []byte) []string {
	text := cmakeComment.ReplaceAllString(string(src), "")
	return strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '(' || r == ')' || r == '"'
	})
}

var (
	kbuildFlagLine = regexp.MustCompile(`^\s*((?:subdir-)?ccflags-[^\s:+?=]*|EXTRA_CFLAGS|CFLAGS_[^\s:+?=]+)\s*[:+?]?=(.*)$`)
	includeFlag    = regexp.MustCompile(`(?:^|\s)-I\s*(\S+)`)
)

// kbuildIncludeDirs reads the -I directories a Kbuild file or Makefile in dir
// adds: those for dir's files, and those subdir-ccflags adds for every file
// below it too. A relative -I is relative to the top of the tree, where Kbuild
// runs the compiler; $(src) and $(obj) are dir, $(srctree) the top.
func kbuildIncludeDirs(src []byte, dir string) (here, below []string) {
	text := strings.ReplaceAll(string(src), "\\\n", " ")
	for _, line := range strings.Split(text, "\n") {
		m := kbuildFlagLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, f := range includeFlag.FindAllStringSubmatch(m[2], -1) {
			arg := strings.Trim(f[1], `"'`)
			arg = strings.ReplaceAll(arg, "$(srctree)/$(src)", "$(src)")
			// The architecture is configured: the directory is one per
			// architecture, matched as a pattern.
			for _, v := range []string{"$(SRCARCH)", "$(ARCH)", "$(SUBARCH)"} {
				arg = strings.ReplaceAll(arg, v, "*")
			}
			var d string
			switch {
			case strings.HasPrefix(arg, "$(src)") || strings.HasPrefix(arg, "$(obj)"):
				d = repoDir(dir, "./"+strings.TrimPrefix(arg[6:], "/"))
			case strings.HasPrefix(arg, "$(srctree)"):
				d = repoDir(".", "./"+strings.TrimPrefix(arg[len("$(srctree)"):], "/"))
			default:
				d = repoDir(".", arg)
			}
			if d == "" {
				continue
			}
			if strings.HasPrefix(m[1], "subdir-") {
				below = append(below, d)
			} else {
				here = append(here, d)
			}
		}
	}
	return here, below
}

// repoDir is arg, relative to dir, as a repository-relative directory: "" for an
// absolute path, one that leaves the repository, or one with a variable left in
// it. The repository root is ".".
func repoDir(dir, arg string) string {
	if arg == "" || strings.ContainsAny(arg, "$<>@?[") || path.IsAbs(arg) || filepath.IsAbs(arg) {
		return ""
	}
	joined := path.Clean(path.Join(dir, arg))
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return ""
	}
	return joined
}
