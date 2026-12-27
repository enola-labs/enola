package kotlinextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// What a value is, where a call is made on it without a declared name between.
//
//	Svc().run()                        // a construction
//	h.inner.run()                      // a member of a typed value
//	shared.run()                       // a top-level property, here or in another file
//	val s = given ?: Svc()             // both sides are a Svc
//	val a = if (x) Svc() else Svc()    // so are both branches
//	for (a in services) a.run()        // services: List<Svc>
//	Svc().use { r -> r.run() }         // the receiver, handed to the lambda
//
// A type another file declares is written the way factoryreturns.go writes one: a
// member as the type before it, fieldMark and the member (`app.Holder#inner`), a
// top-level property as its canonical name and valueMark (`app.shared^`).
// resolveTypedCalls reads the marks once every file's facts are in.
//
// A name is a top-level property only when nothing nearer declares it, so every
// local, parameter, loop variable, lambda parameter and member is bound in its scope,
// to "" where its type is not known.

const (
	// fieldMark precedes a member of the type before it.
	fieldMark = "#"
	// valueMark follows the canonical name of a top-level property.
	valueMark = "^"
	// elementMark follows a name in a type scope for the type of its elements:
	// `xs[]` for `xs: List<Svc>`.
	elementMark = "[]"
)

// kotlinCollections are the types a for loop reads elements of their one type
// argument from.
var kotlinCollections = map[string]bool{
	"List": true, "MutableList": true, "ArrayList": true, "Set": true, "MutableSet": true,
	"HashSet": true, "LinkedHashSet": true, "Collection": true, "MutableCollection": true,
	"Iterable": true, "Sequence": true, "Array": true,
}

// kotlinReceiverLambdas are the functions that hand their receiver to their lambda.
var kotlinReceiverLambdas = map[string]bool{"let": true, "also": true, "use": true}

// valueType is one top-level property and its type, "" when that is not known.
type valueType struct{ file, typ string }

// expressionType is receiverType for an expression made of others.
func (w *astWalker) expressionType(n *sitter.Node) string {
	switch kindOf(n) {
	case "parenthesized_expression":
		return w.receiverType(firstNamedChild(n))
	case "unary_expression":
		// `s!!.run()`
		if last := n.Child(n.ChildCount() - 1); last != nil && nodeText(last, w.src) == "!!" {
			return w.receiverType(firstNamedChild(n))
		}
	case "as_expression":
		return w.typeCandidate(lastTypeIdentifier(firstTypeChild(n), w.src))
	case "binary_expression":
		if operatorToken(n) == "?:" && n.NamedChildCount() == 2 {
			return w.commonType(n.NamedChild(0), n.NamedChild(1))
		}
	case "if_expression":
		// The branches stand after `)` and after `else`.
		var branches []*sitter.Node
		for i := uint(1); i < n.ChildCount(); i++ {
			if p := kindOf(n.Child(i - 1)); (p == ")" || p == "else") && n.Child(i).IsNamed() {
				branches = append(branches, n.Child(i))
			}
		}
		if len(branches) == 2 {
			return w.commonType(branches[0], branches[1])
		}
	case "index_expression":
		// `parts[i].run()`: an element of a List<Part>.
		return w.collectionElement(firstNamedChild(n))
	case "block":
		return w.receiverType(kotlinUnprefixed(lastNamedChild(n)))
	}
	return ""
}

// commonType is the type both alternatives have. One that yields nothing (null, a
// return or a throw) leaves the other's.
func (w *astWalker) commonType(a, b *sitter.Node) string {
	switch {
	case kotlinYieldsNothing(a, w.src):
		return w.receiverType(kotlinUnprefixed(b))
	case kotlinYieldsNothing(b, w.src):
		return w.receiverType(kotlinUnprefixed(a))
	}
	t := w.receiverType(kotlinUnprefixed(a))
	if t == "" {
		return ""
	}
	// A construction is written with callMark, the same type declared without.
	if u := w.receiverType(kotlinUnprefixed(b)); strings.TrimSuffix(t, callMark) != strings.TrimSuffix(u, callMark) {
		return ""
	}
	return t
}

