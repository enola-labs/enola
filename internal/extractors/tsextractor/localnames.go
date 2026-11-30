package tsextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Names a function binds.
//
// A bare call names an import or a function of the directory, "<dir>.<name>". Inside
// `new Promise(resolve => setTimeout(() => resolve()))` it names neither: resolve is a
// parameter, and "<dir>.resolve" is whatever else the directory, or a barrel of it,
// calls by that word. So is a destructured binding, a local, a caught error and a
// function declared inside another: none is a symbol, and a call to one binds nothing.
//
// Scopes are the language's. A parameter covers its function, defaults included; let,
// const, a class and a function declaration cover their block; var covers its function.
// What a file binds at module scope is not here, since that is a symbol or stands for
// one: the top level of a file, of a namespace and of a wrapper (wrapperBody), less the
// plain variables a wrapper keeps to itself, which are not symbols either.
//
// Some locals do stand for a symbol and carry it: a name bound from a module the
// function loads itself (`const { run } = await import('./run')`, require), one taken
// off an object whose members are symbols (`const { list } = ordersApi`), and one taken
// off an object under the name of a module value the file hands on by that name
// (`connect(null, { save })(({ save }) => …)`): what it is given is the module's.

// localNames is what the functions of one file bind, read on first use.
type localNames struct {
	kinds   *tsutil.KindTable
	root    *sitter.Node
	src     []byte
	dir     string
	relFile string
	aliases map[string]tsAlias
	files   *tsFileIndex
	roots   map[string]string // memberCallRoots
	values  map[string]string // moduleValues

	built    bool
	heads    map[string]int32 // name -> its last binding, an index into bindings
	bindings []localBinding
	// standsFor is set once a binding stands for a symbol.
	standsFor bool
	handed    map[string][]uint // module value -> where an object literal holds it by its name
}

// localBinding is one binding of a name: the bytes it covers, the symbol it stands
// for if it stands for one, and the name's previous binding (-1 for none). A name bound
// to a whole loaded module stands for none, and keeps the module's file, to read members
// off.
type localBinding struct {
	start, end uint
	target     string
	module     string
	prev       int32
	member     string // the name it was taken off an object by, "" when it was not
}

func newLocalNames(kinds *tsutil.KindTable, root *sitter.Node, src []byte, relFile string, aliases map[string]tsAlias, files *tsFileIndex, roots, values map[string]string) *localNames {
	return &localNames{kinds: kinds, root: root, src: src, dir: factpath.Dir(relFile), relFile: relFile, aliases: aliases, files: files, roots: roots, values: values}
}

// call reports whether a function binds the bare name at n, a callee or an argument,
// and the symbol the innermost binding stands for ("" when it stands for none).
func (l *localNames) call(n *sitter.Node) (target string, bound bool) {
	if l == nil {
		return "", false
	}
	l.build()
	i := l.innermost(l.src[n.StartByte():n.EndByte()], n.StartByte())
	if i < 0 {
		return "", false
	}
	b := &l.bindings[i]
	if b.member != "" && b.target == "" && b.member == nodeText(n, l.src) && l.handsOn(b.member) {
		return "", false
	}
	return b.target, true
}

func (l *localNames) build() {
	if !l.built {
		l.built = true
		l.heads, l.handed = map[string]int32{}, map[string][]uint{}
		l.module(l.root, wrapperDepth, span{}, nil)
	}
}

// standsForSome reports whether any local of the file stands for a symbol.
func (l *localNames) standsForSome() bool {
	if l == nil {
		return false
	}
	l.build()
	return l.standsFor
}

// member returns the name a local standing for no symbol was taken off an object by:
// `save` for a call to run under `({ save: run }) => run()`, as `props.save()` says.
func (l *localNames) member(n *sitter.Node) string {
	if l == nil {
		return ""
	}
	l.build()
	if i := l.innermost(l.src[n.StartByte():n.EndByte()], n.StartByte()); i >= 0 {
		return l.bindings[i].member
	}
	return ""
}

