package swiftextractor

import (
	"slices"
	"strconv"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// The grammar gives a call a lower precedence than `+ - * /` and the prefix
// operators, so `a + f(x)` parses as a call whose callee is `a + f`, and `!f(x)` as
// a call whose callee is `!f`. The call is the right operand's, or the operator's
// target's. `.member(x)`, an implicit member call, is the same prefix shape with `.`
// as its operator: a static member of a type the context infers.

// operatorCallee returns the callee a call names when the grammar wrapped it in an
// arithmetic or prefix operator: the right operand, or the prefix target, unwrapped
// again. An implicit member (`.member`) and any other callee are returned as is.
func operatorCallee(callee *sitter.Node, src []byte) *sitter.Node {
	for callee != nil {
		var next *sitter.Node
		switch kindOf(callee) {
		case "additive_expression", "multiplicative_expression":
			next = callee.ChildByFieldName("rhs")
		case "prefix_expression":
			if implicitMember(callee, src) != "" {
				return callee
			}
			if op := callee.ChildByFieldName("operation"); op == nil || nodeText(op, src) == "." {
				return callee // `.a.b(x)`: an implicit member chain, not followed
			}
			next = callee.ChildByFieldName("target")
		}
		if next == nil {
			return callee
		}
		callee = next
	}
	return callee
}

// An implicit member call, `.member(...)`, calls a static member of the type the
// context infers, or makes an enum case. Names alone cannot tell them apart: a type
// that wraps a backing enum declares `static func ipv4(host:port:)` beside the
// case `ipv4(host:port:)`, and a framework type can have the same factory as the
// repository's. So the call binds only where the source states the type the
// context infers:
//
//	static var tls: Environment { .custom(name: "tls") }  // the declared type
//	static func make() -> Self { return .build(a: 1) }    // Self, the enclosing type
//	let c: Config = .defaults()                           // the annotation
//	self = .ipv4(host: h, port: p)                        // the enclosing type
//	server.address = .unix(path: p)                       // the property's type
//	respond(to: r, advertising: .basic(realm: r))         // the parameter's type
//	paint(.pulsing(4))                                     // an unlabeled parameter's
//
// A property is typed by its annotation in its own type, or, written through
// another receiver, by the one type every repository property of that name states.
// A parameter is typed by the one type every repository function of the called name
// states for that label, an unlabeled argument by its place among the unlabeled
// parameters (`paint(.pulsing(4))`). It binds to the static or class method of that type whose
// parameters take the labels the call writes, in order (one with a default may be
// left out); not when several types of that name declare one, and never to the
// method the call is written in. Anything else is not recorded.

// propImplicitCalls holds the walker's notes to resolveImplicitCalls on a fact.
const propImplicitCalls = "swift_implicit_calls"

// propStaticLabels holds, on a static or class method, its parameters' argument
// labels; propStatedType, on a property, the type it states; propParamTypes, on a
// function, the type each argument label states. They are for resolveImplicitCalls
// alone and do not leave the extractor.
const (
	propStaticLabels   = "swift_static_labels"
	propStatedType     = "swift_stated_type"
	propParamTypes     = "swift_param_types"
	propCaseParamTypes = "swift_case_param_types"
)

// noteCaseTypes records, on the enum that declares entry, the type each case's
// associated values state, keyed "case label" as a function's parameters are keyed
// "function label": `case orphan(id: Int, referencedBy: Site)` gives
// "orphan referencedBy" Site, `case lone(Site)` gives "lone _0" Site.
func (w *astWalker) noteCaseTypes(entry *sitter.Node) {
	idx := w.currentOwner()
	if idx < 0 {
		return
	}
	types, _ := w.out[idx].PropAny(propCaseParamTypes).(map[string]string)
	caseName := ""
	for i := uint(0); i < entry.ChildCount(); i++ {
		c := entry.Child(i)
		switch entry.FieldNameForChild(uint32(i)) {
		case "name":
			caseName = nodeText(c, w.src)
		case "data_contents":
			if caseName == "" || kindOf(c) != "enum_type_parameters" {
				continue
			}
			label, unlabeled := "", 0
			for j := uint(0); j < c.ChildCount(); j++ {
				p := c.Child(j)
				if c.FieldNameForChild(uint32(j)) != "name" {
					if kindOf(p) == "simple_identifier" {
						label = nodeText(p, w.src)
					}
					continue
				}
				key := label
				if key == "" || key == "_" {
					key = unlabeledKey(unlabeled)
					unlabeled++
				}
				if t := statedType(p, w.src); t != "" {
					if types == nil {
						types = map[string]string{}
					}
					types[caseName+" "+key] = t
				}
				label = ""
			}
		}
	}
	if len(types) > 0 {
		w.out[idx].SetProp(propCaseParamTypes, types)
	}
}

// swiftImplicitCall is one `.member(...)` call, the argument labels it writes, and
// where its type comes from: typ when the walk read it, else the property it is
// assigned to, else the function and label it is passed to.
type swiftImplicitCall struct {
	member string
	labels []string
	typ    string
	prop   string
	fn     string
	label  string
	// ctor is the type an enclosing construction `Window(pane: .member())` names,
	// and ctorLabels that construction's argument labels: the parameter is one of
	// the init those labels pick, or of the memberwise init.
	ctor       string
	ctorLabels []string
}

// noteDeclaredTypes records, on a function, its static-ness and its parameters'
// stated types.
func noteDeclaredTypes(f *facts.Fact, modifierText string, fn *sitter.Node, src []byte) {
	labels := parameterLabels(fn, src)
	if isTypeMember(modifierText, fn) {
		f.SetProp(propStaticLabels, append([]string{}, labels...))
	}
	if types := parameterTypes(fn, labels, src); len(types) > 0 {
		f.SetProp(propParamTypes, types)
	}
}

// parameterTypes maps each parameter of fn, a function or an init, to the type it
// states: by its label, an unlabeled one by its place among the unlabeled ones.
func parameterTypes(fn *sitter.Node, labels []string, src []byte) map[string]string {
	types := map[string]string{}
	k, unlabeled := 0, 0
	for i := uint(0); i < fn.ChildCount(); i++ {
		p := fn.Child(i)
		if kindOf(p) != "parameter" {
			continue
		}
		// An unlabeled parameter is keyed by its place among the unlabeled ones,
		// `_0`, `_1`, as an unlabeled argument is (implicitContext).
		key := ""
		if k < len(labels) {
			key = labels[k]
			if key == "_" {
				key = unlabeledKey(unlabeled)
				unlabeled++
			}
		}
		if t := statedType(parameterTypeNode(p), src); t != "" && key != "" {
			types[key] = t
		}
		k++
	}
	return types
}

// notePropertyType records the type a property states.
func (w *astWalker) notePropertyType(f *facts.Fact, prop *sitter.Node) {
	if ta := findChildByKind(prop, "type_annotation"); ta != nil {
		if t := statedType(firstTypeNode(ta), w.src); t != "" {
			f.SetProp(propStatedType, t)
		}
	}
}

// noteImplicitCall records the implicit member call `.member(...)` at call.
// `.init(...)` constructs the inferred type and runs one of its inits.
func (w *astWalker) noteImplicitCall(member string, call *sitter.Node) {
	if member == "" || isCapitalized(member) {
		return
	}
	idx := w.currentOwner()
	if idx < 0 {
		return
	}
	n := swiftImplicitCall{member: member, labels: callArgumentLabels(call, w.src)}
	w.implicitContext(call, &n)
	if n.typ == "" && n.prop == "" && n.fn == "" && n.ctor == "" {
		return
	}
	notes, _ := w.out[idx].PropAny(propImplicitCalls).([]swiftImplicitCall)
	w.out[idx].SetProp(propImplicitCalls, append(notes, n))
}

// implicitContext fills in where the type the context of call infers is stated.
func (w *astWalker) implicitContext(call *sitter.Node, n *swiftImplicitCall) {
	// `x ?? .member()`: the right operand has the type of the whole expression.
	p := call.Parent()
	for p != nil && kindOf(p) == "nil_coalescing_expression" {
		if r := p.ChildByFieldName("if_nil"); r == nil || r.StartByte() != call.StartByte() {
			return
		}
		call, p = p, p.Parent()
	}
	if p == nil {
		return
	}
	enclosing := lastDotComponent(w.enclosingType())
	selfType := func(t string) string {
		if t == "Self" {
			return enclosing
		}
		return t
	}
	switch kindOf(p) {
	case "control_transfer_statement":
		if strings.HasPrefix(nodeText(p, w.src), "return") {
			n.typ = selfType(w.declaredResultType(p))
		}
	case "statements":
		if p.NamedChildCount() == 1 {
			switch kindOf(p.Parent()) {
			case "function_body", "computed_property", "computed_getter":
				n.typ = selfType(w.declaredResultType(p))
			}
		}
	case "property_declaration":
		if v := p.ChildByFieldName("value"); v != nil && v.StartByte() == call.StartByte() {
			if ta := findChildByKind(p, "type_annotation"); ta != nil {
				n.typ = selfType(statedType(firstTypeNode(ta), w.src))
			}
		}
	case "assignment", "tuple_expression":
		r := p.ChildByFieldName("result")
		t := firstNamedChild(p.ChildByFieldName("target"))
		if kindOf(p) == "tuple_expression" {
			// `(a, b) = (x, .member())`: the target of the same position.
			r, t = call, tupleTarget(p, call)
		}
		if r == nil || r.StartByte() != call.StartByte() || t == nil {
			return
		}
		switch kindOf(t) {
		case "self_expression":
			n.typ = enclosing
		case "simple_identifier":
			name := nodeText(t, w.src)
			if lt, ok := w.localTypes[name]; ok {
				n.typ = lt
			} else if mt := w.memberTypes[name]; mt != "" {
				n.typ = mt
			} else {
				n.prop = name
			}
		case "navigation_expression":
			if recv := t.ChildByFieldName("target"); recv != nil && kindOf(recv) == "self_expression" {
				if mt := w.memberTypes[swiftNavigationMember(t, w.src)]; mt != "" {
					n.typ = mt
					return
				}
			}
			n.prop = swiftNavigationMember(t, w.src)
		}
	case "array_literal":
		// `var out: [Element] = [.member()]`, `out = [.member()]`, `out += [...]`:
		// an element of a literal the array type of its destination states.
		switch q := p.Parent(); kindOf(q) {
		case "property_declaration":
			if v := q.ChildByFieldName("value"); v != nil && v.StartByte() == p.StartByte() {
				n.typ = w.annotatedElementType(q)
			}
		case "assignment":
			if r := q.ChildByFieldName("result"); r != nil && r.StartByte() == p.StartByte() {
				n.typ = w.elementTypeOf(firstNamedChild(q.ChildByFieldName("target")))
			}
		}
	case "value_argument":
		args := p.Parent()
		if args == nil || kindOf(args) != "value_arguments" || args.Parent() == nil {
			return
		}
		outer := args.Parent().Parent()
		if outer == nil || kindOf(outer) != "call_expression" {
			return
		}
		label := "_"
		if l := p.ChildByFieldName("name"); l != nil {
			label = strings.TrimSuffix(nodeText(l, w.src), ":")
		}
		if label == "_" {
			// `paint(.pulsing(4))`: the parameter in the same place among the
			// unlabeled ones.
			label = unlabeledKey(unlabeledIndex(args, p))
		}
		// `out.append(.member())`, `out.insert(.member(), at: 0)`: the element an
		// array the receiver is stated to be takes.
		if callee := firstNamedChild(outer); label == unlabeledKey(0) && kindOf(callee) == "navigation_expression" {
			switch swiftNavigationMember(callee, w.src) {
			case "append", "insert":
				recv := callee.ChildByFieldName("target")
				if recv == nil {
					recv = firstNamedChild(callee)
				}
				if et := w.elementTypeOf(recv); et != "" {
					n.typ = et
					return
				}
			}
		}
		switch callee := operatorCallee(firstNamedChild(outer), w.src); kindOf(callee) {
		case "simple_identifier":
			n.fn = nodeText(callee, w.src)
		case "navigation_expression":
			n.fn = swiftNavigationMember(callee, w.src)
		case "prefix_expression":
			// `.orphan(referencedBy: .member())`: an enum case, or a static method,
			// itself written as an implicit member. Its parameters are typed by name
			// as a function's are, a case's by its associated values.
			n.fn = implicitMember(callee, w.src)
		}
		if isCapitalized(n.fn) {
			// A construction, `Window(pane: .member())`: its parameters are an init's.
			n.ctor, n.fn = n.fn, ""
		} else if n.fn == "init" && kindOf(firstNamedChild(outer)) == "navigation_expression" {
			// `Window.init(pane: .member())`, the same construction written out.
			if recv := firstNamedChild(firstNamedChild(outer)); recv != nil && isCapitalized(lastDotComponent(nodeText(recv, w.src))) {
				n.ctor, n.fn = lastDotComponent(nodeText(recv, w.src)), ""
			}
		}
		if n.ctor != "" {
			n.ctorLabels = callArgumentLabels(outer, w.src)
		}
		n.label = label
	}
}

// unlabeledKey names the i-th unlabeled parameter or argument of a call.
func unlabeledKey(i int) string { return "_" + strconv.Itoa(i) }

// unlabeledIndex returns how many unlabeled arguments come before arg in args.
func unlabeledIndex(args, arg *sitter.Node) int {
	n := 0
	for i := uint(0); i < args.ChildCount(); i++ {
		c := args.Child(i)
		if kindOf(c) != "value_argument" {
			continue
		}
		if c.StartByte() == arg.StartByte() {
			break
		}
		if c.ChildByFieldName("name") == nil {
			n++
		}
	}
	return n
}

// tupleTarget returns the target an element of a tuple assigned to a tuple of
// targets is assigned to, (a, b) = (x, elem), or nil.
func tupleTarget(tuple, elem *sitter.Node) *sitter.Node {
	asg := tuple.Parent()
	if asg == nil || kindOf(asg) != "assignment" {
		return nil
	}
	if r := asg.ChildByFieldName("result"); r == nil || r.StartByte() != tuple.StartByte() {
		return nil
	}
	targets := firstNamedChild(asg.ChildByFieldName("target"))
	if targets == nil || kindOf(targets) != "tuple_expression" {
		return nil
	}
	values := tupleValues(tuple)
	dests := tupleValues(targets)
	if len(values) != len(dests) {
		return nil
	}
	for i, v := range values {
		if v.StartByte() == elem.StartByte() && v.EndByte() == elem.EndByte() {
			return dests[i]
		}
	}
	return nil
}

// tupleValues returns the elements of a tuple_expression, labelled or not.
func tupleValues(tuple *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	for i := uint(0); i < tuple.ChildCount(); i++ {
		if tuple.FieldNameForChild(uint32(i)) == "value" {
			out = append(out, tuple.Child(i))
		}
	}
	return out
}

// declaredResultType returns the type the function or computed property enclosing
// node states it returns; "" inside a closure, whose result type is not stated.
func (w *astWalker) declaredResultType(node *sitter.Node) string {
	for p := node.Parent(); p != nil; p = p.Parent() {
		switch kindOf(p) {
		case "lambda_literal", "init_declaration", "subscript_declaration", "deinit_declaration":
			return ""
		case "property_declaration":
			if ta := findChildByKind(p, "type_annotation"); ta != nil {
				return statedType(firstTypeNode(ta), w.src)
			}
			return ""
		case "function_declaration":
			return statedReturnType(p, w.src)
		}
	}
	return ""
}

// labelsAccept reports whether a call writing args can call a function whose
// parameters take params: args is params with some left out, in order.
func labelsAccept(params, args []string) bool {
	j := 0
	for _, a := range args {
		for j < len(params) && params[j] != a {
			j++
		}
		if j == len(params) {
			return false
		}
		j++
	}
	return true
}

// resolveImplicitCalls writes the edge for each noted implicit member call.
func resolveImplicitCalls(allFacts []facts.Fact, index *swiftIndexes) {
	static := map[string][][]string{} // overloads share a name
	propTypes := map[string]map[string]bool{}
	paramTypes := map[string]map[string]bool{} // "fn label"
	ctors := ctorParams{
		inits:  map[string]map[string]string{},
		stored: map[string]map[string]string{},
	}
	for i := range allFacts {
		f := &allFacts[i]
		short := lastDotComponent(f.Name)
		if labels, ok := f.PropAny(propStaticLabels).([]string); ok {
			static[f.Name] = append(static[f.Name], labels)
			f.DelProp(propStaticLabels)
		}
		if t, ok := f.PropAny(propStatedType).(string); ok {
			addType(propTypes, short, t)
			if owner := ownerOf(f.Name); owner != "" {
				if ctors.stored[owner] == nil {
					ctors.stored[owner] = map[string]string{}
				}
				ctors.stored[owner][short] = t
			}
			f.DelProp(propStatedType)
		}
		if types, ok := f.PropAny(propCaseParamTypes).(map[string]string); ok {
			for key, t := range types {
				addType(paramTypes, key, t)
			}
			f.DelProp(propCaseParamTypes)
		}
		if types, ok := f.PropAny(propParamTypes).(map[string]string); ok {
			if isInitName(short) {
				ctors.inits[f.Name] = types
			} else {
				for label, t := range types {
					addType(paramTypes, short+" "+label, t)
				}
			}
			f.DelProp(propParamTypes)
		}
	}
	inits := map[string][]string{} // qualified type -> its init facts
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolMethod && isInitName(lastDotComponent(f.Name)) {
			inits[ownerOf(f.Name)] = append(inits[ownerOf(f.Name)], f.Name)
		}
	}
	ctors.owners = inits
	for i := range allFacts {
		f := &allFacts[i]
		notes, ok := f.PropAny(propImplicitCalls).([]swiftImplicitCall)
		if !ok {
			continue
		}
		f.DelProp(propImplicitCalls)
		methods := index.forFile(f.File).methods
		for _, n := range notes {
			if n.member == "init" {
				bindImplicitInit(f, n, propTypes, paramTypes, ctors, inits)
				continue
			}
			typ := n.typ
			switch {
			case typ != "":
			case n.prop != "":
				typ = onlyType(propTypes[n.prop])
			case n.fn != "":
				typ = onlyType(paramTypes[n.fn+" "+n.label])
			case n.ctor != "":
				typ = ctors.paramType(n)
			}
			if typ == "" {
				continue
			}
			var cands []string
			for _, m := range methods[n.member] {
				if lastDotComponent(ownerOf(m)) != typ || slices.Contains(cands, m) {
					continue
				}
				for _, params := range static[m] {
					if labelsAccept(params, n.labels) {
						cands = append(cands, m)
						break
					}
				}
			}
			if len(cands) != 1 || cands[0] == f.Name || f.HasRelation(facts.RelCalls, cands[0]) {
				continue
			}
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: cands[0]})
		}
	}
}