func kotlinYieldsNothing(n *sitter.Node, src []byte) bool {
	switch kindOf(n) {
	case "return_expression", "throw_expression", "break_expression", "continue_expression":
		return true
	}
	return nodeText(n, src) == "null"
}

// initializerOf returns the expression after a declaration's `=`, or nil.
func initializerOf(decl *sitter.Node) *sitter.Node {
	for i := uint(1); i < decl.ChildCount(); i++ {
		if kindOf(decl.Child(i-1)) == "=" && decl.Child(i).IsNamed() {
			return kotlinUnprefixed(decl.Child(i))
		}
	}
	return nil
}

// bindVariable records in a scope what a declaration (a variable_declaration, a
// parameter, a class_parameter) names: its type, "" when not known, and the type of
// its elements for a collection.
func (w *astWalker) bindVariable(types, ext map[string]string, decl *sitter.Node, typ string) {
	id := firstIdentifierChild(decl)
	if id == nil {
		return
	}
	name := nodeText(id, w.src)
	types[name] = typ
	if e := w.elementType(firstTypeChild(decl)); e != "" {
		types[name+elementMark] = e
	} else {
		delete(types, name+elementMark)
	}
	w.bindExt(ext, name, decl)
}

// elementType returns the type of the elements of a written collection type.
func (w *astWalker) elementType(typeNode *sitter.Node) string {
	ut := namedType(typeNode)
	name := lastTypeIdentifier(ut, w.src)
	if !kotlinCollections[name] || w.importMap[name] != "" {
		return ""
	}
	args := findChildByKind(ut, "type_arguments")
	if args == nil || args.NamedChildCount() != 1 {
		return ""
	}
	return w.typeCandidate(lastTypeIdentifier(firstTypeChild(args.NamedChild(0)), w.src))
}

// collectionElement returns the type of the elements of a name of a collection type.
func (w *astWalker) collectionElement(coll *sitter.Node) string {
	if coll == nil {
		return ""
	}
	if kotlinIsIdentifier(coll) {
		name := nodeText(coll, w.src)
		if _, local := w.localTypes[name]; local {
			return w.localTypes[name+elementMark]
		}
		for i := len(w.memberTypes) - 1; i >= 0; i-- {
			if _, ok := w.memberTypes[i][name]; ok {
				return w.memberTypes[i][name+elementMark]
			}
		}
		return ""
	}
	if navReceiverIsThis(coll, w.src) && len(w.memberTypes) > 0 {
		if member, _ := calleeName(coll, w.src); member != "" {
			return w.memberTypes[len(w.memberTypes)-1][member+elementMark]
		}
	}
	return ""
}

// declaredVariables returns the variable declarations under a node that holds only
// declarations: lambda parameters, a destructuring, a for loop's variable.
func declaredVariables(n *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	for i := uint(0); i < n.NamedChildCount(); i++ {
		switch c := n.NamedChild(i); kindOf(c) {
		case "variable_declaration":
			out = append(out, c)
		case "multi_variable_declaration":
			out = append(out, declaredVariables(c)...)
		}
	}
	return out
}

// shadow remembers what names mean in the local scope and returns the function that
// puts it back.
func (w *astWalker) shadow(names []string) func() {
	types, ext := w.localTypes, w.localExt
	type old struct {
		typ, elem, ext string
		local          bool
	}
	saved := make([]old, len(names))
	for i, n := range names {
		t, ok := types[n]
		saved[i] = old{t, types[n+elementMark], ext[n], ok}
	}
	return func() {
		for i, n := range names {
			delete(types, n)
			delete(types, n+elementMark)
			delete(ext, n)
			if saved[i].local {
				types[n] = saved[i].typ
			}
			if saved[i].elem != "" {
				types[n+elementMark] = saved[i].elem
			}
			if saved[i].ext != "" {
				ext[n] = saved[i].ext
			}
		}
	}
}

