package dotnetextractor

import (
	"encoding/xml"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
)

// compileItems is what one MSBuild file says about what is compiled with what, paths as
// written.
type compileItems struct {
	// refs are the project references whose assembly the compiler is given: not an
	// analyzer, and not one kept for build order (ReferenceOutputAssembly false).
	refs []refItem
	// sources are its <Compile Include> items. One under a Condition is often a
	// polyfill linked for .NET Framework: it is not what the name means in the
	// project's other builds.
	sources []sourceItem
	usings  []usingItem
	imports []string // <Import Project>
	// implicit is the ImplicitUsings property, "" where it is not set.
	implicit string
	inRef    bool // inside a ProjectReference counted in refs
	cond     bool // inside a conditional ItemGroup
}

// refItem is a project reference. A private one (PrivateAssets="all") does not pass on
// to the projects that reference this one.
type refItem struct {
	path    string
	private bool
}

// usingItem is a <Using Include>: a namespace or, when static, a type opened in every
// file, or a name given an alias there.
type usingItem struct {
	name, alias string
}

type sourceItem struct {
	path        string
	conditional bool
}

func (c *compileItems) start(t xml.StartElement) {
	switch t.Name.Local {
	case "ProjectReference":
		inc := attr(t, "Include")
		if inc != "" && !strings.EqualFold(attr(t, "ReferenceOutputAssembly"), "false") &&
			!strings.EqualFold(attr(t, "OutputItemType"), "Analyzer") {
			c.refs = append(c.refs, refItem{inc, keepsPrivate(attr(t, "PrivateAssets"))})
			c.inRef = true
		}
	case "ItemGroup":
		c.cond = attr(t, "Condition") != ""
	case "Compile":
		conditional := c.cond || attr(t, "Condition") != ""
		for _, inc := range strings.Split(attr(t, "Include"), ";") {
			if inc = strings.TrimSpace(inc); inc != "" {
				c.sources = append(c.sources, sourceItem{inc, conditional})
			}
		}
	case "Using":
		for _, name := range strings.Split(attr(t, "Include"), ";") {
			if name = strings.TrimSpace(name); name != "" {
				c.usings = append(c.usings, usingItem{name, attr(t, "Alias")})
			}
		}
	case "Import":
		if p := attr(t, "Project"); p != "" {
			c.imports = append(c.imports, p)
		}
	}
}

// keepsPrivate reports whether a PrivateAssets value holds back the assembly.
func keepsPrivate(assets string) bool {
	for _, a := range strings.Split(assets, ";") {
		if a = strings.TrimSpace(a); strings.EqualFold(a, "all") || strings.EqualFold(a, "compile") {
			return true
		}
	}
	return false
}

func (c *compileItems) text(element, v string) {
	if element == "ImplicitUsings" {
		c.implicit = v
	}
	if element == "PrivateAssets" && c.inRef {
		c.refs[len(c.refs)-1].private = keepsPrivate(v)
	}
	if (element == "ReferenceOutputAssembly" || element == "OutputItemType") && c.inRef &&
		(strings.EqualFold(v, "false") || strings.EqualFold(v, "Analyzer")) {
		c.refs = c.refs[:len(c.refs)-1]
		c.inRef = false
	}
}

func (c *compileItems) end(t xml.EndElement) {
	if t.Name.Local == "ProjectReference" {
		c.inRef = false
	}
}

// parseCompileItems reads a file a project imports.
func parseCompileItems(repoPath, relFile string) compileItems {
	var c compileItems
	f, err := os.Open(filepath.Join(repoPath, relFile))
	if err != nil {
		return c
	}
	defer func() { _ = f.Close() }()
	dec := xml.NewDecoder(f)
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	cur := ""
	for {
		tok, err := dec.Token()
		if err != nil {
			return c // includes io.EOF; a truncated file yields what was read so far
		}
		switch t := tok.(type) {
		case xml.StartElement:
			cur = t.Name.Local
			c.start(t)
		case xml.CharData:
			if v := strings.TrimSpace(string(t)); v != "" {
				c.text(cur, v)
			}
		case xml.EndElement:
			c.end(t)
			cur = ""
		}
	}
}

