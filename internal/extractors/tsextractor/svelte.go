package tsextractor

import (
	"bytes"
	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"

	"github.com/enola-labs/enola/internal/factpath"
	sitter "github.com/enola-labs/enola/internal/treesitter"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

// svelteScriptBlock holds the extracted <script> content from a Svelte SFC.
type svelteScriptBlock struct {
	Content   []byte
	IsModule  bool   // <script context="module"> (Svelte 4) or <script module> (Svelte 5)
	Lang      string // "ts", "tsx", or ""
	StartLine int
}

// extractSvelteScriptBlocks extracts all <script> blocks from a Svelte SFC.
// A Svelte file may have an instance script and a module script.
func extractSvelteScriptBlocks(src []byte) []*svelteScriptBlock {
	var blocks []*svelteScriptBlock
	pos := 0
	for {
		remaining := src[pos:]
		idx := indexCaseInsensitive(remaining, []byte("<script"))
		if idx < 0 {
			break
		}
		tagStart := pos + idx

		tagEnd := bytes.IndexByte(src[tagStart:], '>')
		if tagEnd < 0 {
			break
		}
		tagEnd += tagStart

		attrs := string(src[tagStart : tagEnd+1])

		closeIdx := indexCaseInsensitive(src[tagEnd+1:], []byte("</script>"))
		if closeIdx < 0 {
			break
		}
		closeIdx += tagEnd + 1

		content := src[tagEnd+1 : closeIdx]
		lower := strings.ToLower(attrs)
		isModule := strings.Contains(lower, "module") || strings.Contains(lower, `context="module"`)
		lang := extractAttr(attrs, "lang")
		startLine := bytes.Count(src[:tagEnd+1], []byte("\n"))

		blocks = append(blocks, &svelteScriptBlock{
			Content:   content,
			IsModule:  isModule,
			Lang:      lang,
			StartLine: startLine,
		})

		pos = closeIdx + len("</script>")
	}
	return blocks
}

func detectSvelteKit(repoPath string) bool {
	tsRoot, _ := findTSRoot(repoPath)
	return detectSvelteKitRoot(repoPath, tsRoot)
}

func detectSvelteKitRoot(repoPath, tsRoot string) bool {
	return detectSvelteKitAt(tsRoot) || (tsRoot != repoPath && detectSvelteKitAt(repoPath))
}

// isSvelteKitMarker reports a file whose presence can make its directory a SvelteKit app.
func isSvelteKitMarker(name string) bool {
	switch name {
	case "package.json", "svelte.config.js", "svelte.config.ts", "svelte.config.mjs":
		return true
	}
	return false
}

func detectSvelteKitAt(dir string) bool {
	for _, name := range []string{"svelte.config.js", "svelte.config.ts", "svelte.config.mjs"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return hasPkgDependency(dir, "@sveltejs/kit")
}

var svelteAliasEntryRe = regexp.MustCompile(`(?m)(?:["']([^"']+)["']|([A-Za-z_$][A-Za-z0-9_$@./-]*))\s*:\s*["']([^"']+)["']`)

// isSvelteKitVirtualImport identifies modules supplied by SvelteKit's compiler rather
// than by a source file. They are neither third-party packages nor unresolved local
// aliases, so dependency facts classify them separately as framework-provided.
func isSvelteKitVirtualImport(path string) bool {
	return path == "$service-worker" || strings.HasPrefix(path, "$app/") || strings.HasPrefix(path, "$env/")
}

// staticSvelteKitAliases reads literal entries from kit.alias without executing the
// config. Dynamic expressions, spreads, computed keys and imported constants are
// deliberately skipped: deterministic partial coverage is safer than evaluating user
// code during a snapshot or guessing what an expression returns.
func staticSvelteKitAliases(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	clean := stripJSONC(data)
	kit := jsObjectPropertyBody(clean, "kit")
	if kit == nil {
		return nil
	}
	body := jsObjectPropertyBody(kit, "alias")
	if body == nil {
		return nil
	}
	out := map[string]string{}
	for _, m := range svelteAliasEntryRe.FindAllSubmatch(body, -1) {
		key := string(m[1])
		if key == "" {
			key = string(m[2])
		}
		out[key] = string(m[3])
	}
	return out
}

// jsObjectPropertyBody returns the inside of a literal object assigned to prop.
// It balances nested objects and strings but intentionally understands no JavaScript
// expressions beyond that shape; callers use it only as a boundary for literal reads.
func jsObjectPropertyBody(data []byte, prop string) []byte {
	pattern := `(?:\b` + regexp.QuoteMeta(prop) + `\b|["']` + regexp.QuoteMeta(prop) + `["'])\s*:\s*\{`
	loc := regexp.MustCompile(pattern).FindIndex(data)
	if loc == nil {
		return nil
	}
	open := bytes.LastIndexByte(data[loc[0]:loc[1]], '{') + loc[0]
	depth, quote, escaped := 0, byte(0), false
	end := -1
	for i := open; i < len(data); i++ {
		c := data[i]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			continue
		}
		switch c {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
				i = len(data)
			}
		}
	}
	if end < 0 {
		return nil
	}
	return data[open+1 : end]
}

