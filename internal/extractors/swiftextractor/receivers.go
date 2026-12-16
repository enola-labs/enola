package swiftextractor

import (
	"slices"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// Calls on a receiver whose type the source states.
//
//	func didPrepare(_ urlRequest: URLRequest, for request: Request) {
//	    request.didPrepare(urlRequest)            // Request's, not Session's
//	    let task = request.task(for: urlRequest, using: session)
//	}
//	let prepared: URLRequest = …
//	try prepared.validate()                       // an extension of URLRequest
//
// A member call is bound in resolveMethodCalls by its name alone, which works while
// one type in the project declares a method of that name and leaves the call bare
// once two do, which is when it matters most. Where the receiver's type is written
// down (self, a parameter, a let or var with a type annotation or a constructor
// call) the call is bound to the method that type, one of its extensions or the
// nearest of its supertypes declares. A receiver of any other kind is left to
// resolveMethodCalls as before.

// propTypedCalls holds the walker's notes to resolveTypedCalls on a function fact.
const propTypedCalls = "swift_typed_calls"

// swiftTypedCall is one member call whose receiver's type is stated.
type swiftTypedCall struct {
	typ    string // simple type name
	method string
	// stated marks a receiver that is a value of typ (a parameter, a local or a
	// stored property), as opposed to self or a type; bare marks such a call whose
	// bare edge the walker left to resolveTypedCalls.
	stated, bare bool
	// owner and prop name a property of owner, the type an extension extends, that
	// the walk could not type; bounds are the generic bounds in scope there. typ is
	// filled from the property's declaration (extensionmembers.go).
	owner, prop string
	bounds      map[string]string
}

// statedType reduces a written type to the simple name of the type a value of it
// has: `Request?` and `Request!` are a Request, `[Request]` and a tuple none.
func statedType(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	t := strings.TrimSpace(nodeText(node, src))
	t = strings.TrimRight(t, "?!")
	// `(any Store)?`: the parentheses only group the optional's wrapped type.
	if inner, ok := strings.CutPrefix(t, "("); ok && strings.HasSuffix(inner, ")") &&
		!strings.ContainsAny(inner, ",") && !strings.Contains(inner, "->") {
		t = strings.TrimSpace(strings.TrimSuffix(inner, ")"))
	}
	if t == "" || strings.ContainsAny(t[:1], "[(") {
		return ""
	}
	// A metatype, T.Type, is a value whose members are T's: a static method call,
	// or a #selector naming T's method in a swizzle (objcroots.go).
	t = strings.TrimSuffix(t, ".Type")
	// An opaque or existential type, `some Store` or `any Store`, is a value of a
	// type conforming to Store: its members are Store's requirements.
	if rest, ok := strings.CutPrefix(t, "some "); ok {
		t = strings.TrimSpace(rest)
	} else if rest, ok := strings.CutPrefix(t, "any "); ok {
		t = strings.TrimSpace(rest)
	}
	if name := extractTypeName(t); isTypeName(name) {
		return name
	}
	return ""
}

// bindParameters records a function's typed parameters by their internal name.
func (w *astWalker) bindParameters(fn *sitter.Node) {
	w.localTypes = make(map[string]string)
	for i := uint(0); i < fn.ChildCount(); i++ {
		p := fn.Child(i)
		if kindOf(p) != "parameter" {
			continue
		}
		name := p.ChildByFieldName("name")
		if name == nil {
			continue
		}
		if t := statedType(parameterTypeNode(p), w.src); t != "" {
			w.localTypes[nodeText(name, w.src)] = t
		}
		if et := arrayElementType(parameterTypeNode(p), w.src); et != "" {
			w.localTypes[elemKey(nodeText(name, w.src))] = et
		}
	}
}

// elemKey is the key under which localTypes and memberTypes hold the element type
// of a name whose stated type is an array, `[T]`. No Swift name starts with "[",
// so it cannot meet a name's own key.
func elemKey(name string) string { return "[]" + name }

// arrayElementType reduces a written array type, `[T]`, `[T]?`, `Array<T>` or
// `inout [T]`, to the simple name of its element type; "" for any other type, a
// dictionary and a nested array among them.
func arrayElementType(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	t := strings.TrimSpace(nodeText(node, src))
	t = strings.TrimSpace(strings.TrimPrefix(t, "inout "))
	t = strings.TrimRight(t, "?!")
	inner := ""
	switch {
	case strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]"):
		inner = t[1 : len(t)-1]
	case strings.HasPrefix(t, "Array<") && strings.HasSuffix(t, ">"):
		inner = strings.TrimSuffix(strings.TrimPrefix(t, "Array<"), ">")
	case strings.HasPrefix(t, "ContiguousArray<") && strings.HasSuffix(t, ">"):
		inner = strings.TrimSuffix(strings.TrimPrefix(t, "ContiguousArray<"), ">")
	}
	inner = strings.TrimSpace(inner)
	if inner == "" || strings.ContainsAny(inner, "[](<>:,?!") || strings.Contains(inner, " ") {
		return ""
	}
	if name := extractTypeName(inner); isTypeName(name) {
		return name
	}
	return ""
}