// loaded returns the file of the module a local is bound to, "" when it is none.
func (l *localNames) loaded(n *sitter.Node) string {
	if l == nil {
		return ""
	}
	l.build()
	if i := l.innermost(l.src[n.StartByte():n.EndByte()], n.StartByte()); i >= 0 {
		return l.bindings[i].module
	}
	return ""
}

// handsOn reports whether an object literal of the file holds the module's value of
// this name, under this name.
func (l *localNames) handsOn(name string) bool {
	for _, pos := range l.handed[name] {
		if l.innermost([]byte(name), pos) < 0 {
			return true
		}
	}
	return false
}

// innermost returns the binding of name that holds where pos is, or -1.
func (l *localNames) innermost(name []byte, pos uint) int32 {
	i, ok := l.heads[string(name)]
	if !ok {
		return -1
	}
	found := int32(-1)
	for ; i >= 0; i = l.bindings[i].prev {
		b := &l.bindings[i]
		if b.start <= pos && pos < b.end && (found < 0 || b.start >= l.bindings[found].start) {
			found = i
		}
	}
	return found
}

// span is a range of bytes; its zero value covers nothing.
type span struct{ start, end uint }

func spanOf(n *sitter.Node) span { return span{n.StartByte(), n.EndByte()} }

// localScope is where a declaration's names are bound: a block's for let, const,
// classes and functions, the function's for var. Either is empty at module scope.
type localScope struct{ block, function span }

func (l *localNames) bind(name *sitter.Node, over span, b localBinding) {
	if over == (span{}) {
		return
	}
	// The map is read before the name is copied: a name repeats far more than it is new.
	text := l.src[name.StartByte():name.EndByte()]
	prev, ok := l.heads[string(text)]
	if !ok {
		prev = -1
	}
	b.start, b.end, b.prev = over.start, over.end, prev
	l.standsFor = l.standsFor || b.target != ""
	l.heads[string(text)] = int32(len(l.bindings))
	l.bindings = append(l.bindings, b)
}

// pattern binds every name a binding pattern binds. A default is an expression, and
// a type names nothing.
func (l *localNames) pattern(p *sitter.Node, over span) {
	if p != nil {
		l.patternNode(*p, over)
	}
}

func (l *localNames) patternNode(node sitter.Node, over span) {
	p := &node
	if over == (span{}) {
		return
	}
	switch kindOf(l.kinds, p) {
	case "identifier":
		l.bind(p, over, localBinding{})
	case "shorthand_property_identifier_pattern":
		l.bind(p, over, localBinding{member: nodeText(p, l.src)})
	case "pair_pattern":
		value := p.ChildByFieldName("value")
		if kindOf(l.kinds, value) == "assignment_pattern" {
			value = value.ChildByFieldName("left")
		}
		if key := p.ChildByFieldName("key"); kindOf(l.kinds, value) == "identifier" && kindOf(l.kinds, key) == "property_identifier" {
			l.bind(value, over, localBinding{member: nodeText(key, l.src)})
			return
		}
		l.pattern(value, over)
	case "assignment_pattern", "object_assignment_pattern":
		l.pattern(p.ChildByFieldName("left"), over)
	case "object_pattern", "array_pattern", "rest_pattern":
		for i := range p.NamedChildCount() {
			if c, ok := p.NamedChildAt(i); ok {
				l.patternNode(c, over)
			}
		}
	}
}

