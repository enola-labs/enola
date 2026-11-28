package rustextractor

import (
	"path"
	"strings"
)

type rustPathOverride struct {
	module, file string
	// conventional is set when only a cfg_attr redirects the module: without
	// evaluating cfg, the conventional file is the module wherever it is false.
	conventional bool
}

// rustModDecl is a `mod name;` a file declares: its module is another file.
type rustModDecl struct {
	file, name string
}

type rustDeclarationKey struct {
	file, name string
}

// Empty paths still block a conventional lookup: a nonliteral or missing path
// must not accidentally bind a same-named sibling file.
func rustPathAttributeValues(attr rustAttribute, src []byte) []string {
	if attr.path == "cfg_attr" {
		var paths []string
		cfgAttrApplies(attr.args, src, func(nested rustAttribute, src []byte) bool {
			paths = append(paths, rustPathAttributeValues(nested, src)...)
			return false
		})
		return paths
	}
	if attr.path != "path" {
		return nil
	}
	value, _ := stringLiteralValue(attr.value, src)
	// Escaped paths need Rust string decoding before they can name a file.
	if strings.Contains(value, "\\") {
		value = ""
	}
	return []string{value}
}

func (w *astWalker) notePathOverrides(p rustImportPath, paths []string, conditional bool) {
	module := path.Join(p.root, strings.Join(p.segments, "/"))
	base := path.Dir(w.relFile)
	if len(w.modStack) > 0 {
		stem := strings.TrimSuffix(path.Base(w.relFile), ".rs")
		if stem != "lib" && stem != "main" && stem != "mod" {
			base = path.Join(base, stem)
		}
		base = path.Join(base, strings.Join(w.modStack, "/"))
	}
	if len(paths) == 0 {
		paths = []string{""}
	}
	for _, literal := range paths {
		file := ""
		if literal != "" && !path.IsAbs(literal) {
			file = path.Join(base, literal)
		}
		w.pathOverrides = append(w.pathOverrides, rustPathOverride{module: module, file: file, conventional: conditional})
	}
}

// rustOverrideDeclarations names the declarations a call bound through a redirected
// module can reach: for each file the module may be redirected to, the call's
// remaining path read as an inline namespace of that file, and as modules of the
// directory a redirected file owns, with the last segment the function (a module
// loaded by #[path] resolves its own `mod child;` beside it, so `platform/mod.rs` and
// `platform/child.rs` are siblings). conventional reports that a cfg_attr alone
// redirects the module, so the conventional lookup stays a candidate too.
func rustOverrideDeclarations(binding string, overrides []rustPathOverride, declared map[string]map[string]bool) (declarations []rustDeclarationKey, overridden, conventional bool) {
	if binding == "" {
		return nil, false, false
	}
	longest := ""
	for _, override := range overrides {
		if strings.HasPrefix(binding, override.module+"/") && len(override.module) > len(longest) {
			longest = override.module
		}
	}
	if longest == "" {
		return nil, false, false
	}
	remaining := strings.Split(strings.TrimPrefix(binding, longest+"/"), "/")
	for _, override := range overrides {
		if override.module != longest {
			continue
		}
		conventional = conventional || override.conventional
		if override.file == "" {
			continue
		}
		dir := path.Dir(override.file)
		// The whole remainder inside the redirected file.
		declarations = append(declarations, rustDeclarationKey{override.file, dir + "." + strings.Join(remaining, ".")})
		// Its leading segments as child modules of the directory it owns, each
		// one only where its parent file declares `mod child;`: a child written
		// inline there is no file, and an unrelated child.rs is not its module.
		type owner struct{ file, dir string }
		frontier := []owner{{override.file, dir}}
		for k := 0; k < len(remaining)-1; k++ {
			var next []owner
			for _, o := range frontier {
				if !declared[o.file][remaining[k]] {
					continue
				}
				childDir := path.Join(o.dir, remaining[k])
				for _, file := range []string{childDir + ".rs", childDir + "/mod.rs"} {
					next = append(next, owner{file, childDir})
					declarations = append(declarations, rustDeclarationKey{file, path.Dir(file) + "." + strings.Join(remaining[k+1:], ".")})
				}
			}
			frontier = next
		}
	}
	return declarations, true, conventional
}