// annotatedElementType is the element type a let or var's annotation states, "" when
// it states no array.
func (w *astWalker) annotatedElementType(prop *sitter.Node) string {
	if ta := findChildByKind(prop, "type_annotation"); ta != nil {
		return arrayElementType(firstTypeNode(ta), w.src)
	}
	return ""
}

// elementTypeOf is the element type of the array a value written as a name or a
// member of self is stated to be. A local or parameter of that name shadows the
// enclosing type's property even when it states no array.
func (w *astWalker) elementTypeOf(target *sitter.Node) string {
	switch kindOf(target) {
	case "simple_identifier":
		name := nodeText(target, w.src)
		if et, ok := w.localTypes[elemKey(name)]; ok {
			return et
		}
		if _, ok := w.localTypes[name]; ok {
			return ""
		}
		return w.memberTypes[elemKey(name)]
	case "navigation_expression":
		inner := target.ChildByFieldName("target")
		if inner == nil {
			inner = firstNamedChild(target)
		}
		if inner == nil || kindOf(inner) != "self_expression" && nodeText(inner, w.src) != "self" {
			return ""
		}
		return w.memberTypes[elemKey(swiftNavigationMember(target, w.src))]
	}
	return ""
}

// propertyType returns a let or var's name and the type it states: its annotation, or
// the type it is constructed from (`let cache = Cache()`, `Cache<Key>()`); "" for none.
func (w *astWalker) propertyType(prop *sitter.Node) (string, string) {
	nameNode := propertyNameNode(prop, w.src)
	if nameNode == nil {
		return "", ""
	}
	t := ""
	if ta := findChildByKind(prop, "type_annotation"); ta != nil {
		t = statedType(firstTypeNode(ta), w.src)
	} else if v := prop.ChildByFieldName("value"); v != nil {
		t = w.constructedType(v)
	}
	return nodeText(nameNode, w.src), t
}

// constructedType is the simple name of the type a construction makes: `Cache()`, or
// with type arguments `Cache<Key>()`, which the grammar reads as a node of its own.
func (w *astWalker) constructedType(v *sitter.Node) string {
	name := ""
	switch kindOf(v) {
	case "call_expression":
		if callee := firstNamedChild(v); callee != nil && kindOf(callee) == "simple_identifier" {
			name = nodeText(callee, w.src)
		}
	case "constructor_expression":
		ct := v.ChildByFieldName("constructed_type")
		if ct == nil || kindOf(ct) != "user_type" {
			return ""
		}
		for i := uint(0); i < ct.NamedChildCount(); i++ {
			if c := ct.NamedChild(i); kindOf(c) == "type_identifier" {
				name = nodeText(c, w.src)
			}
		}
	}
	if isTypeName(name) {
		return name
	}
	return ""
}

// bindLocal records the type a local let or var states. A local of no stated type
// shadows a typed name, the enclosing type's stored property among them.
func (w *astWalker) bindLocal(prop *sitter.Node) {
	if name, t := w.propertyType(prop); name != "" {
		w.localTypes[name] = t
		w.localTypes[elemKey(name)] = w.annotatedElementType(prop)
	}
}

