package tsextractor

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/dircache"

	sitter "github.com/enola-labs/enola/internal/treesitter"
	"github.com/enola-labs/enola/internal/workspace"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
)

// Tailwind design tokens: the colors, spacing, radii and the rest a project's
// Tailwind theme declares, and the components whose class strings use them. A
// token is a constant symbol (dead-code leaves data members out by default) named
// tailwind/<section>.<token>; a class naming it (`bg-app-bg-accent`) is a names
// edge from the component, or the file, to the token. Only tokens the repository
// declares are matched: Tailwind's built-in palette (`bg-red-500`) is not, so a
// class matches only a name somebody here chose.
const (
	propToken         = "token"
	propTokenSection  = "token_section"
	propTokenSource   = "token_source"
	tokenSourceTW     = "tailwind"
	tailwindTokenRoot = "tailwind/"
)

// tailwindSections maps a theme section to the utility prefixes that take its
// tokens. `text` serves both colors and fontSize; a class is matched against every
// section its prefix serves.
var tailwindSections = map[string][]string{
	"colors": {"bg", "text", "border", "border-x", "border-y", "border-t", "border-r", "border-b", "border-l",
		"ring", "ring-offset", "outline", "fill", "stroke", "from", "via", "to", "divide", "placeholder",
		"caret", "accent", "decoration", "shadow"},
	"backgroundColor": {"bg"}, "textColor": {"text"}, "borderColor": {"border"},
	"spacing": {"p", "px", "py", "pt", "pr", "pb", "pl", "m", "mx", "my", "mt", "mr", "mb", "ml", "gap", "gap-x",
		"gap-y", "space-x", "space-y", "w", "h", "min-w", "min-h", "max-w", "max-h", "inset", "top", "right",
		"bottom", "left", "size", "translate-x", "translate-y"},
	"fontSize":           {"text"},
	"fontFamily":         {"font"},
	"fontWeight":         {"font"},
	"borderRadius":       {"rounded", "rounded-t", "rounded-r", "rounded-b", "rounded-l", "rounded-tl", "rounded-tr", "rounded-br", "rounded-bl"},
	"boxShadow":          {"shadow"},
	"zIndex":             {"z"},
	"width":              {"w"},
	"height":             {"h"},
	"maxWidth":           {"max-w"},
	"lineHeight":         {"leading"},
	"letterSpacing":      {"tracking"},
	"backgroundImage":    {"bg"},
	"animation":          {"animate"},
	"transitionProperty": {"transition"},
}

var tailwindSpecificSections = map[string]bool{"textColor": true, "backgroundColor": true, "borderColor": true}

// tailwindV4Namespaces maps a v4 @theme variable namespace to its v3 section. The
// longest namespace a variable starts with is its own: --text-color-muted is a
// text color, not a font size named color-muted. An empty section is a namespace
// no section here serves.
var tailwindV4Namespaces = map[string]string{
	"color": "colors", "spacing": "spacing", "font": "fontFamily", "text": "fontSize",
	"radius": "borderRadius", "shadow": "boxShadow", "leading": "lineHeight", "tracking": "letterSpacing",
	"text-color": "textColor", "background-color": "backgroundColor", "border-color": "borderColor",
	"font-weight": "fontWeight", "text-shadow": "", "inset-shadow": "", "drop-shadow": "",
}

// v4Token splits a @theme variable's name into its section and token.
func v4Token(name string) (section, token string) {
	best := ""
	for ns := range tailwindV4Namespaces {
		if len(ns) > len(best) && strings.HasPrefix(name, ns+"-") && len(name) > len(ns)+1 {
			best = ns
		}
	}
	if tailwindV4Namespaces[best] == "" {
		return "", ""
	}
	return tailwindV4Namespaces[best], name[len(best)+1:]
}

var (
	tailwindConfigRe = regexp.MustCompile(`(^|/)tailwind\.config\.(js|cjs|mjs|ts|cts|mts)$`)
	themeBlockRe     = regexp.MustCompile(`@theme(?:\s+[a-z]+)?\s*\{([^}]*)\}`)
	themeVarRe       = regexp.MustCompile(`--([a-z][A-Za-z0-9_-]*)\s*:\s*([^;]+);`)
	classStringRe    = regexp.MustCompile("\"([^\"\\n]*)\"|'([^'\\n]*)'|`([^`]*)`")
)

