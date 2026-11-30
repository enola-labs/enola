package tsextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

type fileRefs struct {
	kinds   *tsutil.KindTable
	src     []byte
	ctx     *extractCtx
	aliases map[string]tsAlias
	fileDir string
	root    *sitter.Node

	internal    map[string]string // local name -> canonical target (internal modules only)
	namespaces  map[string]string // `import * as ns` local -> module dir
	nsFiles     map[string]string // `import * as ns` local -> module file, when indexed
	nsDynamic   []string          // module files indexed by a key the code does not pin down
	nsAll       []string          // module files indexed by `keyof typeof ns`
	reexports   []string          // canonical targets re-exported via `export { x } from './y'`
	defaultRefs []string          // default-export targets of default-imported modules
	named       []facts.Relation  // values handed on at file scope (fileScopeValueRefs)

	targets []string
	seen    map[string]bool
	local   bool // a bare name was one a function binds
}

// collectTSFileRefs performs a whole-file reference pass for the dead-code detector.
//
// The per-function call walk (collectCallsWithMetrics) only records call_expression
// edges inside function bodies, so it misses the ways a React/CommonJS codebase
// actually uses a symbol: rendering a component in JSX (<Foo/>), passing an imported
// identifier as a value (route configs — `{ component: Foo }`), namespace member
// access (`ns.foo`), and require()-bound names. Many of these live at module scope
// (top-level route arrays), which has no enclosing symbol fact to hang an edge on.
//
// We fold every such reference into a single KindFileRef fact — the reference-only
// carrier the dead-code detector already consumes for top-level references — so
// genuinely-used code is not mis-reported as dead. References are matched downstream
// by short name, so binding a local import name to "<moduleDir>.<name>" is enough
// even when the canonical declaration lives behind a folder index (the last segment
// still matches). This only ever ADDS references, so it can hide a real orphan but
// never invent a false one — the detector's deliberate conservative bias.
//
// kind selects the emitted fact kind: facts.KindFileRef for the production
// file-scope pass, facts.KindTestRef when the caller is ExtractTestRefs walking a
// test/spec file. The walk and resolvers are identical either way — a reference
// from a test is spelled exactly as the same reference from production code.
func (e *TSExtractor) collectTSFileRefs(kinds *tsutil.KindTable, root *sitter.Node, ctx *extractCtx, aliases map[string]tsAlias, kind string) []facts.Fact {
	r := &fileRefs{
		kinds:      kinds,
		src:        ctx.src,
		ctx:        ctx,
		aliases:    aliases,
		fileDir:    factpath.Dir(ctx.relFile),
		root:       root,
		internal:   make(map[string]string),
		namespaces: make(map[string]string),
		nsFiles:    make(map[string]string),
		seen:       make(map[string]bool),
	}
	// Pass 1: parse the bindings — static imports, `export … from` re-exports, and
	// require()/dynamic-import assignments — into name → target maps.
	for i := range root.ChildCount() {
		r.bindStatement(root.Child(i))
	}
	// Pass 2: walk the whole tree collecting references — to the imported/required
	// bindings above and, in call positions, to same-module declarations.
	r.walk(root)
	for _, t := range r.reexports {
		r.add(t)
	}
	for _, t := range r.defaultRefs {
		r.add(t)
	}
	r.named = fileScopeValueRefs(kinds, root, ctx)
	return r.fact(kind)
}

