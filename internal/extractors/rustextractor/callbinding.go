package rustextractor

import (
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Directory names alone cannot distinguish a.rs::load from b.rs::load.
// Keep the source binding until every declaration is available, then qualify
// colliding functions by their file and land calls only on that declaration.
type rustFreeCall struct {
	owner  int
	target string
	// file and name are the declaration of a bare call to a name of its own module.
	file, name string
	// path is what the call spells, when it is imported or written through a module.
	path   rustImportPath
	module bool
	// local is a call to a local binding: its target is not a function.
	local bool
}

// rustImportPath is a path to an item from the source root of a crate. A path
// written relative to its module also keeps the spelling (up modules out of
// from's inline modules mods, then tail), because the module of a file loaded by
// #[path] is known only once every file is walked.
type rustImportPath struct {
	root     string
	segments []string
	from     string
	relative bool
	up       int
	mods     []string
	tail     []string
}

func (p rustImportPath) join(rest []string) rustImportPath {
	if len(rest) == 0 {
		return p
	}
	p.segments = append(slices.Clone(p.segments), rest...)
	p.tail = append(slices.Clone(p.tail), rest...)
	return p
}

func (p rustImportPath) binding() string {
	return path.Join(p.root, strings.Join(p.segments, "/"))
}

// rustReexport is one name a module's `use` brings into scope (a glob when name is
// "*"), which a path through that module can then spell. module is the module as
// symbol names spell it: the file's directory and its inline modules.
type rustReexport struct {
	file, module, name string
	path               rustImportPath
}

// rustTestScope stands for an inline test module in a module path: such a module
// declares no symbols, and its super is the module around it.
const rustTestScope = "#test"

func appendRustFreeCalls(dst, calls []rustFreeCall, offset, factCount int) []rustFreeCall {
	for _, call := range calls {
		// Test-module owners are deferred until their test reference exists.
		// Validate locally: rebasing -1 could otherwise select a previous file.
		if call.owner < 0 || call.owner >= factCount {
			continue
		}
		call.owner += offset
		dst = append(dst, call)
	}
	return dst
}

func (w *astWalker) absoluteCallPath(segs []string) (rustImportPath, bool) {
	if len(segs) == 0 {
		return rustImportPath{}, false
	}
	root := w.callSourceRoot(w.crateDir)
	rel := strings.TrimPrefix(w.relFile, root+"/")
	if root == "." {
		rel = w.relFile
	}
	// A test, example, benchmark or extra binary is a crate of its own: only a path
	// that names another crate says where it leads.
	ownCrate := rel != w.relFile || root == "."
	if strings.HasPrefix(rel, "bin/") {
		ownCrate = false
	}
	var current []string
	if ownCrate {
		current = strings.Split(strings.TrimSuffix(rel, ".rs"), "/")
		switch current[len(current)-1] {
		case "lib", "main", "mod":
			current = current[:len(current)-1]
		}
	}
	mods := slices.Clone(w.modStack)
	for range w.testInlineDepth {
		mods = append(mods, rustTestScope)
	}
	relative := func(up int, rest []string) (rustImportPath, bool) {
		at := append(slices.Clone(current), mods...)
		if !ownCrate || up > len(at) {
			return rustImportPath{}, false
		}
		return rustImportPath{
			root: root, segments: append(at[:len(at)-up], rest...), from: w.relFile,
			relative: true, up: up, mods: mods, tail: slices.Clone(rest),
		}, true
	}
	switch segs[0] {
	case "crate":
		if !ownCrate {
			return rustImportPath{}, false
		}
		return rustImportPath{root: root, segments: slices.Clone(segs[1:]), from: w.relFile}, true
	case "self":
		rest := segs[1:]
		up := 0
		for len(rest) > 0 && rest[0] == "super" {
			up, rest = up+1, rest[1:]
		}
		return relative(up, rest)
	case "super":
		up, rest := 0, segs
		for len(rest) > 0 && rest[0] == "super" {
			up, rest = up+1, rest[1:]
		}
		return relative(up, rest)
	}
	// A module and a function may share a name (`mod load; pub use load::load;`): what
	// stands before `::` is the module.
	if w.isKnownSubmodule(segs[0]) || len(segs) > 1 && w.isInlineMod(segs[0]) {
		return relative(0, segs)
	}
	if imported, ok := w.importPaths[segs[0]]; ok {
		return imported.join(segs[1:]), true
	}
	name := segs[0]
	for _, c := range w.crates {
		if c.dir != w.crateDir {
			continue
		}
		if real := c.renames[name]; real != "" && !isReexportingFacade(real, name, w.crates) {
			name = real
		}
		break
	}
	dir, ok := crateDirByName(name, w.crates)
	if !ok {
		return rustImportPath{}, false
	}
	return rustImportPath{root: w.callSourceRoot(dir), segments: slices.Clone(segs[1:])}, true
}

// callSourceRoot is the directory a crate's root file is in. A build.rs beside the
// manifest does not make the manifest's directory the root.
func (w *astWalker) callSourceRoot(crateDir string) string {
	src := path.Join(crateDir, "src")
	if w.moduleFiles[path.Join(src, "lib.rs")] || w.moduleFiles[path.Join(src, "main.rs")] {
		return src
	}
	return crateSourceRoot(crateDir, w.moduleDirs)
}

func (w *astWalker) noteFreeCall(fn *sitter.Node, target, name string) {
	switch kindOf(fn) {
	case "identifier":
		w.noteFreeCallPath(nil, target, name)
	case "scoped_identifier":
		w.noteFreeCallPath(strings.Split(nodeText(fn, w.src), "::"), target, name)
	}
}

// noteFreeCallPath records the binding of a call emitted as target: a bare name, or
// the path segs.
func (w *astWalker) noteFreeCallPath(segs []string, target, name string) {
	owner := -1
	if !w.inTestMod {
		if len(w.ownerStack) > 0 {
			owner = w.ownerStack[len(w.ownerStack)-1]
		} else {
			owner = w.ensureFileRefFact()
		}
	}
	call := rustFreeCall{owner: owner, target: target}
	if len(segs) == 0 {
		p, imported := w.importPaths[name]
		_, mapped := w.importMap[name]
		switch {
		case w.callShadowed[name]:
			call.local = true
		case imported:
			call.path, call.module = p, true
		case !mapped && !w.currentMethods()[name]:
			call.file, call.name = w.relFile, w.dir+"."+w.qualifyMod(name)
		default:
			return
		}
	} else {
		for _, seg := range segs[:len(segs)-1] {
			if seg == "" || !isModuleSegment(seg) {
				return
			}
		}
		p, ok := w.absoluteCallPath(segs)
		if !ok {
			return
		}
		call.path, call.module = p, true
	}
	w.freeCalls = append(w.freeCalls, call)
}

// noteReexport records one `use` leaf of the module being walked. A function's own
// `use` names nothing outside it; its globs still supply the function's bare calls.
func (w *astWalker) noteReexport(node *sitter.Node, name string, p rustImportPath) {
	if name == "" || name != "*" && (w.inTestMod || kindOf(node.Parent()) != "source_file" && kindOf(node.Parent()) != "declaration_list") {
		return
	}
	module := w.dir
	if len(w.modStack) > 0 {
		module += "." + strings.Join(w.modStack, ".")
	}
	w.reexports = append(w.reexports, rustReexport{file: w.relFile, module: module, name: name, path: p})
}

// A callable local must never become a call to a same-named free function.
// When any binding in this function shadows a name, leave that name unresolved.
func rustCallShadows(node *sitter.Node, src []byte) map[string]bool {
	scope := rustLoopScope{}
	var walk func(*sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		if n != node && kindOf(n) == "function_item" {
			return
		}
		switch kindOf(n) {
		case "parameter", "let_declaration", "for_expression", "match_arm":
			rustBindPattern(n.ChildByFieldName("pattern"), src, &scope)
		case "closure_parameters":
			for i := range n.NamedChildCount() {
				rustBindPattern(n.NamedChild(i), src, &scope)
			}
		}
		for i := range n.NamedChildCount() {
			walk(n.NamedChild(i))
		}
	}
	walk(node)
	return scope.vars
}

// rustCallResolver places the paths free calls spell on the functions they name.
type rustCallResolver struct {
	moduleFiles   map[string]bool
	byDeclaration map[rustDeclarationKey][]int
	reexports     map[rustDeclarationKey]map[string][]rustImportPath
	overrides     map[string][]rustPathOverride // by the module they redirect
	declared      map[string]map[string]bool
	placed        map[string]rustPlacement // memo of place
	// spelled holds every name a function or a re-export bears: no other is worth
	// following through the globs of a repository.
	spelled map[string]bool
	// loadedAs lists the modules each #[path] file is loaded as.
	loadedAs map[string][]string
}

// spellings are the absolute paths p can stand for: one, unless it is relative to a
// file #[path] loads under other modules than its own name says.
func (r *rustCallResolver) spellings(p rustImportPath) []rustImportPath {
	modules := r.loadedAs[p.from]
	if !p.relative || len(modules) == 0 {
		return []rustImportPath{p}
	}
	var out []rustImportPath
	for _, module := range modules {
		rel, ok := strings.CutPrefix(module, p.root+"/")
		if p.root == "." {
			rel, ok = module, true
		}
		if !ok {
			continue
		}
		at := append(strings.Split(rel, "/"), p.mods...)
		if p.up > len(at) {
			continue
		}
		q := p
		q.segments = append(at[:len(at)-p.up], p.tail...)
		out = append(out, q)
	}
	return out
}

// sites are the places p's item would be declared under the conventional layout. A
// module with children may live in payload.rs even when payload/ exists, so the
// file layout decides and not the deepest directory. A crate that has both a
// library and a binary root offers both, its own first.
func (r *rustCallResolver) sites(p rustImportPath) []rustDeclarationKey {
	if len(p.segments) == 0 {
		return nil
	}
	mods := p.segments[:len(p.segments)-1]
	for n := len(mods); n >= 0; n-- {
		base := path.Join(append([]string{p.root}, mods[:n]...)...)
		candidates := []string{base + ".rs", path.Join(base, "mod.rs")}
		if n == 0 {
			candidates = []string{path.Join(base, "lib.rs"), path.Join(base, "main.rs")}
			if p.from == candidates[1] {
				slices.Reverse(candidates)
			}
		}
		var out []rustDeclarationKey
		for _, file := range candidates {
			if r.moduleFiles[file] {
				out = append(out, rustDeclarationKey{file, path.Dir(file) + "." + strings.Join(p.segments[n:], ".")})
			}
		}
		if n > 0 && len(out) > 1 {
			return nil
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

type rustPlacement struct {
	found      []int
	overridden bool
}

// place is path for a whole call, remembered: a repository spells few paths many times.
func (r *rustCallResolver) place(p rustImportPath) ([]int, bool) {
	// Where the path is written matters only in a file #[path] loads, and in a binary
	// root, which its own crate paths prefer.
	key := p.binding()
	if p.relative && len(r.loadedAs[p.from]) > 0 {
		key += "\x00" + p.from + "\x00" + strings.Join(p.mods, "/") + "\x00" + strconv.Itoa(p.up) + "\x00" + strings.Join(p.tail, "/")
	} else if path.Base(p.from) == "main.rs" {
		key += "\x00" + p.from
	}
	if got, ok := r.placed[key]; ok {
		return got.found, got.overridden
	}
	found, overridden := r.path(p, map[rustDeclarationKey]bool{})
	r.placed[key] = rustPlacement{found, overridden}
	return found, overridden
}

// redirects returns the overrides of the innermost #[path] module binding is in.
func (r *rustCallResolver) redirects(binding string) []rustPathOverride {
	if len(r.overrides) == 0 {
		return nil
	}
	for i := strings.LastIndexByte(binding, '/'); i > 0; i = strings.LastIndexByte(binding[:i], '/') {
		if o := r.overrides[binding[:i]]; len(o) > 0 {
			return o
		}
	}
	return nil
}

// path returns the declared functions p names. overridden reports that a #[path]
// module alone decides, so a conventional file must not stand in for it.
func (r *rustCallResolver) path(p rustImportPath, seen map[rustDeclarationKey]bool) (out []int, overridden bool) {
	for _, q := range r.spellings(p) {
		binding := q.binding()
		declarations, redirected, conventional := rustOverrideDeclarations(binding, r.redirects(binding), r.declared)
		for _, d := range declarations {
			out = append(out, r.at(d, seen)...)
		}
		if redirected && !conventional {
			overridden = true
			continue
		}
		for _, site := range r.sites(q) {
			if found := r.at(site, seen); len(found) > 0 {
				out = append(out, found...)
				break
			}
		}
	}
	return out, overridden
}

// at returns the functions a name reaches in one file: those it declares, else those
// its modules re-export, by name before by glob.
func (r *rustCallResolver) at(d rustDeclarationKey, seen map[rustDeclarationKey]bool) []int {
	if found := r.byDeclaration[d]; len(found) > 0 {
		return found
	}
	if seen[d] || !r.spelled[lastRustSegment(d.name)] {
		return nil
	}
	seen[d] = true
	dir := path.Dir(d.file)
	segs := strings.Split(strings.TrimPrefix(d.name, dir+"."), ".")
	follow := func(i int, name string, rest []string) (out []int) {
		module := dir
		if i > 0 {
			module += "." + strings.Join(segs[:i], ".")
		}
		for _, p := range r.reexports[rustDeclarationKey{d.file, module}][name] {
			q := p.join(rest)
			// `pub use x::x` of an inline module spells a longer path each time.
			if len(q.segments) > rustMaxPath {
				continue
			}
			found, _ := r.path(q, seen)
			out = append(out, found...)
		}
		return out
	}
	last := len(segs) - 1
	for i := last; i >= 0; i-- {
		if out := follow(i, segs[i], segs[i+1:]); len(out) > 0 {
			return out
		}
	}
	// Only the function is looked for through a glob, not a module on the way to it.
	return follow(last, "*", segs[last:])
}

func lastRustSegment(name string) string {
	return name[strings.LastIndexByte(name, '.')+1:]
}

// rustMaxPath bounds the paths re-exports are followed through; no real one is close.
const rustMaxPath = 24

// resolveRustFunctionCalls qualifies by file the functions that share a name across
// files, and lands each noted call on the functions its binding names.
func resolveRustFunctionCalls(all []facts.Fact, calls []rustFreeCall, reexports []rustReexport, moduleFiles map[string]bool, pathOverrides []rustPathOverride, declaredMods map[string]map[string]bool) {
	r := &rustCallResolver{
		moduleFiles: moduleFiles, declared: declaredMods,
		overrides:     map[string][]rustPathOverride{},
		placed:        map[string]rustPlacement{},
		spelled:       map[string]bool{},
		byDeclaration: map[rustDeclarationKey][]int{},
		reexports:     map[rustDeclarationKey]map[string][]rustImportPath{},
		loadedAs:      map[string][]string{},
	}
	for _, o := range pathOverrides {
		r.overrides[o.module] = append(r.overrides[o.module], o)
		if o.file != "" && !slices.Contains(r.loadedAs[o.file], o.module) {
			r.loadedAs[o.file] = append(r.loadedAs[o.file], o.module)
		}
	}
	for _, x := range reexports {
		scope := rustDeclarationKey{x.file, x.module}
		if r.reexports[scope] == nil {
			r.reexports[scope] = map[string][]rustImportPath{}
		}
		r.spelled[x.name] = true
		r.reexports[scope][x.name] = append(r.reexports[scope][x.name], x.path)
	}
	byName := map[string][]int{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolFunc {
			continue
		}
		key := rustDeclarationKey{f.File, f.Name}
		r.byDeclaration[key] = append(r.byDeclaration[key], i)
		byName[f.Name] = append(byName[f.Name], i)
		r.spelled[lastRustSegment(f.Name)] = true
	}
	// qualified maps a name shared across files to the names it was split into.
	qualified := map[string][]string{}
	for name, indices := range byName {
		multipleFiles := false
		for _, i := range indices[1:] {
			if all[i].File != all[indices[0]].File {
				multipleFiles = true
				break
			}
		}
		if !multipleFiles {
			continue
		}
		for _, i := range indices {
			f := &all[i]
			prefix := path.Dir(f.File) + "."
			f.Name = prefix + path.Base(f.File) + "." + strings.TrimPrefix(f.Name, prefix)
			qualified[name] = append(qualified[name], f.Name)
		}
		slices.Sort(qualified[name])
		qualified[name] = slices.Compact(qualified[name])
	}
	// More than one source call can collapse to the same directory-based edge.
	// Collect all replacements before removing it, so both endpoints survive.
	byOwner := map[int]map[string]map[string]bool{}
	bare := map[rustDeclarationKey][]int{}
	for _, c := range calls {
		if c.owner < 0 || c.owner >= len(all) {
			continue
		}
		targets := map[string]bool{}
		switch {
		case c.local:
			targets[c.target] = true
		case c.module:
			found, overridden := r.place(c.path)
			for _, i := range found {
				targets[all[i].Name] = true
			}
			if len(found) > 0 {
				break
			}
			if overridden {
				targets[path.Dir(c.path.binding())+"::"+path.Base(c.path.binding())] = true
				break
			}
			targets[r.undeclared(all, c.target, r.sites(c.path), byName)] = true
		default:
			site := rustDeclarationKey{c.file, c.name}
			found, done := bare[site]
			if !done {
				found = r.at(site, map[rustDeclarationKey]bool{})
				bare[site] = found
			}
			for _, i := range found {
				targets[all[i].Name] = true
			}
			if len(found) == 0 {
				targets[r.undeclared(all, c.target, []rustDeclarationKey{site}, byName)] = true
			}
		}
		if byOwner[c.owner] == nil {
			byOwner[c.owner] = map[string]map[string]bool{}
		}
		if byOwner[c.owner][c.target] == nil {
			byOwner[c.owner][c.target] = map[string]bool{}
		}
		maps.Copy(byOwner[c.owner][c.target], targets)
	}
	for i := range all {
		f := &all[i]
		rename := func(target string) []string {
			if noted := byOwner[i][target]; len(noted) > 0 {
				return slices.Sorted(maps.Keys(noted))
			}
			// A reference nothing placed (a macro's argument, a glob of another
			// crate) reached every declaration while they shared the name.
			if split := qualified[target]; len(split) > 0 {
				return split
			}
			return nil
		}
		renameRustCalls(f, rename)
	}
}

// undeclared places a call whose stated module neither declares nor re-exports the
// function in sight. The file that owns a directory (mod.rs, lib.rs) has the files
// beside it for children, and re-exports from them inside macros too (`cfg_rt! { pub
// use now::now; }`), so the one function of that name there is it. Any other file must
// not land on a sibling's function just because both share a directory.
func (r *rustCallResolver) undeclared(all []facts.Fact, target string, sites []rustDeclarationKey, byName map[string][]int) string {
	for _, s := range sites {
		declared := byName[s.name]
		if len(declared) == 0 {
			continue
		}
		dir := path.Dir(s.file)
		switch path.Base(s.file) {
		case "mod.rs", "lib.rs", "main.rs":
			if name := all[declared[0]].Name; !slices.ContainsFunc(declared, func(i int) bool { return all[i].Name != name }) {
				return name
			}
		}
		return dir + "." + path.Base(s.file) + "." + strings.TrimPrefix(s.name, dir+".")
	}
	return target
}

// renameRustCalls replaces a fact's call targets, and the same names in the loop
// metrics beside them, by what rename returns; nil keeps the target.
func renameRustCalls(f *facts.Fact, rename func(string) []string) {
	changed := false
	for _, rel := range f.Relations {
		if rel.Kind == facts.RelCalls && rename(rel.Target) != nil {
			changed = true
			break
		}
	}
	if !changed {
		return
	}
	var rels []facts.Relation
	replaced := map[string]bool{}
	for _, rel := range f.Relations {
		to := []string(nil)
		if rel.Kind == facts.RelCalls {
			to = rename(rel.Target)
		}
		if to == nil {
			rels = append(rels, rel)
			continue
		}
		if replaced[rel.Target] {
			continue
		}
		replaced[rel.Target] = true
		for _, target := range to {
			rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: target})
		}
	}
	f.Relations = rels
	if list, ok := f.PropAny(propValueRefs).([]string); ok {
		out, _ := renameRustCallList(list, nil, rename)
		slices.Sort(out)
		f.SetProp(propValueRefs, out)
	}
	if list, ok := f.PropAny("calls_in_loop").([]string); ok {
		out, _ := renameRustCallList(list, nil, rename)
		f.SetProp("calls_in_loop", out)
	}
	if list, ok := f.PropAny("calls_in_scaling_loop").([]string); ok {
		depths, _ := f.PropAny("calls_in_scaling_loop_depth").([]int)
		out, outDepths := renameRustCallList(list, depths, rename)
		f.SetProp("calls_in_scaling_loop", out)
		if len(depths) == len(list) {
			f.SetProp("calls_in_scaling_loop_depth", outDepths)
		}
	}
}

func renameRustCallList(list []string, depths []int, rename func(string) []string) ([]string, []int) {
	out := make([]string, 0, len(list))
	outDepths := make([]int, 0, len(depths))
	for i, name := range list {
		to := rename(name)
		if to == nil {
			to = []string{name}
		}
		for _, target := range to {
			out = append(out, target)
			if len(depths) == len(list) {
				outDepths = append(outDepths, depths[i])
			}
		}
	}
	return out, outDepths
}