type tailwindToken struct {
	section, name, value, file string
	line                       int
	// prefix is set, alone, on the entry recording a config's `prefix: "tw-"`.
	prefix string
	// source is the theme file the token was read from: a config, a preset, a
	// stylesheet's @theme. A token spread in from another module is written there.
	source string
}

// tailwindTokens reads the tokens a repository's Tailwind themes declare: every
// tailwind.config.*, every preset or plugin module (a file importing from
// "tailwindcss"), and every @theme block in CSS. read records each file a theme is
// followed into, so the cache key covers its content (plugin.DiskReader).
func tailwindTokens(repoPath string, files []string, read func(relPath string)) []tailwindToken {
	var out []tailwindToken
	pkgNames := map[string]string{}
	for _, f := range files {
		rel := filepath.ToSlash(f)
		if facts.IsTestPath(rel) {
			continue
		}
		// Tailwind's own package declares its default palette in @theme; those are
		// the built-in tokens, which no project here chose.
		if (path.Ext(rel) == ".css" || importsTailwindPath(rel)) && packageNameAbove(repoPath, rel, pkgNames) == "tailwindcss" {
			continue
		}
		switch ext := path.Ext(rel); {
		case ext == ".css" || ext == ".scss" || ext == ".pcss":
			src, err := os.ReadFile(filepath.Join(repoPath, f)) //factpath:host
			if err != nil || !strings.Contains(string(src), "@theme") {
				continue
			}
			out = append(out, tailwindV4Tokens(string(src), rel)...)
		case tailwindConfigRe.MatchString(rel):
			out = append(out, withSource(readTailwindTheme(repoPath, rel, read), rel)...)
		case ext == ".ts" || ext == ".js" || ext == ".cjs" || ext == ".mjs":
			src, err := os.ReadFile(filepath.Join(repoPath, f)) //factpath:host
			if err != nil || !importsTailwind(string(src)) {
				continue
			}
			out = append(out, withSource(readTailwindTheme(repoPath, rel, read), rel)...)
		}
	}
	return out
}

func withSource(tokens []tailwindToken, source string) []tailwindToken {
	for i := range tokens {
		tokens[i].source = source
	}
	return tokens
}

// importsTailwindPath reports a script file that may be a preset or plugin module.
func importsTailwindPath(rel string) bool {
	switch path.Ext(rel) {
	case ".ts", ".js", ".cjs", ".mjs":
		return true
	}
	return false
}

// packageNameAbove returns the name of the package.json nearest above a file, read
// from disk and cached per directory.
func packageNameAbove(repoPath, rel string, cache map[string]string) string {
	var walked []string
	dir := path.Dir(rel)
	name := ""
	for {
		if n, ok := cache[dir]; ok {
			name = n
			break
		}
		walked = append(walked, dir)
		if raw, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(dir), "package.json")); err == nil { //factpath:host
			var pkg struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &pkg)
			name = pkg.Name
			break
		}
		if dir == "." || dir == "/" || dir == "" {
			break
		}
		dir = path.Dir(dir)
	}
	for _, d := range walked {
		cache[d] = name
	}
	return name
}

func tailwindV4Tokens(src, rel string) []tailwindToken {
	var out []tailwindToken
	for _, block := range themeBlockRe.FindAllStringSubmatchIndex(src, -1) {
		body := src[block[2]:block[3]]
		for _, m := range themeVarRe.FindAllStringSubmatchIndex(body, -1) {
			section, name := v4Token(body[m[2]:m[3]])
			if section == "" {
				continue
			}
			line := 1 + strings.Count(src[:block[2]+m[0]], "\n")
			out = append(out, tailwindToken{section: section, name: name, value: strings.TrimSpace(body[m[4]:m[5]]), file: rel, line: line, source: rel})
		}
	}
	return out
}

