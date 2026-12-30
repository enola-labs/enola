package pythonimports

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/hierarchy"
)

// A walk through re-exports may lead in a circle or, for a name nothing declares, through
// every module its imports reach. maxHops bounds the steps an __init__.py names, and
// maxGuesses those from a module that only imports from several others.
const (
	maxHops    = 8
	maxGuesses = 2
)

// walk counts the steps taken so far.
type walk struct{ hops, guesses int }

// Index finds the declaration a dotted path reaches in another loaded repository. It
// reads the facts alone, so the aliases built from it are the same over a restored store.
type Index struct {
	store *facts.Store
	// packages maps an importable top-level name to where repositories declare it.
	packages map[string][]packageDir
	// imports maps a module, or a package by its directory, to what it imports.
	imports map[location]*moduleImports
	// aliases maps a module's `Alias = Class` name to the class name it is written with.
	aliases map[location]map[string]string
	tree    *hierarchy.Index // built when a member has to be looked up on a base
	memo    map[string]Target
	// visited holds the names one Resolve has looked for, which imports may lead back to.
	visited map[string]bool
}

type packageDir struct{ repo, dir string }

type location struct{ repo, path string }

// moduleImports are the from-imports of a module. A name another module takes from it that
// it does not declare is one it imported, so of its sources the one declaring that name
// is meant; an __init__.py also says which name comes from which.
type moduleImports struct {
	names map[string][]source
	from  []source
}

// source is the module an import names: a path in the repository, or, when external, a
// dotted path into another one.
type source struct {
	path     string
	external bool
}

// Target is what a dotted path reaches.
type Target struct {
	Key facts.FactKey
	// Member is set when Key is a class that declares and inherits no such member as
	// far as the graph shows: `Color.RED`, `Model.model_validate`.
	Member bool
}

// NewIndex reads the packages the loaded repositories install, or returns nil when fewer
// than two repositories are loaded or none installs a Python package.
func NewIndex(store *facts.Store) *Index {
	if len(store.RepoLabels()) < 2 {
		return nil
	}
	x := &Index{store: store, packages: map[string][]packageDir{}, imports: map[location]*moduleImports{}, aliases: map[location]map[string]string{}, memo: map[string]Target{}}
	all := store.FactsRef()
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindModule || f.Repo == "" {
			continue
		}
		name := f.PropString(facts.PropImportPackage)
		if at := (packageDir{f.Repo, f.Name}); name != "" && !slices.Contains(x.packages[name], at) {
			x.packages[name] = append(x.packages[name], at)
		}
		x.readAliases(f)
	}
	if len(x.packages) == 0 {
		return nil
	}
	for i := range all {
		if all[i].Kind == facts.KindDependency {
			x.readImport(&all[i])
		}
	}
	return x
}

// readAliases records the module-level class aliases of a directory's files.
func (x *Index) readAliases(f *facts.Fact) {
	add := func(alias, class string) {
		file, name, ok := strings.Cut(alias, ".")
		if !ok {
			return
		}
		at := location{f.Repo, strings.TrimSuffix(f.Name+"/"+file, "/__init__")}
		if x.aliases[at] == nil {
			x.aliases[at] = map[string]string{}
		}
		x.aliases[at][name] = class
	}
	switch m := f.PropAny(facts.PropClassAliases).(type) {
	case map[string]string:
		for alias, class := range m {
			add(alias, class)
		}
	case map[string]any:
		for alias, class := range m {
			if s, ok := class.(string); ok {
				add(alias, s)
			}
		}
	}
}

// readImport records what a from-import makes a name of the importing module.
func (x *Index) readImport(f *facts.Fact) {
	module, ok := strings.CutSuffix(f.IdentityFile(), ".py")
	if !ok || f.Repo == "" || !f.PropBool("from") {
		return
	}
	module = strings.TrimSuffix(module, "/__init__")
	var from source
	for _, r := range f.Relations {
		if r.Kind == facts.RelImports {
			from = source{path: r.Target, external: !strings.Contains(r.Target, "/")}
			break
		}
	}
	if from.path == "" || f.PropString("source") == "stdlib" {
		return
	}
	at := location{f.Repo, module}
	in := x.imports[at]
	if in == nil {
		in = &moduleImports{names: map[string][]source{}}
		x.imports[at] = in
	}
	for _, n := range f.PropStrings(facts.PropReexports) {
		if !slices.Contains(in.names[n], from) {
			in.names[n] = append(in.names[n], from)
		}
	}
	if !slices.Contains(in.from, from) {
		in.from = append(in.from, from)
	}
}

// loaded reports whether a repository installs the package a dotted path starts with.
func (x *Index) loaded(dotted string) bool {
	top, _, _ := strings.Cut(dotted, ".")
	return len(x.packages[top]) > 0
}

// anyBaseLoaded is loaded for the bases of a facts.PropOutsideMembers entry, which follow
// its first three words.
func (x *Index) anyBaseLoaded(entry string) bool {
	for word := 0; entry != ""; word++ {
		var w string
		w, entry, _ = strings.Cut(entry, " ")
		if word >= 3 && x.loaded(w) {
			return true
		}
	}
	return false
}

// Resolve finds the declaration a dotted path written in importer reaches in another
// repository. ok is false when nothing declares it, when two repositories do, and when
// the importer installs a package of that name itself.
func (x *Index) Resolve(importer, dotted string) (Target, bool) {
	top, _, _ := strings.Cut(dotted, ".")
	for _, p := range x.packages[top] {
		if p.repo == importer {
			return Target{}, false
		}
	}
	return x.resolve(dotted, walk{})
}