// implicitUsings are the namespaces ImplicitUsings opens, by what the SDK's name starts
// with. Every SDK that has the property builds on the first.
var implicitUsings = []struct {
	sdk        string
	namespaces []string
}{
	{"", []string{"System", "System.Collections.Generic", "System.IO", "System.Linq",
		"System.Net.Http", "System.Threading", "System.Threading.Tasks"}},
	{"Microsoft.NET.Sdk.Web", []string{"System.Net.Http.Json", "Microsoft.AspNetCore.Builder",
		"Microsoft.AspNetCore.Hosting", "Microsoft.AspNetCore.Http", "Microsoft.AspNetCore.Routing",
		"Microsoft.Extensions.Configuration", "Microsoft.Extensions.DependencyInjection",
		"Microsoft.Extensions.Hosting", "Microsoft.Extensions.Logging"}},
	{"Microsoft.NET.Sdk.Worker", []string{"Microsoft.Extensions.Configuration",
		"Microsoft.Extensions.DependencyInjection", "Microsoft.Extensions.Hosting", "Microsoft.Extensions.Logging"}},
}

// isMSBuildImport reports whether a file holds MSBuild items a project imports.
func isMSBuildImport(relFile string) bool {
	ext := strings.ToLower(filepath.Ext(relFile))
	return ext == ".props" || ext == ".targets"
}

// compilesNothing reports whether a project's SDK only gathers other projects or runs
// targets. What lies below its directory is not its source.
func compilesNothing(sdk string) bool {
	name, _, _ := strings.Cut(sdk, "/")
	return strings.EqualFold(name, "Microsoft.Build.NoTargets") || strings.EqualFold(name, "Microsoft.Build.Traversal")
}

// projectScopes says which project compiles a file, and whose declarations that
// project's sources see: those of the projects it references, transitively as MSBuild
// has it, and of the shared projects (.projitems) it imports.
type projectScopes struct {
	projectDirs map[string]bool        // directories holding a project or a shared project
	shared      map[string]bool        // of those, the shared projects
	refs        map[string][]string    // directory -> directories it references or imports
	privateRefs map[string][]string    // directory -> those it references for itself alone
	importers   map[string][]string    // shared project -> the projects compiling it
	usings      map[string][]usingItem // directory -> its <Using> items
	rootNS      map[string]string      // directory -> the namespace its Razor components fall in
	linkers     map[string][]linker    // source file -> projects elsewhere that name it
	reach       map[string]map[string]bool
	dirOf       map[string]string // file directory -> project directory
}

func newProjectScopes(repoPath string, projects []*msbuildProject, importFiles, csFiles []string) projectScopes {
	s := projectScopes{
		projectDirs: map[string]bool{}, shared: map[string]bool{}, refs: map[string][]string{}, privateRefs: map[string][]string{},
		importers: map[string][]string{}, usings: map[string][]usingItem{},
		rootNS: map[string]string{}, linkers: map[string][]linker{},
		reach: map[string]map[string]bool{}, dirOf: map[string]string{},
	}
	r := &msbuildReader{repoPath: repoPath, files: newPathIndex(), sources: newPathIndex(), parsed: map[string]compileItems{}}
	for _, p := range projects {
		r.files.add(p.file)
		if !compilesNothing(p.sdk) {
			s.projectDirs[p.dir] = true
		}
	}
	for _, f := range importFiles {
		f = filepath.ToSlash(f)
		r.files.add(f)
		if isSharedProjectItems(f) {
			s.projectDirs[path.Dir(f)] = true
			s.shared[path.Dir(f)] = true
		}
	}
	for _, f := range csFiles {
		r.sources.add(filepath.ToSlash(f))
	}
	sort.Strings(r.sources.paths)
	for _, p := range projects {
		if s.rootNS[p.dir] == "" {
			s.rootNS[p.dir] = p.rootNS
			if p.rootNS == "" {
				s.rootNS[p.dir] = strings.TrimSuffix(path.Base(p.file), path.Ext(p.file))
			}
		}
		r.readProject(&s, p)
	}
	return s
}

