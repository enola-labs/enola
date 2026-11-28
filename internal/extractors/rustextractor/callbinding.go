package rustextractor

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Directory names alone cannot distinguish a.rs::load from b.rs::load.
// Keep the source binding until every declaration is available, then qualify
// colliding functions by their file and land calls only on that declaration.
type rustFreeCall struct {
	owner              int
	target, file, name string
	binding            string
	module             bool
}

type rustImportPath struct {
	root     string
	segments []string
}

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
	root := crateSourceRoot(w.crateDir, w.moduleDirs)
	rel := strings.TrimPrefix(w.relFile, root+"/")
	if rel == w.relFile {
		return rustImportPath{}, false
	}
	current := strings.Split(strings.TrimSuffix(rel, ".rs"), "/")
	switch current[len(current)-1] {
	case "lib", "main", "mod":
		current = current[:len(current)-1]
	}
	current = append(current, w.modStack...)
	rest := segs
	switch segs[0] {
	case "crate":
		current, rest = nil, segs[1:]
	case "self":
		rest = segs[1:]
	case "super":
		for len(rest) > 0 && rest[0] == "super" {
			if len(current) == 0 {
				return rustImportPath{}, false
			}
			current, rest = current[:len(current)-1], rest[1:]
		}
	default:
		if imported, ok := w.importPaths[segs[0]]; ok {
			return rustImportPath{root: imported.root, segments: append(append([]string{}, imported.segments...), segs[1:]...)}, true
		}
		if !w.isKnownSubmodule(segs[0]) {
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
			root, current, rest = crateSourceRoot(dir, w.moduleDirs), nil, segs[1:]
		}
	}
	return rustImportPath{root: root, segments: append(append([]string{}, current...), rest...)}, true
}

// A module with children may live in payload.rs even when payload/ exists.
// Follow the actual file layout rather than choosing the deepest directory.
func (w *astWalker) callPathDeclaration(p rustImportPath) (file, name string) {
	if len(p.segments) == 0 {
		return "", ""
	}
	mods := p.segments[:len(p.segments)-1]
	for n := len(mods); n >= 0; n-- {
		base := path.Join(append([]string{p.root}, mods[:n]...)...)
		var candidates []string
		if n == 0 {
			candidates = []string{path.Join(base, "lib.rs"), path.Join(base, "main.rs")}
		} else {
			candidates = []string{base + ".rs", path.Join(base, "mod.rs")}
		}
		for _, candidate := range candidates {
			if !w.moduleFiles[candidate] {
				continue
			}
			if file != "" {
				return "", ""
			}
			file = candidate
		}
		if file != "" {
			return file, path.Dir(file) + "." + strings.Join(p.segments[n:], ".")
		}
	}
	return "", ""
}

func (w *astWalker) noteFreeCall(fn *sitter.Node, target, name string) {
	owner := -1
	if !w.inTestMod {
		if len(w.ownerStack) > 0 {
			owner = w.ownerStack[len(w.ownerStack)-1]
		} else {
			owner = w.ensureFileRefFact()
		}
	}
	var file, declaration, binding string
	if kindOf(fn) == "identifier" {
		if w.callShadowed[name] {
			return
		}
		if p, ok := w.importPaths[name]; ok {
			file, declaration = w.callPathDeclaration(p)
			binding = path.Join(p.root, strings.Join(p.segments, "/"))
		} else if _, imported := w.importMap[name]; !imported && !w.currentMethods()[name] {
			file, declaration = w.relFile, w.dir+"."+w.qualifyMod(name)
		}
	} else if kindOf(fn) == "scoped_identifier" {
		segs := strings.Split(nodeText(fn, w.src), "::")
		for _, seg := range segs[:len(segs)-1] {
			if seg == "" || !isModuleSegment(seg) {
				return
			}
		}
		if p, ok := w.absoluteCallPath(segs); ok {
			file, declaration = w.callPathDeclaration(p)
			binding = path.Join(p.root, strings.Join(p.segments, "/"))
		}
	}
	if file != "" || binding != "" {
		_, imported := w.importPaths[name]
		w.freeCalls = append(w.freeCalls, rustFreeCall{owner: owner, target: target, file: file, name: declaration, binding: binding, module: imported || kindOf(fn) == "scoped_identifier"})
	}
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

func resolveRustFunctionCalls(all []facts.Fact, calls []rustFreeCall, pathOverrides []rustPathOverride, declaredMods map[string]map[string]bool) {
	type key = rustDeclarationKey
	byDeclaration := map[key][]int{}
	byName := map[string][]int{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolFunc {
			continue
		}
		byDeclaration[key{f.File, f.Name}] = append(byDeclaration[key{f.File, f.Name}], i)
		byName[f.Name] = append(byName[f.Name], i)
	}
	for _, indices := range byName {
		if len(indices) < 2 {
			continue
		}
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
		}
	}
	// More than one source call can collapse to the same directory-based edge.
	// Collect all replacements before removing it, so both endpoints survive.
	type replacements map[string]map[string]bool
	byOwner := map[int]replacements{}
	for _, c := range calls {
		if c.owner < 0 || c.owner >= len(all) {
			continue
		}
		indices := byDeclaration[key{c.file, c.name}]
		// A name absent from the stated module must not land on a sibling's
		// same-named function just because both files share a directory.
		target := c.target
		if len(indices) == 1 {
			target = all[indices[0]].Name
		} else if len(byName[c.name]) > 0 {
			target = path.Dir(c.file) + "." + path.Base(c.file) + "." + strings.TrimPrefix(c.name, path.Dir(c.file)+".")
		}
		targets := map[string]bool{target: true}
		if declarations, overridden, conventional := rustOverrideDeclarations(c.binding, pathOverrides, declaredMods); c.module && overridden {
			// An explicit module path displaces the conventional filename. Keep
			// all declared platform alternatives, without selecting a host cfg;
			// where only a cfg_attr redirects, the conventional file is one of them.
			found := map[string]bool{}
			for _, declaration := range declarations {
				if matches := byDeclaration[key{declaration.file, declaration.name}]; len(matches) == 1 {
					found[all[matches[0]].Name] = true
				}
			}
			if conventional {
				found[target] = true
			}
			targets = found
			if len(targets) == 0 {
				targets[path.Dir(c.binding)+"::"+path.Base(c.binding)] = true
			}
		}
		if byOwner[c.owner] == nil {
			byOwner[c.owner] = replacements{}
		}
		if byOwner[c.owner][c.target] == nil {
			byOwner[c.owner][c.target] = map[string]bool{}
		}
		maps.Copy(byOwner[c.owner][c.target], targets)
	}
	for owner, rename := range byOwner {
		f := &all[owner]
		var rels []facts.Relation
		replaced := map[string]bool{}
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && len(rename[r.Target]) > 0 {
				if replaced[r.Target] {
					continue
				}
				replaced[r.Target] = true
				for _, target := range slices.Sorted(maps.Keys(rename[r.Target])) {
					rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: target})
				}
			} else {
				rels = append(rels, r)
			}
		}
		f.Relations = rels
		for _, prop := range []string{"calls_in_loop", "calls_in_scaling_loop"} {
			if list, ok := f.PropAny(prop).([]string); ok {
				for j, old := range list {
					if len(rename[old]) == 1 {
						for target := range rename[old] {
							list[j] = target
						}
					}
				}
			}
		}
	}
}