// themeReader evaluates the object literals a theme is written as, following
// spreads and identifiers into the files they are imported from (relative imports,
// a few hops), the way a preset spreads `theme.extend` from its own module.
type themeReader struct {
	repoPath string
	kinds    *tsutil.KindTable
	parsed   map[string]*themeFile
	read     func(relPath string) // records each file read, the walked ones included
}

type themeFile struct {
	rel     string
	src     []byte
	root    *sitter.Node
	tree    *sitter.Tree
	imports map[string]string // local binding -> repo-relative file stem
	consts  map[string]*sitter.Node
}

func readTailwindTheme(repoPath, rel string, read func(relPath string)) []tailwindToken {
	r := &themeReader{repoPath: repoPath, kinds: tsKindsFor(false), parsed: map[string]*themeFile{}, read: read}
	defer r.close()
	tf := r.file(rel)
	if tf == nil {
		return nil
	}
	var out []tailwindToken
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if kindOf(r.kinds, n) == "pair" {
			switch key := strings.Trim(nodeText(n.ChildByFieldName("key"), tf.src), `"'`); {
			case key == "theme":
				out = append(out, r.theme(tf, n.ChildByFieldName("value"), 0)...)
				return
			case key == "prefix" && kindOf(r.kinds, n.ChildByFieldName("value")) == "string":
				out = append(out, tailwindToken{prefix: strings.Trim(nodeText(n.ChildByFieldName("value"), tf.src), `"'`)})
				return
			}
		}
		for i := range n.NamedChildCount() {
			walk(n.NamedChild(i))
		}
	}
	walk(tf.root)
	// A theme module that is spread into a preset elsewhere (`export const theme = {
	// extend: {...} }`) is read where it is declared too.
	for name, v := range tf.consts {
		if strings.EqualFold(name, "theme") {
			out = append(out, r.theme(tf, v, 0)...)
		}
	}
	return out
}

func (r *themeReader) close() {
	for _, f := range r.parsed {
		if f != nil && f.tree != nil {
			f.tree.Close()
		}
	}
}

func (r *themeReader) file(rel string) *themeFile {
	if tf, ok := r.parsed[rel]; ok {
		return tf
	}
	r.parsed[rel] = nil
	// An import is followed to disk, past the walk: a relative one can climb out of
	// the repository (`..` survives the lexical clean) or into a linked worktree
	// nested in it. Neither is this checkout's file.
	abs := filepath.Join(r.repoPath, filepath.FromSlash(rel)) //factpath:host
	if !workspace.InCheckout(r.repoPath, abs) {
		return nil
	}
	// Recorded before the read: an import is followed past the walk, where the cache
	// key cannot see the file, and a candidate that is missing now may appear later.
	r.read(rel)
	src, err := os.ReadFile(abs)
	if err != nil {
		return nil
	}
	parser := sitter.NewParser()
	defer parser.Close()
	if parser.SetLanguage(sitter.NewLanguage(typescript.LanguageTypescript())) != nil {
		return nil
	}
	tree := parser.Parse(src, nil)
	tf := &themeFile{rel: rel, src: src, root: tree.RootNode(), tree: tree, imports: map[string]string{}, consts: map[string]*sitter.Node{}}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		switch kindOf(r.kinds, n) {
		case "import_statement":
			if s := findChildByKind(r.kinds, n, "string"); s != nil {
				spec := strings.Trim(nodeText(s, src), `"'`)
				if strings.HasPrefix(spec, ".") {
					target := factpath.Clean(path.Join(path.Dir(rel), spec))
					for _, id := range regexp.MustCompile(`[A-Za-z_$][\w$]*`).FindAllString(nodeText(n, src)[:strings.LastIndex(nodeText(n, src), "from")], -1) {
						if id != "import" && id != "type" && id != "as" {
							tf.imports[id] = target
						}
					}
				}
			}
			return
		case "variable_declarator":
			if name, val := n.ChildByFieldName("name"), n.ChildByFieldName("value"); name != nil && val != nil {
				tf.consts[nodeText(name, src)] = val
			}
		}
		for i := range n.NamedChildCount() {
			walk(n.NamedChild(i))
		}
	}
	walk(tf.root)
	r.parsed[rel] = tf
	return tf
}