// linker is a project that compiles a file by naming it.
type linker struct {
	project     string
	conditional bool
}

// siteProject is the project a file's names are looked up in: the one whose directory
// holds it, or the one project elsewhere that names it.
func (s *projectScopes) siteProject(file string) string {
	if dir := s.projectDir(file); dir != "" {
		return dir
	}
	if by := s.linkers[file]; len(by) == 1 {
		return by[0].project
	}
	return ""
}

// pathIndex finds a repository file by the end of its path.
type pathIndex struct {
	known  map[string]bool
	byBase map[string][]string // lower-case file name -> paths
	paths  []string
}

func newPathIndex() *pathIndex {
	return &pathIndex{known: map[string]bool{}, byBase: map[string][]string{}}
}

func (x *pathIndex) add(file string) {
	base := strings.ToLower(path.Base(file))
	x.byBase[base] = append(x.byBase[base], file)
	x.known[file] = true
	x.paths = append(x.paths, file)
}

// ending returns the one path that ends with tail, or "".
func (x *pathIndex) ending(tail string) string {
	found := ""
	for _, f := range x.byBase[strings.ToLower(path.Base(tail))] {
		if f != tail && !strings.HasSuffix(f, "/"+tail) {
			continue
		}
		if found != "" {
			return ""
		}
		found = f
	}
	return found
}

// msbuildReader follows what projects import. Conditions are ignored, as in
// parseProjectFile.
type msbuildReader struct {
	repoPath       string
	files, sources *pathIndex
	parsed         map[string]compileItems
}

// readProject reads a project file and everything it imports whose path can be read,
// with the Directory.Build files MSBuild imports on its own.
func (r *msbuildReader) readProject(s *projectScopes, p *msbuildProject) {
	seen := map[string]bool{p.file: true}
	var read func(file string, c compileItems)
	follow := func(file string) {
		if file == "" || seen[file] {
			return
		}
		seen[file] = true
		c, ok := r.parsed[file]
		if !ok {
			c = parseCompileItems(r.repoPath, file)
			r.parsed[file] = c
		}
		read(file, c)
	}
	implicit := ""
	read = func(file string, c compileItems) {
		dir := path.Dir(file)
		if implicit == "" {
			implicit = c.implicit // the project's own value is read first
		}
		s.usings[p.dir] = append(s.usings[p.dir], c.usings...)
		for _, inc := range c.refs {
			f := r.resolve(r.files, p.dir, dir, inc.path)
			switch {
			case f == "":
			case inc.private:
				s.privateRefs[p.dir] = append(s.privateRefs[p.dir], path.Dir(f))
			default:
				s.refs[p.dir] = append(s.refs[p.dir], path.Dir(f))
			}
		}
		for _, inc := range c.sources {
			r.link(s, p.dir, dir, inc.path, inc.conditional)
		}
		for _, inc := range c.imports {
			f := r.resolve(r.files, dir, dir, inc)
			if isSharedProjectItems(f) {
				shared := path.Dir(f)
				s.refs[p.dir] = append(s.refs[p.dir], shared)
				s.importers[shared] = append(s.importers[shared], p.dir)
			}
			follow(f)
		}
	}
	read(p.file, p.compile)
	follow(r.above(p.dir, "Directory.Build.props"))
	follow(r.above(p.dir, "Directory.Build.targets"))
	if strings.EqualFold(implicit, "enable") || strings.EqualFold(implicit, "true") {
		for _, of := range implicitUsings {
			if strings.HasPrefix(p.sdk, of.sdk) {
				for _, ns := range of.namespaces {
					s.usings[p.dir] = append(s.usings[p.dir], usingItem{name: ns})
				}
			}
		}
	}
}