func (r *fileRefs) fact(kind string) []facts.Fact {
	// Lookups on a namespace are settled by bindNamespaceLookups, which runs in the
	// production pass only: the test-ref pass has no symbols to mark.
	lookups := kind == facts.KindFileRef && (len(r.nsDynamic) > 0 || len(r.nsAll) > 0)
	// A file all of whose references are to names its functions bind keeps its fact:
	// it may be the only one of the file, and of its directory.
	if len(r.targets) == 0 && len(r.named) == 0 && !lookups && !r.local {
		return nil
	}
	rels := make([]facts.Relation, 0, len(r.targets)+len(r.named))
	for _, t := range r.targets {
		rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: t})
	}
	rels = append(rels, r.named...)
	props := map[string]any{"language": "typescript"}
	if lookups {
		if len(r.nsDynamic) > 0 {
			props[propNamespaceDynamic] = r.nsDynamic
		}
		if len(r.nsAll) > 0 {
			props[propNamespaceAll] = r.nsAll
		}
	}
	return []facts.Fact{{
		Kind:      kind,
		Name:      r.ctx.relFile,
		File:      r.ctx.relFile,
		Line:      1,
		Props:     props,
		Relations: rels,
	}}
}

func (r *fileRefs) add(t string) {
	if t != "" && !r.seen[t] {
		r.seen[t] = true
		r.targets = append(r.targets, t)
	}
}

func (r *fileRefs) bind(local, moduleDir, exportName string) {
	if local != "" {
		r.internal[local] = moduleDir + "." + exportName
	}
}

// resolveModule resolves an import specifier to its owning module directory and,
// when the backing file is known, that file's path (for computing the module's
// default-export name). ok is false for external modules. It prefers the exact
// file/folder-index from the known-files set — so a folder module resolves to the
// folder itself, not its parent — falling back to filepath.Dir when the target
// isn't indexed (still lets short-name matching link named imports).
func (r *fileRefs) resolveModule(node *sitter.Node) (moduleDir, indexPath string, ok bool) {
	if node == nil {
		return "", "", false
	}
	importPath := strings.Trim(nodeText(node, r.src), `"'`)
	resolved, isExternal, alias := resolveImportPathVia(importPath, r.fileDir, r.aliases)
	if isExternal {
		return "", "", false
	}
	if idx, dir, found := resolveModuleFile(resolved, r.ctx.knownFiles); found {
		return dir, idx, true
	}
	// An alias to a path that does not exist names a module that does not exist. Its
	// parent directory may well hold one (fs-dir/test -> dir/module/test beside
	// dir/module/index.js), and binding there drew an edge to a symbol the import
	// never reaches.
	if namesNoModule(importPath, resolved, alias, false, r.ctx.files) {
		return resolved, "", true
	}
	return factpath.Dir(resolved), "", true
}

func (r *fileRefs) bindStatement(child *sitter.Node) {
	switch kindOf(r.kinds, child) {
	case "import_statement":
		r.bindImport(child)
	case "export_statement":
		r.bindReexport(child)
	case "lexical_declaration", "variable_declaration":
		r.bindRequires(child)
	}
}

func (r *fileRefs) bindImport(child *sitter.Node) {
	moduleDir, indexPath, ok := r.resolveModule(findChildByKind(r.kinds, child, "string"))
	if !ok {
		return
	}
	clause := findChildByKind(r.kinds, child, "import_clause")
	if clause == nil {
		return
	}
	for j := range clause.ChildCount() {
		c := clause.Child(j)
		switch kindOf(r.kinds, c) {
		case "identifier": // default import: `import Foo from './x'`
			local := nodeText(c, r.src)
			r.bind(local, moduleDir, local)
			file := r.defaultFile(child, indexPath)
			r.bindDefault(local, file)
			// A default import IS a use of the module's default export, whatever
			// the local name: an anonymous `export default connect(...)(X)` in a
			// folder index is "<Folder>Index". Record it so the wrapper symbol is
			// not falsely reported dead.
			if file != "" {
				r.defaultRefs = append(r.defaultRefs, r.ctx.files.defaultUse(file))
			}
		case "namespace_import": // `import * as ns from './x'`
			if id := findChildByKind(r.kinds, c, "identifier"); id != nil {
				r.namespaces[nodeText(id, r.src)] = moduleDir
				if indexPath != "" {
					r.nsFiles[nodeText(id, r.src)] = indexPath
				}
			}
		case "named_imports":
			r.bindNamedImports(c, child, moduleDir, indexPath)
		}
	}
}

