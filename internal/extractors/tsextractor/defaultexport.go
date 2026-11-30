package tsextractor

import (
	"bytes"
	"context"
	"regexp"
	"strings"

	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/parallel"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Default exports.
//
// A default import takes whatever name the importer chooses, so the name it is bound
// under says nothing about the declaration. What a module default-exports is read from
// its source, before any file is extracted, because an import binds while its own file
// is: `export default function f`, `export default f` of a declaration or an import,
// `export { f as default }`, and `export { default } from` followed to the module that
// declares it.
//
// A value with no name of its own is named after the file, as the extractor names its
// symbol (fileSymbolName): an anonymous function or class, a call
// (`export default connect(…)(View)`), a single-file component. Any other expression (an
// object, a member) has no symbol and binds as if unread.
//
// A value made from a declaration of the file, by a call or a construction, stands for it
// to an import bound under the declaration's name (`import View from './view'`, where
// the default is `connect(…)(View)` or a variable holding it). Of an instance, the
// members are the class's whatever the import is called.

// moduleDefault is the symbol a module default-exports and the file that declares it.
type moduleDefault struct {
	target, file string
	// wraps are the declarations of the file the value is made from, which an import of
	// their name means: for a call, any of them.
	wraps map[string]bool
	// named is, for a value that is no symbol, the declaration the file is named for.
	named string
	// class is the class of an instance the module default-exports.
	class string
}

// ownDefault is the default export a module writes itself, rather than one it passes on.
type ownDefault struct {
	kind  ownDefaultKind
	name  string
	class string // of a default that is `new Class()`, or a name bound to one
	made  string // the names a default's name is made from, when it holds a call's result
}

type ownDefaultKind int

const (
	noDefault      ownDefaultKind = iota
	defaultDecl                   // a named declaration
	defaultName                   // a name the module declares or imports
	defaultUnnamed                // an anonymous function or class
	defaultCall                   // the result of a call
	defaultValue                  // a value that is no symbol
)

var (
	defaultDeclRe = regexp.MustCompile(`^(?:abstract\s+)?(?:async\s+)?(?:(?:function|class|interface)\b\s*\*?)\s*(` + jsIdent + `)?`)
	defaultNameRe = regexp.MustCompile(`^` + jsIdent)
	newValueRe    = regexp.MustCompile(`^new\s+(` + jsIdent + `)`)
	// constValueRe reads a top-level variable's name, up to its value.
	constValueRe = regexp.MustCompile(`(?m)^(?:export\s+)?(?:const|let|var)\s+(` + jsIdent + `)\s*(?::[^=\n]+)?=\s*`)
	// madeValueRe reads the head of a call or a construction: what it is made from,
	// before any function or object handed to it.
	madeValueRe = regexp.MustCompile(`^(?:\(|\)|\s|[\w$.,?<>]|=[^>])*`)
	jsIdentRe   = regexp.MustCompile(jsIdent)
)

// notDefaultNames are words an expression may start with that name no declaration.
var notDefaultNames = map[string]bool{
	"new": true, "await": true, "typeof": true, "void": true, "delete": true, "null": true, "true": true,
	"false": true, "undefined": true, "this": true, "super": true, "import": true, "yield": true, "async": true,
	"function": true, "class": true, "abstract": true,
}

// readOwnDefault reads the default export of a script module.
func readOwnDefault(file, src string) ownDefault {
	out := ownDefault{}
	for at := 0; ; {
		i := strings.Index(src[at:], "export")
		if i < 0 {
			return out
		}
		start := at + i
		at = start + len("export")
		if start > 0 && src[start-1] != '\n' {
			continue
		}
		rest := strings.TrimLeft(src[at:], " \t\r\n")
		if len(rest) == len(src[at:]) || !strings.HasPrefix(rest, "default") {
			continue
		}
		tail := rest[len("default"):]
		if tail == "" || isJSIdentByte(tail[0]) {
			continue
		}
		got := readDefaultValue(file, skipJSBlank(tail))
		if got.kind == defaultName {
			got.class, got.made = constructedValue(src, got.name)
		}
		if out.kind != noDefault && out != got {
			// A module has one: the others are text, and which are is not known.
			return ownDefault{kind: defaultValue}
		}
		out = got
	}
}

// constructedValue returns the class a top-level variable is constructed from, or "", and
// the text naming what its value is made from, "" when it is no call.
func constructedValue(src, name string) (class, made string) {
	for _, m := range constValueRe.FindAllStringSubmatchIndex(src, -1) {
		if src[m[2]:m[3]] != name {
			continue
		}
		value := skipJSBlank(src[m[1]:])
		if made = madeValueRe.FindString(value[:statementEnd(value)]); !strings.Contains(made, "(") {
			made = ""
		}
		return constructedClass(value), made
	}
	return "", ""
}

// statementEnd is where a top-level statement's first line not indented under it ends it.
func statementEnd(s string) int {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '\n' && (isJSIdentByte(s[i+1]) || s[i+1] == '/' || s[i+1] == '@') {
			return i
		}
	}
	return len(s)
}

