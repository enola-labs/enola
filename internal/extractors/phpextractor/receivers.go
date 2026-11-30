package phpextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// propReceiverCalls lists, on a function or method, the instance calls whose
// receiver type the source declares, each as `Type::method`. It carries them from
// the symbol walk to bindReceiverCalls, which turns the ones that resolve into
// edges and removes it.
const propReceiverCalls = "receiver_calls"

// classPropertyTypes reads the declared type of each property of a class body: a
// typed property, a promoted constructor parameter, and a property the constructor
// assigns a typed parameter to; then a property's `@var`, and for a class what it
// assigns a private property (doctypes.go).
func (w *phpWalker) classPropertyTypes(body *sitter.Node, isClass bool) map[string]string {
	props := map[string]string{}
	if body == nil {
		return props
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		switch kindOf(member) {
		case "property_declaration":
			typ := w.declaredType(member.ChildByFieldName("type"))
			if typ == "" {
				continue
			}
			for j := uint(0); j < member.NamedChildCount(); j++ {
				if el := member.NamedChild(j); kindOf(el) == "property_element" {
					if name := variableName(el.ChildByFieldName("name"), w.src); name != "" {
						props[name] = typ
					}
				}
			}
		case "method_declaration":
			if phpText(member.ChildByFieldName("name"), w.src) != "__construct" {
				continue
			}
			params := w.parameterTypes(member.ChildByFieldName("parameters"), props)
			w.assignedPropertyTypes(member.ChildByFieldName("body"), params, props)
		}
	}
	w.writtenTypes(body, props, isClass)
	return props
}

// constructorTypes returns the classes a class body's constructor takes as
// parameters, in declaration order, each once.
func (w *phpWalker) constructorTypes(body *sitter.Node) []string {
	if body == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		if kindOf(member) != "method_declaration" || phpText(member.ChildByFieldName("name"), w.src) != "__construct" {
			continue
		}
		params := member.ChildByFieldName("parameters")
		if params == nil {
			continue
		}
		for j := uint(0); j < params.NamedChildCount(); j++ {
			typ := w.declaredType(params.NamedChild(j).ChildByFieldName("type"))
			if typ != "" && !seen[typ] {
				seen[typ] = true
				out = append(out, typ)
			}
		}
	}
	return out
}

// parameterTypes reads the declared type of each parameter. A promoted constructor
// parameter is a property too, and is recorded in promoted when it is given.
func (w *phpWalker) parameterTypes(params *sitter.Node, promoted map[string]string) map[string]string {
	out := map[string]string{}
	if params == nil {
		return out
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		kind := kindOf(p)
		if kind != "simple_parameter" && kind != "property_promotion_parameter" {
			continue
		}
		name := variableName(p.ChildByFieldName("name"), w.src)
		typ := w.declaredType(p.ChildByFieldName("type"))
		if name == "" || typ == "" {
			continue
		}
		out[name] = typ
		if kind == "property_promotion_parameter" && promoted != nil {
			promoted[name] = typ
		}
	}
	return out
}

// assignedPropertyTypes records `$this->prop = $param;` for each typed parameter,
// which is how a constructor written before promotion declares what a property holds.
func (w *phpWalker) assignedPropertyTypes(node *sitter.Node, params, props map[string]string) {
	if node == nil || len(params) == 0 {
		return
	}
	if kindOf(node) == "assignment_expression" {
		left, right := node.ChildByFieldName("left"), node.ChildByFieldName("right")
		if prop := thisProperty(left, w.src); prop != "" && props[prop] == "" {
			if typ := params[variableName(right, w.src)]; typ != "" {
				props[prop] = typ
			}
		}
		return
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		w.assignedPropertyTypes(node.NamedChild(i), params, props)
	}
}

// declaredType returns the class a type declaration names, fully qualified: `Foo`,
// `?Foo` and `Foo|null`. "" for a builtin type and for a union of classes, which
// names no single one.
func (w *phpWalker) declaredType(node *sitter.Node) string {
	if node == nil {
		return ""
	}
	named := node
	if kindOf(node) != "named_type" {
		named = nil
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if c := node.NamedChild(i); kindOf(c) == "named_type" {
				if named != nil {
					return ""
				}
				named = c
			}
		}
		if named == nil {
			return ""
		}
	}
	return w.className(phpText(named, w.src))
}