// bindDefault binds a local name to what file default-exports, when that was read.
func (r *fileRefs) bindDefault(local, file string) {
	if t, ok := r.ctx.files.defaultImport(file, local); ok {
		r.internal[local] = t
	}
}

// defaultFile is the file a statement's module names, for what it default-exports.
func (r *fileRefs) defaultFile(stmt *sitter.Node, indexPath string) string {
	if source := findChildByKind(r.kinds, stmt, "string"); indexPath == "" && source != nil {
		return r.ctx.files.moduleFileOf(strings.Trim(nodeText(source, r.src), `"'`), r.ctx.relFile, r.aliases)
	}
	return indexPath
}

func (r *fileRefs) bindNamedImports(named, stmt *sitter.Node, moduleDir, indexPath string) {
	for k := range named.ChildCount() {
		spec := named.Child(k)
		if kindOf(r.kinds, spec) != "import_specifier" {
			continue
		}
		nameNode := spec.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		exportName := nodeText(nameNode, r.src)
		local := exportName
		if a := spec.ChildByFieldName("alias"); a != nil {
			local = nodeText(a, r.src)
		}
		r.bind(local, moduleDir, exportName)
		if exportName == "default" {
			r.bindDefault(local, r.defaultFile(stmt, indexPath))
		}
	}
}

// `export { a, default as b } from './y'` re-exports y's symbols; record a
// reference to each so a symbol consumed only through a barrel is not
// mis-reported as dead (matched by short name downstream).
func (r *fileRefs) bindReexport(child *sitter.Node) {
	moduleDir, indexPath, ok := r.resolveModule(child.ChildByFieldName("source"))
	if !ok {
		return
	}
	clause := findChildByKind(r.kinds, child, "export_clause")
	if clause == nil {
		return
	}
	for k := range clause.ChildCount() {
		spec := clause.Child(k)
		if kindOf(r.kinds, spec) != "export_specifier" {
			continue
		}
		nameNode := spec.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		// `export { default as X } from './y'` re-exports y's default; the
		// literal name "default" matches no symbol, so resolve it to what y
		// default-exports instead.
		name := nodeText(nameNode, r.src)
		if name == "default" {
			if file := r.defaultFile(child, indexPath); file != "" {
				r.reexports = append(r.reexports, r.ctx.files.defaultUse(file))
				continue
			}
		}
		r.reexports = append(r.reexports, moduleDir+"."+name)
	}
}

// CommonJS: `const x = require('./y')` / `const { a } = require('./y')`.
func (r *fileRefs) bindRequires(child *sitter.Node) {
	for j := range child.ChildCount() {
		d := child.Child(j)
		if kindOf(r.kinds, d) != "variable_declarator" {
			continue
		}
		val := d.ChildByFieldName("value")
		ofDefault := false // `require('./y').default`
		if val != nil && kindOf(r.kinds, val) == "member_expression" && nodeText(val.ChildByFieldName("property"), r.src) == "default" {
			ofDefault = true
			val = val.ChildByFieldName("object")
		}
		if val == nil || kindOf(r.kinds, val) != "call_expression" {
			continue
		}
		fn := val.ChildByFieldName("function")
		if fn == nil || nodeText(fn, r.src) != "require" {
			continue
		}
		args := val.ChildByFieldName("arguments")
		moduleDir, indexPath, ok := r.resolveModule(findChildByKind(r.kinds, args, "string"))
		if !ok {
			continue
		}
		nameNode := d.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		switch kindOf(r.kinds, nameNode) {
		case "identifier":
			local := nodeText(nameNode, r.src)
			r.bind(local, moduleDir, local)
			if ofDefault {
				r.bindDefault(local, r.defaultFile(args, indexPath))
			}
		case "object_pattern":
			if ofDefault {
				continue
			}
			for k := range nameNode.ChildCount() {
				p := nameNode.Child(k)
				switch kindOf(r.kinds, p) {
				case "shorthand_property_identifier_pattern":
					nm := nodeText(p, r.src)
					r.bind(nm, moduleDir, nm)
				case "pair_pattern": // `{ default: X }`
					if v := p.ChildByFieldName("value"); kindOf(r.kinds, v) == "identifier" && nodeText(p.ChildByFieldName("key"), r.src) == "default" {
						r.bindDefault(nodeText(v, r.src), r.defaultFile(args, indexPath))
					}
				}
			}
		}
	}
}