// walkConditional walks an if or guard statement with the names its condition
// binds typed (conditionBindings): an if's in its body, until its else; a guard's
// after it. The condition itself still sees the names it shadows
// (`guard let group = group?.toDomain()`).
func (w *astWalker) walkConditional(stmt *sitter.Node, guard bool) {
	binds := w.conditionBindings(stmt)
	var restore func()
	applied := false
	for i := uint(0); i < stmt.ChildCount(); i++ {
		c := stmt.Child(i)
		switch k := kindOf(c); {
		case guard:
		case k == "else":
			if restore != nil {
				restore()
				restore = nil
			}
		case (k == "{" || k == "statements") && !applied:
			restore = w.applyBindings(binds)
			applied = true
		}
		w.walkForCalls(c)
	}
	if guard {
		w.applyBindings(binds)
	} else if restore != nil {
		restore()
	}
}

// conditionBinding is one name an if or guard condition binds, and its type.
type conditionBinding struct{ name, typ string }

// conditionBindings returns the names an if or guard condition binds: by a cast
// (`if let cell = cell as? ExpandableCell`) the cast's type, by unwrapping a name
// (`if let api = api`) that name's, else none, so the name no longer has the type
// of what it shadows. `if let cell` binds nothing new.
func (w *astWalker) conditionBindings(stmt *sitter.Node) []conditionBinding {
	var out []conditionBinding
	for i := uint(0); i+2 < stmt.ChildCount(); i++ {
		// bound_identifier, then `=` and the value, all condition children.
		if stmt.FieldNameForChild(uint32(i)) != "bound_identifier" || kindOf(stmt.Child(i+1)) != "=" ||
			stmt.FieldNameForChild(uint32(i+2)) != "condition" {
			continue
		}
		value := stmt.Child(i + 2)
		t := ""
		switch kindOf(value) {
		case "as_expression":
			if op := findChildByKind(value, "as_operator"); op != nil && nodeText(op, w.src) != "as" {
				t = statedType(value.ChildByFieldName("name"), w.src)
			}
		case "simple_identifier", "navigation_expression":
			t = w.valueType(value)
		}
		out = append(out, conditionBinding{nodeText(stmt.Child(i), w.src), t})
	}
	return out
}

// applyBindings types the bound names and returns what restores them.
func (w *astWalker) applyBindings(binds []conditionBinding) func() {
	type prev struct {
		typ string
		had bool
	}
	saved := map[string]prev{}
	for _, b := range binds {
		// A bound name is no array the walk knows of: its element key is cleared too.
		for _, key := range []string{b.name, elemKey(b.name)} {
			if _, ok := saved[key]; !ok {
				t, had := w.localTypes[key]
				saved[key] = prev{t, had}
			}
		}
		w.localTypes[b.name] = b.typ
		w.localTypes[elemKey(b.name)] = ""
	}
	return func() {
		for name, p := range saved {
			if p.had {
				w.localTypes[name] = p.typ
			} else {
				delete(w.localTypes, name)
			}
		}
	}
}

// memberTypesOf maps the stored properties a type body declares to the types they
// state, for calls the type's methods make on them: `useCase.execute()`, or
// `self.useCase.execute()`, inside a closure as anywhere else.
func (w *astWalker) memberTypesOf(body *sitter.Node) map[string]string {
	out := map[string]string{}
	for i := uint(0); i < body.ChildCount(); i++ {
		if c := body.Child(i); kindOf(c) == "property_declaration" {
			if name, t := w.propertyType(c); name != "" && t != "" {
				out[name] = t
			} else if et := w.annotatedElementType(c); name != "" && et != "" {
				out[elemKey(name)] = et
			}
		}
	}
	return out
}

// receiverType is the simple type name of a navigation callee's direct receiver
// when the source states it: a typed parameter or local, or a stored property of the
// enclosing type, named bare or through self.
func (w *astWalker) receiverType(callee *sitter.Node) string {
	if w.localTypes == nil || callee == nil || kindOf(callee) != "navigation_expression" {
		return ""
	}
	target := callee.ChildByFieldName("target")
	if target == nil {
		target = firstNamedChild(callee)
	}
	return w.valueType(target)
}

// valueType is the stated type of a value written as a name or a member of self, a
// generic parameter's being its constraint (generics.go).
func (w *astWalker) valueType(target *sitter.Node) string {
	if t := w.statedValueType(target); t != "" {
		return w.boundOf(t)
	}
	return ""
}