// module reads the statements of a scope whose declarations are symbols: the file's
// top level, a namespace's, or a wrapper's, whose plain variables cover own.
func (l *localNames) module(block *sitter.Node, wrappers int, own span, exposed map[string]bool) {
	for i := range block.NamedChildCount() {
		stmt, _ := block.NamedChildAt(i)
		if body := wrapperBody(l.kinds, &stmt); body != nil && wrappers > 0 {
			call, callee := wrapperCall(l.kinds, &stmt)
			l.params(callee, spanOf(callee))
			l.walk(callee.ChildByFieldName("parameters"), localScope{})
			l.module(body, wrappers-1, spanOf(body), wrapperExposes(l.kinds, &stmt, body, l.src))
			l.walk(call.ChildByFieldName("arguments"), localScope{})
			continue
		}
		if k := kindOf(l.kinds, &stmt); own != (span{}) && (k == "lexical_declaration" || k == "variable_declaration") {
			l.wrapperVariables(&stmt, own, exposed)
			continue
		}
		l.walkChildren(&stmt, localScope{function: own}, kindOf(l.kinds, &stmt))
	}
}

// wrapperVariables binds the variables a wrapper declares that are not symbols (see
// withoutPlainVariables). What it destructures is left as the file's own is: a script
// that takes its functions off a loader (`const { read } = core.load("ext:fs/read.js")`)
// means the one its directory declares.
func (l *localNames) wrapperVariables(decl *sitter.Node, own span, exposed map[string]bool) {
	for i := range decl.NamedChildCount() {
		d, _ := decl.NamedChildAt(i)
		if kindOf(l.kinds, &d) != "variable_declarator" {
			continue
		}
		name := d.ChildByFieldName("name")
		if name == nil {
			continue
		}
		if kindOf(l.kinds, name) == "identifier" && functionValue(l.kinds, &d) == nil &&
			!exposed[nodeText(name, l.src)] && !hasObjectMembers(l.kinds, d.ChildByFieldName("value"), l.src) {
			l.declarator(&d, own)
		}
		l.walk(d.ChildByFieldName("value"), localScope{})
	}
}

// walk reads what a node inside a scope binds.
func (l *localNames) walk(n *sitter.Node, sc localScope) {
	if n != nil {
		l.walkNode(*n, sc)
	}
}

// walkNode is walk taking the node by value, which keeps the nodes of a walk off the heap.
func (l *localNames) walkNode(node sitter.Node, sc localScope) {
	n := &node
	switch k := kindOf(l.kinds, n); k {
	case "lexical_declaration", "variable_declaration":
		over := sc.block
		if k == "variable_declaration" {
			over = sc.function
		}
		for i := range n.NamedChildCount() {
			if d, _ := n.NamedChildAt(i); kindOf(l.kinds, &d) == "variable_declarator" {
				l.declarator(&d, over)
			}
		}
		l.walkChildren(n, sc, k)
	case "function_declaration", "generator_function_declaration", "function_signature",
		"class_declaration", "abstract_class_declaration", "enum_declaration":
		if name := n.ChildByFieldName("name"); name != nil {
			l.bind(name, sc.block, localBinding{})
		}
		l.walkChildren(n, sc, k)
	default:
		l.walkChildren(n, sc, k)
	}
}

