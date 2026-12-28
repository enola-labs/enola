package javaextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// #895: RxJava and Reactor share operator names with java.util.stream. On a Stream,
// or on an Rx chain that starts from a collection, the lambda of a flatMap runs per
// element, a loop. On a chain that carries one value (a Single, or an Observable of
// one response), it runs once: "log in, then load the profile" is one request after
// another, not one per element.
//
// The Kotlin extractor judges a whole function by its return type and text
// (detectReactiveContext). That would stop counting a real Stream loop in a function
// that also has an Rx chain, and an Rx chain over a collection. So this judges each
// call by its own receiver chain instead.

// javaReactiveOps are the iterator names that are also RxJava / Reactor operators.
var javaReactiveOps = map[string]bool{
	"map": true, "flatMap": true, "filter": true, "reduce": true,
}

// javaReactivePackages are the packages whose import makes a file's map / flatMap
// possibly an Rx operator. Without one they are a Stream's.
var javaReactivePackages = []string{"io.reactivex.", "rx.", "reactor.core.publisher."}

// javaPerElementSources are the Rx calls that emit each element of a collection or a
// range, so the operators after them run per element.
var javaPerElementSources = map[string]bool{
	"fromIterable": true, "fromArray": true, "fromStream": true, "range": true, "rangeLong": true,
	"flattenAsObservable": true, "flattenAsFlowable": true, "flattenAsFlux": true,
	"flatMapIterable": true, "concatMapIterable": true, "flatMapMany": true,
}

// javaStreamRoots are the types whose static calls start a Stream.
var javaStreamRoots = map[string]bool{
	"Stream": true, "IntStream": true, "LongStream": true, "DoubleStream": true,
	"Arrays": true, "StreamSupport": true, "Collectors": true,
}

// usesReactive reports whether the file imports RxJava or Reactor, one type at a
// time or on demand.
func (w *astWalker) usesReactive() bool {
	for _, imp := range w.importMap {
		if javaReactivePackage(imp) {
			return true
		}
	}
	for _, imp := range w.wildcards {
		if javaReactivePackage(imp + ".") {
			return true
		}
	}
	return false
}

func javaReactivePackage(imp string) bool {
	for _, p := range javaReactivePackages {
		if strings.HasPrefix(imp, p) {
			return true
		}
	}
	return false
}

// javaStreamType reports whether a declared type is a java.util.stream Stream.
func javaStreamType(t string) bool {
	if i := strings.IndexByte(t, '<'); i >= 0 {
		t = t[:i]
	}
	if i := strings.LastIndexByte(t, '.'); i >= 0 {
		if !strings.HasPrefix(t, "java.util.stream.") {
			return false
		}
		t = t[i+1:]
	}
	switch t {
	case "Stream", "IntStream", "LongStream", "DoubleStream", "BaseStream":
		return true
	}
	return false
}

// oneValueReactiveCall reports whether call, an iterator with a lambda, is an Rx
// operator on a chain that carries one value, so its lambda is not a loop. It is one
// when the file imports RxJava or Reactor, the operator is one Rx shares with Stream,
// and nothing in the receiver chain makes it a Stream (.stream(), Stream.of,
// Arrays.stream, a variable of a Stream type) or emits per element
// (Observable.fromIterable, flattenAsObservable, just with several values).
func (w *astWalker) oneValueReactiveCall(call *sitter.Node) bool {
	nameNode := call.ChildByFieldName("name")
	if nameNode == nil || !javaReactiveOps[nodeText(nameNode, w.src)] || !w.usesReactive() {
		return false
	}
	for n := call.ChildByFieldName("object"); n != nil; {
		switch kindOf(n) {
		case "parenthesized_expression":
			n = n.NamedChild(0)
			continue
		case "method_invocation":
			name := ""
			if nn := n.ChildByFieldName("name"); nn != nil {
				name = nodeText(nn, w.src)
			}
			if name == "stream" || name == "parallelStream" || javaPerElementSources[name] {
				return false
			}
			if name == "just" && javaArgCount(n) > 1 {
				return false
			}
			if javaStreamType(w.receiverType(n)) {
				return false
			}
			n = n.ChildByFieldName("object")
		case "identifier":
			id := nodeText(n, w.src)
			return !javaStreamRoots[id] && !javaStreamType(w.receiverType(n))
		default:
			return !javaStreamType(w.receiverType(n))
		}
	}
	return true
}
