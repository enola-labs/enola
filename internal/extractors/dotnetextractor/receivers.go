package dotnetextractor

import (
	"sort"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// Calls on a receiver whose type the source declares.
//
//	private readonly ILibraryManager _libraryManager;   // a field
//	public IFileSystem FileSystem { get; }              // a property
//	class Saver(IItemRepository items) { … }            // a primary-constructor parameter
//	void Run(IEnumerable<Item> batch, ILogger log)      // a parameter
//	Folder parent = FindParent(item);                   // a local
//
// handleInvocation refuses to guess a receiver's type, and that stands: a call on
// a receiver of unknown type is still recorded bare. This is the other case, where
// nothing has to be guessed because the declaration says it. `_libraryManager.
// DeleteItem(…)` is a call on an ILibraryManager, and an edge to
// ILibraryManager.DeleteItem is what lets anything that follows calls edges get
// from a provider to the library behind the interface.
//
// The walker records the receiver's type as written and the method name;
// resolveTypedCalls binds the type like any other reference and finds the
// declaration, on the type or on a base type or interface of it.

// propTypedCalls is the walker's note to resolveTypedCalls. It never leaves the
// extractor.
const propTypedCalls = "typed_calls"

// typedCall is one call whose receiver type is declared.
type typedCall struct {
	written string // as the in-loop metric records it: `_libraryManager.DeleteItem`
	typ     string // the receiver's type as the source names it
	method  string
	// base marks `base.M(…)`: the receiver is the enclosing type's base, and typ
	// is empty.
	base bool
	// inside are the calls whose lambdas this one is made in. nested says that one of
	// them is a library's query, which translates its lambda (querychain.go).
	inside []lambdaCall
	nested bool
	// loop is set on the enumeration a foreach makes, which the source does not write as
	// a call (enumeration.go).
	loop *loopSite
}

// collectMemberTypes maps the fields, properties and primary-constructor
// parameters of a type declaration to their declared types, "" for one no call is
// followed on.
func (w *astWalker) collectMemberTypes(decl, body *sitter.Node) map[string]string {
	out := make(map[string]string)
	if params := findChildByKind(decl, "parameter_list"); params != nil {
		w.bindParameterList(out, params)
	}
	if body == nil {
		return out
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		m := body.NamedChild(i)
		switch kindOf(m) {
		case "field_declaration":
			if vd := findChildByKind(m, "variable_declaration"); vd != nil {
				w.bindVariableDeclaration(out, vd)
			}
		case "property_declaration":
			if findChildByKind(m, "explicit_interface_specifier") != nil {
				continue // not found by its name
			}
			name := m.ChildByFieldName("name")
			if name == nil {
				continue
			}
			typ := m.ChildByFieldName("type")
			out[nodeText(name, w.src)] = w.receiverTypeOf(typ)
			w.bindElements(out, nodeText(name, w.src), typ)
		}
	}
	return out
}

// receiverTypeOf is targetForType for a declaration a call may be made on. An
// array is not its element.
func (w *astWalker) receiverTypeOf(typeNode *sitter.Node) string {
	if typeNode == nil || kindOf(typeNode) == "array_type" {
		return ""
	}
	for _, name := range w.typeParams {
		if textIs(typeNode, w.src, name) {
			return libraryMark + name // a type parameter names no class called T
		}
	}
	return w.targetForType(typeNode)
}

func (w *astWalker) bindParameterList(into map[string]string, params *sitter.Node) {
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if kindOf(p) != "parameter" {
			continue
		}
		nameNode := p.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		name, typ := nodeText(nameNode, w.src), p.ChildByFieldName("type")
		into[name] = w.receiverTypeOf(typ)
		w.bindElements(into, name, typ)
	}
}

