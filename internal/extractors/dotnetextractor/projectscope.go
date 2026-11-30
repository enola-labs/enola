package dotnetextractor

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
)

// projectScopes says which project compiles a file, and whose declarations that
// project's sources see: those of the projects it references, transitively as MSBuild
// has it, and of the shared projects (.projitems) it imports.
type projectScopes struct {
	projectDirs map[string]bool     // directories holding a project or a shared project
	shared      map[string]bool     // of those, the shared projects
	refs        map[string][]string // directory -> directories it references or imports
	importers   map[string][]string // shared project -> the projects compiling it
	usings      map[string][]string // directory -> namespaces its <Using> items open
	rootNS      map[string]string   // directory -> the namespace its Razor components fall in
	reach       map[string]map[string]bool
	dirOf       map[string]string // file directory -> project directory
	below       map[string]int    // directory -> project directories under it
}

func newProjectScopes(projects []*msbuildProject, sharedItems []string) projectScopes {
	s := projectScopes{
		projectDirs: map[string]bool{}, shared: map[string]bool{}, refs: map[string][]string{},
		importers: map[string][]string{}, usings: map[string][]string{},
		rootNS: map[string]string{},
		reach:  map[string]map[string]bool{}, dirOf: map[string]string{}, below: map[string]int{},
	}
	byBase := map[string][]string{} // lower-case file name -> paths
	note := func(file string) {
		base := strings.ToLower(path.Base(file))
		byBase[base] = append(byBase[base], file)
		s.projectDirs[path.Dir(file)] = true
	}
	for _, p := range projects {
		note(p.file)
	}
	for _, f := range sharedItems {
		f = filepath.ToSlash(f)
		note(f)
		s.shared[path.Dir(f)] = true
	}
	for dir := range s.projectDirs {
		for up := path.Dir(dir); up != dir; dir, up = up, path.Dir(up) {
			s.below[up]++
		}
	}
	for _, p := range projects {
		if s.rootNS[p.dir] == "" {
			s.rootNS[p.dir] = p.rootNS
			if p.rootNS == "" {
				s.rootNS[p.dir] = strings.TrimSuffix(path.Base(p.file), path.Ext(p.file))
			}
		}
		s.usings[p.dir] = append(s.usings[p.dir], p.usings...)
		for _, inc := range p.compileRefs {
			if d := projectFileDir(p.dir, inc, byBase); d != "" {
				s.refs[p.dir] = append(s.refs[p.dir], d)
			}
		}
		for _, inc := range p.imports {
			if d := projectFileDir(p.dir, inc, byBase); d != "" {
				s.refs[p.dir] = append(s.refs[p.dir], d)
				s.importers[d] = append(s.importers[d], p.dir)
			}
		}
	}
	return s
}

// projectFileDir resolves a path an MSBuild item writes to the directory of the project
// file it names. A path rooted in a property (`$(LibrariesRoot)\Acme\Acme.csproj`) names
// the one project file that ends as it does.
func projectFileDir(from, inc string, byBase map[string][]string) string {
	inc = strings.ReplaceAll(inc, `\`, "/")
	inc = strings.TrimPrefix(inc, "$(MSBuildThisFileDirectory)")
	i := strings.LastIndex(inc, ")")
	if i < 0 {
		return path.Dir(path.Join(from, inc))
	}
	tail := strings.TrimLeft(inc[i+1:], "/")
	if tail == "" || strings.HasPrefix(tail, "..") {
		return ""
	}
	found := ""
	for _, f := range byBase[strings.ToLower(path.Base(tail))] {
		if f != tail && !strings.HasSuffix(f, "/"+tail) {
			continue
		}
		if found != "" {
			return ""
		}
		found = f
	}
	if found == "" {
		return ""
	}
	return path.Dir(found)
}

// componentNamespace returns the namespace the Razor SDK gives a component that writes
// no @namespace: the project's root namespace and the directories below it.
func (s *projectScopes) componentNamespace(file string) string {
	dir := s.projectDir(file)
	root := s.rootNS[dir]
	if root == "" || strings.Contains(root, "$(") {
		return ""
	}
	rel := factpath.Dir(file)
	if dir != "." {
		rel = strings.TrimPrefix(strings.TrimPrefix(rel, dir), "/")
	}
	if rel == "" || rel == "." {
		return root
	}
	return root + "." + strings.ReplaceAll(rel, "/", ".")
}

// maxNestedProjects is how many projects may lie below a project's directory before
// it is read as one that gathers them (a build driver beside `src/*`) and compiles
// nothing of the folders below it.
const maxNestedProjects = 10

// projectDir returns the directory of the project a file belongs to: the nearest one
// up its path, or "".
func (s *projectScopes) projectDir(file string) string {
	start := factpath.Dir(file)
	if got, ok := s.dirOf[start]; ok {
		return got
	}
	found := ""
	for dir := start; ; {
		if s.projectDirs[dir] && (dir == start || s.below[dir] < maxNestedProjects) {
			found = dir
			break
		}
		up := path.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	s.dirOf[start] = found
	return found
}

// reaches returns the directories whose declarations a project's sources see besides
// its own. A shared project's sources are compiled by each importer, and see what it
// sees.
func (s *projectScopes) reaches(dir string) map[string]bool {
	if got, ok := s.reach[dir]; ok {
		return got
	}
	out := map[string]bool{}
	todo := append([]string(nil), s.refs[dir]...)
	todo = append(todo, s.importers[dir]...)
	for len(todo) > 0 {
		d := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !out[d] {
			out[d] = true
			todo = append(todo, s.refs[d]...)
		}
	}
	s.reach[dir] = out
	return out
}