func (w *astWalker) statedValueType(target *sitter.Node) string {
	if target == nil {
		return ""
	}
	switch kindOf(target) {
	case "simple_identifier":
		name := nodeText(target, w.src)
		if t, ok := w.localTypes[name]; ok {
			return t
		}
		return w.memberTypes[name]
	case "navigation_expression":
		// self.useCase.execute(): the receiver is self's stored property.
		inner := target.ChildByFieldName("target")
		if inner == nil {
			inner = firstNamedChild(target)
		}
		if inner == nil || kindOf(inner) != "self_expression" && nodeText(inner, w.src) != "self" {
			return ""
		}
		text := nodeText(target, w.src)
		return w.memberTypes[text[strings.LastIndexByte(text, '.')+1:]]
	}
	return ""
}

// noteTypedCall records a member call on a receiver of stated type against the
// function being walked.
func (w *astWalker) noteTypedCall(typ, method string) {
	if typ == "" || method == "" || isCapitalized(method) {
		return
	}
	idx := w.currentOwner()
	if idx < 0 {
		return
	}
	notes, _ := w.out[idx].PropAny(propTypedCalls).([]swiftTypedCall)
	w.out[idx].SetProp(propTypedCalls, append(notes, swiftTypedCall{typ: typ, method: method}))
}

// noteStatedReceiverCall records a member call on a parameter, local or stored
// property of stated type. Its bare edge, which resolveMethodCalls binds by name,
// is written in resolveTypedCalls once it is known whether the repository declares
// the type.
func (w *astWalker) noteStatedReceiverCall(typ, method string) {
	if method == "" || isCapitalized(method) {
		return
	}
	idx := w.currentOwner()
	if idx < 0 {
		return
	}
	bare := !w.typedReceiversOnly && !swiftBuiltins[method] && !swiftIterators[method] && !swiftCheapMethods[method]
	notes, _ := w.out[idx].PropAny(propTypedCalls).([]swiftTypedCall)
	w.out[idx].SetProp(propTypedCalls, append(notes, swiftTypedCall{typ: typ, method: method, stated: true, bare: bare}))
}

// resolveTypedCalls binds each noted call to the method its receiver's type
// declares, replacing the bare edge the walker wrote for it, or adding the edge
// where the walker skipped the name. A production caller sees production
// declarations only (scope.go).
//
// A call on a value of a type no declaration of the repository names
// (`config.int(forKey:)` on an imported `ConfigReader`) is a framework call. When
// only classes and structs of the repository declare a method of its name, it gets
// no edge, as a call rooted at such a type (resolveRootedCalls). When an extension
// or a protocol extension declares one too, the bare edge is kept and binds by name
// as before: which of them a foreign value has is not known here, and choosing the
// one open method bound `engine.run()` to an extension of an unrelated framework
// class. A generic parameter, an associated type, Any and AnyObject are not
// foreign: their members are a constraint's or any class's. Nor is a name any Swift
// source declares a type of by its text (declared), so a type the parser lost keeps
// the bare-name binding. The calling member does not count as such an extension:
// its own type's values resolve to it above, and the call of its own name on a
// value of another framework type is that type's method (`self.publisher.assign(to:)`
// inside `extension Signal { func assign(toCombine:) }` is Combine's assign), not a
// call to itself. Nor does a member of a protocol the repository declares, unless
// the repository makes the type conform to it (`extension ConfigReader: Shiny {}`),
// as for a call on the type itself (staticCandidates).
func resolveTypedCalls(allFacts []facts.Fact, hier *swiftHierarchies, index *swiftIndexes, declared map[string]bool) {
	assoc := associatedTypeSet(allFacts)
	members := collectMemberTypes(allFacts)
	for i := range allFacts {
		f := &allFacts[i]
		notes, ok := f.PropAny(propTypedCalls).([]swiftTypedCall)
		if !ok {
			continue
		}
		f.DelProp(propTypedCalls)
		h := hier.forFile(f.File)
		ix := index.forFile(f.File)
		for _, n := range notes {
			if n.prop != "" {
				if n.typ = members.typeOf(n); n.typ == "" {
					// Not typed by its declaration: the bare edge, as the walker
					// wrote it before.
					if n.bare && !f.HasRelation(facts.RelCalls, n.method) {
						f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: n.method})
					}
					continue
				}
			}
			target := h.resolve(n.typ, n.method, f.Name)
			if n.bare && (target == "" || target == f.Name) {
				// The bare edge, for resolveMethodCalls to bind by name, unless the
				// type is foreign and only classes and structs of the repository
				// declare the name.
				foreign := len(ix.owners[n.typ]) == 0 && !declared[n.typ] && !assoc[n.typ] && !anyType[n.typ]
				if target == "" && foreign && !slices.ContainsFunc(ix.openMethods(n.method), func(m string) bool { return m != f.Name && ix.reachableFrom(n.typ, m) }) {
					continue
				}
				if !f.HasRelation(facts.RelCalls, n.method) {
					f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: n.method})
				}
				continue
			}
			if target == "" || target == f.Name {
				continue
			}
			for j := range f.Relations {
				if r := &f.Relations[j]; r.Kind == facts.RelCalls && r.Target == n.method {
					f.Relations = append(f.Relations[:j], f.Relations[j+1:]...)
					break
				}
			}
			if !f.HasRelation(facts.RelCalls, target) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
			if spelled := h.inheritedSpelling(n.typ, n.method, f.Name); spelled != "" {
				// Inherited: keep the type it was called on (PropInheritedCalls).
				f.AddInheritedCalls(spelled)
			}
			if d := h.extendedDeclaration(target, f.Name); d != "" && d != f.Name && !f.HasRelation(facts.RelCalls, d) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: d})
			}
		}
	}
}