// object resolves n to an object literal and the file it is written in: directly,
// through a module constant, an import, a member path (`theme.extend`) or
// `satisfies`/`as` wrappers.
func (r *themeReader) object(tf *themeFile, n *sitter.Node, hops int) (*themeFile, *sitter.Node) {
	if n == nil || hops > 4 {
		return nil, nil
	}
	switch kindOf(r.kinds, n) {
	case "object":
		return tf, n
	case "satisfies_expression", "as_expression", "parenthesized_expression":
		return r.object(tf, n.NamedChild(0), hops)
	case "identifier":
		name := nodeText(n, tf.src)
		if v, ok := tf.consts[name]; ok {
			return r.object(tf, v, hops+1)
		}
		if stem, ok := tf.imports[name]; ok {
			for _, ext := range []string{".ts", ".js", ".mjs", ".cjs", "/index.ts", "/index.js"} {
				if other := r.file(stem + ext); other != nil {
					if v, ok := other.consts[name]; ok {
						return r.object(other, v, hops+1)
					}
				}
			}
		}
	case "member_expression":
		of, obj := r.object(tf, n.ChildByFieldName("object"), hops+1)
		if obj == nil {
			return nil, nil
		}
		key := nodeText(n.ChildByFieldName("property"), tf.src)
		for _, p := range r.pairs(of, obj, hops+1) {
			if p.key == key {
				return r.object(p.file, p.value, hops+1)
			}
		}
	}
	return nil, nil
}

type themePair struct {
	key   string
	value *sitter.Node
	file  *themeFile
}

// pairs lists an object's key/value pairs, spreads expanded.
func (r *themeReader) pairs(tf *themeFile, obj *sitter.Node, hops int) []themePair {
	var out []themePair
	for i := range obj.NamedChildCount() {
		c := obj.NamedChild(i)
		switch kindOf(r.kinds, c) {
		case "pair":
			out = append(out, themePair{key: strings.Trim(nodeText(c.ChildByFieldName("key"), tf.src), `"'`), value: c.ChildByFieldName("value"), file: tf})
		case "spread_element":
			if of, o := r.object(tf, c.NamedChild(0), hops+1); o != nil {
				out = append(out, r.pairs(of, o, hops+1)...)
			}
		}
	}
	return out
}

// theme reads a theme object: its sections, and those of its extend.
func (r *themeReader) theme(tf *themeFile, n *sitter.Node, hops int) []tailwindToken {
	of, obj := r.object(tf, n, hops)
	if obj == nil {
		return nil
	}
	var out []tailwindToken
	for _, p := range r.pairs(of, obj, hops) {
		if p.key == "extend" {
			out = append(out, r.theme(p.file, p.value, hops)...)
			continue
		}
		if _, ok := tailwindSections[p.key]; ok {
			out = append(out, r.section(p.file, p.key, p.value, "", hops)...)
		}
	}
	return out
}

// section flattens a theme section's nested keys the way Tailwind names them:
// app.bg.accent is app-bg-accent, and DEFAULT is the name of its parent.
func (r *themeReader) section(tf *themeFile, section string, n *sitter.Node, prefix string, hops int) []tailwindToken {
	of, obj := r.object(tf, n, hops)
	if obj == nil {
		return nil
	}
	var out []tailwindToken
	for _, p := range r.pairs(of, obj, hops) {
		name := p.key
		if name == "DEFAULT" {
			name = prefix
		} else if prefix != "" {
			name = prefix + "-" + name
		}
		if name == "" {
			continue
		}
		switch kindOf(r.kinds, p.value) {
		case "string", "template_string", "number", "array", "call_expression":
			out = append(out, tailwindToken{section: section, name: name, value: strings.Trim(nodeText(p.value, p.file.src), "\"'`"),
				file: p.file.rel, line: int(p.value.StartPosition().Row) + 1})
		default:
			// Nesting is not a hop: only following a reference is.
			out = append(out, r.section(p.file, section, p.value, name, hops)...)
		}
	}
	return out
}

