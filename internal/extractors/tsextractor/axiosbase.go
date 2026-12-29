package tsextractor

import (
	"bytes"
	"regexp"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// Requests made through an axios instance that carries a baseURL.
//
//	// src/http.ts
//	export const http = axios.create({ baseURL: "/api/v1" });
//
//	// src/catalog.ts
//	import { http } from "./http";
//	http.get("/products");
//
// axios sends that request to /api/v1/products: it joins baseURL and the path with
// one slash. The verb-call pass reads the path the call passes, so without the base
// every route of such a client lost its prefix, and a single-segment one (`/products`)
// matched no versioned server route at all.
//
// The base is read, never guessed. It must be a literal, or fold to one through names
// bound once in the creating file or through a name it imports from a module that
// declares the value as a literal (or as one that folds to a literal in that module).
// An instance whose base is set at run time (`process.env.X`, a later `.baseURL =`
// assignment in the creating file, `<instance>.defaults.baseURL =` in the calling
// file) has no base here, and its calls keep the path they pass.
//
// An absolute base names the host every request goes to as well as the path prefix:
// a call through it is a call to that absolute URL, and is read by the rule a call
// writing the URL out follows (tsClientURL), host and all.
//
// An instance is followed into the files that import it by name or as the default
// export, also through modules that pass it on (`export { x } from`, `export *`,
// an import exported again), as starExports reads them.

// axiosBase is what an instance's baseURL puts before every request: the host of an
// absolute base, "" for a relative one, and the path prefix, "" when it adds none.
type axiosBase struct {
	host, path string
}

// request is the URL a call through the instance asks for with path: the base path
// and path joined as axios joins them, under the base's host when it names one.
func (b axiosBase) request(path string) string {
	joined := joinInstanceBase(b.path, path)
	if b.host != "" {
		return "https://" + b.host + joined
	}
	return joined
}

// axiosFileBases is what one file holds of axios instances with a base.
type axiosFileBases struct {
	// exported maps the names the file exports instances under, "default" for the
	// default export, including the ones it passes on from another module.
	exported map[string]axiosBase
	// constants are the literal values of the names the file imports, read for the
	// bases of the instances it creates.
	constants map[string]string
}

// axiosBaseIndex maps a file to the axios instances it exports and the imported
// constants their bases were read through.
type axiosBaseIndex map[string]axiosFileBases

// baseURLAssignment is a write to some object's baseURL after it was created: an
// interceptor or a setup function changing it at run time.
var baseURLAssignment = regexp.MustCompile(`(?:\.baseURL|\[\s*["']baseURL["']\s*\])\s*=[^=]`)

// buildAxiosBaseIndex parses only the files that could create an instance with a
// base, and then follows the modules that pass an exported one on.
func buildAxiosBaseIndex(tsFiles []string, sources map[string][]byte, stars *starExports) axiosBaseIndex {
	ix := axiosBaseIndex{}
	locals := map[string]map[string]axiosBase{} // instances by the name their file declares them under, per creating file
	consts := &importedConstants{stars: stars, sources: sources, modules: map[string]map[string]string{}}
	for _, rel := range tsFiles {
		src := sources[rel]
		if src == nil || facts.IsTestPath(rel) || !mayCreateAxiosInstance(src) || isBundledSource(src) {
			continue
		}
		withTree(rel, src, func(kinds *tsutil.KindTable, root *sitter.Node) {
			imported := consts.of(kinds, root, src, rel)
			local, exported := fileAxiosInstances(kinds, root, src, imported)
			if len(local) > 0 || len(exported) > 0 {
				locals[rel] = local
			}
			if len(exported) > 0 || len(imported) > 0 {
				ix[rel] = axiosFileBases{exported: exported, constants: imported}
			}
		})
	}
	if len(locals) == 0 || stars == nil {
		return ix
	}
	for _, rel := range tsFiles {
		src := sources[rel]
		if src == nil || facts.IsTestPath(rel) || !bytes.Contains(src, []byte("export")) ||
			(!barrelStarRe.Match(src) && !barrelExportFromRe.Match(src) && !barrelExportRe.Match(src)) {
			continue
		}
		for name, e := range stars.exportsOf(rel) {
			if _, creates := locals[e.file]; e.file == rel || !creates {
				continue
			}
			base, ok := passedOnBase(e, locals[e.file], ix[e.file].exported, stars)
			if !ok {
				continue
			}
			fb := ix[rel]
			if _, own := fb.exported[name]; own {
				continue
			}
			if fb.exported == nil {
				fb.exported = map[string]axiosBase{}
			}
			fb.exported[name] = base
			ix[rel] = fb
		}
	}
	return ix
}

// passedOnBase is the base of the instance a module passes on, declared as e names
// it: by the name its file declares it under, or as that file's default export.
func passedOnBase(e starExport, local, exported map[string]axiosBase, stars *starExports) (axiosBase, bool) {
	dir := factpath.Dir(e.file) + "."
	if !strings.HasPrefix(e.target, dir) {
		return axiosBase{}, false
	}
	name := e.target[len(dir):]
	if e.guess { // the module was not read to export the name: only what it was parsed to export
		b, ok := exported[name]
		return b, ok
	}
	if b, ok := local[name]; ok {
		return b, true
	}
	if d, ok := stars.defaultOf(e.file); ok && d.target == e.target {
		b, ok := exported["default"]
		return b, ok
	}
	return axiosBase{}, false
}

// withTree parses one TypeScript source for fn.
func withTree(rel string, src []byte, fn func(kinds *tsutil.KindTable, root *sitter.Node)) {
	isTSX := strings.HasSuffix(rel, ".tsx") || strings.HasSuffix(rel, ".jsx")
	lang := typescript.LanguageTypescript()
	if isTSX {
		lang = typescript.LanguageTSX()
	}
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(lang)); err != nil {
		return
	}
	tree := parser.Parse(src, nil)
	defer tree.Close()
	fn(tsKindsFor(isTSX), tree.RootNode())
}

