package pythonextractor

import (
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// An instance dispatch table is a dict literal `__init__` assigns to an attribute
// of self, picked from by key and called in another method:
//
//	class Classifier:
//	    def __init__(self):
//	        self.table = {"sample": self.sample}
//
//	    def classify(self, kind, x):
//	        f = self.table.get(kind)     # or self.table[kind](x)
//	        if f is not None:
//	            return f(x)
//
// It is read as a dispatch table of a body is (dispatchtable.go), under one more
// rule: `__init__` binds the attribute once, in a statement of its own body, and
// nothing in the class binds or changes it again. Another `self.table = …`,
// `self.table[k] = …`, `del self.table[k]`, `self.table |= …`, a mutating method
// called on it (update, setdefault, pop, popitem, clear) or a class attribute of
// the same name, anywhere in the class, nested functions included, and the
// attribute is no table. A subclass that rebinds the attribute is not looked for,
// as the attribute types of selfattrs.go do not look for one.
//
// The values are read where they were written, in `__init__`: `self.m` is a method
// of the class, and a name `__init__` binds (a parameter or a local) could hold
// anything and names no target.

// pyInstanceTable is the dict literal an instance table holds, and the names
// `__init__` binds, which hide module names in its values.
type pyInstanceTable struct {
	dict      *sitter.Node
	initBound map[string]bool
}

// pyTableMutators are the dict methods that change a dict in place.
var pyTableMutators = map[string]bool{
	"update": true, "setdefault": true, "pop": true, "popitem": true, "clear": true,
	"__setitem__": true, "__delitem__": true,
}

// collectInstanceTables finds a class's instance dispatch tables, by attribute name.
func collectInstanceTables(body *sitter.Node, src []byte) map[string]*pyInstanceTable {
	if body == nil {
		return nil
	}
	var init *sitter.Node
	binds := map[string]int{}
	spoiled := map[string]bool{}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		written := body.NamedChild(i)
		member := pyDefinition(written)
		if member == nil {
			continue
		}
		switch kindOf(member) {
		case "function_definition":
			// A decorated __init__ may not be the one that runs.
			if pyFuncName(member, src) == "__init__" && kindOf(written) == "function_definition" {
				init = member
			}
			pyInstanceTableUses(member.ChildByFieldName("body"), src, binds, spoiled)
		case "expression_statement":
			// A class attribute of the same name: `table = {...}` in the class body.
			if st := member.NamedChild(0); kindOf(st) == "assignment" {
				pyEachBoundName(st.ChildByFieldName("left"), src, func(name string) { spoiled[name] = true })
			}
		}
	}
	if init == nil {
		return nil
	}
	initBody := init.ChildByFieldName("body")
	var out map[string]*pyInstanceTable
	var bound map[string]bool
	for i := uint(0); initBody != nil && i < initBody.NamedChildCount(); i++ {
		stmt := initBody.NamedChild(i)
		if kindOf(stmt) != "expression_statement" || stmt.NamedChildCount() != 1 {
			continue
		}
		asg := stmt.NamedChild(0)
		if kindOf(asg) != "assignment" {
			continue
		}
		name := selfAttrName(asg.ChildByFieldName("left"), src)
		right := pyUnparen(asg.ChildByFieldName("right"))
		if name == "" || kindOf(right) != "dictionary" || binds[name] != 1 || spoiled[name] {
			continue
		}
		if bound == nil {
			bound = collectLocalBoundNames(init.ChildByFieldName("parameters"), initBody, src)
		}
		if out == nil {
			out = map[string]*pyInstanceTable{}
		}
		out[name] = &pyInstanceTable{dict: right, initBound: bound}
	}
	return out
}

// pyInstanceTableUses counts the bindings of each `self.X` under n and marks an
// attribute that is changed in any other way, nested scopes included.
func pyInstanceTableUses(n *sitter.Node, src []byte, binds map[string]int, spoiled map[string]bool) {
	if n == nil {
		return
	}
	switch kindOf(n) {
	case "assignment", "augmented_assignment":
		left := n.ChildByFieldName("left")
		if name := selfAttrName(left, src); name != "" {
			if kindOf(n) == "augmented_assignment" {
				spoiled[name] = true
			} else {
				binds[name]++
			}
		} else {
			pyEachSelfTarget(left, src, spoiled)
		}
	case "delete_statement":
		pyEachSelfTarget(n, src, spoiled)
	case "call":
		if fn := n.ChildByFieldName("function"); kindOf(fn) == "attribute" {
			if name := selfAttrName(fn.ChildByFieldName("object"), src); name != "" &&
				pyTableMutators[pyText(fn.ChildByFieldName("attribute"), src)] {
				spoiled[name] = true
			}
		}
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		pyInstanceTableUses(n.NamedChild(i), src, binds, spoiled)
	}
}

// pyEachSelfTarget marks every `self.X` an assignment target or a del statement
// writes through: `self.X` in a tuple of targets, and `self.X[k]`.
func pyEachSelfTarget(n *sitter.Node, src []byte, spoiled map[string]bool) {
	if n == nil {
		return
	}
	if name := selfAttrName(n, src); name != "" {
		spoiled[name] = true
		return
	}
	if kindOf(n) == "subscript" {
		pyEachSelfTarget(pyUnparen(n.ChildByFieldName("value")), src, spoiled)
		return
	}
	switch kindOf(n) {
	case "pattern_list", "tuple_pattern", "list_pattern", "expression_list", "parenthesized_expression", "delete_statement", "tuple", "list":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			pyEachSelfTarget(n.NamedChild(i), src, spoiled)
		}
	}
}

// pyEachBoundName calls fn on each plain name an assignment target binds.
func pyEachBoundName(n *sitter.Node, src []byte, fn func(string)) {
	switch kindOf(n) {
	case "identifier":
		fn(pyText(n, src))
	case "pattern_list", "tuple_pattern", "list_pattern":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			pyEachBoundName(n.NamedChild(i), src, fn)
		}
	}
}

// instanceTable is the instance dispatch table `self.X` names in a method of the
// innermost class, or nil: in the class body, and in a nested function that binds
// self anew, self is not the instance.
func (w *pyWalker) instanceTable(n *sitter.Node) (string, *pyInstanceTable) {
	if len(w.instanceTables) == 0 || len(w.instanceTables) != len(w.typeStack) || w.selfRebound > 0 || w.inClassBody() {
		return "", nil
	}
	name := selfAttrName(n, w.src)
	if name == "" {
		return "", nil
	}
	if t := w.instanceTables[len(w.instanceTables)-1][name]; t != nil {
		return name, t
	}
	return "", nil
}

// mentionsInstanceTable says whether a body reads one of the innermost class's
// instance tables, so a body that does not skips the registry pass.
func (w *pyWalker) mentionsInstanceTable(n *sitter.Node) bool {
	if len(w.instanceTables) == 0 || len(w.instanceTables[len(w.instanceTables)-1]) == 0 {
		return false
	}
	var found func(*sitter.Node) bool
	found = func(n *sitter.Node) bool {
		if _, t := w.instanceTable(n); t != nil {
			return true
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if found(n.NamedChild(i)) {
				return true
			}
		}
		return false
	}
	return found(n)
}