func (r *fileRefs) walk(n *sitter.Node) {
	if n == nil {
		return
	}
	switch kindOf(r.kinds, n) {
	case "import_statement":
		return // binding sites, not uses
	case "shorthand_property_identifier":
		// `{ save }` hands an import on, unless a function binds the name.
		if t, ok := r.internal[nodeText(n, r.src)]; ok {
			if _, bound := r.ctx.bound.call(n); !bound {
				r.add(t)
			}
		}
		return
	case "identifier", "type_identifier":
		// type_identifier covers an imported type/interface used only as an
		// annotation (`repo: Repo`), which is otherwise never an edge.
		if t, ok := r.internal[nodeText(n, r.src)]; ok {
			r.add(t)
		}
		// A name taken off a module a function loads is a use of it wherever it is
		// written, as an import is.
		if r.ctx.bound.standsForSome() {
			if t, _ := r.ctx.bound.call(n); t != "" {
				r.add(t)
			}
		}
		return
	case "member_expression":
		if r.memberRef(n) {
			return
		}
	case "subscript_expression":
		r.namespaceLookup(n)
	case "jsx_opening_element", "jsx_self_closing_element":
		if nameNode := n.ChildByFieldName("name"); nameNode != nil {
			if target, ok := r.ctx.bound.call(nameNode); ok {
				r.add(r.boundName(nameNode, target))
			} else {
				r.add(r.resolveJSXTag(nameNode))
			}
		}
	case "call_expression":
		r.callRefs(n)
	}
	for i := range n.ChildCount() {
		r.walk(n.Child(i))
	}
}

// memberRef records `ns.foo` and `Foo.bar` on an imported name, and the default of a
// module the code loads where it is written, and reports whether the member expression
// is fully handled (a namespace member).
func (r *fileRefs) memberRef(n *sitter.Node) bool {
	obj := n.ChildByFieldName("object")
	prop := n.ChildByFieldName("property")
	if prop != nil && string(r.src[prop.StartByte():prop.EndByte()]) == "default" {
		if t, ok := r.ctx.files.defaultImport(r.moduleOf(obj), ""); ok {
			r.add(t)
			return true
		}
	}
	if obj == nil || kindOf(r.kinds, obj) != "identifier" {
		return false
	}
	name := nodeText(obj, r.src)
	if dir, ok := r.namespaces[name]; ok && prop != nil {
		r.add(dir + "." + nodeText(prop, r.src)) // ns.foo -> <dir>.foo
		return true
	}
	if t, ok := r.internal[name]; ok {
		r.add(t) // Foo.bar on imported Foo marks Foo used
	}
	return false
}

// handedOnModuleRef records a module a function hands on whole (`lazy(() =>
// import('./view'))`, a loader map) as a use of its default export, which is what a
// loader reads off it. One a member is read or destructured off says what it uses.
func (r *fileRefs) handedOnModuleRef(call *sitter.Node) {
	if kindOf(r.kinds, call.ChildByFieldName("function")) != "import" {
		return
	}
	value := call
	for {
		p := value.Parent()
		switch kindOf(r.kinds, p) {
		case "await_expression", "parenthesized_expression", "as_expression":
			value = p
			continue
		case "arrow_function":
			if body := p.ChildByFieldName("body"); body == nil || !sameTSNode(body, value) {
				return
			}
		case "return_statement":
		default:
			return
		}
		break
	}
	spec, _ := loadedModule(r.kinds, call, r.src)
	if spec == "" {
		return
	}
	if t, ok := r.ctx.files.defaultImport(r.ctx.files.moduleFileOf(spec, r.ctx.relFile, r.aliases), ""); ok {
		r.add(t)
	}
}