// withSvelteKitAliasFallbacks overlays only aliases absent from the effective
// tsconfig. That preserves the precedence contract: generated/inherited paths win,
// static config literals fill gaps, and $lib is the final convention fallback.
func withSvelteKitAliasFallbacks(repoPath string, roots []tsAliasRoot) []tsAliasRoot {
	if len(roots) == 0 {
		roots = []tsAliasRoot{{dir: "", aliases: map[string]tsAlias{}}}
	}
	for i := range roots {
		addSvelteKitAliasFallbacks(repoPath, &roots[i])
	}
	return roots
}

// withSvelteKitPackageAliasFallbacks does the same for the SvelteKit packages of
// a workspace whose root is not one. A package with no alias root of its own gets
// one, starting from the aliases of the root it compiled under before, so only
// the package's files see $lib and its config's aliases.
func withSvelteKitPackageAliasFallbacks(repoPath string, roots []tsAliasRoot, dirs []string) []tsAliasRoot {
	for _, dir := range dirs {
		i := slices.IndexFunc(roots, func(r tsAliasRoot) bool { return r.dir == dir })
		if i < 0 {
			roots = append(roots, tsAliasRoot{dir: dir, aliases: maps.Clone(aliasesForDir(roots, dir))})
			i = len(roots) - 1
		}
		addSvelteKitAliasFallbacks(repoPath, &roots[i])
	}
	return roots
}

func addSvelteKitAliasFallbacks(repoPath string, root *tsAliasRoot) {
	if root.aliases == nil {
		root.aliases = map[string]tsAlias{}
	}
	configDir := filepath.Join(repoPath, filepath.FromSlash(root.dir)) //factpath:host
	for _, name := range []string{"svelte.config.js", "svelte.config.ts", "svelte.config.mjs"} {
		for key, target := range staticSvelteKitAliases(filepath.Join(configDir, name)) {
			addSvelteAlias(root.aliases, root.dir, key, target)
		}
	}
	if _, ok := root.aliases["$lib/"]; !ok {
		target := factpath.Join(root.dir, "src/lib") + "/"
		root.aliases["$lib/"] = tsAlias{replacement: target}
	}
}

func addSvelteAlias(aliases map[string]tsAlias, root, key, target string) {
	key, target = strings.TrimSpace(key), strings.TrimSpace(target)
	if key == "" || target == "" || filepath.IsAbs(target) || strings.Contains(target, "${") {
		return
	}
	target = factpath.Clean(factpath.Join(root, target))
	if strings.HasSuffix(key, "/*") {
		prefix := strings.TrimSuffix(key, "*")
		if _, exists := aliases[prefix]; !exists {
			aliases[prefix] = tsAlias{replacement: strings.TrimSuffix(target, "*")}
		}
		return
	}
	if _, exists := aliases[key]; !exists {
		aliases[key] = tsAlias{replacement: target, exact: true}
	}
	if _, exists := aliases[key+"/"]; !exists {
		aliases[key+"/"] = tsAlias{replacement: target + "/"}
	}
}