func mayCreateAxiosInstance(src []byte) bool {
	return bytes.Contains(src, []byte("axios")) && bytes.Contains(src, []byte(".create")) && bytes.Contains(src, []byte("baseURL"))
}

// importedConstants reads the literal values of names imported from another module
// of the repository, for a baseURL written as one.
type importedConstants struct {
	stars   *starExports
	sources map[string][]byte
	modules map[string]map[string]string // per declaring file, its names that fold to a literal
}

// of maps the names a file imports by name, and binds nowhere itself, to the literal
// value the module they come from declares them with. A name the module passes on
// from another is read where it is declared. A value that is not a literal and does
// not fold to one in its own module (one it imports in turn, one from the
// environment) is left out.
func (c *importedConstants) of(kinds *tsutil.KindTable, root *sitter.Node, src []byte, rel string) map[string]string {
	if c.stars == nil || !bytes.Contains(src, []byte("import")) {
		return nil
	}
	var out map[string]string
	var bound map[string]bool
	for i := range root.ChildCount() {
		stmt := root.Child(i)
		if kindOf(kinds, stmt) != "import_statement" {
			continue
		}
		source := findChildByKind(kinds, stmt, "string")
		clause := findChildByKind(kinds, stmt, "import_clause")
		if source == nil || clause == nil {
			continue
		}
		named := findChildByKind(kinds, clause, "named_imports")
		if named == nil {
			continue
		}
		file := ""
		for k := range named.ChildCount() {
			spec := named.Child(k)
			n := spec.ChildByFieldName("name")
			if kindOf(kinds, spec) != "import_specifier" || n == nil {
				continue
			}
			name := strings.Trim(nodeText(n, src), `"'`)
			local := name
			if a := spec.ChildByFieldName("alias"); a != nil {
				local = nodeText(a, src)
			}
			if file == "" {
				if file = c.stars.resolve(rel, strings.Trim(nodeText(source, src), `"'`)); file == "" {
					break
				}
			}
			e := c.stars.exported(file, name)
			if e.guess {
				continue
			}
			v, ok := c.value(e)
			if !ok {
				continue
			}
			if bound == nil {
				bound = boundNames(kinds, root, src)
			}
			if bound[local] {
				continue // the file shadows or rebinds the imported name somewhere
			}
			if out == nil {
				out = map[string]string{}
			}
			out[local] = v
		}
	}
	return out
}

