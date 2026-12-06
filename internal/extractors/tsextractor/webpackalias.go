package tsextractor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/factpath"
)

// webpackConfigNames are what the webpack CLI reads from the directory it runs in
// when no --config is given.
var webpackConfigNames = []string{"webpack.config.js", "webpack.config.cjs", "webpack.config.mjs", "webpack.config.ts"}

// addWebpackAliases adds the resolve.alias of the webpack configs the package in dir
// builds with: the default config beside its package.json, and every config its
// scripts hand webpack with --config, wherever that file sits. The aliases apply
// to the package, not to the config's own directory. Where two configs map a name
// differently, neither is taken.
func addWebpackAliases(out map[string]tsAlias, repoPath, dir string, names map[string]bool) {
	configs := webpackConfigs(repoPath, dir, names)
	if len(configs) == 0 {
		return
	}
	wp := &webpackScope{repoPath: repoPath, deps: packageDeps(dir)}
	merged := map[string]tsAlias{}
	for _, cfg := range configs {
		src, err := os.ReadFile(cfg) //factpath:host
		if err != nil {
			continue
		}
		cdir := filepath.Dir(cfg) //factpath:host
		crel, err := filepath.Rel(repoPath, cdir)
		if err != nil {
			continue
		}
		crel = factpath.Slash(crel)
		if crel == "." {
			crel = ""
		}
		one := map[string]tsAlias{}
		readConfigAliases(one, src, cdir, crel, aliasViaWebpack, false, wp)
		for k, a := range one {
			if prev, ok := merged[k]; ok && !sameAliasTarget(prev, a) {
				a = tsAlias{unresolved: aliasUnresolvedDynamic, via: aliasViaWebpack, exact: a.exact}
			}
			merged[k] = a
		}
	}
	for k, a := range merged {
		out[k] = a
	}
}

// webpackScope is what a webpack config's reader knows of the package it builds.
type webpackScope struct {
	repoPath string
	deps     map[string]bool // the package's dependencies
}

// webpackConfigs lists the webpack configs of the package in dir, as host paths:
// the default one first, then those the scripts name, in script-name order.
func webpackConfigs(repoPath, dir string, names map[string]bool) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = filepath.Clean(p) //factpath:host
		if seen[p] {
			return
		}
		if rel, err := filepath.Rel(repoPath, p); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) { //factpath:host
			return
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	// A webpack.config.* elsewhere is a config some package's script names, read
	// with that package: on its own it would be a package with no dependencies.
	if !names["package.json"] {
		return out
	}
	for _, name := range webpackConfigNames {
		if names[name] {
			add(filepath.Join(dir, name))
			break
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "package.json")) //factpath:host
	if err != nil {
		return out
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return out
	}
	keys := make([]string, 0, len(pkg.Scripts))
	for k := range pkg.Scripts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, c := range webpackScriptConfigs(pkg.Scripts[k]) {
			add(filepath.Join(dir, filepath.FromSlash(c)))
		}
	}
	return out
}

// webpackScriptConfigs returns the --config (or -c) paths a script passes to a
// webpack command (webpack, webpack-cli, webpack-dev-server).
func webpackScriptConfigs(script string) []string {
	var out []string
	inWebpack := false
	fields := strings.Fields(script)
	for i := 0; i < len(fields); i++ {
		tok := strings.Trim(fields[i], `"'`)
		switch tok {
		case "&&", "||", ";", "|":
			inWebpack = false
			continue
		}
		switch filepath.Base(tok) {
		case "webpack", "webpack-cli", "webpack-dev-server":
			inWebpack = true
			continue
		}
		if !inWebpack {
			continue
		}
		if v, ok := strings.CutPrefix(tok, "--config="); ok {
			out = append(out, strings.Trim(v, `"'`))
		} else if (tok == "--config" || tok == "-c") && i+1 < len(fields) {
			i++
			out = append(out, strings.Trim(fields[i], `"'`))
		}
	}
	return out
}

// packageDeps is the set of packages dir's package.json depends on.
func packageDeps(dir string) map[string]bool {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json")) //factpath:host
	if err != nil {
		return nil
	}
	var pkg map[string]json.RawMessage
	if json.Unmarshal(raw, &pkg) != nil {
		return nil
	}
	out := map[string]bool{}
	for _, key := range []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		var deps map[string]any
		if json.Unmarshal(pkg[key], &deps) == nil {
			for name := range deps {
				out[name] = true
			}
		}
	}
	return out
}

// readRequire records `const { a, b: c } = require('./x')` the way readImport records
// an import, for a name an alias value may be built from.
func (r *configReader) readRequire(pattern, val *sitter.Node) {
	if kindOf(r.kinds, val) != "call_expression" || nodeText(val.ChildByFieldName("function"), r.src) != "require" {
		return
	}
	args := namedArgs(r.kinds, val.ChildByFieldName("arguments"))
	if len(args) != 1 {
		return
	}
	spec, ok := r.literal(args[0])
	if !ok || !strings.HasPrefix(spec, ".") {
		return
	}
	for i := range pattern.NamedChildCount() {
		p := pattern.NamedChild(i)
		switch kindOf(r.kinds, p) {
		case "shorthand_property_identifier_pattern":
			name := nodeText(p, r.src)
			r.imports[name] = [2]string{spec, name}
		case "pair_pattern":
			key, value := p.ChildByFieldName("key"), p.ChildByFieldName("value")
			if key != nil && kindOf(r.kinds, value) == "identifier" {
				r.imports[nodeText(value, r.src)] = [2]string{spec, nodeText(key, r.src)}
			}
		}
	}
}

