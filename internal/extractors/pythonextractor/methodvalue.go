package pythonextractor

import (
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A method read through self or cls without a call is handed on as a value:
// `return self.test_func`, `register(callback=self.on_done)`. Its call edge is
// missing, so a method used only that way read as dead. Such a read is recorded as
// `names` when the class declares the method, and otherwise left to the
// inherited-calls binder (PropMemberNames), which looks it up through the class's
// bases and adds an edge only when it lands on a method. Nothing binds by the
// name alone: a same-named method of another class is never reached.

// noteSelfMemberRead records `self.<attr>` or `cls.<attr>` read in a method's body.
func (w *pyWalker) noteSelfMemberRead(node *sitter.Node) {
	owner := w.currentOwner()
	if owner == nil || w.selfRebound > 0 || w.enclosingType() == "" || owner.PropString("symbol_kind") != facts.SymbolMethod {
		return
	}
	obj, attr := node.ChildByFieldName("object"), node.ChildByFieldName("attribute")
	if obj == nil || attr == nil || kindOf(obj) != "identifier" {
		return
	}
	if o := pyText(obj, w.src); o != "self" && o != "cls" {
		return
	}
	if !pyReadNotCalled(node) {
		return
	}
	name := pyText(attr, w.src)
	if !w.currentMethods()[name] {
		owner.AddPropStrings(facts.PropMemberNames, name)
		return
	}
	target := w.module + "." + w.enclosingType() + "." + name
	if target == owner.Name || owner.HasRelation(facts.RelNames, target) {
		return
	}
	owner.Relations = append(owner.Relations, facts.Relation{Kind: facts.RelNames, Target: target})
}

// pyReadNotCalled reports an attribute that is read and not called: neither the
// callee of a call nor a target an assignment or del writes.
func pyReadNotCalled(node *sitter.Node) bool {
	cur, p := node, node.Parent()
	for p != nil && pyGroupingKinds[kindOf(p)] {
		cur, p = p, p.Parent()
	}
	if p == nil {
		return true
	}
	same := func(field string) bool {
		c := p.ChildByFieldName(field)
		return c != nil && c.StartByte() == cur.StartByte() && c.EndByte() == cur.EndByte()
	}
	switch kindOf(p) {
	case "call":
		return !same("function")
	case "assignment", "augmented_assignment":
		return !same("left")
	case "for_statement", "for_in_clause":
		return !same("left")
	case "delete_statement":
		return false
	}
	return true
}

// pyGroupingKinds are the nodes between an attribute and the statement using it
// that do not change whether it is read or written.
var pyGroupingKinds = map[string]bool{
	"pattern_list": true, "tuple_pattern": true, "list_pattern": true, "parenthesized_expression": true,
	"tuple": true, "list": true, "expression_list": true,
}

// pyRebindsSelf reports a nested definition in which self or cls names something
// else: a class, or a function taking self or cls as a parameter.
func pyRebindsSelf(def *sitter.Node, src []byte) bool {
	switch kindOf(def) {
	case "class_definition":
		return true
	case "function_definition":
		bound := map[string]bool{}
		pyParamBoundNames(def.ChildByFieldName("parameters"), src, bound)
		return bound["self"] || bound["cls"]
	}
	return false
}

// A function wrapped in `functools.partial` is called when the partial is, with
// the arguments bound here: `run = partial(self._run_task, key)` is
// `run = lambda: self._run_task(key)`. Where the partial is used on the spot
// (called, handed to a call, or bound to a local the same loop or body then calls
// or hands on), the wrapped function is recorded as a call made there, so a
// partial built and submitted per item is a call per item. A partial stored for
// later (`self._lazy[key] = partial(self._import_hook, …)`) runs when something
// else reads it, not here, and adds nothing: passing the function, or reading
// `self.f`, already records the reference.

// emitPartialCall records the function a `functools.partial(f, …)` call wraps as
// called from the current owner, when the partial is used where it is built.
func (w *pyWalker) emitPartialCall(call, fn *sitter.Node) {
	if !w.isFunctoolsPartial(fn) || !w.partialUsedHere(call) {
		return
	}
	args := call.ChildByFieldName("arguments")
	if args == nil || kindOf(args) != "argument_list" || args.NamedChildCount() == 0 {
		return
	}
	wrapped := args.NamedChild(0)
	if k := kindOf(wrapped); k != "identifier" && k != "attribute" {
		return
	}
	w.emitCallEdge(wrapped)
}

// partialUsedHere reports a partial that is called, passed to a call, or bound to
// a local name that the enclosing loop body, or the function body when there is
// no loop, calls or passes to a call.
func (w *pyWalker) partialUsedHere(call *sitter.Node) bool {
	cur, p := call, call.Parent()
	for p != nil && kindOf(p) == "parenthesized_expression" {
		cur, p = p, p.Parent()
	}
	if p == nil {
		return false
	}
	switch kindOf(p) {
	case "argument_list", "keyword_argument":
		return true
	case "call":
		f := p.ChildByFieldName("function")
		return f != nil && f.StartByte() == cur.StartByte() && f.EndByte() == cur.EndByte()
	case "assignment":
		left, right := p.ChildByFieldName("left"), p.ChildByFieldName("right")
		if left == nil || right == nil || kindOf(left) != "identifier" || right.StartByte() != cur.StartByte() {
			return false
		}
		return pyNameUsedAsCallable(pyPartialScope(p), pyText(left, w.src), left, w.src)
	}
	return false
}

// pyPartialScope is the body a bound partial must be used in: the innermost loop
// around the assignment, or else its function.
func pyPartialScope(n *sitter.Node) *sitter.Node {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch kindOf(p) {
		case "for_statement", "while_statement":
			return p.ChildByFieldName("body")
		case "function_definition", "lambda", "class_definition", "module":
			return p
		}
	}
	return nil
}

// pyNameUsedAsCallable reports whether scope calls name, or passes it to a call,
// anywhere but at the binding itself.
func pyNameUsedAsCallable(scope *sitter.Node, name string, binding *sitter.Node, src []byte) bool {
	if scope == nil {
		return false
	}
	found := false
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil || found {
			return
		}
		if kindOf(n) == "identifier" && n.StartByte() != binding.StartByte() && pyText(n, src) == name {
			if p := n.Parent(); p != nil {
				switch kindOf(p) {
				case "argument_list":
					found = true
				case "keyword_argument":
					v := p.ChildByFieldName("value")
					found = v != nil && v.StartByte() == n.StartByte()
				case "call":
					f := p.ChildByFieldName("function")
					found = f != nil && f.StartByte() == n.StartByte()
				}
			}
			return
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(scope)
	return found
}

// isFunctoolsPartial reports a callee that is functools.partial: `partial`
// imported from functools, or `functools.partial` on the imported module.
func (w *pyWalker) isFunctoolsPartial(fn *sitter.Node) bool {
	switch kindOf(fn) {
	case "identifier":
		name := pyText(fn, w.src)
		if w.localBound[name] {
			return false
		}
		target, _ := w.imported(name)
		return target == "functools.partial"
	case "attribute":
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if obj == nil || attr == nil || kindOf(obj) != "identifier" || pyText(attr, w.src) != "partial" {
			return false
		}
		mod := pyText(obj, w.src)
		if w.localBound[mod] {
			return false
		}
		target, _ := w.imported(mod)
		return target == "functools"
	}
	return false
}