// bindTailwind adds a token symbol per declared token and a names edge from each
// production file's component (a .vue component, or the one component a file
// declares) or its file_ref to every token its class strings use.
func bindTailwind(all []facts.Fact, tokens []tailwindToken, repoPath string, files, tsFiles []string, sources map[string][]byte) []facts.Fact {
	if len(tokens) == 0 {
		return all
	}
	files = withPackageManifests(repoPath, files)
	usesTailwind := tailwindProjects(repoPath, files)
	tokenFiles := map[string]bool{}
	for _, t := range tokens {
		if t.file != "" {
			tokenFiles[t.file] = true
		}
	}
	// A name declared in one file is tailwind/<section>.<name>; one declared in
	// several is a token per declaring directory, tailwind/<dir>/<section>.<name>.
	declDirs := map[string]map[string]bool{} // section.name -> declaring directories
	for _, t := range tokens {
		if t.prefix == "" {
			key := t.section + "." + t.name
			if declDirs[key] == nil {
				declDirs[key] = map[string]bool{}
			}
			declDirs[key][factpath.Dir(t.file)] = true
		}
	}
	scope := newTailwindScope(repoPath, files, tokens)
	bySection := map[string]map[string][]*tokenDecl{} // section -> token -> declarations
	declOf := map[string]*tokenDecl{}
	seen := map[string]bool{}
	var prefixes []string
	for _, t := range tokens {
		if t.prefix != "" {
			prefixes = append(prefixes, t.prefix)
			continue
		}
		node := tailwindTokenRoot + t.section + "." + t.name
		if dir := factpath.Dir(t.file); len(declDirs[t.section+"."+t.name]) > 1 && dir != "." {
			node = tailwindTokenRoot + dir + "/" + t.section + "." + t.name
		}
		if bySection[t.section] == nil {
			bySection[t.section] = map[string][]*tokenDecl{}
		}
		d := declOf[node]
		if d == nil {
			d = &tokenDecl{node: node}
			declOf[node] = d
			bySection[t.section][t.name] = append(bySection[t.section][t.name], d)
		}
		if owner := scope.project(t.source); !slices.Contains(d.owners, owner) {
			d.owners = append(d.owners, owner)
		}
		key := node + "\x00" + t.file
		if seen[key] {
			continue
		}
		seen[key] = true
		all = append(all, facts.Fact{Kind: facts.KindSymbol, Name: node, File: t.file, Line: t.line, EndLine: t.line, Props: map[string]any{
			"symbol_kind": facts.SymbolConstant, "language": "typescript", propToken: t.name,
			propTokenSection: t.section, propTokenSource: tokenSourceTW, "value": t.value,
		}, Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: factpath.Dir(t.file)}}})
	}
	byPrefix := map[string][]string{} // utility prefix -> sections
	for section, prefixes := range tailwindSections {
		if bySection[section] == nil {
			continue
		}
		for _, p := range prefixes {
			byPrefix[p] = append(byPrefix[p], section)
		}
	}
	// A utility tries its specific section before the shared palette, as Tailwind
	// does: text-muted is --text-color-muted before --color-muted.
	for _, sections := range byPrefix {
		sort.Slice(sections, func(i, j int) bool {
			if a, b := tailwindSpecificSections[sections[i]], tailwindSpecificSections[sections[j]]; a != b {
				return a
			}
			return sections[i] < sections[j]
		})
	}
	components := map[string][]int{}
	fileRefs := map[string]int{}
	templates := map[string]int{} // an Angular component's templateUrl -> the component
	decls := map[string][]int{}   // file -> the declarations a class string can sit in, by line
	for i, f := range all {
		switch {
		case f.Kind == facts.KindFileRef:
			fileRefs[f.File] = i
		case f.Kind == facts.KindSymbol && f.Props["web_component"] == "component":
			components[f.File] = append(components[f.File], i)
		}
		if f.Kind == facts.KindSymbol && isClassHolder(f) {
			decls[f.File] = append(decls[f.File], i)
		}
		if url, _ := f.Props["angular_template_url"].(string); url != "" && f.Kind == facts.KindSymbol {
			templates[url] = i
		}
	}
	for file := range decls {
		sort.SliceStable(decls[file], func(a, b int) bool { return all[decls[file][a]].Line < all[decls[file][b]].Line })
	}
	// HTML is read only from disk: an Angular template is where most of an Angular
	// application's classes are, and it belongs to the component that names it.
	scan := append([]string(nil), tsFiles...)
	html := map[string][]byte{}
	// A stylesheet uses tokens in its @apply lists (`@apply bg-ui-bg-subtle;`), read
	// from disk like a template.
	for _, f := range files {
		if f = filepath.ToSlash(f); (isAngularTemplateFile(f) || isStylesheet(f)) && !facts.IsTestPath(f) && usesTailwind(f) {
			if src, err := os.ReadFile(filepath.Join(repoPath, f)); err == nil { //factpath:host
				html[f] = src
				scan = append(scan, f)
			}
		}
	}
	fileRef := func(file string) int {
		if i, ok := fileRefs[file]; ok {
			return i
		}
		all = append(all, facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Line: 1, Props: map[string]any{"language": "typescript"}})
		fileRefs[file] = len(all) - 1
		return len(all) - 1
	}
	// A theme is no user of its own tokens, and code outside a Tailwind project (the
	// framework's own compiler, a codemod's data) names classes it does not style
	// anything with.
	var users []string
	for _, file := range scan {
		if !facts.IsTestPath(file) && !tokenFiles[file] && !tailwindConfigRe.MatchString(file) && usesTailwind(file) {
			users = append(users, file)
		}
	}
	// Which declaration a class names depends on the file's project: what it reaches
	// is worked out here, before the files are read in parallel.
	for f, src := range html {
		if isStylesheet(f) {
			scope.addImports(f, string(src))
		}
	}
	reaches := map[string]map[string]reached{}
	lookups := map[string]tokenLookup{}
	for _, file := range users {
		p := scope.project(file)
		if reaches[p] == nil {
			reaches[p] = scope.reach(p)
		}
		reach := reaches[p]
		themed := scope.themed(reach)
		lookups[file] = func(section, name string) []string {
			if ds := bySection[section][name]; len(ds) > 0 {
				return resolveDecls(ds, reach, themed)
			}
			return nil
		}
	}
	// Reading a file's classes parses it to blank its comments, so it runs per file in
	// parallel; who uses them is decided below, in file order.
	usedBy := parallel.MapFiles(context.Background(), users, func(file string) []tokenUse {
		lookup := lookups[file]
		src, ok := html[file]
		if !ok {
			src = sources[file]
		}
		if len(src) == 0 {
			return nil
		}
		text := string(src)
		if isStylesheet(file) {
			return tailwindApplyTokens(text, prefixes, byPrefix, lookup)
		}
		if !isAngularTemplateFile(file) {
			text = string(blankTSComments(src, file))
		}
		return tailwindClassTokens(text, prefixes, byPrefix, lookup)
	})
	for fi, file := range users {
		used := usedBy[fi]
		if len(used) == 0 {
			continue
		}
		// Who uses a class: the component an Angular template or a .vue file is;
		// otherwise the declaration the string is written in, by line (a component's
		// JSX, a variants constant), or the file for a string above every declaration.
		holder := func(line int) int {
			if c, ok := templates[file]; ok {
				return c
			}
			if c := components[file]; len(c) == 1 && isVueFile(file) {
				return c[0]
			}
			best := -1
			for _, i := range decls[file] {
				if all[i].Line > line {
					break
				}
				best = i
			}
			if best < 0 {
				return fileRef(file)
			}
			return best
		}
		for _, u := range used {
			idx := holder(u.line)
			if !all[idx].HasRelation(facts.RelNames, u.node) {
				all[idx].Relations = append(all[idx].Relations, facts.Relation{Kind: facts.RelNames, Target: u.node})
			}
		}
	}
	return all
}