// readWebpackAliasBinding reads an alias object bound to a const and every
// Object.assign(name, ...) that extends it. An assign at the top level replaces what
// it names. One under a condition (an EE build, a Vue 3 build) is one build's
// alternative: a name every build maps the same way is kept, and a name the builds
// map differently is resolved by none of them. That includes a name only some builds
// map, when the others still import it as a package or through another alias.
func (r *configReader) readWebpackAliasBinding(out map[string]tsAlias, name string, v *sitter.Node, order *int) {
	base := map[string]tsAlias{}
	r.readAliasValue(base, v, order)
	var alts []map[string]tsAlias
	for _, as := range r.assignsTo(name) {
		m := map[string]tsAlias{}
		for _, arg := range as.args {
			r.readAliasValue(m, arg, order)
		}
		if !as.conditional {
			for k, a := range m {
				base[k] = a
			}
			continue
		}
		alts = append(alts, m)
	}
	result := make(map[string]tsAlias, len(base))
	for k, a := range base {
		result[k] = a
	}
	for _, m := range alts {
		for k, a := range m {
			if b, ok := base[k]; ok {
				if !sameAliasTarget(a, b) {
					result[k] = tsAlias{unresolved: aliasUnresolvedDynamic, via: r.via, exact: a.exact}
				}
				continue
			}
			// A build whose directory this checkout does not have (another edition's
			// tree) is not one it can make: its name stays as it was.
			if !a.external && a.unresolved == "" && !r.onDisk(a.replacement) {
				continue
			}
			prev, seen := result[k]
			if (seen && !sameAliasTarget(prev, a)) || (!seen && r.unaliasedResolves(k, base)) {
				a = tsAlias{unresolved: aliasUnresolvedDynamic, via: r.via, exact: a.exact}
			}
			result[k] = a
		}
	}
	for k, a := range result {
		out[k] = a
	}
}

type aliasAssign struct {
	args        []*sitter.Node
	conditional bool
}

// assignsTo finds the Object.assign(name, ...) calls of the module, in source order,
// with the objects they copy in and whether they run under a condition.
func (r *configReader) assignsTo(name string) []aliasAssign {
	var out []aliasAssign
	var walk func(n *sitter.Node, conditional bool)
	walk = func(n *sitter.Node, conditional bool) {
		if n == nil {
			return
		}
		if kindOf(r.kinds, n) == "call_expression" && nodeText(n.ChildByFieldName("function"), r.src) == "Object.assign" {
			args := namedArgs(r.kinds, n.ChildByFieldName("arguments"))
			if len(args) > 1 && kindOf(r.kinds, args[0]) == "identifier" && nodeText(args[0], r.src) == name {
				out = append(out, aliasAssign{args: args[1:], conditional: conditional})
				return
			}
		}
		for i := range n.NamedChildCount() {
			walk(n.NamedChild(i), conditional)
		}
	}
	if r.root == nil {
		return nil
	}
	for i := range r.root.NamedChildCount() {
		stmt := r.root.NamedChild(i)
		if kindOf(r.kinds, stmt) == "expression_statement" {
			if call := stmt.NamedChild(0); kindOf(r.kinds, call) == "call_expression" {
				walk(call, false)
				continue
			}
		}
		walk(stmt, true)
	}
	return out
}

// unaliasedResolves reports whether a specifier key names something without its
// alias: a package the project depends on, or a path another alias already maps.
func (r *configReader) unaliasedResolves(key string, base map[string]tsAlias) bool {
	spec := strings.TrimSuffix(key, "/")
	parts := strings.SplitN(spec, "/", 3)
	pkg := parts[0]
	if strings.HasPrefix(spec, "@") && len(parts) >= 2 {
		pkg = parts[0] + "/" + parts[1]
	}
	if r.wp != nil && r.wp.deps[pkg] {
		return true
	}
	for p, a := range base {
		if !a.exact && strings.HasSuffix(p, "/") && strings.HasPrefix(spec+"/", p) && p != spec+"/" {
			return true
		}
	}
	return false
}

// onDisk reports whether a repository path an alias maps to exists: a file, a
// directory, or a module named without its extension.
func (r *configReader) onDisk(rel string) bool {
	if r.wp == nil {
		return true
	}
	p := filepath.Join(r.wp.repoPath, filepath.FromSlash(strings.TrimSuffix(rel, "/"))) //factpath:host
	if _, err := os.Stat(p); err == nil {
		return true
	}
	for _, ext := range tsModuleExts {
		if _, err := os.Stat(p + ext); err == nil {
			return true
		}
	}
	return false
}

// sameAliasTarget reports whether two aliases send a specifier to the same place.
func sameAliasTarget(a, b tsAlias) bool {
	return a.replacement == b.replacement && a.suffix == b.suffix && a.exact == b.exact &&
		a.external == b.external && a.unresolved == b.unresolved && a.re == nil && b.re == nil
}