// bindImplicitInit binds `.init(…)` to an init of the type its context states: the
// one type of that name declaring inits, its init of the call's labels, else its
// only init when the call's labels can call it. It instantiates the type even when
// no init of its own takes the labels.
func bindImplicitInit(f *facts.Fact, n swiftImplicitCall, propTypes, paramTypes map[string]map[string]bool, ctors ctorParams, inits map[string][]string) {
	typ := n.typ
	switch {
	case typ != "":
	case n.prop != "":
		typ = onlyType(propTypes[n.prop])
	case n.fn != "":
		typ = onlyType(paramTypes[n.fn+" "+n.label])
	case n.ctor != "":
		typ = ctors.paramType(n)
	}
	owner := initOwnerNamed(inits, typ)
	if owner == "" {
		return
	}
	target := ""
	switch cands := inits[owner]; {
	case slices.Contains(cands, owner+"."+initName(n.labels)):
		target = owner + "." + initName(n.labels)
	case len(cands) == 1 && labelsAccept(initLabels(lastDotComponent(cands[0])), n.labels):
		target = cands[0]
	}
	if target == f.Name {
		return
	}
	// The type is made whichever init runs: one of its own, or, when none takes
	// the labels, the memberwise init or one the framework declares.
	if !f.HasRelation(facts.RelInstantiates, owner) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelInstantiates, Target: owner})
	}
	if target != "" && !f.HasRelation(facts.RelCalls, target) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
	}
}

