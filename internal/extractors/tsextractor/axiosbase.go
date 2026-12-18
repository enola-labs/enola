package tsextractor

import (
	"bytes"
	"regexp"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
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
// bound once in the creating file; an absolute base keeps only its path. An instance
// whose base is set at run time (`process.env.X`, a later `.baseURL =` assignment in
// the creating file, `<instance>.defaults.baseURL =` in the calling file) has no base
// here, and its calls keep the path they pass. An instance is followed into the files
// that import it by name or as the default export; a re-export through another module
// is not followed.

// axiosBaseIndex maps a file to the axios instances it exports, by exported name
// ("default" for the default export), to each instance's base path.
type axiosBaseIndex map[string]map[string]string

// baseURLAssignment is a write to some object's baseURL after it was created: an
// interceptor or a setup function changing it at run time.
var baseURLAssignment = regexp.MustCompile(`(?:\.baseURL|\[\s*["']baseURL["']\s*\])\s*=[^=]`)

// buildAxiosBaseIndex parses only the files that could export an instance with a base.
func buildAxiosBaseIndex(tsFiles []string, sources map[string][]byte) axiosBaseIndex {
	ix := axiosBaseIndex{}
	for _, rel := range tsFiles {
		src := sources[rel]
		if src == nil || facts.IsTestPath(rel) || !bytes.Contains(src, []byte("export")) || !mayCreateAxiosInstance(src) {
			continue
		}
		isTSX := strings.HasSuffix(rel, ".tsx") || strings.HasSuffix(rel, ".jsx")
		lang := typescript.LanguageTypescript()
		if isTSX {
			lang = typescript.LanguageTSX()
		}
		parser := sitter.NewParser()
		if err := parser.SetLanguage(sitter.NewLanguage(lang)); err != nil {
			parser.Close()
			continue
		}
		tree := parser.Parse(src, nil)
		if _, exported := fileAxiosInstances(tsKindsFor(isTSX), tree.RootNode(), src); len(exported) > 0 {
			ix[rel] = exported
		}
		tree.Close()
		parser.Close()
	}
	return ix
}

func mayCreateAxiosInstance(src []byte) bool {
	return bytes.Contains(src, []byte("axios")) && bytes.Contains(src, []byte(".create")) && bytes.Contains(src, []byte("baseURL"))
}

// fileAxiosInstances returns the axios instances a file creates with a readable base:
// by local name, and by the name the file exports each under.
func fileAxiosInstances(kinds *tsutil.KindTable, root *sitter.Node, src []byte) (local, exported map[string]string) {
	if !mayCreateAxiosInstance(src) || baseURLAssignment.Match(src) {
		return nil, nil
	}
	module := singleAssignedLocals(kinds, root, src)
	r := pathResolver{kinds: kinds, src: src, locals: module}
	for name, value := range module {
		if base, ok := axiosCreateBase(kinds, value, src, r); ok {
			if local == nil {
				local = map[string]string{}
			}
			local[name] = base
		}
	}
	export := func(name, base string) {
		if exported == nil {
			exported = map[string]string{}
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

// axiosCreateBase reads the base path of `axios.create({ baseURL: … })`. ok is false
// for any other value, for an instance created without a baseURL, and for a baseURL
// this cannot read as a literal.
func axiosCreateBase(kinds *tsutil.KindTable, value *sitter.Node, src []byte, r pathResolver) (string, bool) {
	if value == nil || kindOf(kinds, value) != "call_expression" {
		return "", false
	}
	fn := value.ChildByFieldName("function")
	if fn == nil || strings.Join(strings.Fields(nodeText(fn, src)), "") != "axios.create" {
		return "", false
	}
	args := callArguments(kinds, value)
	if len(args) == 0 || kindOf(kinds, args[0]) != "object" {
		return "", false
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
		return "", false
	}
	var parts []pathPart
	if kindOf(kinds, base) == "shorthand_property_identifier" {
		if v, ok := r.locals["baseURL"]; ok {
			parts = r.parts(v, 1)
		}
	} else {
		parts = r.parts(base, 0)
	}
	var text strings.Builder
	for _, p := range parts {
		if !p.known {
			return "", false
		}
		text.WriteString(p.text)
	}
	return instanceBasePath(text.String())
}

// instanceBasePath is the path prefix a literal baseURL puts before every request: the
// path of an absolute URL, or a rooted path, without its trailing slash. A base that
// adds nothing ("/", a bare host) has no prefix to read.
func instanceBasePath(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if host, rest, absolute := splitAbsoluteURL(p); absolute {
		if host == "" {
			return "", false
		}
		p = rest
		if p == "" {
			return "", false
		}
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "?#{}$ ") {
		return "", false
	}
	p = strings.TrimRight(p, "/")
	return p, p != ""
}

// axiosInstanceBases maps the names this file calls axios instances by to their base
// paths: the instances it creates, and the ones it imports from a file that exports
// them. A name the file binds anywhere else, or whose base it sets at run time, is
// left out.
func axiosInstanceBases(kinds *tsutil.KindTable, root *sitter.Node, src []byte, ix axiosBaseIndex, resolve func(spec string) (string, bool)) map[string]string {
	out, _ := fileAxiosInstances(kinds, root, src)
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
			if !ok || ix[file] == nil {
				continue
			}
			add := func(local, exported string) {
				base, ok := ix[file][exported]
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
					out = map[string]string{}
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
func instanceReceiver(src []byte, off int, instances map[string]string) (string, bool) {
	if len(instances) == 0 {
		return "", false
	}
	recv := identifierEndingAt(src, off)
	base, ok := instances[recv]
	if !ok {
		return "", false
	}
	start := off - len(recv)
	for start > 0 && (src[start-1] == ' ' || src[start-1] == '\t' || src[start-1] == '\n' || src[start-1] == '\r') {
		start--
	}
	if start > 0 && src[start-1] == '.' {
		return "", false
	}
	return base, true
}

// joinInstanceBase joins a base path and a request path with exactly one slash, as
// axios does.
func joinInstanceBase(base, path string) string {
	return base + "/" + strings.TrimLeft(path, "/")
}

// callInstanceBase is the base path of the axios instance a call is made on, when the
// file binds the receiver once to `axios.create({ baseURL: … })` with a readable base
// and never sets it at run time; "" otherwise.
func callInstanceBase(kinds *tsutil.KindTable, call *sitter.Node, src []byte, module map[string]*sitter.Node) string {
	fn := calleeOf(kinds, call)
	if fn == nil || kindOf(kinds, fn) != "member_expression" {
		return ""
	}
	obj := fn.ChildByFieldName("object")
	if obj == nil || kindOf(kinds, obj) != "identifier" {
		return ""
	}
	name := nodeText(obj, src)
	if baseURLAssignment.Match(src) || runtimeBaseFor(src, name) {
		return ""
	}
	base, ok := axiosCreateBase(kinds, module[name], src, pathResolver{kinds: kinds, src: src, locals: module})
	if !ok {
		return ""
	}
	return base
}

// ownsASegment reports a request path that names something besides an instance's base:
// a literal segment of its own. `/${resource}` under a base of /api/v1 is the base and
// a placeholder, which is as unknown as the path was without the base.
func ownsASegment(path string) bool {
	_, ok := cleanTSPath("/"+strings.TrimLeft(path, "/"), nil)
	return ok
}
