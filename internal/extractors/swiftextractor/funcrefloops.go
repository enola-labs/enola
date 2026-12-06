package swiftextractor

import sitter "github.com/enola-labs/enola/internal/treesitter"

// An iterator method given a function in place of a closure runs that function
// per element, the same loop its closure form is: `row.map(String.init)`,
// `items.map(\.name)`, `row.reduce(0, +)`, `row.filter(isEven)`,
// `row.sorted(by: <)`, `row.first(where: matches)`.
//
// What counts as a function, so that a value argument (`prefix(5)`, `contains(x)`,
// `split(separator: " ")`) stays no loop:
//   - an operator or a key path, on any iterator method;
//   - a name or a member of one (`isEven`, `String.init`) as the argument of a
//     method that takes nothing but a function (swiftFunctionOnlyIterators), as
//     reduce's argument after its initial value, or under a predicate label
//     (swiftPredicateLabels).
// map and flatMap, which Optional has too, count only in a chain that shows a
// sequence (sequenceChain), whatever the function.
// A call that returns the function (`const(x)`) is not counted: map is as often a
// functor's (Result, IO, a connection value) as a collection's, and the call says
// nothing about which.

// swiftFunctionOnlyIterators are iterator methods whose only argument is the
// function they run per element.
var swiftFunctionOnlyIterators = map[string]bool{
	"map": true, "compactMap": true, "flatMap": true, "filter": true,
	"forEach": true, "allSatisfy": true,
}

// swiftOptionalCombinators are the iterator methods Optional has too. Given a
// function, `id.map(String.init)` or `user.map(\.name)` reads the same on an
// Optional as on an Array, and nothing but `?` or `??` marks the Optional
// (optionalCombinator), so these count only where the chain shows a sequence
// (sequenceChain).
var swiftOptionalCombinators = map[string]bool{"map": true, "flatMap": true}

// swiftSequenceOnly are methods a sequence has and an Optional does not: one of
// them after the call, or a call to one as its receiver, shows a sequence.
var swiftSequenceOnly = map[string]bool{
	"joined": true, "sorted": true, "filter": true, "reduce": true, "count": true,
	"first": true, "last": true, "prefix": true, "suffix": true, "dropFirst": true,
	"dropLast": true, "contains": true, "compactMap": true, "forEach": true,
	"enumerated": true, "reversed": true, "min": true, "max": true, "isEmpty": true,
	"allSatisfy": true, "split": true, "indices": true, "zip": true,
}

// sequenceChain reports a call whose chain shows a sequence: a sequence-only
// member read off its result (`xs.map(String.init).joined()`), or a receiver
// that is a call to one (`xs.filter(p).map(f)`).
func sequenceChain(call *sitter.Node, src []byte) bool {
	if p := call.Parent(); p != nil && kindOf(p) == "navigation_expression" {
		if t := p.ChildByFieldName("target"); t != nil && sameNode(t, call) {
			if suffix := p.ChildByFieldName("suffix"); suffix != nil {
				if id := suffix.ChildByFieldName("suffix"); id != nil && swiftSequenceOnly[nodeText(id, src)] {
					return true
				}
			}
		}
	}
	callee := firstNamedChild(call)
	if callee == nil || kindOf(callee) != "navigation_expression" {
		return false
	}
	recv := callee.ChildByFieldName("target")
	if recv == nil || kindOf(recv) != "call_expression" {
		return false
	}
	name, isNav, _, _ := calleeInfo(firstNamedChild(recv), src)
	return isNav && swiftSequenceOnly[name]
}

// swiftPredicateLabels label the function argument of an iterator method:
// first(where:), sorted(by:), prefix(while:), split(whereSeparator:).
var swiftPredicateLabels = map[string]bool{
	"where": true, "by": true, "while": true, "whereSeparator": true,
}

// functionArgument reports whether the iterator call named name passes a function
// where its closure would go.
func functionArgument(call *sitter.Node, name string, src []byte) bool {
	suffix := findChildByKind(call, "call_suffix")
	if suffix == nil {
		return false
	}
	va := findChildByKind(suffix, "value_arguments")
	if va == nil || swiftOptionalCombinators[name] && !sequenceChain(call, src) {
		return false
	}
	pos := 0
	for i := uint(0); i < va.NamedChildCount(); i++ {
		arg := va.NamedChild(i)
		if kindOf(arg) != "value_argument" {
			continue
		}
		value := arg.ChildByFieldName("value")
		label := arg.ChildByFieldName("name")
		switch {
		case value == nil || !value.IsNamed():
			// An operator (`+`, `<`) is an unnamed token.
			return true
		case isKeyPathValue(value):
			return true
		case !isFunctionReference(value):
			// A call that builds the function (`const(x)`, `formatter()`) is as
			// often a functor's map (Result, IO, a connection) as a collection's.
		case label != nil && swiftPredicateLabels[nodeText(label, src)]:
			return true
		case label == nil && swiftFunctionOnlyIterators[name]:
			return true
		case name == "reduce" && pos > 0 && label == nil:
			// reduce(0, +), reduce(into: [], add): Sequence's function is unlabeled,
			// where a reducer's reduce(into:action:) labels its value.
			return true
		}
		pos++
	}
	return false
}

// isFunctionReference reports a name or a member of one (`isEven`, `String.init`,
// `Self.double`), the form a function passed by reference takes.
func isFunctionReference(n *sitter.Node) bool {
	for n != nil {
		switch kindOf(n) {
		case "simple_identifier", "self_expression":
			return true
		case "navigation_expression":
			n = n.ChildByFieldName("target")
		default:
			return false
		}
	}
	return false
}

// isKeyPathValue reports a key path (`\.name`, `\Item.name`).
func isKeyPathValue(n *sitter.Node) bool {
	for n != nil {
		switch kindOf(n) {
		case "key_path_expression":
			return true
		case "navigation_expression":
			n = n.ChildByFieldName("target")
		default:
			return false
		}
	}
	return false
}

// countFunctionLoop counts the iterator call named name as a loop when it passes a
// function where its closure would go (closure is the closure it has, if any).
// There is no body of its own to walk: the function it runs is declared elsewhere.
// An Optional's map runs it at most once and a literal receiver a fixed number of
// times, so neither adds depth.
func (w *astWalker) countFunctionLoop(call *sitter.Node, name string, closure *sitter.Node, once bool) {
	if closure != nil || !functionArgument(call, name, w.src) {
		return
	}
	w.metrics.loopCount++
	w.metrics.decisions++
	if once {
		return
	}
	if callee := firstNamedChild(call); callee != nil && swiftConstantBoundReceiver(callee.ChildByFieldName("target"), w.src) {
		return
	}
	if w.loopDepth+1 > w.metrics.loopDepth {
		w.metrics.loopDepth = w.loopDepth + 1
	}
}