// detectSvelteKitRoute checks if a file path corresponds to a SvelteKit route.
func detectSvelteKitRoute(relFile string) *facts.Fact {
	parts := strings.Split(filepath.ToSlash(relFile), "/")

	for i, p := range parts {
		if p == "routes" && i < len(parts)-1 {
			fileName := parts[len(parts)-1]
			ext := filepath.Ext(fileName)
			baseName := strings.TrimSuffix(fileName, ext)

			switch baseName {
			case "+page", "+layout", "+error":
				// Page/layout/error components
			case "+server":
				// API route handler
			case "+page.server", "+layout.server":
				// Server-side load functions — not routes themselves
				return nil
			default:
				return nil
			}

			segParts := parts[i+1 : len(parts)-1]
			urlParts := make([]string, 0, len(segParts))
			for _, seg := range segParts {
				if len(seg) >= 2 && seg[0] == '(' && seg[len(seg)-1] == ')' {
					continue
				}
				urlParts = append(urlParts, seg)
			}

			routePath := "/" + strings.Join(urlParts, "/")

			method := "GET"
			routeType := baseName[1:] // strip leading "+"
			if baseName == "+server" {
				// An endpoint serves the verbs its file exports, which fileRouteVerbs
				// reads off the symbols; until then it has none.
				method = ""
			}

			return &facts.Fact{
				Kind: facts.KindRoute,
				Name: routePath,
				File: relFile,
				Line: 1,
				Props: map[string]any{
					"method":    method,
					"type":      routeType,
					"router":    "sveltekit",
					"language":  "typescript",
					"framework": "sveltekit",
				},
			}
		}
	}

	return nil
}

func isSvelteFile(path string) bool {
	return strings.ToLower(filepath.Ext(path)) == ".svelte"
}

// svelteJSKeywords are excluded from markup identifier scanning — they can appear
// inside a mustache expression (`{#if x}`, `{x ? a : b}`) but never name a script
// symbol, so capturing them would be a wasted no-op at best.
var svelteJSKeywords = map[string]bool{
	"if": true, "else": true, "each": true, "as": true, "await": true, "then": true,
	"catch": true, "true": true, "false": true, "null": true, "undefined": true,
	"this": true, "new": true, "typeof": true, "in": true, "of": true, "async": true,
	"return": true, "const": true, "let": true, "var": true, "function": true,
	"void": true, "delete": true, "instanceof": true, "yield": true, "from": true,
}

var (
	svelteIdentRe     = regexp.MustCompile(`[A-Za-z_$][A-Za-z0-9_$]*`)
	svelteDirectiveRe = regexp.MustCompile(`\b(?:bind|use):([A-Za-z_$][A-Za-z0-9_$]*)`)
)

// findTagBlockSpans returns the byte ranges [start,end) of every `<tag ...>...
// </tag>` element (case-insensitive) in src, so callers can exclude them from a
// markup scan. Mirrors extractSvelteScriptBlocks' tag-finding but is reusable for
// any tag name (here: script and style).
func findTagBlockSpans(src []byte, tag string) [][2]int {
	var spans [][2]int
	pos := 0
	openTag := []byte("<" + tag)
	closeTag := []byte("</" + tag + ">")
	for {
		remaining := src[pos:]
		idx := indexCaseInsensitive(remaining, openTag)
		if idx < 0 {
			break
		}
		tagStart := pos + idx

		tagEnd := bytes.IndexByte(src[tagStart:], '>')
		if tagEnd < 0 {
			break
		}
		tagEnd += tagStart

		closeIdx := indexCaseInsensitive(src[tagEnd+1:], closeTag)
		if closeIdx < 0 {
			break
		}
		closeIdx += tagEnd + 1

		end := closeIdx + len(closeTag)
		spans = append(spans, [2]int{tagStart, end})
		pos = end
	}
	return spans
}