// moduleOf is the file of the module an expression holds: a namespace import, a local
// bound to a loaded module, or the load itself.
func (r *fileRefs) moduleOf(obj *sitter.Node) string {
	if kindOf(r.kinds, obj) == "identifier" {
		if file := r.ctx.bound.loaded(obj); file != "" {
			return file
		}
		return r.nsFiles[nodeText(obj, r.src)]
	}
	if spec, _ := loadedModule(r.kinds, obj, r.src); spec != "" {
		return r.ctx.files.moduleFileOf(spec, r.ctx.relFile, r.aliases)
	}
	return ""
}

// A bare callee and identifier arguments are USE positions (never
// declarations), so it is safe to resolve them same-module as well as via
// imports. This catches module-scope calls the per-function walk cannot see
// (`startSession()` at file top level) and functions passed as values
// (`connect(mapStateToProps, actions)`, HOC/callback wiring) — otherwise a
// symbol used only that way is falsely reported dead.
func (r *fileRefs) callRefs(n *sitter.Node) {
	r.loadedComponentRef(n)
	r.handedOnModuleRef(n)
	if fn := n.ChildByFieldName("function"); fn != nil && kindOf(r.kinds, fn) == "identifier" {
		r.add(r.bareName(fn))
	}
	args := n.ChildByFieldName("arguments")
	if args == nil {
		return
	}
	for i := range args.ChildCount() {
		if a := args.Child(i); kindOf(r.kinds, a) == "identifier" {
			r.add(r.bareName(a))
		}
	}
}

// bareName resolves a callee or an argument written as a bare name. One a function
// binds stands for what the binding does, usually nothing.
func (r *fileRefs) bareName(n *sitter.Node) string {
	if target, ok := r.ctx.bound.call(n); ok {
		return r.boundName(n, target)
	}
	return r.resolveLocalOrImport(nodeText(n, r.src))
}

// boundName is what a use of a local refers to: the symbol it stands for, or, for one
// taken off an object (`({ onSave }) => onSave()`), a member of that name of some
// object. Whose is not known, so it is named under the file, where it can be no
// symbol, and the dead-code detector matches it by its name.
func (r *fileRefs) boundName(n *sitter.Node, target string) string {
	if target != "" {
		return target
	}
	if m := r.ctx.bound.member(n); m != "" {
		return r.ctx.relFile + "." + m
	}
	r.local = true
	return ""
}

// loadedComponentRef records `require('./X.vue')` and `import('./X.vue')` as a use
// of the component the file declares, the way a static default import of it is
// (bindImport's defaultRefs). A single-file component has no other export, so
// loading the file can only be for that: `Vue.component('x', require('./X.vue')
// .default)` registers it, and `component: () => import('./X.vue')` routes to it.
// A script module is left out: a require() of one may run it for its side
// effects, and the names it binds are followed in bindRequires.
func (r *fileRefs) loadedComponentRef(call *sitter.Node) {
	fn := call.ChildByFieldName("function")
	if fn == nil {
		return
	}
	isRequire := kindOf(r.kinds, fn) == "identifier" && nodeText(fn, r.src) == "require"
	if !isRequire && kindOf(r.kinds, fn) != "import" {
		return
	}
	moduleDir, file, ok := r.resolveModule(findChildByKind(r.kinds, call.ChildByFieldName("arguments"), "string"))
	if !ok || file == "" || (!isVueFile(file) && !isSvelteFile(file)) {
		return
	}
	r.add(moduleDir + "." + fileSymbolName(file))
}