// bindScoped binds declarations for the length of a scope. typ is the type of the
// first one that writes none.
func (w *astWalker) bindScoped(decls []*sitter.Node, typ string) func() {
	names := make([]string, 0, len(decls))
	for _, d := range decls {
		if id := firstIdentifierChild(d); id != nil {
			names = append(names, nodeText(id, w.src))
		}
	}
	restore := w.shadow(names)
	for _, d := range decls {
		t := w.declaredType(d)
		if firstTypeChild(d) == nil {
			t, typ = typ, ""
		}
		w.bindVariable(w.localTypes, w.localExt, d, t)
	}
	return restore
}

// enterScope binds the names a node declares for its own subtree, and returns the
// function that ends the scope, nil when the node opens none.
func (w *astWalker) enterScope(n *sitter.Node, kind string) func() {
	switch kind {
	case "lambda_literal":
		return w.enterLambda(n)
	case "catch_block":
		return w.bindScoped([]*sitter.Node{n}, "")
	case "when_subject":
		w.bindProperty(w.localTypes, w.localExt, n)
	case "anonymous_function":
		if params := findChildByKind(n, "function_value_parameters"); params != nil {
			var decls []*sitter.Node
			for i := uint(0); i < params.NamedChildCount(); i++ {
				if p := params.NamedChild(i); kindOf(p) == "parameter" {
					decls = append(decls, p)
				}
			}
			return w.bindScoped(decls, "")
		}
	}
	return nil
}

// enterLoop binds a for loop's variable to the type of the collection's elements.
func (w *astWalker) enterLoop(loop, coll *sitter.Node) func() {
	typ := ""
	if findChildByKind(loop, "variable_declaration") != nil {
		typ = w.collectionElement(coll)
	}
	return w.bindScoped(declaredVariables(loop), typ)
}

// enterLambda binds a lambda's parameters, or the implicit `it`: to the receiver of
// `let`, `also` and `use`, and otherwise to no known type.
func (w *astWalker) enterLambda(lit *sitter.Node) func() {
	typ := w.lambdaReceiver(lit)
	params := findChildByKind(lit, "lambda_parameters")
	if params == nil {
		restore := w.shadow([]string{"it"})
		w.localTypes["it"] = typ
		delete(w.localTypes, "it"+elementMark)
		delete(w.localExt, "it")
		return restore
	}
	if findChildByKind(params, "multi_variable_declaration") != nil {
		typ = ""
	}
	return w.bindScoped(declaredVariables(params), typ)
}

// lambdaReceiver returns the type of x for the lambda of `x.let { … }`.
func (w *astWalker) lambdaReceiver(lit *sitter.Node) string {
	call := lit.Parent()
	if call != nil && kindOf(call) == "annotated_lambda" {
		call = call.Parent()
	}
	if call == nil || kindOf(call) != "call_expression" {
		return ""
	}
	callee := kotlinUnprefixed(firstNamedChild(call))
	if callee == nil || kindOf(callee) != "navigation_expression" {
		return ""
	}
	if name, _ := calleeName(callee, w.src); !kotlinReceiverLambdas[name] {
		return ""
	}
	return w.receiverType(kotlinUnprefixed(firstNamedChild(callee)))
}

// topLevelValue returns the marked name a value nothing in scope declares would have
// as a top-level property: an imported one, or one of the file's package.
func (w *astWalker) topLevelValue(name string) string {
	if target, ok := w.importMap[name]; ok {
		if target == "" {
			return ""
		}
		return target + valueMark
	}
	if _, external := w.extImports[name]; external {
		return ""
	}
	return w.dir + "." + name + valueMark
}

// memberScopes returns the types whose members a bare name may be: the receiver of
// the extension function, and the enclosing types.
func (w *astWalker) memberScopes() []string {
	var out []string
	if w.extReceiver != "" {
		out = append(out, w.extReceiver)
	}
	for i := len(w.typeStack); i > 0; i-- {
		out = append(out, w.dir+"."+strings.Join(w.typeStack[:i], "."))
	}
	return out
}

