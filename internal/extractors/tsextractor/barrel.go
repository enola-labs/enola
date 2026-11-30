package tsextractor

import (
	"path"
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

var (
	barrelExportFromRe = regexp.MustCompile(`export\s*\{([^}]*)\}\s*from\s*['"]([^'"]+)['"]`)
	barrelExportRe     = regexp.MustCompile(`export\s*(?:type\s*)?\{([^}]*)\}\s*;?\s*(?:\n|$)`)
	barrelDefaultImpRe = regexp.MustCompile(`import\s+(?:type\s+)?(` + jsIdent + `)\s*(?:,\s*(?:\{[^}]*\}|\*\s*as\s+` + jsIdent + `)\s*)?\bfrom\s*['"]([^'"]+)['"]`)
	barrelNamedImpRe   = regexp.MustCompile(`import\s*(?:type\s*)?(?:\s` + jsIdent + `\s*,\s*)?\{([^}]*)\}\s*from\s*['"]([^'"]+)['"]`)
	barrelStarRe       = regexp.MustCompile(`export\s*\*\s*from\s*['"]([^'"]+)['"]`)
	barrelCommentRe    = regexp.MustCompile(`//[^\n]*|(?s:/\*.*?\*/)`)
	// barrelDeclRe reads a top-level declaration: group 1 is its export keyword,
	// group 2 its default keyword, group 3 its name.
	barrelDeclRe = regexp.MustCompile(`(?m)^(export\s+)?(?:declare\s+)?(default\s+)?(?:async\s+)?(?:abstract\s+)?(?:function\s*\*?|class|const\s+enum|enum|interface|type|const|let|var|namespace)\s+(` + jsIdent + `)`)
)

// jsIdent is an identifier as JavaScript spells it, Unicode letters included
// (`ɵɵdefineComponent`).
const jsIdent = `[\p{L}\p{Nl}_$][\p{L}\p{Nl}\p{Mn}\p{Mc}\p{Nd}\p{Pc}_$]*`

// barrels maps "<folder>.<Name>" to the symbol a module re-exports under that name. A
// folder's index file passes names on with `export { A } from './a'`, or a binding
// imported and then exported (`import V from './v.vue'; export { V }`), followed
// through every module that passes the name on again to its declaration. An
// import of the folder binds to "<folder>.<Name>", which no fact declares, so without
// this a barrel leaves every import through it dangling.
//
// A name the index passes on with `export * from './x'` binds to where x declares it,
// followed through nested stars (see starExports). A name any file of the folder
// declares stays the folder's, so only a name that would otherwise name nothing moves.
//
// Any other module that re-exports (`src/public-api.ts` with `export * from
// './impl/x'`) is a barrel too: an import of it binds to "<its folder>.<Name>" the
// same way. Its names move under the same rule, an index's entry wins over it, and a
// name two such modules of one folder pass on from different declarations moves for
// neither.
func (s *starExports) barrels(tsFiles []string) map[string]string {
	out := map[string]string{}
	side := map[string]string{} // entries of modules other than an index
	clash := map[string]bool{}
	for _, file := range tsFiles {
		if facts.IsTestPath(file) {
			continue
		}
		src := string(s.read(file))
		if !strings.Contains(src, "export") {
			continue
		}
		folder := factpath.Dir(file)
		if strings.TrimSuffix(path.Base(file), path.Ext(file)) != "index" {
			if !barrelStarRe.MatchString(src) && !barrelExportFromRe.MatchString(src) && !barrelExportRe.MatchString(src) {
				continue
			}
			for name, e := range s.exportsOf(file) {
				if name == "default" {
					continue // no import names it: the importer says which (defaultImport)
				}
				key := folder + "." + name
				if e.target == key || s.folderDeclares(folder, name) {
					continue
				}
				if prev, ok := side[key]; ok && prev != e.target {
					clash[key] = true
				}
				side[key] = e.target
			}
			continue
		}
		for name, e := range s.exportsOf(file) {
			if name == "default" {
				continue
			}
			key := folder + "." + name
			if e.target == key || (e.viaStar && (out[key] != "" || s.folderDeclares(folder, name))) {
				continue
			}
			out[key] = e.target
		}
	}
	for key, t := range side {
		if !clash[key] && out[key] == "" {
			out[key] = t
		}
	}
	return out
}

// resolveReexportSource resolves the path a re-export names to its module, including
// a `.js` specifier for the `.ts` file it compiles from, as TypeScript ESM spells it.
func resolveReexportSource(resolved string, known map[string]bool) (idx, dir string, ok bool) {
	if idx, dir, ok = resolveModuleFile(resolved, known); ok {
		return idx, dir, true
	}
	if stem, cut := stripEmittedExt(resolved); cut {
		return resolveModuleFile(stem, known)
	}
	return "", "", false
}

// starExport is where a name a module exports is declared: the symbol it names and
// the file that declares it. viaStar marks a name the module passes on with
// `export *` rather than exporting it by name.
type starExport struct {
	target, file string
	viaStar      bool
	class        string // of a default that is an instance
	guess        bool   // the module it comes from declares no such name that was read
}

// starExports reads what modules export, following `export * from`, for the index
// files a folder import goes through. It reads sources, not facts, so the test-ref
// pass, which has no symbols, binds the same names the production pass does.
type starExports struct {
	read        func(string) []byte
	known       map[string]bool
	modules     func(from, spec string) string // the file a package specifier names, "" for an external package
	byDir       map[string][]string
	memo        map[string]map[string]starExport
	decls       map[string]map[string]bool
	busy        map[string]bool
	own         map[string]ownDefault    // what each file default-exports itself
	defaults    map[string]moduleDefault // what each file default-exports, "" for nothing
	busyDefault map[string]bool
	cutting     int // counts the cycles cut; a module read across one is not memoised
	steps       int // modules read; past maxStarSteps every result is memoised
}

// packageModules resolves a package specifier as the import pass does, through the
// aliases of the importing file's directory.
func packageModules(aliasRoots []tsAliasRoot, known map[string]bool) func(from, spec string) string {
	return func(from, spec string) string {
		dir := factpath.Dir(from)
		resolved, external := resolveImportPath(spec, dir, aliasesForDir(aliasRoots, dir))
		if external {
			return ""
		}
		idx, _, _ := resolveReexportSource(resolved, known)
		return idx
	}
}

// maxStarSteps bounds the rereading of modules inside a cycle of stars, whose
// results are not memoised because a cut cycle leaves them partial.
const maxStarSteps = 100000

func newStarExports(tsFiles []string, read func(string) []byte, known map[string]bool, modules func(from, spec string) string) *starExports {
	s := &starExports{read: read, known: known, modules: modules, byDir: map[string][]string{},
		memo: map[string]map[string]starExport{}, decls: map[string]map[string]bool{}, busy: map[string]bool{},
		own: map[string]ownDefault{}, defaults: map[string]moduleDefault{}, busyDefault: map[string]bool{}}
	for _, f := range tsFiles {
		if !facts.IsTestPath(f) {
			s.byDir[factpath.Dir(f)] = append(s.byDir[factpath.Dir(f)], f)
		}
	}
	return s
}

// folderDeclares reports whether a file of folder declares name at its top level,
// which names the symbol "<folder>.<name>" that a reference to the folder already
// reaches.
func (s *starExports) folderDeclares(folder, name string) bool {
	d, ok := s.decls[folder]
	if !ok {
		d = map[string]bool{}
		for _, f := range s.byDir[folder] {
			for _, m := range barrelDeclRe.FindAllStringSubmatch(string(s.read(f)), -1) {
				d[m[3]] = true
			}
		}
		s.decls[folder] = d
	}
	return d[name]
}

// passedOn returns the keys of barrels whose folder declares no such name itself.
func (s *starExports) passedOn(barrels map[string]string) map[string]bool {
	out := make(map[string]bool, len(barrels))
	for key := range barrels {
		if dot := strings.LastIndexByte(key, '.'); !s.folderDeclares(key[:dot], key[dot+1:]) {
			out[key] = true
		}
	}
	return out
}

// folderDeclarations reports whether a file of a folder declares a name at its top
// level, over every file given: unlike folderDeclares it reads test support folders
// (`testing/`), whose helpers are symbols a test reaches through a barrel.
func folderDeclarations(files map[string]bool, read func(string) []byte) func(folder, name string) bool {
	byDir := map[string][]string{}
	for f := range files {
		byDir[factpath.Dir(f)] = append(byDir[factpath.Dir(f)], f)
	}
	decls := map[string]map[string]bool{}
	return func(folder, name string) bool {
		d, ok := decls[folder]
		if !ok {
			d = map[string]bool{}
			for _, f := range byDir[folder] {
				for _, m := range barrelDeclRe.FindAllStringSubmatch(string(read(f)), -1) {
					d[m[3]] = true
				}
			}
			decls[folder] = d
		}
		return d[name]
	}
}

// resolve returns the file a specifier written in from names, "" when it is not one of
// the repository's: a relative path, or a package of the repository (a workspace
// member, a path alias), as an import of it resolves.
func (s *starExports) resolve(from, spec string) string {
	if !strings.HasPrefix(spec, ".") {
		if s.modules == nil {
			return ""
		}
		return s.modules(from, spec)
	}
	idx, _, ok := resolveReexportSource(factpath.Clean(path.Join(factpath.Dir(from), spec)), s.known)
	if !ok {
		return ""
	}
	return idx
}

// exportsOf maps each name file exports to where it is declared: the file's own
// declarations, exported where they are written or in a list (`export { A, B as C }`),
// and, followed into the modules they name, `export { X } from`, `import { X } from …;
// export { X }` and `export *`. A name the file exports itself, by declaration or by
// name, shadows the same name from a star; a name two star sources declare differently
// is exported by neither, as TypeScript leaves it out. A module already being read (an
// import cycle) adds nothing.
func (s *starExports) exportsOf(file string) map[string]starExport {
	if m, ok := s.memo[file]; ok {
		return m
	}
	if s.busy[file] {
		s.cutting++
		return nil
	}
	s.busy[file] = true
	s.steps++
	cutBefore := s.cutting
	src := string(s.read(file))
	dir := factpath.Dir(file)
	out := map[string]starExport{}
	declared := map[string]bool{}
	for _, m := range barrelDeclRe.FindAllStringSubmatch(src, -1) {
		declared[m[3]] = true
		if m[1] != "" && m[2] == "" {
			out[m[3]] = starExport{target: dir + "." + m[3], file: file}
		}
	}
	for _, m := range barrelExportFromRe.FindAllStringSubmatch(src, -1) {
		source := s.resolve(file, m[2])
		if source == "" {
			continue
		}
		for _, spec := range splitSpecifiers(m[1]) {
			out[spec[1]] = s.exported(source, spec[0])
		}
	}
	var listed [][2]string // what the export lists name, the alias second
	for _, m := range barrelExportRe.FindAllStringSubmatch(src, -1) {
		listed = append(listed, splitSpecifiers(m[1])...)
	}
	imported := s.importsOf(file, src, listed)
	for _, spec := range listed {
		if imp, ok := imported[spec[0]]; ok {
			out[spec[1]] = s.exported(imp[0], imp[1])
		} else if declared[spec[0]] {
			out[spec[1]] = starExport{target: dir + "." + spec[0], file: file}
		}
	}
	fromStars := map[string]starExport{}
	ambiguous := map[string]bool{}
	for _, m := range barrelStarRe.FindAllStringSubmatch(src, -1) {
		source := s.resolve(file, m[1])
		if source == "" {
			continue
		}
		for name, e := range s.exportsOf(source) {
			if _, own := out[name]; own || name == "default" {
				continue
			}
			if prev, seen := fromStars[name]; seen && (prev.file != e.file || prev.target != e.target) {
				ambiguous[name] = true
			}
			fromStars[name] = starExport{target: e.target, file: e.file, viaStar: true}
		}
	}
	for name, e := range fromStars {
		if !ambiguous[name] {
			out[name] = e
		}
	}
	delete(s.busy, file)
	if s.cutting == cutBefore || s.steps > maxStarSteps {
		s.memo[file] = out
	}
	return out
}

// exported returns where the name source exports is declared. One it was not read to
// export is taken to be its own declaration of that name.
func (s *starExports) exported(source, name string) starExport {
	if name == "default" {
		if d, ok := s.defaultOf(source); ok {
			return starExport{target: d.target, file: d.file, class: d.class}
		}
		return starExport{target: fileNamedDefault(source).target, file: source, guess: true}
	}
	if e, ok := s.exportsOf(source)[name]; ok {
		return starExport{target: e.target, file: e.file, class: e.class, guess: e.guess}
	}
	return starExport{target: factpath.Dir(source) + "." + name, file: source, guess: true}
}

// importsOf maps the imported names among listed, as file binds them, to the source
// that exports each and its name there. Only a source that provides one is resolved.
func (s *starExports) importsOf(file, src string, listed [][2]string) map[string][2]string {
	if len(listed) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(listed))
	for _, spec := range listed {
		wanted[spec[0]] = true
	}
	out := map[string][2]string{}
	for _, m := range barrelDefaultImpRe.FindAllStringSubmatch(src, -1) {
		if !wanted[m[1]] {
			continue
		}
		if source := s.resolve(file, m[2]); source != "" {
			out[m[1]] = [2]string{source, "default"}
		}
	}
	for _, m := range barrelNamedImpRe.FindAllStringSubmatch(src, -1) {
		source := ""
		for _, spec := range splitSpecifiers(m[1]) {
			if !wanted[spec[1]] {
				continue
			}
			if source == "" {
				if source = s.resolve(file, m[2]); source == "" {
					break
				}
			}
			out[spec[1]] = [2]string{source, spec[0]}
		}
	}
	return out
}