// walkChildren reads what the children of a node bind, opening the scope the node
// is. A statement at module scope is entered here, so that its own name is not bound.
func (l *localNames) walkChildren(n *sitter.Node, sc localScope, kind string) {
	switch kind {
	case "function_declaration", "generator_function_declaration", "function_expression", "function",
		"generator_function", "arrow_function", "method_definition":
		own := spanOf(n)
		switch kind {
		case "function_expression", "function", "generator_function":
			// Its name is its own, unless it may be what a module-scope declaration or
			// export is: there the name is the symbol's.
			if name := n.ChildByFieldName("name"); name != nil && sc.block != (span{}) {
				l.bind(name, own, localBinding{})
			}
		}
		l.params(n, own)
		sc = localScope{block: own, function: own}
		if body := n.ChildByFieldName("body"); body != nil {
			sc.function = spanOf(body)
		}
	case "class_static_block":
		sc = localScope{block: spanOf(n), function: spanOf(n)}
	case "statement_block", "switch_body", "for_statement":
		sc.block = spanOf(n)
	case "for_in_statement":
		sc.block = spanOf(n)
		switch kindOf(l.kinds, n.ChildByFieldName("kind")) {
		case "const", "let":
			l.pattern(n.ChildByFieldName("left"), sc.block)
		case "var":
			l.pattern(n.ChildByFieldName("left"), sc.function)
		}
	case "catch_clause":
		sc.block = spanOf(n)
		l.pattern(n.ChildByFieldName("parameter"), sc.block)
	case "internal_module", "module":
		// A namespace's members are written as its own declarations are.
		if body := n.ChildByFieldName("body"); body != nil {
			l.module(body, 0, span{}, nil)
		}
		return
	case "call_expression":
		l.thenBinding(n)
	case "assignment_expression":
		l.assigned(n)
	case "shorthand_property_identifier":
		if text := l.src[n.StartByte():n.EndByte()]; l.values[string(text)] != "" {
			l.handed[string(text)] = append(l.handed[string(text)], n.StartByte())
		}
		return
	case "identifier", "property_identifier", "string", "type_annotation", "comment", "template_literal_type":
		return
	}
	for i := range n.NamedChildCount() {
		if c, ok := n.NamedChildAt(i); ok {
			l.walkNode(c, sc)
		}
	}
}

// params binds a function's parameters over it.
func (l *localNames) params(fn *sitter.Node, over span) {
	if p := fn.ChildByFieldName("parameter"); p != nil { // `x => …`
		l.pattern(p, over)
		return
	}
	params := fn.ChildByFieldName("parameters")
	if params == nil {
		return
	}
	for i := range params.NamedChildCount() {
		p, _ := params.NamedChildAt(i)
		switch kindOf(l.kinds, &p) {
		case "required_parameter", "optional_parameter":
			l.pattern(p.ChildByFieldName("pattern"), over)
		}
	}
}

// declarator binds the names a variable declarator declares, each to the symbol it
// stands for when its value is a module loaded there or an object whose members are
// symbols.
func (l *localNames) declarator(d *sitter.Node, over span) {
	if over != (span{}) {
		l.bound(d.ChildByFieldName("name"), d.ChildByFieldName("value"), over)
	}
}

// bound binds a declarator's name or pattern over a scope, given its value.
func (l *localNames) bound(name, value *sitter.Node, over span) {
	kind := kindOf(l.kinds, name)
	if value != nil && kind == "array_pattern" && l.allLoaded(name, value, over) {
		return
	}
	if value == nil || (kind != "identifier" && kind != "object_pattern") {
		l.pattern(name, over)
		return
	}
	if spec, require := loadedModule(l.kinds, value, l.src); spec != "" {
		file := l.loads(spec)
		switch {
		case file == "":
			l.pattern(name, over)
		case kind == "object_pattern":
			l.members(name, over, factpath.Dir(file), file)
		case require:
			// As a require at module scope is bound (fileRefs.bindRequires).
			l.bind(name, over, localBinding{target: factpath.Dir(file) + "." + nodeText(name, l.src), module: file})
		default:
			l.bind(name, over, localBinding{module: file})
		}
		return
	}
	if kind == "identifier" {
		l.bind(name, over, localBinding{target: l.loadedMember(value, nodeText(name, l.src))})
		return
	}
	if kindOf(l.kinds, value) == "identifier" {
		obj := nodeText(value, l.src)
		if i := l.innermost([]byte(obj), value.StartByte()); i >= 0 {
			if m := l.bindings[i].module; m != "" {
				l.members(name, over, factpath.Dir(m), m)
				return
			}
		} else if root, ok := l.roots[obj]; ok {
			l.members(name, over, root, "")
			return
		}
	}
	l.pattern(name, over)
}