// anyType holds the types whose values can have any method: AnyObject dispatches
// an @objc method of any class by name.
var anyType = map[string]bool{"Any": true, "AnyObject": true}

// associatedTypeSet returns the associated type names the repository's protocols
// declare.
func associatedTypeSet(allFacts []facts.Fact) map[string]bool {
	out := map[string]bool{}
	for i := range allFacts {
		if s, _ := allFacts[i].PropAny(propAssociatedTypes).(string); s != "" {
			for _, a := range strings.Split(s, ",") {
				out[a] = true
			}
		}
	}
	return out
}

// Calls rooted at a type name.
//
//	Bundle.module.path(forResource: "Words", ofType: "db")
//	SHA256.hash(data: payload)
//	Text("Title").adaptiveFont(.matter, size: 16)
//	Repo.shared.fetch()
//
// The method a member call names is bound in resolveMethodCalls by its name alone
// when one declaration in the repository has it. Rooted at a type the repository
// does not declare, the call is on a framework value, and the one in-repo `path` or
// `hash` a class or struct of the repository declares is somebody else's: binding it
// added a call and a module edge to an unrelated package. Such a value can still
// reach a method the repository adds to a framework type or protocol
// (`extension View { func adaptiveFont(...) }`, `extension Bundle`). So a call rooted
// at an undeclared type binds only to a method whose owner is not a class or struct
// of the repository. A chain that reaches the repository's code (scope.go,
// reachesRepo) binds by name as before, and so does a call on a value of unknown
// type (`coordinator.show()`), which is not rooted at a type.

// propRootedCalls holds the walker's notes to resolveRootedCalls on a fact.
const propRootedCalls = "swift_rooted_calls"

// swiftRootedCall is one member call whose receiver chain starts at a type name.
type swiftRootedCall struct {
	root   string
	via    []string // the members between root and method: `module` in Bundle.module.path()
	method string
}

// noteRootedCall records a member call whose receiver chain starts at the type name
// root. Self is the enclosing type, always the repository's.
func (w *astWalker) noteRootedCall(callee *sitter.Node, root, method string) {
	if root == "Self" {
		w.addTentativeMethodCall(method)
		return
	}
	if method == "" || isCapitalized(method) || swiftBuiltins[method] || swiftIterators[method] || swiftCheapMethods[method] {
		return
	}
	idx := w.currentOwner()
	if idx < 0 {
		return
	}
	notes, _ := w.out[idx].PropAny(propRootedCalls).([]swiftRootedCall)
	call := swiftRootedCall{root: root, via: chainMembers(callee.ChildByFieldName("target"), w.src), method: method}
	w.out[idx].SetProp(propRootedCalls, append(notes, call))
}