// svelteMarkupOnly returns the SFC source with every <script> and <style> block
// removed, leaving only the template/markup portion for reference scanning.
func svelteMarkupOnly(src []byte) []byte {
	spans := append(findTagBlockSpans(src, "script"), findTagBlockSpans(src, "style")...)
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })

	var out []byte
	pos := 0
	for _, sp := range spans {
		if sp[0] < pos {
			continue // overlapping/out-of-order tag match, skip rather than corrupt output
		}
		out = append(out, src[pos:sp[0]]...)
		pos = sp[1]
	}
	out = append(out, src[pos:]...)
	return out
}

// scanMustacheExpressions returns the raw byte content of every top-level {...}
// mustache expression in markup — event-handler attribute values (on:click={fn}),
// bind:/use: expression forms (bind:x={fn}), and text/attribute interpolations
// ({fn(x)}) are all syntactically a brace group at this level. It tracks brace
// depth and skips over '/" string literals so a brace inside a string literal
// can't unbalance the scan; backtick template literals are not string-skipped
// (so a nested ${...} is still walked as an expression, which is what we want),
// at the cost of not perfectly balancing a stray literal '{' or '}' inside one.
func scanMustacheExpressions(markup []byte) [][]byte {
	spans := mustacheSpans(markup)
	exprs := make([][]byte, 0, len(spans))
	for _, sp := range spans {
		exprs = append(exprs, markup[sp[0]:sp[1]])
	}
	return exprs
}

// withoutMustacheExpressions returns markup with the inside of every top-level
// {...} expression removed, leaving only element and text structure.
func withoutMustacheExpressions(markup []byte) []byte {
	var out []byte
	pos := 0
	for _, sp := range mustacheSpans(markup) {
		out = append(out, markup[pos:sp[0]]...)
		pos = sp[1]
	}
	return append(out, markup[pos:]...)
}

// mustacheSpans returns the [start,end) byte ranges of the content of every
// top-level {...} expression, as scanMustacheExpressions describes.
func mustacheSpans(markup []byte) [][2]int {
	var spans [][2]int
	depth := 0
	start := 0
	var quote byte
	for i := 0; i < len(markup); i++ {
		c := markup[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			if depth > 0 {
				quote = c
			}
		case '{':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 {
					spans = append(spans, [2]int{start, i})
				}
			}
		}
	}
	return spans
}

// extractSvelteMarkupRefs scans a Svelte SFC's template for identifiers referenced
// only from markup — event-handler attributes (on:click={fn}, onclick={fn}),
// mustache expressions ({fn()}), and bind:/use: directives — that the script-only
// AST walk in extractSvelteScriptBlock can never see (extractSvelteSFC only feeds
// <script> content to the parser; the template is otherwise discarded). It emits a
// single KindFileRef fact per file, exactly like the TS extractor's JSX file-ref
// pass (collectTSFileRefs in ts.go), so these references fold into find_orphans'
// usage graph downstream by short-name matching. The pass only ever ADDS
// references — it can hide a real orphan but never invent a false one.
func extractSvelteMarkupRefs(rawSrc []byte, relFile string) *facts.Fact {
	markup := svelteMarkupOnly(rawSrc)

	seen := make(map[string]bool)
	var targets []string
	add := func(name string) {
		if name == "" || svelteJSKeywords[name] || seen[name] {
			return
		}
		seen[name] = true
		targets = append(targets, name)
	}

	for _, expr := range scanMustacheExpressions(markup) {
		for _, m := range svelteIdentRe.FindAll(expr, -1) {
			add(string(m))
		}
	}
	for _, m := range svelteDirectiveRe.FindAllSubmatch(markup, -1) {
		add(string(m[1]))
	}

	if len(targets) == 0 {
		return nil
	}

	rels := make([]facts.Relation, 0, len(targets))
	for _, t := range targets {
		rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: t})
	}
	return &facts.Fact{
		Kind:      facts.KindFileRef,
		Name:      relFile,
		File:      relFile,
		Line:      1,
		Props:     map[string]any{"language": "typescript"},
		Relations: rels,
	}
}