// bindVariableDeclaration records each declarator of `T a = …, b;`. With `var` the
// type is the initialiser's, where receiverType reads one.
func (w *astWalker) bindVariableDeclaration(into map[string]string, vd *sitter.Node) {
	typeNode := vd.ChildByFieldName("type")
	declared := w.receiverTypeOf(typeNode)
	implicit := typeNode != nil && kindOf(typeNode) == "implicit_type"
	for i := uint(0); i < vd.NamedChildCount(); i++ {
		d := vd.NamedChild(i)
		if kindOf(d) != "variable_declarator" {
			continue
		}
		nameNode := d.ChildByFieldName("name")
		if nameNode == nil {
			nameNode = d.NamedChild(0)
		}
		if nameNode == nil || kindOf(nameNode) != "identifier" {
			continue
		}
		name := nodeText(nameNode, w.src)
		t := declared
		if implicit {
			t = ""
			if v := initializer(d); v != nil {
				t = w.receiverType(v)
			}
		}
		w.bindElements(into, name, typeNode)
		into[name] = t // "" hides a typed member of the name
	}
}

// initializer returns the expression a declarator is initialised with.
// The grammar puts it in an equals_value_clause, or, in the version this extractor
// is built with, directly after the name's `=`.
func initializer(declarator *sitter.Node) *sitter.Node {
	afterEquals := false
	for i := uint(0); i < declarator.ChildCount(); i++ {
		c, ok := declarator.ChildAt(i)
		if !ok {
			continue
		}
		if afterEquals && c.IsNamed() {
			found := c // a copy, so c itself stays on the stack
			return &found
		}
		kind := kindOf(&c)
		if kind == "equals_value_clause" && c.NamedChildCount() == 1 {
			return c.NamedChild(0)
		}
		afterEquals = kind == "="
	}
	return nil
}

// noteDeclaration records the locals a statement declares, as the walk passes it.
func (w *astWalker) noteDeclaration(node *sitter.Node, kind string) {
	if w.localTypes == nil {
		return
	}
	switch kind {
	case "local_declaration_statement", "using_statement":
		if vd := findChildByKind(node, "variable_declaration"); vd != nil {
			w.bindVariableDeclaration(w.localTypes, vd)
		}
	case "foreach_statement":
		left := node.ChildByFieldName("left")
		if left == nil || kindOf(left) != "identifier" {
			return
		}
		typ := node.ChildByFieldName("type")
		t := w.receiverTypeOf(typ)
		if typ != nil && kindOf(typ) == "implicit_type" {
			t = w.collectionElement(node.ChildByFieldName("right"))
		}
		w.localTypes[nodeText(left, w.src)] = t
	}
}

// receiverType returns the declared type of a call's receiver, or "".
func (w *astWalker) receiverType(recv *sitter.Node) string {
	if recv == nil {
		return ""
	}
	switch kindOf(recv) {
	case "identifier":
		name := nodeText(recv, w.src)
		if t, ok := w.localTypes[name]; ok {
			return t
		}
		for i := len(w.memberTypes) - 1; i >= 0; i-- {
			if t, ok := w.memberTypes[i][name]; ok {
				return t
			}
		}
		if !isTypeNameShaped(recv, name) {
			return w.otherHalfMember(name)
		}
	case "invocation_expression", "await_expression":
		// `Factory.Make().Run()`: what the call returns (factoryreturns.go).
		return w.callResultType(recv)
	case "member_access_expression":
		o, n := recv.ChildByFieldName("expression"), recv.ChildByFieldName("name")
		if o == nil || n == nil {
			return ""
		}
		// `this._repo.Save(x)`
		if isThis(o, w.src) {
			if len(w.memberTypes) == 0 {
				return ""
			}
			name := nodeText(n, w.src)
			if t, ok := w.memberTypes[len(w.memberTypes)-1][name]; ok {
				return t
			}
			return w.otherHalfMember(name)
		}
		// `h.Inner.Run()`, `Holder.Shared.Run()`: a member of a typed receiver or of a
		// type, marked.
		owner := w.receiverType(o)
		if k := kindOf(o); owner == "" && (k == "identifier" || k == "generic_name") && isTypeNameShaped(o, nodeText(o, w.src)) {
			owner = w.receiverTypeOf(o)
			if t := w.otherHalfMember(orType + nodeText(o, w.src)); t != "" && k == "identifier" && !strings.HasPrefix(owner, libraryMark) {
				owner = t
			}
		}
		if owner != "" {
			return owner + memberMark + nodeText(n, w.src)
		}
	default:
		return w.expressionType(recv)
	}
	return ""
}

