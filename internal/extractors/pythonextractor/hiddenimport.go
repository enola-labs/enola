package pythonextractor

import (
	"slices"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A local that hides an import may still hold what the import names:
//
//	from django.apps import apps
//
//	def related(model):
//	    apps = model._meta.apps                      # handed on under its own name
//
//	def _check(apps): ...
//	def check(): return _check(apps)                 # given the import by a call

// pyKeptImport is a function in which name holds the imported value though it is bound
// there. Lines are 1-based.
type pyKeptImport struct {
	name       string
	start, end int
}

// keepsImport reports whether, in the function being walked, a local or parameter called
// name holds the import of that name.
func (w *pyWalker) keepsImport(name string) bool {
	if !w.keptRead {
		w.keptRead = true
		if w.root != nil {
			w.kept = collectKeptImports(w.root, w.src)
		}
	}
	if len(w.kept) == 0 {
		return false
	}
	start, end := 1, 0
	if owner := w.currentOwner(); owner != nil {
		start, end = owner.Line, owner.EndLine
	}
	return slices.ContainsFunc(w.kept, func(k pyKeptImport) bool {
		return k.name == name && (end == 0 || k.start <= end && k.end >= start)
	})
}

// collectKeptImports finds the functions of a file in which a name is bound to a value of
// its own name, and those a call in the file gives the module's value of a parameter's
// name.
func collectKeptImports(root *sitter.Node, src []byte) []pyKeptImport {
	var out []pyKeptImport
	given := map[string][]string{} // function -> the names its calls pass
	params := map[string]map[string]bool{}
	spans := map[string][2]int{}
	// scopes are the names bound in each function and comprehension around the node.
	var scopes []map[string]bool
	hidden := func(name string) bool {
		return slices.ContainsFunc(scopes, func(bound map[string]bool) bool { return bound[name] })
	}
	var walk func(n *sitter.Node, start, end int)
	walk = func(n *sitter.Node, start, end int) {
		switch kindOf(n) {
		case "function_definition":
			start, end = int(n.StartPosition().Row)+1, int(n.EndPosition().Row)+1
			if name := n.ChildByFieldName("name"); name != nil {
				bound := map[string]bool{}
				pyParamBoundNames(n.ChildByFieldName("parameters"), src, bound)
				params[pyText(name, src)], spans[pyText(name, src)] = bound, [2]int{start, end}
			}
			scopes = append(scopes, collectLocalBoundNames(n.ChildByFieldName("parameters"), n.ChildByFieldName("body"), src))
			defer func() { scopes = scopes[:len(scopes)-1] }()
		case "list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression", "lambda":
			bound := map[string]bool{}
			pyParamBoundNames(n.ChildByFieldName("parameters"), src, bound)
			for i := uint(0); i < n.NamedChildCount(); i++ {
				if c := n.NamedChild(i); kindOf(c) == "for_in_clause" {
					pyBindTargets(c.ChildByFieldName("left"), src, bound)
				}
			}
			scopes = append(scopes, bound)
			defer func() { scopes = scopes[:len(scopes)-1] }()
		case "assignment":
			left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
			if left != nil && right != nil && kindOf(left) == "identifier" && start > 0 && namesItself(pyText(left, src), right, src) {
				out = append(out, pyKeptImport{name: pyText(left, src), start: start, end: end})
			}
		case "call":
			fn, args := n.ChildByFieldName("function"), n.ChildByFieldName("arguments")
			if fn != nil && args != nil && kindOf(fn) == "identifier" {
				for i := uint(0); i < args.NamedChildCount(); i++ {
					arg := args.NamedChild(i)
					if kindOf(arg) == "keyword_argument" {
						arg = arg.ChildByFieldName("value")
					}
					if arg != nil && kindOf(arg) == "identifier" && !hidden(pyText(arg, src)) {
						given[pyText(fn, src)] = append(given[pyText(fn, src)], pyText(arg, src))
					}
				}
			}
		}
		for i := uint(0); i < uint(n.ChildCount()); i++ {
			walk(n.Child(i), start, end)
		}
	}
	walk(root, 0, 0)
	for fn, names := range given {
		for _, name := range names {
			if params[fn][name] {
				out = append(out, pyKeptImport{name: name, start: spans[fn][0], end: spans[fn][1]})
			}
		}
	}
	return out
}

// namesItself reports whether value is an attribute called name, or `getattr(x, "name")`.
func namesItself(name string, value *sitter.Node, src []byte) bool {
	switch kindOf(value) {
	case "attribute":
		attr := value.ChildByFieldName("attribute")
		return attr != nil && pyText(attr, src) == name
	case "call":
		fn, args := value.ChildByFieldName("function"), value.ChildByFieldName("arguments")
		return fn != nil && args != nil && pyText(fn, src) == "getattr" && args.NamedChildCount() >= 2 &&
			strings.Trim(pyText(args.NamedChild(1), src), `"'`) == name
	}
	return false
}
