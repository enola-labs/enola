package phpextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A callable written as a value calls what it names.
//
//	set_error_handler([Misc::class, 'silence_errors']);
//	usort($rows, 'App\Sort::byDate');
//	array_map('esc_html', $labels);
//
// The method or function such a value names had no caller. A class-constant array
// (`[Foo::class, 'bar']`, `self::class` and `static::class` included) names a method
// wherever it is written; a string names one only as the callable argument of a
// PHP function that calls it, since a string like `'Foo::bar'` is as often an event
// name or a log line. A string is a fully-qualified name, never read through the
// file's imports. The edge goes to a method the named class declares or inherits,
// or to a function the repository declares, and to nothing else; a route or hook
// handler is already reached through its registration and gains no edge. A
// dynamic method name (`$obj->$name()`) names no method and draws no edge.

// propStringCallables carries, on a function, method or file, the callables its
// code writes as values, `Class::method` or a function's name, to
// bindStringCallables. It never leaves the extractor.
const propStringCallables = "_php_string_callables"

// callableArgs are the positions at which PHP functions take a callable they call.
var callableArgs = map[string]int{
	"call_user_func": 0, "call_user_func_array": 0, "forward_static_call": 0, "forward_static_call_array": 0,
	"array_map": 0, "array_filter": 1, "array_walk": 1, "array_walk_recursive": 1, "array_reduce": 1,
	"usort": 1, "uasort": 1, "uksort": 1, "iterator_apply": 1, "preg_replace_callback": 1,
	"spl_autoload_register": 0, "set_error_handler": 0, "set_exception_handler": 0,
	"register_shutdown_function": 0, "register_tick_function": 0, "ob_start": 0, "header_register_callback": 0,
}

// noteStringCallable notes a string the called PHP function takes as its callable.
// A method it names is also a call site of unknown arguments (paramcallers.go).
func (w *phpWalker) noteStringCallable(call, fn *sitter.Node, ownerIdx int) {
	name := strings.TrimPrefix(phpText(fn, w.src), `\`)
	idx, ok := callableArgs[strings.ToLower(name)]
	if !ok || ownerIdx < 0 {
		return
	}
	s := strings.TrimPrefix(stringLiteral(positionalArg(call.ChildByFieldName("arguments"), idx), w.src), `\`)
	class, method, isMethod := strings.Cut(s, "::")
	switch {
	case isMethod && qualifiedName(class) && isIdentifier(method):
		w.out[ownerIdx].AddPropStrings(propStringCallables, class+"::"+method)
		w.callSites = append(w.callSites, method+siteSep)
	case !isMethod && qualifiedName(s):
		w.out[ownerIdx].AddPropStrings(propStringCallables, s)
	}
}

// noteClassCallable notes `[Foo::class, 'bar']`, an array of two elements, as a
// callable naming Foo::bar.
func (w *phpWalker) noteClassCallable(node *sitter.Node, ownerIdx int) {
	if ownerIdx < 0 || node.NamedChildCount() != 2 {
		return
	}
	first, second := node.NamedChild(0), node.NamedChild(1)
	if kindOf(first) != "array_element_initializer" || kindOf(second) != "array_element_initializer" ||
		first.NamedChildCount() != 1 || second.NamedChildCount() != 1 {
		return
	}
	ref := first.NamedChild(0)
	if kindOf(ref) != "class_constant_access_expression" || ref.NamedChildCount() != 2 ||
		phpText(ref.NamedChild(1), w.src) != "class" {
		return
	}
	scope := ref.NamedChild(0)
	if k := kindOf(scope); (k != "name" && k != "qualified_name" && k != "relative_scope") || phpText(scope, w.src) == "parent" {
		return
	}
	method := stringLiteral(second.NamedChild(0), w.src)
	if class := w.className(phpText(scope, w.src)); class != "" && isIdentifier(method) {
		w.out[ownerIdx].AddPropStrings(propStringCallables, class+"::"+method)
	}
}

// qualifiedName reports whether s is a name, namespaced or not.
func qualifiedName(s string) bool {
	for _, seg := range strings.Split(s, `\`) {
		if !isIdentifier(seg) {
			return false
		}
	}
	return true
}

// bindStringCallables adds a calls edge from each noted callable to the method or
// function it names, and removes the carrier prop.
func bindStringCallables(allFacts []facts.Fact) {
	ix := newClassIndex(allFacts)
	funcs := map[string]bool{}
	handlers := map[string]bool{}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolFunc {
			funcs[f.Name] = true
		}
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelHandledBy {
				handlers[rel.Target] = true
			}
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		raw, ok := f.Props[propStringCallables]
		if !ok {
			continue
		}
		delete(f.Props, propStringCallables)
		names, _ := raw.([]string)
		for _, name := range names {
			target := ""
			if sep := strings.LastIndex(name, "::"); sep > 0 {
				if ix.hasClass(name[:sep]) {
					target = ix.declaringMethod(name[:sep], name[sep+2:])
				}
			} else if funcs[name] {
				target = name
			}
			if target != "" && target != f.Name && !handlers[target] && !f.HasRelation(facts.RelCalls, target) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
		}
	}
}