// value is the literal a module declares the name e points at with, folded through
// that module's own single-assigned names only.
func (c *importedConstants) value(e starExport) (string, bool) {
	dir := factpath.Dir(e.file) + "."
	if !strings.HasPrefix(e.target, dir) {
		return "", false
	}
	values, read := c.modules[e.file]
	if !read {
		values = map[string]string{}
		if src := c.sources[e.file]; src != nil {
			withTree(e.file, src, func(kinds *tsutil.KindTable, root *sitter.Node) {
				module := singleAssignedLocals(kinds, root, src)
				r := pathResolver{kinds: kinds, src: src, locals: module}
			names:
				for name, value := range module {
					var text strings.Builder
					for _, p := range r.parts(value, 1) {
						if !p.known {
							continue names
						}
						text.WriteString(p.text)
					}
					values[name] = text.String()
				}
			})
		}
		c.modules[e.file] = values
	}
	v, ok := values[e.target[len(dir):]]
	return v, ok
}

// fileAxiosInstances returns the axios instances a file creates with a readable base:
// by local name, and by the name the file exports each under. imported holds the
// values of the constants the file imports (importedConstants.of).
func fileAxiosInstances(kinds *tsutil.KindTable, root *sitter.Node, src []byte, imported map[string]string) (local, exported map[string]axiosBase) {
	if !mayCreateAxiosInstance(src) || baseURLAssignment.Match(src) {
		return nil, nil
	}
	module := singleAssignedLocals(kinds, root, src)
	r := pathResolver{kinds: kinds, src: src, locals: module, imported: imported}
	for name, value := range module {
		if base, ok := axiosCreateBase(kinds, value, src, r); ok {
			if local == nil {
				local = map[string]axiosBase{}
			}
			local[name] = base
		}
	}
	export := func(name string, base axiosBase) {
		if exported == nil {
			exported = map[string]axiosBase{}
		}
		exported[name] = base
	}
	for i := range root.ChildCount() {
		stmt := root.Child(i)
		if kindOf(kinds, stmt) != "export_statement" || stmt.ChildByFieldName("source") != nil {
			continue
		}
		if d := stmt.ChildByFieldName("declaration"); d != nil {
			switch kindOf(kinds, d) {
			case "lexical_declaration", "variable_declaration":
				for j := range d.ChildCount() {
					if n := d.Child(j).ChildByFieldName("name"); kindOf(kinds, d.Child(j)) == "variable_declarator" && n != nil {
						if base, ok := local[nodeText(n, src)]; ok {
							export(nodeText(n, src), base)
						}
					}
				}
			}
			continue
		}
		if v := stmt.ChildByFieldName("value"); v != nil { // export default <expression>
			if kindOf(kinds, v) == "identifier" {
				if base, ok := local[nodeText(v, src)]; ok {
					export("default", base)
				}
			} else if base, ok := axiosCreateBase(kinds, v, src, r); ok {
				export("default", base)
			}
			continue
		}
		clause := findChildByKind(kinds, stmt, "export_clause")
		if clause == nil {
			continue
		}
		for j := range clause.ChildCount() {
			spec := clause.Child(j)
			n := spec.ChildByFieldName("name")
			if kindOf(kinds, spec) != "export_specifier" || n == nil {
				continue
			}
			base, ok := local[nodeText(n, src)]
			if !ok {
				continue
			}
			name := nodeText(n, src)
			if a := spec.ChildByFieldName("alias"); a != nil {
				name = strings.Trim(nodeText(a, src), `"'`)
			}
			export(name, base)
		}
	}
	return local, exported
}