// splitSpecifiers reads `A, B as C, type D` into {name, alias} pairs.
func splitSpecifiers(list string) [][2]string {
	if strings.Contains(list, "/") {
		list = barrelCommentRe.ReplaceAllString(list, " ")
	}
	var out [][2]string
	for _, part := range strings.Split(list, ",") {
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(part), "type "))
		switch {
		case len(fields) == 1:
			out = append(out, [2]string{fields[0], fields[0]})
		case len(fields) == 3 && fields[1] == "as":
			out = append(out, [2]string{fields[0], fields[2]})
		}
	}
	return out
}

// resolveBarrelCalls rewrites a dangling edge target to the symbol a barrel
// re-exports under that name, when that symbol exists: a call, a function passed as
// a value, `new Foo()`, an injected or declared dependency alike. Only an edge to a
// module (declares, imports) names no symbol and is left alone.
func resolveBarrelCalls(all []facts.Fact, barrels map[string]string) {
	if len(barrels) == 0 {
		return
	}
	exists := make(map[string]bool, len(all))
	for _, f := range all {
		if f.Kind == facts.KindSymbol {
			exists[f.Name] = true
		}
	}
	for i := range all {
		for j := range all[i].Relations {
			r := &all[i].Relations[j]
			if !namesSymbol(r.Kind) || exists[r.Target] {
				continue
			}
			if t := barrels[r.Target]; t != "" && exists[t] {
				r.Target = t
			}
		}
	}
}

// namesSymbol reports whether an edge of kind targets a symbol, which a barrel can
// stand in for, rather than a module.
func namesSymbol(kind string) bool {
	return kind != facts.RelDeclares && kind != facts.RelImports
}
