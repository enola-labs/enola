package javaextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a map holds.
//
//	private final Map<String, Link> links;
//	links.get(id).close();                                      // Link.close
//	for (var link : links.values()) link.close();
//	for (var e : links.entrySet()) e.getValue().close();
//	for (Map.Entry<String, Link> e : sorted(links)) e.getValue().close();

// holding is what a variable holds: the type of a collection's elements, or of the
// values of a map or a map's entry.
type holding struct{ elem, value string }

func (w *astWalker) holdingType(typeNode *sitter.Node) holding {
	return holding{w.elementType(typeNode), w.valueType(typeNode)}
}

// heldType returns the part of holdingType a mark names.
func (w *astWalker) heldType(typeNode *sitter.Node, mark string) string {
	if mark == valueMark {
		return w.valueType(typeNode)
	}
	return w.elementType(typeNode)
}

// mapTypes are the library's maps, whose second type argument is that of the values.
var mapTypes = map[string]bool{
	"Map": true, "HashMap": true, "LinkedHashMap": true, "TreeMap": true, "SortedMap": true,
	"NavigableMap": true, "ConcurrentMap": true, "ConcurrentHashMap": true, "ConcurrentNavigableMap": true,
	"ConcurrentSkipListMap": true, "EnumMap": true, "WeakHashMap": true, "IdentityHashMap": true,
	"Hashtable": true,
}

// mapValueMethods are the methods of a map, or of an entry, that give a value.
var mapValueMethods = map[string]bool{
	"get": true, "getOrDefault": true, "getValue": true, "remove": true, "put": true, "putIfAbsent": true,
	"computeIfAbsent": true, "computeIfPresent": true, "compute": true, "merge": true, "replace": true,
}

// valueType returns the type of the values a written map or entry type holds.
func (w *astWalker) valueType(typeNode *sitter.Node) string {
	if typeNode == nil {
		return ""
	}
	switch kindOf(typeNode) {
	case "annotated_type":
		return w.valueType(lastNamedChild(typeNode))
	case "generic_type":
		full := typeFullName(typeNode, w.src)
		base := lastTypeComponent(full)
		q := w.importMap[base]
		switch {
		case q != "" && !strings.HasPrefix(q, "java.util."):
			return ""
		case base == "Entry" && (q != "" || full == "Map.Entry" || full == "java.util.Map.Entry"):
		case !mapTypes[base]:
			return ""
		}
		return w.lastArgument(typeNode, 2)
	}
	return ""
}

// entryValue returns the type of the values of the map whose entries an expression
// gives, `links` of `links.entrySet()`.
func (w *astWalker) entryValue(expr *sitter.Node) string {
	if expr == nil || kindOf(expr) != "method_invocation" {
		return ""
	}
	if name := expr.ChildByFieldName("name"); name == nil || nodeText(name, w.src) != "entrySet" {
		return ""
	}
	return w.heldOf(expr.ChildByFieldName("object"), valueMark)
}

// mapValue returns the type of the values of a map, or of an entry, that is known to be
// one: a variable's, or an expression's whose type is written in this file. Whether
// another type's field or method gives a map is for resolveCallMarks to tell.
func (w *astWalker) mapValue(expr *sitter.Node) string {
	if expr == nil {
		return ""
	}
	switch kindOf(expr) {
	case "field_access", "method_invocation":
		// Following a chain here as well would double the walk at each of its calls.
		if o := expr.ChildByFieldName("object"); o != nil && kindOf(o) != "this" {
			return ""
		}
	case "parenthesized_expression":
		return w.mapValue(expr.NamedChild(0))
	}
	return w.heldOf(expr, valueMark)
}

// cutHolder splits a type marked as what a collection or map holds.
func cutHolder(t string) (path, mark string) {
	for _, m := range []string{elementMark, valueMark} {
		if p, ok := strings.CutSuffix(t, m); ok {
			return p, m
		}
	}
	return t, ""
}