// isClassHolder reports whether a symbol is a declaration a class string can be
// written in: not an object member (its declaration holds it), not a type.
func isClassHolder(f facts.Fact) bool {
	if b, _ := f.Props["object_member"].(bool); b {
		return false
	}
	switch f.Props["symbol_kind"] {
	case facts.SymbolInterface, "type", "type_alias", "enum":
		return false
	}
	return f.Props[propToken] == nil
}

// tokenLookup returns the token nodes a section and name resolve to for one file.
type tokenLookup func(section, name string) []string

type tokenUse struct {
	node string
	line int
}

// tailwindClassTokens returns each token a file's class strings use, once per line
// it is used on.
func tailwindClassTokens(src string, prefixes []string, byPrefix map[string][]string, lookup tokenLookup) []tokenUse {
	seen := map[tokenUse]bool{}
	var out []tokenUse
	for _, m := range classStringRe.FindAllStringSubmatchIndex(src, -1) {
		var s string
		for g := 1; g <= 3; g++ {
			if m[2*g] >= 0 {
				s = src[m[2*g]:m[2*g+1]]
			}
		}
		if !strings.Contains(s, "-") {
			continue
		}
		line := 1 + strings.Count(src[:m[0]], "\n")
		for _, cls := range strings.Fields(s) {
			for _, node := range tailwindClassToken(cls, prefixes, byPrefix, lookup) {
				if u := (tokenUse{node, line}); !seen[u] {
					seen[u] = true
					out = append(out, u)
				}
			}
		}
	}
	return out
}