// noteValueType records the type of a top-level property on its fact. One on a
// receiver (`val Foo.shared`) is never named alone.
func (w *astWalker) noteValueType(f *facts.Fact, prop *sitter.Node) {
	if firstTypeChild(prop) != nil {
		return
	}
	types := make(map[string]string)
	w.bindProperty(types, make(map[string]string), prop)
	for name, t := range types {
		if t != "" && !strings.HasSuffix(name, elementMark) {
			f.SetProp(propValueType, t)
		}
	}
}

// collectValueTypes returns the top-level properties of each name.
func collectValueTypes(all []facts.Fact) map[string][]valueType {
	out := make(map[string][]valueType)
	typed := make(map[string]bool)
	for i := range all {
		if t := all[i].PropString(propValueType); t != "" {
			typed[all[i].Name] = true
		}
	}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || !typed[f.Name] {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolConstant, facts.SymbolVariable:
			out[f.Name] = append(out[f.Name], valueType{f.File, f.PropString(propValueType)})
		}
		f.DelProp(propValueType)
	}
	return out
}

// resolveValue is resolve for a type without callMark at its end: a member, a
// top-level property, or a type as written.
func (r returnTypes) resolveValue(t string, depth int) string {
	if name, ok := strings.CutSuffix(t, valueMark); ok {
		return r.valueOf(name, depth)
	}
	at := strings.LastIndex(t, fieldMark)
	if at < 0 {
		// `LOGGER.run()`: a capitalized name was written as a type.
		if v := r.valueOf(t, depth); v != "" && !r.classes[t] {
			return v
		}
		// `val part: Part` inside MultipartBody names MultipartBody.Part.
		if dot := strings.LastIndexByte(t, '.'); dot > 0 && !r.exists[t] && strings.HasPrefix(r.from, t[:dot+1]) {
			if nested := r.inScopeOf(r.from, t); nested != "" {
				return nested
			}
		}
		return t
	}
	recv, member := r.resolve(t[:at], depth+1), t[at+1:]
	if recv == "" {
		return ""
	}
	if owner, typ := r.member(recv, member); typ != "" {
		return r.inScopeOf(owner+"."+member, r.resolve(typ, depth+1))
	}
	if nested := recv + "." + member; r.exists[nested] {
		return nested // `Outer.Inner.parse(x)`: a type, not a member
	}
	return ""
}

// member returns the type that declares a member, typ, its companion or the nearest
// supertype, and the member's type.
func (r returnTypes) member(typ, name string) (owner, memberType string) {
	seen := map[string]bool{}
	for queue := []string{typ}; len(queue) > 0; {
		t := queue[0]
		queue = queue[1:]
		if seen[t] {
			continue
		}
		seen[t] = true
		for _, o := range []string{t, t + ".Companion"} {
			if mt := r.members[o][name]; mt != "" {
				return o, mt
			}
		}
		queue = append(queue, r.supers[t]...)
	}
	return "", ""
}

// valueOf returns the type of a top-level property: the file's own, which a private
// one of that name in another file does not touch, else the one all of them have.
func (r returnTypes) valueOf(name string, depth int) string {
	decls := r.values[name]
	if len(decls) == 0 {
		return ""
	}
	typ := decls[0].typ
	for _, d := range decls {
		if d.file == r.file {
			return r.resolve(d.typ, depth+1)
		}
		if d.typ != typ {
			typ = ""
		}
	}
	return r.resolve(typ, depth+1)
}

// shadowed reports whether a call's receiver, read as a top-level property, is a
// member of a type in whose scope the call is written.
func (r returnTypes) shadowed(c typedCall) bool {
	if len(c.scopes) == 0 {
		return false
	}
	path := c.typ[:strings.Index(c.typ, valueMark)]
	name := path[strings.LastIndexByte(path, '.')+1:]
	for _, s := range c.scopes {
		if _, t := r.member(s, name); t != "" {
			return true
		}
	}
	return false
}