// noteLocalRootedCall records a member call on a local constant read from a chain
// rooted at a type, `let center = NotificationCenter.default` then
// `center.addObserver(…)`, as the call written out would be:
// `NotificationCenter.default.addObserver(…)`, a framework call where the
// repository does not declare the root (resolveRootedCalls). It reports whether
// the call was noted.
func (w *astWalker) noteLocalRootedCall(callee *sitter.Node, method string) bool {
	target := callee.ChildByFieldName("target")
	if target == nil || kindOf(target) != "simple_identifier" {
		return false
	}
	decl := w.localBinding(callee, nodeText(target, w.src))
	if decl == nil || findChildByKind(decl, "type_annotation") != nil {
		return false
	}
	if vb := findChildByKind(decl, "value_binding_pattern"); vb == nil || !strings.HasPrefix(nodeText(vb, w.src), "let") {
		return false // a var may hold anything later
	}
	v := decl.ChildByFieldName("value")
	if v == nil || (kindOf(v) != "navigation_expression" && kindOf(v) != "call_expression") {
		return false
	}
	root := navigationRoot(v, w.src)
	if !isCapitalized(root) || root == "Self" || w.boundOf(root) != root || genericParamInScope(v, root, w.src) {
		return false
	}
	if head, _, _ := strings.Cut(nodeText(v, w.src), "."); strings.Contains(head, "<") {
		return false // Unmanaged<T>.fromOpaque(p).takeUnretainedValue() is a T
	}
	via := chainMembers(v, w.src)
	if len(via) == 0 {
		return false // `let x = Type()` is a construction, typed by propertyType
	}
	if method == "" || isCapitalized(method) || swiftBuiltins[method] || swiftIterators[method] || swiftCheapMethods[method] {
		return true // as noteRootedCall: such a name records nothing
	}
	idx := w.currentOwner()
	if idx < 0 {
		return true
	}
	notes, _ := w.out[idx].PropAny(propRootedCalls).([]swiftRootedCall)
	w.out[idx].SetProp(propRootedCalls, append(notes, swiftRootedCall{root: root, via: via, method: method}))
	return true
}

// chainMembers returns the member names a receiver chain passes through, from the
// outermost in: `af` for SecPolicy.af, `make` and `shared` for Repo.shared.make().
func chainMembers(node *sitter.Node, src []byte) []string {
	var out []string
	for node != nil {
		switch kindOf(node) {
		case "navigation_expression":
			suffix := node.ChildByFieldName("suffix")
			if suffix == nil {
				suffix = findChildByKind(node, "navigation_suffix")
			}
			if suffix != nil {
				if id := findFirstIdentifier(suffix, src); id != nil {
					out = append(out, nodeText(id, src))
				}
			}
			target := node.ChildByFieldName("target")
			if target == nil {
				target = firstNamedChild(node)
			}
			node = target
		case "call_expression":
			node = firstNamedChild(node)
		default:
			return out
		}
	}
	return out
}

// resolveRootedCalls writes the edge for each noted call, against the declarations
// the calling file sees (scope.go). A chain that reaches the repository gets the
// bare edge, for resolveTypedCalls and resolveMethodCalls to bind as any member
// call. Any other binds among openCandidates: one is bound, several stay bare, none
// gets no edge. A call on the type itself binds no member of a protocol the
// repository declares and does not make the type conform to (staticCandidates); a
// type, generic parameter or associated type any source declares is not taken for
// a framework type there. A file's top-level fact left with no edge is dropped, as
// the walker drops one whose statements call nothing.
func resolveRootedCalls(allFacts []facts.Fact, index *swiftIndexes, pre swiftPrescan) []facts.Fact {
	var empty map[int]bool
	assoc := associatedTypeSet(allFacts)
	for i := range allFacts {
		f := &allFacts[i]
		notes, ok := f.PropAny(propRootedCalls).([]swiftRootedCall)
		if !ok {
			continue
		}
		f.DelProp(propRootedCalls)
		ix := index.forFile(f.File)
		for _, n := range notes {
			target := n.method
			if !ix.reachesRepo(n.root, n.via) {
				open := ix.openCandidates(n.method)
				if len(n.via) == 0 && !pre.declared[n.root] && !pre.generics[n.root] && !assoc[n.root] {
					open = ix.staticCandidates(n.root, n.method)
				}
				switch len(open) {
				case 0:
					continue
				case 1:
					target = open[0]
				}
			}
			if !f.HasRelation(facts.RelCalls, target) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
		}
		if f.Kind == facts.KindFileRef && len(f.Relations) == 0 {
			if f.PropAny(propValueNotes) != nil {
				f.SetProp(propDropUnlessValues, true) // resolveValueRefs decides
				continue
			}
			if empty == nil {
				empty = map[int]bool{}
			}
			empty[i] = true
		}
	}
	if len(empty) == 0 {
		return allFacts
	}
	out := allFacts[:0]
	for i := range allFacts {
		if !empty[i] {
			out = append(out, allFacts[i])
		}
	}
	return out
}