// className returns the fully-qualified class a name written in this file refers to,
// as PHP resolves it: through the imports, else relative to the current namespace.
// "" for self or static outside a class.
func (w *phpWalker) className(raw string) string {
	raw = strings.TrimSpace(raw)
	switch raw {
	case "":
		return ""
	case "self", "static":
		if len(w.typeStack) == 0 {
			return ""
		}
		return w.typeStack[len(w.typeStack)-1]
	}
	if strings.HasPrefix(raw, `\`) {
		return strings.TrimLeft(raw, `\`)
	}
	first := raw
	if i := strings.IndexByte(raw, '\\'); i >= 0 {
		first = raw[:i]
	}
	if _, imported := w.importMap[first]; imported {
		return w.resolveRef(raw)
	}
	return w.qualify(raw)
}

// recordReceiverCall notes an instance call whose receiver type is declared: `$this`,
// a typed property of `$this`, a typed parameter, an object created in place
// (`(new Action)->execute()`), or a local or call result of known type
// (factoryreturns.go). The call keeps its bare-name
// edge; bindReceiverCalls adds the resolved one once every file is read.
func (w *phpWalker) recordReceiverCall(call *sitter.Node, ownerIdx int, method string) {
	if ownerIdx < 0 {
		return
	}
	obj := call.ChildByFieldName("object")
	typ := w.receiverOf(obj, w.localTypes)
	if typ == "" {
		if prop := thisProperty(obj, w.src); prop != "" && len(w.typeStack) > 0 {
			// A property a parent class may type, in another file: the
			// inherited-calls binder reads it there (facts.PropMemberCalls).
			w.out[ownerIdx].AddPropStrings(facts.PropMemberCalls, prop+"."+method)
		}
		// A relation read in place, `$story->author->notify()`, holds what a local
		// assigned it would: bindReceiverCalls reads it as eloquentResult does.
		if kindOf(obj) == "member_access_expression" {
			typ = w.valueType(obj, w.localTypes)
		}
		if typ == "" {
			return
		}
	}
	target := typ + "::" + method
	calls, _ := w.out[ownerIdx].Props[propReceiverCalls].([]string)
	for _, c := range calls {
		if c == target {
			return
		}
	}
	w.out[ownerIdx].Props[propReceiverCalls] = append(calls, target)
}

// variableName returns a `$name` node's name without the sigil.
func variableName(node *sitter.Node, src []byte) string {
	if node == nil || kindOf(node) != "variable_name" {
		return ""
	}
	return strings.TrimPrefix(phpText(node, src), "$")
}

// thisProperty returns prop for a `$this->prop` node, "" for anything else.
func thisProperty(node *sitter.Node, src []byte) string {
	if node == nil || kindOf(node) != "member_access_expression" {
		return ""
	}
	if variableName(node.ChildByFieldName("object"), src) != "this" {
		return ""
	}
	if name := node.ChildByFieldName("name"); name != nil && kindOf(name) == "name" {
		return phpText(name, src)
	}
	return ""
}

// bindReceiverCalls adds a calls edge for each instance call whose receiver type is
// declared, to the method that call runs, in place.
//
// The symbol walk can only name such a call by its bare method name, which matches
// no symbol, so a walk from a controller stopped at the first injected service. The
// edge is added beside the bare name, never in its place, and only to a method this
// repository declares: on the receiver's class, or on the parent class or trait it
// inherits it from. A receiver typed by an interface reaches the interface's method,
// and the implementing method when exactly one class implements the interface.
//
// The one call named without a declaration is a framework method on an Eloquent model
// (`$order->delete()` on a route-bound Order): the model is this repository's, and the
// call is how the code touches it.
//
// A receiver no declared return type names may be a model an Eloquent query fetched
// (`Story::find($id)`, an element of `->get()`), read as bindRelationReads reads it.
// Such a call binds only to a method the model, a parent or a trait declares: the
// query's model is inferred, and a framework method on it adds nothing.
func bindReceiverCalls(allFacts []facts.Fact, relations relationResolver) {
	ix := newClassIndex(allFacts)
	if relations.ix == nil {
		relations.ix = ix
	}
	models := map[string]bool{}
	isModel := func(class string) bool {
		known, seen := models[class]
		if !seen {
			known = ix.hasClass(class) && ix.extendsEloquent(class, map[string]bool{})
			models[class] = known
		}
		return known
	}
	marks := returnMarks{ix: ix, returns: map[string]string{}}
	for i := range allFacts {
		if t, ok := allFacts[i].Props[propReturnType].(string); ok {
			marks.returns[allFacts[i].Name] = t
			delete(allFacts[i].Props, propReturnType)
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		// A Blade view's code is walked onto its file reference fact (blade.go).
		if (f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef) || f.Props == nil {
			continue
		}
		calls, _ := f.Props[propReceiverCalls].([]string)
		delete(f.Props, propReceiverCalls)
		for _, call := range calls {
			sep := strings.LastIndex(call, "::")
			if sep <= 0 {
				continue
			}
			typ, fetched := marks.typeOf(call[:sep], 0), false
			if !ix.hasClass(typ) && !ix.interfaces[typ] {
				if class, kind := relations.eloquentResult(call[:sep], 0); kind == ofModel && ix.hasClass(class) {
					typ, fetched = class, true
				}
			}
			if typ == "" {
				continue
			}
			call = typ + call[sep:]
			sep = len(typ)
			targets := ix.callTargets(call[:sep], call[sep+2:])
			if len(targets) == 1 && targets[0] != call && ix.hasClass(call[:sep]) {
				// Inherited: keep the class it was called on (PropInheritedCalls).
				f.AddInheritedCalls(call)
			}
			// A model calling a framework method on itself says nothing new.
			if len(targets) == 0 && !fetched && !strings.HasPrefix(f.Name, call[:sep]+"::") && isModel(call[:sep]) {
				targets = []string{call}
			}
			for _, target := range targets {
				if target != f.Name && !f.HasRelation(facts.RelCalls, target) {
					f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
				}
			}
		}
	}
}

// callTargets returns the declared methods a call of method on a receiver of the
// given type runs.
func (ix *classIndex) callTargets(typ, method string) []string {
	if ix.hasClass(typ) {
		if target := ix.declaringMethod(typ, method); target != "" {
			return []string{target}
		}
		return nil
	}
	if !ix.interfaces[typ] {
		return nil
	}
	var out []string
	if name := typ + "::" + method; ix.methods[name] {
		out = append(out, name)
	}
	if impls := ix.implementers[typ]; len(impls) == 1 {
		if target := ix.declaringMethod(impls[0], method); target != "" {
			out = append(out, target)
		}
	}
	return out
}

// propParamTypes carries the classes a declaration's types name, from the per-file
// walk to bindParameterTypes: on a function or method its parameters' and its return
// type's, on a class its properties'. It never reaches the graph.
const propParamTypes = "_param_types"

// nameParameterTypes notes, on a function or method, each class its parameters are
// declared as: a Laravel action asking the container for a FormRequest, a listener
// taking its event. Every class of a union or intersection counts; a builtin, self
// and the enclosing class do not.
func (w *phpWalker) nameParameterTypes(ownerIdx int, params *sitter.Node) {
	if params == nil {
		return
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		switch kindOf(p) {
		case "simple_parameter", "variadic_parameter", "property_promotion_parameter":
		default:
			continue
		}
		w.nameType(ownerIdx, p.ChildByFieldName("type"))
	}
}

// nameType notes, on the fact at ownerIdx, the classes a declared type names.
func (w *phpWalker) nameType(ownerIdx int, typ *sitter.Node) {
	for _, class := range w.namedTypes(typ, nil) {
		if !w.isEnclosingType(class) {
			w.out[ownerIdx].AddPropStrings(propParamTypes, class)
		}
	}
}

// namePropertyTypes notes, on a class, each class its properties are declared as. One
// its constructor takes is not noted: the class injects it already.
func (w *phpWalker) namePropertyTypes(classIdx int, body *sitter.Node) {
	if body == nil {
		return
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		if member := body.NamedChild(i); kindOf(member) == "property_declaration" {
			w.nameType(classIdx, member.ChildByFieldName("type"))
		}
	}
}

// bindParameterTypes turns the types noted on each class, function and method
// into names edges, for the classes the repository declares only: a framework type
// (`Request`, `Collection`) has no declaration here to reach.
func bindParameterTypes(allFacts []facts.Fact, declared map[string]bool) {
	for i := range allFacts {
		f := &allFacts[i]
		raw, ok := f.Props[propParamTypes]
		if !ok {
			continue
		}
		delete(f.Props, propParamTypes)
		types, _ := raw.([]string)
		for _, class := range types {
			if declared[class] && !f.HasRelation(facts.RelNames, class) && !f.HasRelation(facts.RelInjects, class) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelNames, Target: class})
			}
		}
	}
}

// namedTypes returns the classes a type declaration names, fully qualified, in
// source order.
func (w *phpWalker) namedTypes(node *sitter.Node, out []string) []string {
	if node == nil {
		return out
	}
	if kindOf(node) != "named_type" {
		for i := uint(0); i < node.NamedChildCount(); i++ {
			out = w.namedTypes(node.NamedChild(i), out)
		}
		return out
	}
	raw := phpText(node, w.src)
	if typeKeywords[strings.ToLower(raw)] {
		return out
	}
	if class := w.className(raw); class != "" {
		out = append(out, class)
	}
	return out
}

// typeKeywords are the type names that are no class, where the grammar reads them
// as a name.
var typeKeywords = map[string]bool{"parent": true, "static": true, "object": true, "mixed": true,
	"iterable": true, "callable": true, "never": true, "void": true, "null": true, "false": true, "true": true}

// declaredClasses is the set of class-like types the PHP facts declare.
func declaredClasses(ff []facts.Fact) map[string]bool {
	out := map[string]bool{}
	for i := range ff {
		f := &ff[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolInterface, facts.SymbolEnum:
			out[f.Name] = true
		}
	}
	return out
}