// ctorParams types the parameters of constructions: inits holds each init fact's
// parameter types, stored the stated types of each type's stored properties (the
// memberwise init's parameters), owners each type's declared inits.
type ctorParams struct {
	inits  map[string]map[string]string
	stored map[string]map[string]string
	owners map[string][]string
}

// paramType is the type the parameter n is passed to states, in the construction
// n.ctor(…): the init of the type of that simple name its labels pick, or, for a
// type that declares none, the stored property of the label. "" when the type's
// name is not one type's or no one init takes those labels.
func (c ctorParams) paramType(n swiftImplicitCall) string {
	if owner := initOwnerNamed(c.owners, n.ctor); owner != "" {
		init := ""
		if exact := owner + "." + initName(n.ctorLabels); slices.Contains(c.owners[owner], exact) {
			init = exact
		} else {
			for _, cand := range c.owners[owner] {
				if labelsAccept(initLabels(lastDotComponent(cand)), n.ctorLabels) {
					if init != "" {
						return ""
					}
					init = cand
				}
			}
		}
		return c.inits[init][n.label]
	}
	// No declared init: the memberwise one, whose labels are the stored properties.
	found := ""
	for owner := range c.stored {
		if lastDotComponent(owner) != n.ctor {
			continue
		}
		if found != "" {
			return ""
		}
		found = owner
	}
	if found == "" {
		return ""
	}
	for owner := range c.owners {
		if lastDotComponent(owner) == n.ctor {
			return "" // a type of that name declares inits: no memberwise one
		}
	}
	return c.stored[found][n.label]
}

// initLabels returns the argument labels an init's short name states:
// init(_:count:) is ["_", "count"].
func initLabels(short string) []string {
	inner := strings.TrimSuffix(strings.TrimPrefix(short, "init("), ")")
	if inner == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(inner, ":"), ":")
}

func addType(m map[string]map[string]bool, key, t string) {
	if m[key] == nil {
		m[key] = map[string]bool{}
	}
	m[key][t] = true
}

// onlyType returns the one type of a set, "" when it holds none or several.
func onlyType(types map[string]bool) string {
	if len(types) != 1 {
		return ""
	}
	for t := range types {
		return t
	}
	return ""
}
