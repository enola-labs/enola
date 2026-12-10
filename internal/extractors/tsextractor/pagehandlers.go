package tsextractor

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
)

// A page is an HTML document or a server-side template that renders one. The
// functions a page's classic <script src> files declare at top level are globals,
// and a page's inline event handler attributes (onclick="openModal('x')") call them.
// No source file names those calls, so without reading the page they are dead code.

// pageTemplateExts are the server-side template extensions that render HTML. A
// compound name (page.html.tmpl, index.html.erb) ends in one of these too.
var pageTemplateExts = map[string]bool{
	".tmpl": true, ".gohtml": true, ".gotmpl": true,
	".erb": true, ".ejs": true,
	".njk": true, ".jinja": true, ".jinja2": true, ".j2": true,
	".twig": true, ".mustache": true, ".handlebars": true,
}

// isMarkupPage reports whether a path is a page: an .html/.htm file or a server-side
// template. .hbs is read too, but is already a TypeScript-extractor file (Ember).
func isMarkupPage(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	return ext == ".html" || ext == ".htm" || ext == ".hbs" || pageTemplateExts[ext]
}

// pageScript is a classic script a page loads, in document order.
type pageScript struct {
	File string // repository file the src names
	Line int    // 1-based line of the <script> tag
}

// pageClassicScripts returns the repository files a page loads with a classic
// <script src> (no type="module": a module's top-level names are not globals), in
// document order. A src that names no repository file, or names one only
// ambiguously, is left out rather than guessed.
func pageClassicScripts(src []byte, relFile string, scripts *scriptFileIndex) []pageScript {
	var out []pageScript
	for _, block := range extractVueScriptBlocks(src) {
		if strings.EqualFold(strings.TrimSpace(extractAttr(block.Attrs, "type")), "module") {
			continue
		}
		spec := extractAttr(block.Attrs, "src")
		if spec == "" {
			continue
		}
		if target := scripts.resolve(relFile, spec); target != "" {
			out = append(out, pageScript{File: target, Line: block.StartLine + 1})
		}
	}
	return out
}

// scriptFileIndex finds the repository file a <script src> names.
type scriptFileIndex struct {
	known    map[string]bool
	bySuffix map[string][]string // last path segment → files with that base name
}

func newScriptFileIndex(knownFiles map[string]bool) *scriptFileIndex {
	idx := &scriptFileIndex{known: knownFiles, bySuffix: map[string][]string{}}
	for f := range knownFiles {
		idx.bySuffix[path.Base(f)] = append(idx.bySuffix[path.Base(f)], f)
	}
	for _, fs := range idx.bySuffix {
		sort.Strings(fs)
	}
	return idx
}

// templateMarkers open template code that a src can hold where a path should be.
var templateMarkers = []string{"{{", "{%", "<%", "<?", "${", "@{"}

// resolve names the repository file a script src points at, or "".
//
//   - A relative src is joined to the page's directory.
//   - A root-absolute src (/assets/app.js) is served from a root this repository does
//     not declare, so it is tried against the page's directory and each directory
//     above it, nearest first: a server usually serves the page and its assets from
//     one tree.
//   - Failing that, the one repository file whose path ends in the src is taken; with
//     two or more candidates nothing is.
//
// A remote URL, or a src holding template code, names no file here.
func (x *scriptFileIndex) resolve(page, spec string) string {
	spec = strings.TrimSpace(spec)
	if i := strings.IndexAny(spec, "?#"); i >= 0 {
		spec = spec[:i]
	}
	if spec == "" || strings.HasPrefix(spec, "//") || strings.Contains(spec, "://") || strings.HasPrefix(spec, "data:") {
		return ""
	}
	for _, m := range templateMarkers {
		if strings.Contains(spec, m) {
			return ""
		}
	}
	dir := factpath.Dir(page)
	if !strings.HasPrefix(spec, "/") {
		if t := factpath.Clean(path.Join(dir, spec)); x.known[t] {
			return t
		}
	} else {
		rel := strings.TrimLeft(spec, "/")
		for d := dir; ; d = factpath.Dir(d) {
			if t := factpath.Clean(path.Join(d, rel)); x.known[t] {
				return t
			}
			if d == "" || d == "." {
				break
			}
		}
	}
	tail := "/" + strings.TrimLeft(strings.TrimPrefix(spec, "./"), "/")
	for strings.HasPrefix(tail, "/../") {
		tail = tail[3:]
	}
	var found string
	for _, f := range x.bySuffix[path.Base(tail)] {
		if f == tail[1:] || strings.HasSuffix("/"+f, tail) {
			if found != "" {
				return ""
			}
			found = f
		}
	}
	return found
}