// axiosCreateBase reads the base of `axios.create({ baseURL: … })`. ok is false for
// any other value, for an instance created without a baseURL, and for a baseURL this
// cannot read as a literal.
func axiosCreateBase(kinds *tsutil.KindTable, value *sitter.Node, src []byte, r pathResolver) (axiosBase, bool) {
	if value == nil || kindOf(kinds, value) != "call_expression" {
		return axiosBase{}, false
	}
	fn := value.ChildByFieldName("function")
	if fn == nil || strings.Join(strings.Fields(nodeText(fn, src)), "") != "axios.create" {
		return axiosBase{}, false
	}
	args := callArguments(kinds, value)
	if len(args) == 0 || kindOf(kinds, args[0]) != "object" {
		return axiosBase{}, false
	}
	var base *sitter.Node
	for i := range args[0].ChildCount() {
		pair := args[0].Child(i)
		switch kindOf(kinds, pair) {
		case "pair":
			if key := pair.ChildByFieldName("key"); key != nil && strings.Trim(nodeText(key, src), `"'`) == "baseURL" {
				base = pair.ChildByFieldName("value")
			}
		case "shorthand_property_identifier":
			if nodeText(pair, src) == "baseURL" {
				base = pair
			}
		case "spread_element":
			base = nil // a spread after the key may replace it
		}
	}
	if base == nil {
		return axiosBase{}, false
	}
	var parts []pathPart
	if kindOf(kinds, base) == "shorthand_property_identifier" {
		if v, ok := r.locals["baseURL"]; ok {
			parts = r.parts(v, 1)
		} else if v, ok := r.imported["baseURL"]; ok {
			parts = []pathPart{{text: v, known: true}}
		}
	} else {
		parts = r.parts(base, 0)
	}
	if len(parts) == 0 {
		return axiosBase{}, false
	}
	var text strings.Builder
	for _, p := range parts {
		if !p.known {
			return axiosBase{}, false
		}
		text.WriteString(p.text)
	}
	return instanceBase(text.String())
}

// instanceBase is what a literal baseURL puts before every request: for an absolute
// URL its host and path, for a rooted path the path, without its trailing slash. A
// relative base that adds nothing ("/") has nothing to read; an absolute one with no
// path still names its host.
func instanceBase(raw string) (axiosBase, bool) {
	p := strings.TrimSpace(raw)
	var host string
	if h, rest, absolute := splitAbsoluteURL(p); absolute {
		if h == "" || strings.ContainsAny(h, "{}$ ") {
			return axiosBase{}, false
		}
		host, p = h, rest
		if p == "" || p == "/" {
			return axiosBase{host: host}, true
		}
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "?#{}$ ") {
		return axiosBase{}, false
	}
	p = strings.TrimRight(p, "/")
	if p == "" && host == "" {
		return axiosBase{}, false
	}
	return axiosBase{host: host, path: p}, true
}

// axiosInstanceBases maps the names this file calls axios instances by to their
// bases: the instances it creates, and the ones it imports from a file that exports
// them. A name the file binds anywhere else, or whose base it sets at run time, is
// left out.
func axiosInstanceBases(kinds *tsutil.KindTable, root *sitter.Node, src []byte, relFile string, ix axiosBaseIndex, resolve func(spec string) (string, bool)) map[string]axiosBase {
	out, _ := fileAxiosInstances(kinds, root, src, ix[relFile].constants)
	if len(ix) > 0 && bytes.Contains(src, []byte("import")) {
		var bound map[string]bool
		for i := range root.ChildCount() {
			stmt := root.Child(i)
			if kindOf(kinds, stmt) != "import_statement" {
				continue
			}
			source := findChildByKind(kinds, stmt, "string")
			clause := findChildByKind(kinds, stmt, "import_clause")
			if source == nil || clause == nil {
				continue
			}
			file, ok := resolve(strings.Trim(nodeText(source, src), `"'`))
			if !ok || ix[file].exported == nil {
				continue
			}
			add := func(local, exported string) {
				base, ok := ix[file].exported[exported]
				if !ok {
					return
				}
				if bound == nil {
					bound = boundNames(kinds, root, src)
				}
				if bound[local] {
					return // the file shadows or rebinds the imported name somewhere
				}
				if out == nil {
					out = map[string]axiosBase{}
				}
				out[local] = base
			}
			for j := range clause.ChildCount() {
				c := clause.Child(j)
				switch kindOf(kinds, c) {
				case "identifier": // import api from "./http"
					add(nodeText(c, src), "default")
				case "named_imports":
					for k := range c.ChildCount() {
						spec := c.Child(k)
						n := spec.ChildByFieldName("name")
						if kindOf(kinds, spec) != "import_specifier" || n == nil {
							continue
						}
						exported := strings.Trim(nodeText(n, src), `"'`)
						local := exported
						if a := spec.ChildByFieldName("alias"); a != nil {
							local = nodeText(a, src)
						}
						add(local, exported)
					}
				}
			}
		}
	}
	for name := range out {
		if runtimeBaseFor(src, name) {
			delete(out, name)
		}
	}
	return out
}