// otherHalfMember is the type of a name no scope of this file declares, inside a
// `partial` type: a member that another file's half, or a base type, may declare.
// resolveCallMarks reads it once the halves are merged. "" outside a partial type.
func (w *astWalker) otherHalfMember(name string) string {
	for i := len(w.partialStack) - 1; i >= 0; i-- {
		if w.partialStack[i] {
			return boundMark + w.canonicalName(strings.Join(w.typeStack[:i+1], ".")) + memberMark + name
		}
	}
	return ""
}

// isThis reports whether an expression is `this`. The grammar parses it as an
// anonymous `this` token, where older grammars had a this_expression node.
func isThis(n *sitter.Node, src []byte) bool {
	return kindOf(n) == "this_expression" || textIs(n, src, "this")
}

// untypedMember returns the member a receiver names, `this.x` or a bare `x` that is
// no local, when no enclosing type declares it: one a base type may. "" otherwise.
func (w *astWalker) untypedMember(recv *sitter.Node) string {
	if recv == nil || len(w.typeStack) == 0 {
		return ""
	}
	var name string
	switch kindOf(recv) {
	case "identifier":
		name = nodeText(recv, w.src)
		if _, local := w.localTypes[name]; local {
			return ""
		}
	case "member_access_expression":
		o, n := recv.ChildByFieldName("expression"), recv.ChildByFieldName("name")
		if o == nil || n == nil || !isThis(o, w.src) {
			return ""
		}
		name = nodeText(n, w.src)
	default:
		return ""
	}
	for i := len(w.memberTypes) - 1; i >= 0; i-- {
		if _, ok := w.memberTypes[i][name]; ok {
			return ""
		}
	}
	return name
}

// noteTypedCall records a call on a receiver of declared type against the member
// being walked.
func (w *astWalker) noteTypedCall(written, typ, method string) {
	if w.metrics == nil || typ == "" {
		return
	}
	w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{written: written, typ: typ, method: method, inside: w.insideQueries})
}

// noteBaseCall records `base.M(…)` against the member being walked. The walker
// binds it to this type's own M, the only M it knows, so nothing that follows
// calls edges got from an override to what it extends: `base.Update(item)` saved
// the list to disk, and the override carried no I/O.
func (w *astWalker) noteBaseCall(method string) {
	if w.metrics == nil {
		return
	}
	w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{written: "base." + method, method: method, base: true})
}