var (
	applyRe      = regexp.MustCompile(`@apply\s+([^;{}]+)`)
	cssCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

// isStylesheet reports a file whose @apply lists name Tailwind classes.
func isStylesheet(file string) bool {
	switch factpath.Ext(file) {
	case ".css", ".scss", ".pcss", ".postcss":
		return true
	}
	return false
}

// tailwindApplyTokens returns each token a stylesheet's @apply lists use. Only @apply
// is read: a quoted string in CSS is a font name or a URL, not a class.
func tailwindApplyTokens(src string, prefixes []string, byPrefix map[string][]string, lookup tokenLookup) []tokenUse {
	src = cssCommentRe.ReplaceAllStringFunc(src, func(c string) string { return strings.Repeat("\n", strings.Count(c, "\n")) })
	seen := map[tokenUse]bool{}
	var out []tokenUse
	for _, m := range applyRe.FindAllStringSubmatchIndex(src, -1) {
		line := 1 + strings.Count(src[:m[0]], "\n")
		for _, cls := range strings.Fields(src[m[2]:m[3]]) {
			if cls == "!important" {
				continue
			}
			for _, node := range tailwindClassToken(cls, prefixes, byPrefix, lookup) {
				if u := (tokenUse{node, line}); !seen[u] {
					seen[u] = true
					out = append(out, u)
				}
			}
		}
	}
	return out
}

// tailwindClassToken matches one class against the declared tokens: variants
// (`hover:`, `md:`, `data-[x]:`) and `!` / `-` are stripped, then the longest
// utility prefix is tried with the remainder as the token, an opacity modifier
// (`/50`) dropped.
func tailwindClassToken(cls string, prefixes []string, byPrefix map[string][]string, lookup tokenLookup) []string {
	depth := 0
	cut := -1
	for i, ch := range cls {
		switch ch {
		case '[':
			depth++
		case ']':
			depth--
		case ':':
			if depth == 0 {
				cut = i
			}
		}
	}
	cls = strings.TrimPrefix(cls[cut+1:], "!")
	if strings.HasPrefix(cls, "--") {
		return nil // a CSS custom property (`--font-sans`), not a class
	}
	cls = strings.TrimPrefix(cls, "-") // a negative utility, -m-4
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(cls, p) {
			cls = strings.TrimPrefix(strings.TrimPrefix(cls, p), "-")
			break
		}
	}
	if i := strings.IndexByte(cls, '/'); i > 0 {
		cls = cls[:i]
	}
	best := 0
	var bestNodes []string
	for i := len(cls) - 1; i > 0; i-- {
		if cls[i] != '-' {
			continue
		}
		prefix, rest := cls[:i], cls[i+1:]
		for _, section := range byPrefix[prefix] {
			if nodes := lookup(section, rest); len(nodes) > 0 && len(prefix) > best {
				best, bestNodes = len(prefix), nodes
			}
		}
	}
	return bestNodes
}