// runtimeBaseFor reports a file that sets an instance's defaults.baseURL itself.
func runtimeBaseFor(src []byte, name string) bool {
	needle := []byte(name + ".defaults")
	for i := bytes.Index(src, needle); i >= 0; {
		if i == 0 || !isIdentByte(src[i-1]) {
			rest := src[i+len(needle):]
			if loc := baseURLAssignment.FindIndex(rest); loc != nil && loc[0] == 0 {
				return true
			}
		}
		next := bytes.Index(src[i+1:], needle)
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return false
}

// instanceReceiver reports the axios instance a verb call at off is made on: the
// identifier right before the dot, when nothing is written before the identifier but
// whitespace or punctuation. `store.http.get(…)` is a call on whatever store holds,
// not on the module's http.
func instanceReceiver(src []byte, off int, instances map[string]axiosBase) (axiosBase, bool) {
	if len(instances) == 0 {
		return axiosBase{}, false
	}
	recv := identifierEndingAt(src, off)
	base, ok := instances[recv]
	if !ok {
		return axiosBase{}, false
	}
	start := off - len(recv)
	for start > 0 && (src[start-1] == ' ' || src[start-1] == '\t' || src[start-1] == '\n' || src[start-1] == '\r') {
		start--
	}
	if start > 0 && src[start-1] == '.' {
		return axiosBase{}, false
	}
	return base, true
}

// joinInstanceBase joins a base path and a request path with exactly one slash, as
// axios does.
func joinInstanceBase(base, path string) string {
	return base + "/" + strings.TrimLeft(path, "/")
}

// callInstanceBase is the base of the axios instance a call is made on, when the
// file binds the receiver once to `axios.create({ baseURL: … })` with a readable base
// and never sets it at run time; "" otherwise, and for a base that names only a host.
//
// instances is the file's table of instances with a base (axiosInstanceBases), the one
// a direct call on an instance is read through: with it a helper gets the same base,
// its host and a base read from an imported constant included. Without it the base is
// read off the instance's own axios.create in this file.
func callInstanceBase(kinds *tsutil.KindTable, call *sitter.Node, src []byte, module map[string]*sitter.Node, instances map[string]axiosBase) (axiosBase, bool) {
	fn := calleeOf(kinds, call)
	if fn == nil || kindOf(kinds, fn) != "member_expression" {
		return axiosBase{}, false
	}
	obj := fn.ChildByFieldName("object")
	if obj == nil || kindOf(kinds, obj) != "identifier" {
		return axiosBase{}, false
	}
	name := nodeText(obj, src)
	if baseURLAssignment.Match(src) || runtimeBaseFor(src, name) {
		return axiosBase{}, false
	}
	if base, ok := instances[name]; ok {
		return base, base.path != "" || base.host != ""
	}
	base, ok := axiosCreateBase(kinds, module[name], src, pathResolver{kinds: kinds, src: src, locals: module})
	return base, ok && (base.path != "" || base.host != "")
}

// ownsASegment reports a request path that names something besides an instance's base:
// a literal segment of its own. `/${resource}` under a base of /api/v1 is the base and
// a placeholder, which is as unknown as the path was without the base.
func ownsASegment(path string) bool {
	_, ok := cleanTSPath("/"+strings.TrimLeft(path, "/"), nil)
	return ok
}