var (
	svelteComponentTagRe = regexp.MustCompile(`<([A-Z][A-Za-z0-9_$]*)`)
	htmlCommentRe        = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// svelteComponentTagRefs returns, sorted, the declarations named by the component
// tags in an SFC's markup. Svelte reads a capitalised tag as a component, never
// an HTML element, so `<CrateRow>` renders whatever the script bound to CrateRow.
// Only a name an import of this repository bound is resolved: a component from a
// package, or a capitalised word with no import, names nothing here. Script,
// style and comment text is never markup, and neither is a {...} expression,
// where `Array<Role>` is a type argument.
func svelteComponentTagRefs(rawSrc []byte, imported map[string]string, self string) []string {
	if len(imported) == 0 {
		return nil
	}
	markup := withoutMustacheExpressions(htmlCommentRe.ReplaceAll(svelteMarkupOnly(rawSrc), nil))
	seen := map[string]bool{}
	var targets []string
	for _, m := range svelteComponentTagRe.FindAllSubmatch(markup, -1) {
		target := imported[string(m[1])]
		if target == "" || target == self || seen[target] {
			continue
		}
		seen[target] = true
		targets = append(targets, target)
	}
	sort.Strings(targets)
	return targets
}

// extractSvelteSFC extracts architectural facts from a Svelte Single File Component.
func (e *TSExtractor) extractSvelteSFC(kinds *tsutil.KindTable, rawSrc []byte, relFile string, isSvelteKit bool, aliases map[string]tsAlias, files *tsFileIndex) []facts.Fact {
	var result []facts.Fact
	blocks := extractSvelteScriptBlocks(rawSrc)

	dir := factpath.Dir(relFile)
	componentName := fileSymbolName(relFile)
	factName := dir + "." + componentName

	// The instance script sees what the module script binds, so that one is read first.
	read := make([]svelteScript, len(blocks))
	var outer svelteBindings
	for _, module := range []bool{true, false} {
		for i, block := range blocks {
			if block.IsModule == module {
				read[i] = e.extractSvelteScriptBlock(kinds, block, relFile, factName, isSvelteKit, aliases, files, outer)
				if module {
					outer = read[i].bindings
				}
			}
		}
	}
	imported := map[string]string{}
	var fileRefs []facts.Fact
	var setup []facts.Relation
	for _, script := range read {
		result = append(result, script.facts...)
		fileRefs = append(fileRefs, script.fileRefs...)
		setup = append(setup, script.setup...)
		for local, target := range script.components {
			imported[local] = target
		}
	}

	if ref := extractSvelteMarkupRefs(rawSrc, relFile); ref != nil {
		fileRefs = append(fileRefs, *ref)
	}
	result = append(result, svelteFileRef(relFile, fileRefs)...)
	fw := "svelte"
	if isSvelteKit {
		fw = "sveltekit"
	}

	found := false
	for i := range result {
		if result[i].Kind == facts.KindSymbol && result[i].Name == factName {
			result[i].SetProp("web_component", "component")
			result[i].SetProp("framework", fw)
			found = true
			break
		}
	}
	if !found {
		result = append(result, facts.Fact{
			Kind: facts.KindSymbol,
			Name: factName,
			File: relFile,
			Line: 1,
			Props: map[string]any{
				"symbol_kind":   facts.SymbolFunc,
				"exported":      true,
				"language":      "typescript",
				"web_component": "component",
				"framework":     fw,
			},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: dir}},
		})
	}

	// A component tag in the markup renders the component the script imported
	// under that name. Hang the reference off this component, as the Vue template
	// pass does, after what the script's own top level refers to.
	for _, target := range svelteComponentTagRefs(rawSrc, imported, factName) {
		setup = append(setup, facts.Relation{Kind: facts.RelCalls, Target: target})
	}
	if setup = withoutOwnState(setup, result); len(setup) > 0 {
		for i := range result {
			if result[i].Kind != facts.KindSymbol || result[i].Name != factName {
				continue
			}
			for _, r := range setup {
				if !result[i].HasRelation(r.Kind, r.Target) {
					result[i].Relations = append(result[i].Relations, r)
				}
			}
			break
		}
	}

	if isSvelteKit {
		if routeFact := detectSvelteKitRoute(relFile); routeFact != nil {
			result = append(result, *routeFact)
		}
	}

	return result
}

