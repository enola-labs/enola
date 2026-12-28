package dotnetextractor

import (
	"bytes"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a value is, where a call is made on it without a declared name between.
//
//	new Svc().Run();                          // a construction
//	((Svc)x).Run();                           // a cast
//	var a = x ? new Svc() : new Svc();        // both branches are a Svc
//	var s = given ?? new Svc();               // so are both sides
//	foreach (var a in services) a.Run();      // services: List<Svc>

// elementMark follows a name in a type scope for the type of its elements:
// `xs[]` for `List<Svc> xs`.
const elementMark = "[]"

// collectionTypes are the types a foreach reads elements of their one type argument
// from.
var collectionTypes = map[string]bool{
	"List": true, "IList": true, "IReadOnlyList": true, "IEnumerable": true, "IAsyncEnumerable": true,
	"ICollection": true, "IReadOnlyCollection": true, "Collection": true, "ReadOnlyCollection": true,
	"ObservableCollection": true, "HashSet": true, "ISet": true, "IReadOnlySet": true, "SortedSet": true,
	"FrozenSet": true, "Queue": true, "Stack": true, "LinkedList": true, "IQueryable": true,
	"ConcurrentBag": true, "ConcurrentQueue": true, "ConcurrentStack": true, "ImmutableArray": true,
	"ImmutableList": true, "ImmutableHashSet": true, "IImmutableList": true, "Span": true, "ReadOnlySpan": true,
	// No collection: what a factory makes is its type argument too (callResultType).
	"IDbContextFactory": true, "PooledDbContextFactory": true,
}

// expressionType is receiverType for an expression that states its type or is made of
// others.
func (w *astWalker) expressionType(n *sitter.Node) string {
	switch kindOf(n) {
	case "object_creation_expression":
		return w.receiverTypeOf(n.ChildByFieldName("type"))
	case "cast_expression":
		return w.receiverTypeOf(n.ChildByFieldName("type"))
	case "as_expression":
		return w.receiverTypeOf(n.ChildByFieldName("right"))
	case "parenthesized_expression":
		return w.receiverType(n.NamedChild(0))
	case "query_expression":
		return w.queryExpressionType(n)
	case "postfix_unary_expression":
		// `h!.Run()`
		if bytes.HasSuffix(nodeBytes(n, w.src), []byte("!")) {
			return w.receiverType(n.NamedChild(0))
		}
	case "conditional_expression":
		return w.commonType(n.ChildByFieldName("consequence"), n.ChildByFieldName("alternative"))
	case "binary_expression":
		if op := n.ChildByFieldName("operator"); op != nil && textIs(op, w.src, "??") {
			return w.commonType(n.ChildByFieldName("left"), n.ChildByFieldName("right"))
		}
	}
	return ""
}

// commonType is the type both alternatives have. One that yields nothing (null,
// default, a throw) leaves the other's.
func (w *astWalker) commonType(a, b *sitter.Node) string {
	switch {
	case a == nil || b == nil:
		return ""
	case yieldsNothing(a, w.src):
		return w.receiverType(b)
	case yieldsNothing(b, w.src):
		return w.receiverType(a)
	}
	if t := w.receiverType(a); t == w.receiverType(b) {
		return t
	}
	return ""
}

func yieldsNothing(n *sitter.Node, src []byte) bool {
	return kindOf(n) == "throw_expression" || textIs(n, src, "null") || textIs(n, src, "default")
}

// bindElements records the type of the elements of a name of a collection type.
func (w *astWalker) bindElements(into map[string]string, name string, typeNode *sitter.Node) {
	if e := w.elementType(typeNode); e != "" {
		into[name+elementMark] = e
	} else {
		delete(into, name+elementMark)
	}
}

// elementType returns the type of the elements of a written collection type.
func (w *astWalker) elementType(typeNode *sitter.Node) string {
	if typeNode != nil && kindOf(typeNode) == "nullable_type" {
		typeNode = typeNode.ChildByFieldName("type")
	}
	if typeNode == nil {
		return ""
	}
	switch kindOf(typeNode) {
	case "array_type":
		return w.receiverTypeOf(typeNode.ChildByFieldName("type"))
	case "generic_name":
		if id, ok := typeNode.NamedChildAt(0); !ok || !collectionTypes[string(nodeBytes(&id, w.src))] {
			return ""
		}
		if args := findChildByKind(typeNode, "type_argument_list"); args != nil && args.NamedChildCount() == 1 {
			return w.receiverTypeOf(args.NamedChild(0))
		}
	}
	return ""
}

// collectionElement returns the type of the elements of a name of a collection type.
func (w *astWalker) collectionElement(coll *sitter.Node) string {
	if coll == nil {
		return ""
	}
	switch kindOf(coll) {
	case "identifier":
		name := nodeText(coll, w.src)
		key := name + elementMark
		if t := w.localTypes[key]; t != "" {
			return t
		}
		if _, ok := w.localTypes[name]; ok {
			return ""
		}
		for i := len(w.memberTypes) - 1; i >= 0; i-- {
			if _, ok := w.memberTypes[i][name]; ok {
				return w.memberTypes[i][key]
			}
		}
		return w.otherHalfMember(key)
	case "member_access_expression":
		o, n := coll.ChildByFieldName("expression"), coll.ChildByFieldName("name")
		if o != nil && n != nil && isThis(o, w.src) && len(w.memberTypes) > 0 {
			name := nodeText(n, w.src)
			if _, ok := w.memberTypes[len(w.memberTypes)-1][name]; ok {
				return w.memberTypes[len(w.memberTypes)-1][name+elementMark]
			}
			return w.otherHalfMember(name + elementMark)
		}
	}
	return ""
}

// splitElements parts the types a scope declares from those of its collections'
// elements.
func splitElements(types map[string]string) (declared, elements map[string]string) {
	declared, elements = make(map[string]string, len(types)), make(map[string]string)
	for name, t := range types {
		switch {
		case t == "":
		case strings.HasSuffix(name, elementMark):
			elements[name] = t
		default:
			declared[name] = t
		}
	}
	return declared, elements
}