// resolveTypedCalls turns the walker's notes into calls edges. resolve binds a
// type name as written from a namespace, as it does for every other reference.
//
// The method is looked for on the type and then up its base types and interfaces,
// nearest first, and the edge is made only when it lands on a declaration. The
// same name replaces the written text in the in-loop lists, so the performance
// analyzer reads a resolved callee where it read `_libraryManager.DeleteItem`.
//
// A receiver whose type does not resolve is a library's, and the call is classed
// by that library's member: named in io_calls, which makes the member io_direct,
// or, when it is in a loop and does no I/O, in pure_calls, which the performance
// analyzer takes over a reading of the name.
func resolveTypedCalls(all []facts.Fact, resolve func(target, fromNS string) (string, bool)) {
	exists := make(map[string]bool, len(all))
	supers := make(map[string][]string)
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		exists[f.Name] = true
		for _, r := range f.Relations {
			if r.Kind == facts.RelImplements {
				supers[f.Name] = append(supers[f.Name], r.Target)
			}
		}
	}
	declaring := func(typ, method string) string {
		seen := map[string]bool{}
		for queue := []string{typ}; len(queue) > 0; {
			t := queue[0]
			queue = queue[1:]
			if seen[t] {
				continue
			}
			seen[t] = true
			if exists[t+"."+method] {
				return t + "." + method
			}
			queue = append(queue, supers[t]...)
		}
		return ""
	}

	resolveCallMarks(all, supers, resolve, declaring)

	// Which declarations make a library I/O call, before any is marked: see
	// overloadedWithoutIO.
	makesIO := make(map[int]bool)
	for i := range all {
		calls, _ := all[i].PropAny(propTypedCalls).([]typedCall)
		fromNS, _ := all[i].PropAny("namespace").(string)
		for _, c := range calls {
			if c.base {
				continue
			}
			if _, written, known := boundType(c.typ, fromNS, resolve); !known && c.class(written) == csCallIO {
				makesIO[i] = true
				break
			}
		}
	}
	mixed := overloadedWithoutIO(all, makesIO)

	for i := range all {
		f := &all[i]
		calls, ok := f.PropAny(propTypedCalls).([]typedCall)
		if !ok {
			continue
		}
		f.DelProp(propTypedCalls)
		fromNS, _ := f.PropAny("namespace").(string)
		rename := make(map[string]string)
		ioCalls := make(map[string]bool)
		pureCalls := make(map[string]bool)
		for _, c := range calls {
			if c.base {
				// The nearest declaration above the enclosing type.
				if dot := strings.LastIndexByte(f.Name, '.'); dot > 0 {
					for _, super := range supers[f.Name[:dot]] {
						if target := declaring(super, c.method); target != "" && target != f.Name {
							if !f.HasRelation(facts.RelCalls, target) {
								f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
							}
							break
						}
					}
				}
				continue
			}
			typ, written, known := boundType(c.typ, fromNS, resolve)
			if c.loop != nil {
				if !known && c.class(written) == csCallIO {
					ioCalls[c.written] = true
					c.loop.record(f, c.written)
				}
				continue
			}
			if !known {
				// A library's type: the call is what that library's member is
				// (ioprim.go).
				switch c.class(written) {
				case csCallIO:
					ioCalls[c.written] = true
				case csCallPure:
					pureCalls[c.written] = true
				}
				continue
			}
			target := declaring(typ, c.method)
			if target == "" || target == f.Name {
				continue
			}
			if !f.HasRelation(facts.RelCalls, target) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
			if own := typ + "." + c.method; target != own {
				// Inherited: keep the type it was called on (PropInheritedCalls).
				f.AddInheritedCalls(own)
			}
			rename[c.written] = target
		}
		// A call that does no I/O is worth recording only where its name would be
		// read: in a loop.
		var pure []string
		for _, key := range []string{"calls_in_loop", "calls_in_scaling_loop"} {
			if list, ok := f.PropAny(key).([]string); ok {
				for j, c := range list {
					if to, ok := rename[c]; ok {
						list[j] = to
					} else if pureCalls[c] && !ioCalls[c] {
						pureCalls[c] = false
						pure = append(pure, c)
					}
				}
			}
		}
		if len(pure) > 0 {
			sort.Strings(pure)
			f.SetProp("pure_calls", pure)
		}
		if len(ioCalls) > 0 {
			names := make([]string, 0, len(ioCalls))
			for c := range ioCalls {
				names = append(names, c)
			}
			sort.Strings(names)
			if !mixed[f.Name] {
				f.SetProp("io_direct", true)
			}
			f.SetProp("io_calls", names)
		}
	}
}

// overloadedWithoutIO returns the names borne by several declarations of which at
// least one makes no library I/O call and is not io_direct already.
//
// Overloads share one fact name, and performs_io travels by name. `toJsonNode(Path)`
// reads a file and `toJsonNode(String)` parses a string: marking the name
// io_direct for the first would make every caller of the second reach I/O, and a
// utility class has exactly this shape. So a library call makes an overloaded
// name io_direct only when every overload makes one, is io_direct already, or
// delegates to another overload. The call is still named in io_calls on the
// overload that makes it.
func overloadedWithoutIO(all []facts.Fact, makesIO map[int]bool) map[string]bool {
	count := make(map[string]int)
	io := make(map[string]int)
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		count[f.Name]++
		// An overload that hands on to another of the same name does what that
		// one does: `execute(String...)` looping over `execute(String, boolean)`.
		if direct, _ := f.PropAny("io_direct").(bool); direct || makesIO[i] || f.HasRelation(facts.RelCalls, f.Name) {
			io[f.Name]++
		}
	}
	out := make(map[string]bool)
	for name, n := range count {
		if n > 1 && io[name] < n {
			out[name] = true
		}
	}
	return out
}