// constructedClass returns the class an expression constructs an instance of, or "" when
// the instance is not its value (`new Builder().build()`).
func constructedClass(expr string) string {
	m := newValueRe.FindStringSubmatchIndex(expr)
	if m == nil {
		return ""
	}
	after := expr[m[1]:]
	if i := strings.IndexAny(after, "(;\n"); i < 0 || after[i] != '(' {
		after = strings.TrimPrefix(after, ";")
	} else if strings.ContainsAny(after[:i], ".[") {
		return ""
	} else {
		after = afterParens(after[i:])
	}
	if !endsExpression(after) {
		return ""
	}
	return expr[m[2]:m[3]]
}

// afterParens returns what follows a parenthesized list, "." when it does not close.
// Quoted text is skipped.
func afterParens(s string) string {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return s[i+1:]
			}
		case '"', '\'', '`':
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		}
	}
	return "."
}

// readDefaultValue reads what follows `export default`.
func readDefaultValue(file, tail string) ownDefault {
	if tail == "" || strings.IndexByte("{[\"'`0123456789/-!~", tail[0]) >= 0 {
		return ownDefault{kind: defaultValue}
	}
	if strings.HasPrefix(tail, "<template") && isEmberTemplateTagFile(file) {
		return ownDefault{kind: defaultUnnamed}
	}
	if m := defaultDeclRe.FindStringSubmatch(tail); m != nil {
		if m[1] == "" || m[1] == "extends" || m[1] == "implements" {
			return ownDefault{kind: defaultUnnamed}
		}
		return ownDefault{kind: defaultDecl, name: m[1]}
	}
	if name := defaultNameRe.FindString(tail); name != "" && !notDefaultNames[name] && endsExpression(tail[len(name):]) {
		return ownDefault{kind: defaultName, name: name}
	}
	if class := constructedClass(tail); class != "" {
		return ownDefault{kind: defaultValue, class: class}
	}
	return ownDefault{kind: parseDefaultValue(file, tail)}
}

// endsExpression reports whether nothing after a name continues the expression it is.
func endsExpression(after string) bool {
	line := strings.TrimLeft(after, " \t")
	if len(line) < len(after) && (strings.HasPrefix(line, "as ") || strings.HasPrefix(line, "satisfies ")) {
		return true
	}
	rest := skipJSBlank(line)
	if rest == "" || rest[0] == ';' {
		return true
	}
	if i := strings.IndexByte(line[:len(line)-len(rest)], '\n'); i < 0 {
		return false
	}
	return strings.IndexByte(".([`?=&|+-*/%<>,:!^", rest[0]) < 0
}

// skipJSBlank cuts leading white space and comments.
func skipJSBlank(s string) string {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		end := ""
		switch {
		case strings.HasPrefix(s, "//"):
			end = "\n"
		case strings.HasPrefix(s, "/*"):
			end = "*/"
		default:
			return s
		}
		i := strings.Index(s, end)
		if i < 0 {
			return ""
		}
		s = s[i+len(end):]
	}
}

func isJSIdentByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// parseDefaultValue tells an anonymous function and a call from any other expression,
// as exportFacts does. The statement is parsed on its own: it starts at the module's
// top level, so it is read there as it is here.
func parseDefaultValue(file, tail string) ownDefaultKind {
	isTSX := strings.HasSuffix(file, ".tsx") || strings.HasSuffix(file, ".jsx")
	kinds := tsKindsFor(isTSX)
	lang := typescript.LanguageTypescript()
	if isTSX {
		lang = typescript.LanguageTSX()
	}
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(lang)); err != nil {
		return defaultValue
	}
	tree := parser.Parse([]byte("export default "+tail), nil)
	defer tree.Close()
	stmt := tree.RootNode().NamedChild(0)
	if kindOf(kinds, stmt) != "export_statement" {
		return defaultValue
	}
	switch {
	case findChildByKind(kinds, stmt, "function_expression") != nil,
		findChildByKind(kinds, stmt, "generator_function") != nil,
		findChildByKind(kinds, stmt, "class") != nil,
		findChildByKind(kinds, stmt, "arrow_function") != nil:
		return defaultUnnamed
	case findChildByKind(kinds, stmt, "call_expression") != nil:
		return defaultCall
	}
	return defaultValue
}

// readDefaults resolves what each file default-exports.
func (s *starExports) readDefaults(ctx context.Context, files []string) map[string]moduleDefault {
	var exporting []string
	srcs := map[string][]byte{}
	for _, f := range files {
		if isVueFile(f) || isSvelteFile(f) {
			continue
		}
		src := s.read(f)
		switch writes, passes := exportsDefault(src); {
		case writes:
			exporting = append(exporting, f)
			srcs[f] = src
		case passes:
			s.own[f] = ownDefault{}
		default:
			s.own[f] = ownDefault{}
			s.defaults[f] = moduleDefault{}
		}
	}
	own := parallel.MapFiles(ctx, exporting, func(f string) ownDefault { return readOwnDefault(f, string(srcs[f])) })
	for i, f := range exporting {
		s.own[f] = own[i]
	}
	out := make(map[string]moduleDefault, len(exporting))
	for _, f := range files {
		if d, ok := s.defaultOf(f); ok || d.class != "" || s.own[f].kind != noDefault {
			out[f] = d
		}
	}
	return out
}

// exportsDefault reports whether a module may write `export default`, and whether one of
// its export lists names default.
func exportsDefault(src []byte) (writes, passes bool) {
	for {
		i := bytes.Index(src, []byte("export"))
		if i < 0 {
			return writes, passes
		}
		src = bytes.TrimLeft(src[i+len("export"):], " \t\r\n")
		if bytes.HasPrefix(src, []byte("default")) {
			return true, true
		}
		src = bytes.TrimLeft(bytes.TrimPrefix(src, []byte("type")), " \t\r\n")
		if len(src) > 0 && src[0] == '{' {
			if end := bytes.IndexByte(src, '}'); end > 0 && bytes.Contains(src[:end], []byte("default")) {
				passes = true
			}
		}
	}
}

// defaultOf returns what file default-exports, followed into the modules it passes the
// default on from, or false when that is no symbol.
func (s *starExports) defaultOf(file string) (moduleDefault, bool) {
	if isVueFile(file) || isSvelteFile(file) {
		return fileNamedDefault(file), true
	}
	if d, ok := s.defaults[file]; ok {
		return d, d.target != ""
	}
	if s.busyDefault[file] {
		s.cutting++
		return moduleDefault{}, false
	}
	s.busyDefault[file] = true
	cutBefore := s.cutting
	d := s.readDefault(file)
	delete(s.busyDefault, file)
	if s.cutting == cutBefore {
		s.defaults[file] = d
	}
	return d, d.target != ""
}