// loadedMember returns the symbol a member of a loaded module names, "" for any other
// value: `(await import('./run')).run`, `require('./run').run`, and `mod.run` where mod
// is bound to the module. A default export that was not read goes by the local name.
func (l *localNames) loadedMember(value *sitter.Node, local string) string {
	if kindOf(l.kinds, value) != "member_expression" {
		return ""
	}
	prop := value.ChildByFieldName("property")
	obj := value.ChildByFieldName("object")
	if prop == nil {
		return ""
	}
	var file string
	if kindOf(l.kinds, obj) == "identifier" {
		if i := l.innermost([]byte(nodeText(obj, l.src)), obj.StartByte()); i >= 0 && l.bindings[i].module != "" {
			file = l.bindings[i].module
		}
	} else if spec, _ := loadedModule(l.kinds, obj, l.src); spec != "" {
		file = l.loads(spec)
	}
	if file == "" {
		return ""
	}
	member := nodeText(prop, l.src)
	if member == "default" {
		if t, ok := l.files.defaultImport(file, local); ok {
			return t
		}
		member = local
	}
	return factpath.Dir(file) + "." + member
}

// assigned reads `({ run } = await import('./run'))` on a variable a function declared
// without a value: the variable stands for what it is given.
func (l *localNames) assigned(n *sitter.Node) {
	left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
	kind := kindOf(l.kinds, left)
	if kind != "identifier" && kind != "object_pattern" {
		return
	}
	if spec, _ := loadedModule(l.kinds, right, l.src); spec == "" && l.loadedMember(right, "") == "" {
		return
	}
	// Read the assignment as a declaration covering nothing, then move what it names
	// to the binding each name has here.
	from := len(l.bindings)
	here := span{n.StartByte(), n.StartByte()}
	l.bound(left, right, here)
	read := l.bindings[from:]
	l.bindings = l.bindings[:from]
	for name, i := range l.heads {
		if int(i) < from {
			continue
		}
		b := read[int(i)-from]
		prev := b.prev
		for int(prev) >= from { // the pattern names it twice
			prev = read[int(prev)-from].prev
		}
		if prev < 0 {
			delete(l.heads, name)
			continue
		}
		l.heads[name] = prev
		if j := l.innermost([]byte(name), n.StartByte()); j >= 0 && l.bindings[j].target == "" && l.bindings[j].module == "" {
			l.bindings[j].target, l.bindings[j].module = b.target, b.module
		}
	}
}

// members binds what an object pattern takes off owner, a module or an object whose
// members are symbols, each name to the member it is. file is the module's, for what it
// default-exports. A nested pattern or a rest names no member.
func (l *localNames) members(pattern *sitter.Node, over span, owner, file string) {
	for i := range pattern.NamedChildCount() {
		p, _ := pattern.NamedChildAt(i)
		local, key := &p, &p
		target := ""
		switch kindOf(l.kinds, &p) {
		case "pair_pattern":
			key, local = p.ChildByFieldName("key"), p.ChildByFieldName("value")
			if kindOf(l.kinds, local) == "assignment_pattern" {
				local = local.ChildByFieldName("left")
			}
			if kindOf(l.kinds, key) != "property_identifier" {
				l.pattern(local, over)
				continue
			}
			if nodeText(key, l.src) == "default" {
				key = local
				target, _ = l.files.defaultImport(file, nodeText(local, l.src))
			}
		case "object_assignment_pattern":
			local = p.ChildByFieldName("left")
			key = local
		}
		switch kindOf(l.kinds, local) {
		case "identifier", "shorthand_property_identifier_pattern":
			if target == "" {
				target = owner + "." + nodeText(key, l.src)
			}
			l.bind(local, over, localBinding{target: target})
		default:
			l.pattern(local, over)
		}
	}
}