// markupPages returns the pages among a repository's files, outside test trees.
func markupPages(files []string) []string {
	var out []string
	for _, f := range files {
		f = filepath.ToSlash(f)
		if isMarkupPage(f) && !facts.IsTestPath(f) {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

// templateSpan matches server-side template code: Go/Jinja/Twig/Handlebars
// {{ }} and {% %}, ERB/EJS <% %>, PHP <? ?>. It is blanked before a page's event
// handlers are read, so neither its quotes nor its identifiers count as script.
var templateSpan = regexp.MustCompile(`(?s)\{\{.*?\}\}|\{%.*?%\}|<%.*?%>|<\?.*?\?>`)

// scriptOrStyle matches an inline <script> or <style> element. Its text is code, so
// `x.once = 'y'` there is no attribute; it is blanked before handlers are read.
var scriptOrStyle = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>|<style\b[^>]*>.*?</style\s*>`)

// handlerAttr matches an inline event handler attribute (onclick="…", onchange='…',
// oninput=f()) and captures its value. The preceding character keeps `x.onclick =`
// in script out: an attribute follows whitespace, a quote or a slash.
var handlerAttr = regexp.MustCompile(`(?i)[\s"'/]on[a-z]+\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"']+))`)

// inlineDecl matches a name an inline script of the page declares. Such a name
// shadows a loaded script's global (or is the page's own function, which is no
// symbol), so a handler naming it is not resolved to a file.
var inlineDecl = regexp.MustCompile(`(?:\bfunction\s*\*?\s*|\b(?:var|let|const|class)\s+)([A-Za-z_$][\w$]*)`)

var htmlEntities = strings.NewReplacer("&quot;", `"`, "&#34;", `"`, "&#39;", "'", "&#x27;", "'", "&apos;", "'", "&amp;", "&", "&lt;", "<", "&gt;", ">")

// handlerNames returns the global names a page's inline event handlers read: a bare
// identifier (openModal in `openModal('x')`), or the member of window, self or
// globalThis. A member of anything else (obj.f) and the inside of string literals
// are not globals.
func handlerNames(src []byte) map[string]bool {
	text := templateSpan.ReplaceAllString(string(src), " ")
	text = scriptOrStyle.ReplaceAllString(text, " ")
	names := map[string]bool{}
	for _, m := range handlerAttr.FindAllStringSubmatch(text, -1) {
		v := m[1] + m[2] + m[3]
		handlerGlobals(htmlEntities.Replace(v), names)
	}
	return names
}

// handlerGlobals adds the global names a handler body reads to names. It is a lexer, not
// a parser: a handler is one or two statements, often with template code blanked
// out of it, which a parser would read as errors.
func handlerGlobals(js string, names map[string]bool) {
	prevDot := false   // the last token was "."
	globalObj := false // ... and the one before it window, self or globalThis
	lastIdent := ""
	for i := 0; i < len(js); {
		c := js[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			for j < len(js) && js[j] != c {
				if js[j] == '\\' {
					j++
				}
				j++
			}
			i = j + 1
			prevDot, lastIdent = false, ""
		case isIdentStart(c):
			j := i + 1
			for j < len(js) && isIdentPart(js[j]) {
				j++
			}
			id := js[i:j]
			if !prevDot || globalObj {
				names[id] = true
			}
			globalObj = false
			prevDot, lastIdent = false, id
			i = j
		case c == '.':
			globalObj = lastIdent == "window" || lastIdent == "self" || lastIdent == "globalThis"
			prevDot, lastIdent = true, ""
			i++
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		default:
			if c >= '0' && c <= '9' {
				j := i + 1
				for j < len(js) && (isIdentPart(js[j]) || js[j] == '.') {
					j++
				}
				i = j
			} else {
				i++
			}
			prevDot, globalObj, lastIdent = false, false, ""
		}
	}
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isIdentPart(c byte) bool { return isIdentStart(c) || c >= '0' && c <= '9' }

// inlineDeclared returns the names the page's inline scripts declare.
func inlineDeclared(src []byte) map[string]bool {
	out := map[string]bool{}
	for _, block := range extractVueScriptBlocks(src) {
		if extractAttr(block.Attrs, "src") != "" {
			continue
		}
		for _, m := range inlineDecl.FindAllSubmatch(block.Content, -1) {
			out[string(m[1])] = true
		}
	}
	return out
}

// pageHandlerFacts reads every page in the repository and emits, for one that calls
// a global of a classic script it loads from an event handler attribute, a file_ref
// whose calls name those globals. A name resolves to the top-level declaration of the
// last loaded script that declares it, as the browser's global scope does; a name no
// loaded script declares, or one the page declares itself, is not resolved.
func pageHandlerFacts(ctx context.Context, repoPath string, files []string, knownFiles map[string]bool, all []facts.Fact) []facts.Fact {
	pages := markupPages(files)
	if len(pages) == 0 {
		return nil
	}
	scripts := newScriptFileIndex(knownFiles)
	type pageRead struct {
		loads []pageScript
		names map[string]bool
		own   map[string]bool
	}
	reads := parallel.MapFiles(ctx, pages, func(relFile string) *pageRead {
		src, err := os.ReadFile(filepath.Join(repoPath, relFile)) //factpath:host
		if err != nil {
			return nil
		}
		loads := pageClassicScripts(src, relFile, scripts)
		if len(loads) == 0 {
			return nil
		}
		names := handlerNames(src)
		if len(names) == 0 {
			return nil
		}
		return &pageRead{loads: loads, names: names, own: inlineDeclared(src)}
	})

	needed := map[string]bool{}
	for _, r := range reads {
		if r != nil {
			for _, s := range r.loads {
				needed[s.File] = true
			}
		}
	}
	if len(needed) == 0 {
		return nil
	}
	// The top-level declarations of each loaded script, by short name. A member's
	// name carries its owner after the directory (dir.Class.method), so it is left out.
	globals := map[string]map[string]string{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || !needed[f.File] {
			continue
		}
		short, ok := strings.CutPrefix(f.Name, factpath.Dir(f.File)+".")
		if !ok || short == "" || strings.Contains(short, ".") {
			continue
		}
		if globals[f.File] == nil {
			globals[f.File] = map[string]string{}
		}
		globals[f.File][short] = f.Name
	}

	var out []facts.Fact
	for i, r := range reads {
		if r == nil {
			continue
		}
		bound := map[string]string{}
		for _, s := range r.loads {
			for short, name := range globals[s.File] {
				bound[short] = name // a later script redeclares the global
			}
		}
		var targets []string
		for n := range r.names {
			if r.own[n] {
				continue
			}
			if name, ok := bound[n]; ok {
				targets = append(targets, name)
			}
		}
		if len(targets) == 0 {
			continue
		}
		sort.Strings(targets)
		rels := make([]facts.Relation, len(targets))
		for j, t := range targets {
			rels[j] = facts.Relation{Kind: facts.RelCalls, Target: t}
		}
		out = append(out, facts.Fact{
			Kind:      facts.KindFileRef,
			Name:      pages[i],
			File:      pages[i],
			Line:      1,
			Props:     map[string]any{"language": "typescript", "event_handlers": true},
			Relations: rels,
		})
	}
	return out
}