func (s *starExports) readDefault(file string) moduleDefault {
	src := string(s.read(file))
	own, ok := s.own[file]
	if !ok { // a file outside the set readDefaults was given
		own = readOwnDefault(file, src)
		s.own[file] = own
	}
	switch own.kind {
	case defaultDecl:
		return moduleDefault{target: factpath.Dir(file) + "." + own.name, file: file}
	case defaultName:
		d := s.localName(file, src, own.name)
		s.madeFrom(&d, file, src, own.class, own.made)
		return d
	case defaultValue:
		var d moduleDefault
		s.madeFrom(&d, file, src, own.class, "")
		if n := fileSymbolName(file); topLevelNames(src)[n] {
			d.named = factpath.Dir(file) + "." + n
		}
		return d
	case defaultUnnamed:
		return fileNamedDefault(file)
	case defaultCall:
		d := fileNamedDefault(file)
		d.wraps = topLevelNames(src)
		return d
	case noDefault:
		if e, ok := s.exportsOf(file)["default"]; ok && !e.guess {
			d := moduleDefault{target: e.target, file: e.file, class: e.class}
			if e.file == file && d.class == "" {
				class, made := constructedValue(src, lastDotSeg(e.target))
				s.madeFrom(&d, file, src, class, made)
			}
			return d
		}
	}
	return moduleDefault{}
}

// madeFrom records on d the class it is an instance of and the declarations of file that
// made names.
func (s *starExports) madeFrom(d *moduleDefault, file, src, class, made string) {
	if class != "" {
		d.class = s.localName(file, src, class).target
	}
	if made == "" || d.target == "" {
		return
	}
	declared := topLevelNames(src)
	for _, n := range jsIdentRe.FindAllString(made, -1) {
		if declared[n] && n != lastDotSeg(d.target) {
			if d.wraps == nil {
				d.wraps = map[string]bool{}
			}
			d.wraps[n] = true
		}
	}
}

// localName returns where a name used in file is declared: there, or where it is
// imported from.
func (s *starExports) localName(file, src, name string) moduleDefault {
	if imp, ok := s.importsOf(file, src, [][2]string{{name, name}})[name]; ok {
		if e := s.exported(imp[0], imp[1]); !e.guess {
			return moduleDefault{target: e.target, file: e.file, class: e.class}
		}
		return moduleDefault{}
	}
	if topLevelNames(src)[name] {
		return moduleDefault{target: factpath.Dir(file) + "." + name, file: file}
	}
	return moduleDefault{}
}

// fileNamedDefault is a default export named after its file.
func fileNamedDefault(file string) moduleDefault {
	return moduleDefault{target: factpath.Dir(file) + "." + fileSymbolName(file), file: file}
}

// topLevelNames are the names a module declares at its top level.
func topLevelNames(src string) map[string]bool {
	out := map[string]bool{}
	for _, m := range barrelDeclRe.FindAllStringSubmatch(src, -1) {
		out[m[3]] = true
	}
	return out
}

// defaultImport returns the symbol a default import of file, bound as local, names, or
// false when the file default-exports none that could be read.
func (ix *tsFileIndex) defaultImport(file, local string) (string, bool) {
	if ix == nil || file == "" {
		return "", false
	}
	d := ix.defaults[file]
	if d.wraps[local] {
		return factpath.Dir(file) + "." + local, true
	}
	return d.target, d.target != ""
}

// defaultClass returns the class file's default export is an instance of, or "".
func (ix *tsFileIndex) defaultClass(file string) string {
	if ix == nil {
		return ""
	}
	return ix.defaults[file].class
}

// defaultUse returns the symbol a use of file's default export names where no local
// name says which: the one read, the class of an instance, or the one the file is named
// for, which a module whose default is no symbol must declare and one that writes no
// default export (CommonJS) is taken to hold.
func (ix *tsFileIndex) defaultUse(file string) string {
	if t, ok := ix.defaultImport(file, ""); ok {
		return t
	}
	if ix != nil {
		if d, ok := ix.defaults[file]; ok {
			if d.class != "" {
				return d.class
			}
			return d.named
		}
	}
	return fileNamedDefault(file).target
}

// moduleFileOf returns the repository file a specifier written in relFile names, the
// one a `.js` specifier compiles from included, or "".
func (ix *tsFileIndex) moduleFileOf(spec, relFile string, aliases map[string]tsAlias) string {
	resolved, external := resolveImportPath(spec, factpath.Dir(relFile), aliases)
	if !external {
		file, _, _ := resolveReexportSource(resolved, ix.knownFiles())
		return file
	}
	file, _ := ix.resolve(spec, relFile)
	return file
}