// svelteScript is what one script block holds.
type svelteScript struct {
	facts    []facts.Fact
	fileRefs []facts.Fact
	// setup is what the block's top level refers to (svelteScriptRefs).
	setup []facts.Relation
	// components are the imports of this repository's modules, local name to the
	// symbol the imported file declares, for the markup's component tags.
	components map[string]string
	bindings   svelteBindings
}

// extractSvelteScriptBlock reads a script block. self is the component's symbol, and
// outer what the module script binds around an instance script.
func (e *TSExtractor) extractSvelteScriptBlock(kinds *tsutil.KindTable, block *svelteScriptBlock, relFile, self string, isSvelteKit bool, aliases map[string]tsAlias, files *tsFileIndex, outer svelteBindings) svelteScript {
	isTSX := block.Lang == "tsx"
	lang := typescript.LanguageTypescript()
	if isTSX {
		lang = typescript.LanguageTSX()
	}

	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(lang)); err != nil {
		return svelteScript{}
	}

	tree := parser.Parse(block.Content, nil)
	defer tree.Close()

	root := tree.RootNode()

	var result []facts.Fact
	result = append(result, e.extractImports(kinds, root, block.Content, relFile, aliases, isSvelteKit, files)...)
	componentImports := buildVueImportBindings(kinds, root, block.Content, relFile, aliases, files).internal

	importMap, internalImports := buildImportBindings(kinds, root, block.Content, relFile, aliases, files)
	values := moduleValues(kinds, root, block.Content, factpath.Dir(relFile), importMap, internalImports)
	roots := memberCallRoots(kinds, root, block.Content, factpath.Dir(relFile), internalImports)
	bindings := svelteBindings{importMap: importMap, internal: internalImports, values: values, memberRoots: roots}
	bindings.under(outer)
	ctx := &extractCtx{
		src:         block.Content,
		relFile:     relFile,
		dir:         factpath.Dir(relFile),
		isTSX:       isTSX,
		importMap:   importMap,
		values:      values,
		memberRoots: roots,
		bound:       newLocalNames(kinds, root, block.Content, relFile, aliases, files, roots, values),
		files:       files,
		imports:     buildEmberImportBindings(kinds, root, block.Content, relFile, aliases, files),
		knownFiles:  files.knownFiles(),
	}
	decls := e.extractDeclarations(kinds, root, ctx)

	if exported := collectExportedLocalNames(kinds, root, block.Content); len(exported) > 0 {
		for i := range decls {
			if decls[i].Kind != facts.KindSymbol {
				continue
			}
			local := decls[i].Name[strings.LastIndexByte(decls[i].Name, '.')+1:]
			if exported[local] {
				decls[i].SetProp("exported", true)
			}
		}
	}
	result = append(result, decls...)

	if block.StartLine > 0 {
		for i := range result {
			if result[i].Line > 0 {
				result[i].Line += block.StartLine
			}
			if result[i].EndLine > 0 {
				result[i].EndLine += block.StartLine
			}
		}
	}

	ctx.taken = svelteTakenNames(kinds, root, block.Content)
	return svelteScript{
		facts:      result,
		fileRefs:   e.collectTSFileRefs(kinds, root, ctx, aliases, facts.KindFileRef),
		setup:      svelteScriptRefs(kinds, root, ctx, self),
		components: componentImports,
		bindings:   bindings,
	}
}