// withPackageManifests adds the package.json files a repository holds to the
// indexed files: which projects use Tailwind and where one ends is read from them,
// and an index that ignores JSON (`**/*.json`) still has them on disk. The walk
// skips what collectPackageNames skips.
func withPackageManifests(repoPath string, files []string) []string {
	seen := map[string]bool{}
	for _, f := range files {
		seen[filepath.ToSlash(f)] = true
	}
	out := slices.Clip(files)
	_ = dircache.WalkDir(repoPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if p != repoPath && (strings.HasPrefix(name, ".") || tsSkipDirs[name] || name == "testdata" || dircache.IsLinkedWorktree(repoPath, p)) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "package.json" {
			return nil
		}
		rel, err := filepath.Rel(repoPath, p) //factpath:host
		if err == nil && !seen[factpath.Slash(rel)] {
			out = append(out, factpath.Slash(rel))
		}
		return nil
	})
	return out
}

// tailwindProjects reports whether a file belongs to a project that styles with
// Tailwind: walking up from the file, a tailwind.config.* before the nearest
// package.json, a stylesheet of the project importing tailwindcss (v4's entry, which
// needs no config and works with the dependency hoisted to the workspace root), or
// that package.json depending on tailwindcss. A dependency on a plugin alone
// (@tailwindcss/typography) does not make a package one: a theme package depends on
// plugins it lists for the apps importing it. The walk stops at the package boundary, so a monorepo root depending on Tailwind
// does not claim every package under it.
func tailwindProjects(repoPath string, files []string) func(string) bool {
	configs := map[string]bool{}
	manifests := map[string]bool{}
	for _, f := range files {
		f = filepath.ToSlash(f)
		switch {
		case tailwindConfigRe.MatchString(f):
			configs[factpath.Dir(f)] = true
		case path.Base(f) == "package.json":
			manifests[factpath.Dir(f)] = true
		}
	}
	// The project a stylesheet belongs to: the nearest config or manifest above it.
	entries := map[string]bool{}
	for _, f := range files {
		if f = filepath.ToSlash(f); !isStylesheet(f) || facts.IsTestPath(f) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(f))) //factpath:host
		if err != nil || !tailwindEntryRe.Match(src) {
			continue
		}
		for dir := factpath.Dir(f); dir != "" && dir != "/"; dir = factpath.Dir(dir) {
			if configs[dir] || manifests[dir] || dir == "." {
				entries[dir] = true
				break
			}
		}
	}
	cache := map[string]bool{}
	var dirUses func(dir string) bool
	dirUses = func(dir string) bool {
		if v, ok := cache[dir]; ok {
			return v
		}
		var v bool
		switch {
		case configs[dir] || entries[dir]:
			v = true
		case manifests[dir]:
			v = manifestDependsOn(filepath.Join(repoPath, filepath.FromSlash(dir), "package.json"), "tailwindcss")
		case dir == "." || dir == "":
			v = false
		default:
			v = dirUses(factpath.Dir(dir))
		}
		cache[dir] = v
		return v
	}
	return func(file string) bool { return dirUses(factpath.Dir(filepath.ToSlash(file))) }
}

func manifestDependsOn(manifest, dep string) bool {
	raw, err := os.ReadFile(manifest) //factpath:host
	if err != nil {
		return false
	}
	var pkg struct {
		Dependencies, DevDependencies, PeerDependencies map[string]string
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return false
	}
	_, a := pkg.Dependencies[dep]
	_, b := pkg.DevDependencies[dep]
	_, c := pkg.PeerDependencies[dep]
	return a || b || c
}

// tailwindEntryRe matches a stylesheet importing Tailwind itself, v4's entry point:
// `@import "tailwindcss";`, `@import 'tailwindcss/utilities.css' layer(utilities)`.
var tailwindEntryRe = regexp.MustCompile(`@import\s+(?:url\()?["']tailwindcss(?:/[^"']*)?["']`)

// importsTailwind reports whether a module imports from tailwindcss: a preset, a
// plugin, or a config typed against it.
func importsTailwind(src string) bool {
	return strings.Contains(src, `"tailwindcss`) || strings.Contains(src, `'tailwindcss`)
}