// thenBinding binds the parameter of `import('./x').then(({ run }) => …)`, as the
// same pattern awaited would be. It is read before the function's own parameters, so
// its bindings stand.
func (l *localNames) thenBinding(call *sitter.Node) {
	fn := call.ChildByFieldName("function")
	if kindOf(l.kinds, fn) != "member_expression" {
		return
	}
	obj := fn.ChildByFieldName("object")
	if kindOf(l.kinds, obj) != "call_expression" || nodeText(fn.ChildByFieldName("property"), l.src) != "then" {
		return
	}
	spec, require := loadedModule(l.kinds, obj, l.src)
	args := call.ChildByFieldName("arguments")
	if spec == "" || require || args == nil || args.NamedChildCount() == 0 {
		return
	}
	cb := args.NamedChild(0)
	if !isFunctionValue(l.kinds, cb) {
		return
	}
	pattern := cb.ChildByFieldName("parameter") // `m => …`
	if pattern == nil {
		params := cb.ChildByFieldName("parameters")
		if params == nil || params.NamedChildCount() == 0 {
			return
		}
		pattern = params.NamedChild(0).ChildByFieldName("pattern")
	}
	kind := kindOf(l.kinds, pattern)
	if kind != "object_pattern" && kind != "identifier" {
		return
	}
	file := l.loads(spec)
	switch {
	case file == "":
	case kind == "identifier": // `.then((m) => m.default)`
		l.bind(pattern, spanOf(cb), localBinding{module: file})
	default:
		l.members(pattern, spanOf(cb), factpath.Dir(file), file)
	}
}

// loadedModule returns the specifier a value loads a module by, `await import('x')`
// `require('x')` or a test runner's `vi.importActual('x')`, `jest.requireActual('x')`,
// and whether it is a require; "" for any other value.
func loadedModule(kinds *tsutil.KindTable, value *sitter.Node, src []byte) (spec string, require bool) {
	for value != nil {
		k := kindOf(kinds, value)
		if k != "await_expression" && k != "parenthesized_expression" && k != "as_expression" {
			break
		}
		value = value.NamedChild(0)
	}
	if kindOf(kinds, value) != "call_expression" {
		return "", false
	}
	fn := value.ChildByFieldName("function")
	if kindOf(kinds, fn) == "await_expression" { // `await f<T>(x)`, as the grammar reads it
		fn = fn.NamedChild(0)
	}
	switch kindOf(kinds, fn) {
	case "import":
	case "identifier":
		require = nodeText(fn, src) == "require"
		if !require {
			return "", false
		}
	case "member_expression":
		if t := nodeText(fn, src); t != "vi.importActual" && t != "jest.requireActual" {
			return "", false
		}
	default:
		return "", false
	}
	arg := findChildByKind(kinds, value.ChildByFieldName("arguments"), "string")
	if arg == nil {
		return "", false
	}
	return strings.Trim(nodeText(arg, src), "\"'`"), require
}

// loads returns the file of the module spec names, or "" when spec names no file of
// this repository.
func (l *localNames) loads(spec string) string {
	return l.files.moduleFileOf(spec, l.relFile, l.aliases)
}

// allLoaded binds `const [{ a }, { b }] = await Promise.all([import('./a'), import('./b')])`,
// each element as a declarator of its own, and reports whether the value is that call.
func (l *localNames) allLoaded(pattern, value *sitter.Node, over span) bool {
	if kindOf(l.kinds, value) != "await_expression" {
		return false
	}
	call := value.NamedChild(0)
	if kindOf(l.kinds, call) != "call_expression" || nodeText(call.ChildByFieldName("function"), l.src) != "Promise.all" {
		return false
	}
	args := call.ChildByFieldName("arguments")
	if args == nil || args.NamedChildCount() != 1 || kindOf(l.kinds, args.NamedChild(0)) != "array" {
		return false
	}
	values := args.NamedChild(0)
	if pattern.NamedChildCount() > values.NamedChildCount() {
		return false
	}
	prev := ""
	for i := range pattern.ChildCount() {
		c, _ := pattern.ChildAt(i)
		k := kindOf(l.kinds, &c)
		if k == "," && (prev == "," || prev == "[") {
			return false // `[, b]` skips an element
		}
		prev = k
	}
	for i := range pattern.NamedChildCount() {
		l.bound(pattern.NamedChild(i), values.NamedChild(i), over)
	}
	return true
}
