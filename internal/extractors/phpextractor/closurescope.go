package phpextractor

import (
	"maps"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a variable is inside a closure.
//
//	function f(User $u, array $posts) {
//	    array_map(fn($u) => $u->title(), $posts);               // not the User
//	    array_map(function (Post $u) { … }, $posts);            // a Post
//	    array_map(function ($p) use ($u) { $u->title(); }, …);  // the User
//	    array_map(fn($p) => $u->title(), $posts);               // the User
//	}
//
// The enclosing callable's walk reads a closure's body, so receiver typing read the
// method's `$u` for the closure's. A closure is a scope: a parameter hides what the
// enclosing code holds under its name and takes the type it is written with, a
// closure sees of the outer variables only what its `use` clause captures, and an
// arrow function sees all of them.

// enterClosure makes the variables of a closure or arrow function the ones receiver
// typing reads, and returns the enclosing code's for leaveClosure.
func (w *phpWalker) enterClosure(node *sitter.Node) (params, locals map[string]string) {
	params, locals = w.paramTypes, w.localTypes
	own := node.ChildByFieldName("parameters")
	if kindOf(node) == "arrow_function" {
		if own == nil || own.NamedChildCount() == 0 {
			return params, locals
		}
		// By value, the whole of the enclosing scope.
		w.paramTypes, w.localTypes = maps.Clone(params), maps.Clone(locals)
		for i := uint(0); i < own.NamedChildCount(); i++ {
			if name := variableName(own.NamedChild(i).ChildByFieldName("name"), w.src); name != "" {
				delete(w.paramTypes, name)
				delete(w.localTypes, name)
			}
		}
		for name, t := range w.parameterTypes(own, nil) {
			w.paramTypes[name] = t
		}
		if name, t := w.elementParam(node); t != "" {
			w.paramTypes[name] = t
		}
		return params, locals
	}
	// A captured parameter stays one: its declared type stands whatever the body
	// assigns it, as in the callable that declares it.
	captured, held := map[string]string{}, map[string]string{}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if c := node.NamedChild(i); kindOf(c) == "anonymous_function_use_clause" {
			names := map[string]bool{}
			w.variablesIn(c, names)
			for name := range names {
				if t := params[name]; t != "" {
					captured[name] = t
				} else if t := locals[name]; t != "" {
					held[name] = t
				}
			}
		}
	}
	element, elementType := w.elementParam(node)
	w.paramTypes = w.parameterTypes(own, nil)
	maps.Copy(w.paramTypes, captured)
	if elementType != "" {
		w.paramTypes[element] = elementType
	}
	w.localTypes = w.callableLocalTypes(node.ChildByFieldName("body"), held)
	return params, locals
}

func (w *phpWalker) leaveClosure(params, locals map[string]string) {
	w.paramTypes, w.localTypes = params, locals
}

// elementParam is the undeclared first parameter of a collection callback
// (`$models->each(function ($m) { … })`) and the type of the element it is given:
// noted by the walk of the call, "" for any other closure.
func (w *phpWalker) elementParam(node *sitter.Node) (name, typ string) {
	typ = w.closureElement[node.StartByte()]
	params := node.ChildByFieldName("parameters")
	if typ == "" || params == nil || params.NamedChildCount() == 0 {
		return "", ""
	}
	return variableName(params.NamedChild(0).ChildByFieldName("name"), w.src), typ
}

// noteClosureElement notes, for a collection method's callback, that its undeclared
// first parameter is an element of what the method runs on.
func (w *phpWalker) noteClosureElement(call *sitter.Node, method string) {
	if w.metrics == nil || !elementCallbacks[method] {
		return
	}
	p := firstCallbackParam(call)
	if p == nil || p.ChildByFieldName("type") != nil {
		return
	}
	if t := w.chainReceiver(call.ChildByFieldName("object"), w.localTypes); t != "" {
		if w.closureElement == nil {
			w.closureElement = map[uint]string{}
		}
		w.closureElement[positionalArg(call.ChildByFieldName("arguments"), 0).StartByte()] = t + elementMark
	}
}