// noteMetatype records `Type.self`, a type handed on as a value
// (`responseDecodable(of: Payload.self)`, `register(Cell.self)`), as a names edge to
// the type. Nothing is called or constructed, so a type used only this way read as
// unused. canonicalizeTargets keeps it where the project declares the type.
func (w *astWalker) noteMetatype(nav *sitter.Node) {
	suffix := nav.ChildByFieldName("suffix")
	target := nav.ChildByFieldName("target")
	if suffix == nil || target == nil || kindOf(target) != "simple_identifier" {
		return
	}
	if id := findFirstIdentifier(suffix, w.src); id == nil || nodeText(id, w.src) != "self" {
		return
	}
	if name := nodeText(target, w.src); isTypeName(name) && !isSystemType(name) {
		w.addOwnerEdge(facts.RelNames, name)
	}
}

// noteGenericMetatype records a member read through a specialized generic type,
// `Box<T>.self` or `Box<T>.make(for:)`, which the grammar parses as two comparisons:
// `Box < (T > .self)`, also for `_Box<T>` and `Outer.Box<T>`. Read that way it names Box, and its type argument where that
// is a type; the call binds to Box's method. Two chained comparisons do not compile
// in Swift, so the shape is never a real comparison.
func (w *astWalker) noteGenericMetatype(cmp *sitter.Node) {
	if p := cmp.Parent(); p != nil && kindOf(p) == "comparison_expression" {
		return
	}
	lhs, op, inner := cmp.ChildByFieldName("lhs"), cmp.ChildByFieldName("op"), cmp.ChildByFieldName("rhs")
	if lhs == nil || op == nil || inner == nil || nodeText(op, w.src) != "<" || kindOf(inner) != "comparison_expression" {
		return
	}
	// The generic type: `Box`, or the last component of `Outer.Box`.
	typ := ""
	switch kindOf(lhs) {
	case "simple_identifier":
		typ = strings.Trim(nodeText(lhs, w.src), "`")
	case "navigation_expression":
		typ = staticReceiver(lhs, w.src)
	}
	if typ == "" {
		return
	}
	arg, op2, member := inner.ChildByFieldName("lhs"), inner.ChildByFieldName("op"), inner.ChildByFieldName("rhs")
	if arg == nil || op2 == nil || member == nil || kindOf(arg) != "simple_identifier" || nodeText(op2, w.src) != ">" {
		return
	}
	call := ""
	switch kindOf(member) {
	case "call_expression":
		if callee := firstNamedChild(member); callee != nil && kindOf(callee) == "prefix_expression" {
			call = implicitMember(callee, w.src)
		}
		if call == "" {
			return
		}
	case "prefix_expression":
		if o := member.ChildByFieldName("operation"); o == nil || nodeText(o, w.src) != "." {
			return
		}
	default:
		return
	}
	for _, id := range []*sitter.Node{lhs, arg} {
		if kindOf(id) != "simple_identifier" {
			continue // a qualified type is named by its path (noteStaticPath)
		}
		name := strings.Trim(nodeText(id, w.src), "`")
		if isTypeName(name) && !isSystemType(name) && !genericParamInScope(cmp, name, w.src) {
			w.addOwnerEdge(facts.RelNames, name)
		}
	}
	if call != "" && isTypeName(typ) && !isSystemType(typ) && !genericParamInScope(cmp, typ, w.src) {
		w.noteTypedCall(typ, call)
	}
}