func (x *Index) resolve(dotted string, w walk) (Target, bool) {
	if t, done := x.memo[dotted]; done {
		return t, t.Key.Name != ""
	}
	if w == (walk{}) {
		x.visited = map[string]bool{}
	}
	segs := strings.Split(dotted, ".")
	var found Target
	for _, p := range x.packages[segs[0]] {
		t, ok := x.under(p, segs[1:], w)
		if !ok {
			continue
		}
		if found.Key.Name != "" && found.Key != t.Key {
			found = Target{}
			break
		}
		found = t
	}
	if w == (walk{}) {
		x.memo[dotted] = found
	}
	return found, found.Key.Name != ""
}

// under resolves the path after a package's name, taking the longest module path first.
func (x *Index) under(p packageDir, rest []string, w walk) (Target, bool) {
	for i := len(rest) - 1; i >= 0; i-- {
		module := p.dir
		if i > 0 {
			module += "/" + strings.Join(rest[:i], "/")
		}
		if t, ok := x.member(p.repo, module, rest[i:], w); ok {
			return t, true
		}
	}
	return Target{}, false
}

// member resolves a name, or a class and its member, taken from a module or a package.
func (x *Index) member(repo, module string, tail []string, w walk) (Target, bool) {
	if w.hops > maxHops {
		return Target{}, false
	}
	name := strings.Join(tail, ".")
	for _, prefix := range [...]string{module, module + "/__init__"} {
		if k, _, ok := x.symbol(repo, prefix+"."+name); ok {
			return Target{Key: k}, true
		}
		if len(tail) < 2 {
			continue
		}
		if k, kind, ok := x.symbol(repo, prefix+"."+tail[0]); ok {
			if kind != facts.SymbolClass || len(tail) > 2 {
				return Target{}, false
			}
			if x.tree == nil {
				x.tree = hierarchy.Build(x.store.FactsRef())
			}
			if decl, ok := x.tree.Lookup(repo, k.Name, tail[1]); ok {
				if dk, _, ok := x.symbol(repo, decl); ok {
					return Target{Key: dk}, true
				}
			}
			if t, ok := x.outsideBase(repo, k.Name, tail[1], w); ok {
				return t, true
			}
			return Target{Key: k, Member: true}, true
		}
	}
	visit := repo + " " + module + " " + name
	if x.visited[visit] {
		return Target{}, false
	}
	x.visited[visit] = true
	if class := x.aliases[location{repo, module}][tail[0]]; class != "" {
		return x.member(repo, module, append([]string{class}, tail[1:]...), walk{w.hops + 1, w.guesses})
	}
	in := x.imports[location{repo, module}]
	if in == nil {
		return Target{}, false
	}
	if from := in.names[tail[0]]; len(from) > 0 {
		return x.through(repo, module, from, tail, walk{w.hops + 1, w.guesses})
	}
	if w.guesses == maxGuesses {
		return Target{}, false
	}
	return x.through(repo, module, in.from, tail, walk{w.hops + 1, w.guesses + 1})
}

// outsideBase looks a member up on the classes that a class, or an ancestor of it,
// extends from yet another repository.
func (x *Index) outsideBase(repo, class, member string, w walk) (Target, bool) {
	for _, c := range append([]string{class}, x.tree.Ancestors(repo, class)...) {
		for _, f := range x.store.LookupByExactName(c) {
			if f.Repo != repo || f.Kind != facts.KindSymbol {
				continue
			}
			for _, s := range f.PropStrings(facts.PropOutsideRefs) {
				if r := parseRef(s); r.kind == facts.RelImplements {
					if t, ok := x.resolve(r.target+"."+member, walk{w.hops + 1, w.guesses}); ok && !t.Member {
						return t, true
					}
				}
			}
		}
	}
	return Target{}, false
}

// inherited resolves a facts.PropOutsideMembers entry: the first base that has the member,
// as the path through that base. A super() call takes one class after another, so a base no
// loaded repository declares ends its search, since it may have the member itself.
func (x *Index) inherited(importer string, m memberRef) (string, bool) {
	for _, base := range m.bases {
		if _, ok := x.Resolve(importer, base); !ok {
			if m.super {
				return "", false
			}
			continue
		}
		path := base + "." + m.member
		if t, ok := x.Resolve(importer, path); ok && !t.Member {
			return path, true
		}
	}
	return "", false
}

// through follows a name to the modules a module imports it from. Two that lead to
// different declarations lead to none.
func (x *Index) through(repo, module string, from []source, tail []string, w walk) (Target, bool) {
	var found Target
	for _, s := range from {
		var t Target
		var ok bool
		switch {
		case s.external:
			t, ok = x.resolve(s.path+"."+strings.Join(tail, "."), w)
		case s.path != module:
			t, ok = x.member(repo, s.path, tail, w)
		}
		if !ok {
			continue
		}
		if found.Key.Name != "" && found.Key != t.Key {
			return Target{}, false
		}
		found = t
	}
	return found, found.Key.Name != ""
}

// symbol is the one declaration of a name in a repository and its kind.
func (x *Index) symbol(repo, name string) (key facts.FactKey, kind string, ok bool) {
	for _, f := range x.store.LookupByExactName(name) {
		if f.Repo != repo || f.Kind != facts.KindSymbol {
			continue
		}
		k := facts.FactKey{Repo: f.Repo, Kind: f.Kind, Name: f.Name, File: f.File}
		if ok && k != key {
			return facts.FactKey{}, "", false
		}
		key, kind, ok = k, f.PropString("symbol_kind"), true
	}
	return key, kind, ok
}