// above returns the nearest file of a name in a directory or one above it, or "".
func (r *msbuildReader) above(dir, name string) string {
	for {
		if f := path.Join(dir, name); r.files.known[f] {
			return f
		}
		up := path.Dir(dir)
		if up == dir {
			return ""
		}
		dir = up
	}
}

// resolve returns the repository file a path in an MSBuild file names, or "". base is
// where a relative path starts, dir the directory of the file that writes it. A path
// rooted in a property (`$(LibrariesRoot)\Acme\Acme.csproj`) names the one file that ends
// as it does.
func (r *msbuildReader) resolve(x *pathIndex, base, dir, inc string) string {
	inc = strings.ReplaceAll(inc, `\`, "/")
	if strings.Contains(inc, "GetPathOfFileAbove") {
		// The idiom that chains a Directory.Build file to the one above it.
		if up := path.Dir(dir); up != dir {
			for _, name := range []string{"Directory.Build.props", "Directory.Build.targets"} {
				if strings.Contains(inc, name) {
					return r.above(up, name)
				}
			}
		}
		return ""
	}
	if rest, ok := strings.CutPrefix(inc, "$(MSBuildThisFileDirectory)"); ok {
		base, inc = dir, strings.TrimLeft(rest, "/")
	}
	i := strings.LastIndexByte(inc, ')')
	if i < 0 {
		if f := path.Join(base, inc); x.known[f] {
			return f
		}
		return ""
	}
	tail := strings.TrimLeft(inc[i+1:], "/")
	if tail == "" || strings.HasPrefix(tail, "..") || strings.ContainsAny(tail, "*%@") {
		return ""
	}
	return x.ending(path.Clean(tail))
}

// link records the sources a <Compile Include> names outside the project's directory.
// A wildcard is read where its directory is spelled out: `dir/*.cs`, `dir/**/*.cs`.
func (r *msbuildReader) link(s *projectScopes, project, dir, inc string, conditional bool) {
	note := func(f string) {
		if s.projectDir(f) == project {
			return
		}
		by := s.linkers[f]
		if n := len(by); n > 0 && by[n-1].project == project {
			by[n-1].conditional = by[n-1].conditional && conditional
			return
		}
		s.linkers[f] = append(by, linker{project, conditional})
	}
	star := strings.IndexByte(inc, '*')
	if star < 0 {
		if f := r.resolve(r.sources, project, dir, inc); f != "" {
			note(f)
		}
		return
	}
	inc = strings.ReplaceAll(inc, `\`, "/")
	base := project
	if rest, ok := strings.CutPrefix(inc, "$(MSBuildThisFileDirectory)"); ok {
		base, inc = dir, strings.TrimLeft(rest, "/")
	}
	if strings.ContainsAny(inc, "$%@") {
		return
	}
	slash := strings.LastIndexByte(inc[:strings.IndexByte(inc, '*')], '/')
	if slash < 0 {
		return // in the project's own directory
	}
	from, pattern := path.Join(base, inc[:slash])+"/", inc[slash+1:]
	deep := pattern == "**/*.cs" || pattern == "**"
	if !deep && pattern != "*.cs" {
		return
	}
	for i := sort.SearchStrings(r.sources.paths, from); i < len(r.sources.paths) && strings.HasPrefix(r.sources.paths[i], from); i++ {
		if f := r.sources.paths[i]; deep || !strings.Contains(f[len(from):], "/") {
			note(f)
		}
	}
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

// projectDir returns the directory of the project a file belongs to: the nearest one
// up its path, or "".
func (s *projectScopes) projectDir(file string) string {
	start := factpath.Dir(file)
	if got, ok := s.dirOf[start]; ok {
		return got
	}
	found := ""
	for dir := start; ; {
		if s.projectDirs[dir] {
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
	todo = append(todo, s.privateRefs[dir]...)
	for _, by := range s.importers[dir] {
		todo = append(append(todo, by), s.privateRefs[by]...)
	}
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
