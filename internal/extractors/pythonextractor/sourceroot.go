package pythonextractor

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// A `src` directory with an __init__.py reads as a package, so nothing below it starts an
// import. Many projects have the file by mistake: src/ is on the path, and the code says
// `from domain.order import Order` for src/domain/order.py.

// findSourceRoots records the names that imports start from below such a directory. It
// needs the imports as written, so it runs before resolveImports.
//
// Nothing is recorded for a project that imports `src` itself, where src is the package.
// A name the project also declares as a dependency stays the library's: `import redis`
// beside src/redis/.
func (l *pyLayout) findSourceRoots(repoPath string, files []string, allFacts []facts.Fact) {
	below := map[string]map[string]bool{} // src directory -> names directly in it
	for dir := range l.packages {
		project, ok := strings.CutSuffix("/"+dir, "/src")
		project = strings.TrimPrefix(project, "/")
		if ok && !l.packages[project] && (project == "" || l.projects[project]) {
			below[dir] = map[string]bool{}
		}
	}
	if len(below) == 0 {
		return
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind != facts.RelImports || firstSeg(r.Target) != "src" {
				continue
			}
			for dir := range below {
				if project := strings.TrimSuffix(dir, "src"); strings.HasPrefix(f.File, project) {
					delete(below, dir)
				}
			}
		}
	}
	for mod := range l.modules {
		for dir, names := range below {
			if rest, ok := strings.CutPrefix(mod, dir+"/"); ok {
				name, _, _ := strings.Cut(rest, "/")
				names[name] = true
			}
		}
	}
	for dir, names := range below {
		declared := readRequirementText(repoPath, strings.TrimSuffix(dir, "src"), files)
		for name := range names {
			if name == "__init__" || pyStdlib[name] || requires(declared, name) {
				delete(names, name)
			}
		}
		if len(names) == 0 {
			delete(below, dir)
		}
	}
	l.sourceRoots = below
}

// startsImport reports whether an absolute import can start with name, a file or
// directory of dir.
func (l *pyLayout) startsImport(dir, name string) bool {
	return !l.isPackage(dir) || l.sourceRoots[dir][name]
}

// readRequirementText is the text of the files in a project's directory ("" or "a/b/")
// that list what it depends on.
func readRequirementText(repoPath, project string, files []string) string {
	var out strings.Builder
	for _, file := range files {
		base, ok := strings.CutPrefix(file, project)
		if !ok || strings.Contains(base, "/") {
			continue
		}
		if !pyProjectFiles[base] && base != "Pipfile" && (!strings.Contains(base, "requirements") || !strings.HasSuffix(base, ".txt")) {
			continue
		}
		if src, err := os.ReadFile(filepath.Join(repoPath, file)); err == nil {
			out.Write(src)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// ownNameLine matches a line that gives the project's own name or packages, or a command
// of it, and no dependency.
var ownNameLine = regexp.MustCompile(`^\s*["']?(?:name|packages|py_modules|package_dir|include|known[-_]first[-_]party)["']?\s*=|=\s*["'][\w.]+:`)

// requires reports whether requirement text names a distribution of this name. Reading a
// line that is none as one only leaves the name a library's.
func requires(text, name string) bool {
	if !strings.Contains(strings.ToLower(text), strings.ToLower(firstWord(name))) {
		return false
	}
	pattern := strings.ReplaceAll(regexp.QuoteMeta(name), "_", "[-_.]")
	dependency := regexp.MustCompile(`(?i)(?:^\s*|["'])` + pattern + `\s*(?:\[[^\]]*\]\s*)?(?:["'<>=~!;@,#]|$)`)
	for _, line := range strings.Split(text, "\n") {
		if dependency.MatchString(line) && !ownNameLine.MatchString(line) {
			return true
		}
	}
	return false
}

// firstWord is name up to its first underscore, which a distribution may spell otherwise.
func firstWord(name string) string {
	word, _, _ := strings.Cut(name, "_")
	return word
}
