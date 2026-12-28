package javaextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// #895: RxJava and Reactor share operator names with java.util.stream. On a Stream,
// or on a reactive chain of many values (a Flux, a Flowable, an Observable from a
// collection), the lambda of a flatMap runs per element, a loop. On a chain of one
// value (a Single, a Maybe, a Mono, an Observable of one response) it runs once: "log
// in, then load the profile" is one request after another.
//
// The Kotlin extractor judges a whole function by its return type and text
// (detectReactiveContext). That would stop counting a real Stream loop in a function
// that also has a reactive chain, and a chain over a collection. So each call is
// judged by its own chain, and only positive evidence of one value drops the loop:
// a chain whose type is not known stays a loop.

// javaReactiveOps are the iterator names that are also RxJava / Reactor operators.
var javaReactiveOps = map[string]bool{
	"map": true, "flatMap": true, "filter": true, "reduce": true,
}

// javaPerElementCalls start or turn a chain into one value per element: of a
// collection, an array, a range, or a Stream.
var javaPerElementCalls = map[string]bool{
	"fromIterable": true, "fromArray": true, "fromStream": true, "range": true, "rangeLong": true,
	"flattenAsObservable": true, "flattenAsFlowable": true, "flattenAsFlux": true,
	"flatMapIterable": true, "concatMapIterable": true, "flatMapMany": true,
	"stream": true, "parallelStream": true,
}

// javaStreamRoots are the types whose static calls start a Stream.
var javaStreamRoots = map[string]bool{
	"Stream": true, "IntStream": true, "LongStream": true, "DoubleStream": true,
	"Arrays": true, "StreamSupport": true,
}

// javaStreamOnlyOps are Stream operations RxJava and Reactor do not have. One after
// the call in the same chain makes the chain a Stream.
var javaStreamOnlyOps = map[string]bool{
	"toArray": true, "sum": true, "average": true, "boxed": true, "summaryStatistics": true,
	"mapToInt": true, "mapToLong": true, "mapToDouble": true, "mapToObj": true,
	"findFirst": true, "findAny": true, "anyMatch": true, "allMatch": true, "noneMatch": true,
	"iterator": true, "forEachOrdered": true, "peek": true,
}

// javaCollapsingOps turn many values into one (Observable.toList() is a Single). One
// after the call means a one-value type at the end of the chain says nothing about it.
var javaCollapsingOps = map[string]bool{
	"toList": true, "toSortedList": true, "toMap": true, "toMultimap": true, "collect": true,
	"collectList": true, "collectMap": true, "reduce": true, "count": true,
	"single": true, "singleOrError": true, "first": true, "firstOrError": true,
	"last": true, "lastOrError": true, "elementAt": true, "elementAtOrError": true,
	"all": true, "any": true, "contains": true, "next": true, "then": true,
	"singleOrEmpty": true, "ignoreElements": true, "thenReturn": true, "thenEmpty": true,
	"hasElements": true, "hasElement": true, "collectSortedList": true, "collectMultimap": true,
	"firstElement": true, "lastElement": true, "flatMapCompletable": true, "as": true,
}

// javaRxJavaOnlyOps are RxJava operators a Stream does not have. In a file that uses
// RxJava and not Reactor, one in the chain makes it an RxJava chain. Its values are
// many only for a Flowable or a per-element source, which are checked first.
var javaRxJavaOnlyOps = map[string]bool{
	"subscribeOn": true, "observeOn": true, "subscribe": true, "compose": true,
	"blockingGet": true, "blockingFirst": true, "blockingSingle": true, "blockingLast": true,
	"doOnSuccess": true, "doAfterSuccess": true, "doOnNext": true, "doOnError": true,
	"doOnSubscribe": true, "doOnComplete": true, "doFinally": true,
	"onErrorReturn": true, "onErrorReturnItem": true, "onErrorResumeNext": true,
	"toSingle": true, "toObservable": true, "toMaybe": true, "toCompletable": true,
	"flatMapCompletable": true, "flatMapSingle": true, "flatMapMaybe": true, "flatMapObservable": true,
	"ignoreElement": true, "ignoreElements": true, "andThen": true,
}

// javaToOneOps make one value of many (Observable.single(x) is a Single, Flux.next() a
// Mono). One earlier in the receiver chain means the chain carries one value from it on.
var javaToOneOps = map[string]bool{
	"single": true, "singleOrError": true, "first": true, "firstOrError": true,
	"last": true, "lastOrError": true, "elementAt": true, "elementAtOrError": true,
	"toSingle": true, "toMaybe": true, "toList": true, "toSortedList": true, "toMap": true,
	"toMultimap": true, "collectList": true, "collectMap": true, "count": true, "next": true,
}

// javaRxJavaOneTypes are the RxJava types a flatMap lambda can return only when the
// chain is not a Flowable, whose flatMap takes a Publisher.
var javaRxJavaOneTypes = map[string]bool{"Observable": true, "Single": true, "Maybe": true, "Completable": true}

// manyMark follows a local whose initializer emits per element
// (`Observable<String> each = Observable.fromIterable(xs);`), in localTypes beside it,
// so a chain on the local is judged as the same chain written inline (#897).
const manyMark = "<many>"

// markPerElementLocals records the locals of a declaration whose initializer holds a
// per-element call. bindLocal has already cleared the mark of each name it binds. A
// local declared as one value (`Single<List<String>> all = Observable.fromIterable(ids).toList();`)
// holds one, whatever its initializer is made of.
func (w *astWalker) markPerElementLocals(decl *sitter.Node) {
	if t := decl.ChildByFieldName("type"); t != nil && javaReactiveKind(nodeText(t, w.src)) == kindOne {
		return
	}
	for i := uint(0); i < decl.NamedChildCount(); i++ {
		d := decl.NamedChild(i)
		if kindOf(d) != "variable_declarator" {
			continue
		}
		name, value := d.ChildByFieldName("name"), d.ChildByFieldName("value")
		if name != nil && kindOf(name) == "identifier" && value != nil && w.hasPerElementCall(value) {
			w.setLocal(nodeText(name, w.src)+manyMark, "many")
		}
	}
}

type reactiveKind int

const (
	kindUnknown    reactiveKind = iota
	kindMany                    // a Stream, a Flux, a Flowable: a loop
	kindOne                     // a Single, a Maybe, a Completable, a Mono
	kindObservable              // an RxJava Observable: one value unless a per-element source is in it
)

// javaReactiveKind classifies a declared type, as the walker records it or as it is
// written. A type the walker only marked for the cross-file pass ("T.m()") is unknown.
func javaReactiveKind(t string) reactiveKind {
	if t == "" || strings.HasSuffix(t, callMark) {
		return kindUnknown
	}
	if i := strings.IndexByte(t, '<'); i >= 0 {
		t = t[:i]
	}
	t = strings.TrimSpace(t)
	if i := strings.LastIndexByte(t, '.'); i >= 0 {
		t = t[i+1:]
	}
	switch t {
	case "Stream", "IntStream", "LongStream", "DoubleStream", "BaseStream", "Flux", "Flowable", "ParallelFlowable", "ParallelFlux":
		return kindMany
	case "Single", "Maybe", "Completable", "Mono":
		return kindOne
	case "Observable":
		return kindObservable
	}
	return kindUnknown
}

// reactiveImports reports whether the file imports RxJava and Reactor, one type at a
// time or on demand.
func (w *astWalker) reactiveImports() (rxjava, reactor bool) {
	check := func(imp string) {
		switch {
		case strings.HasPrefix(imp, "io.reactivex.") || strings.HasPrefix(imp, "rx."):
			rxjava = true
		case strings.HasPrefix(imp, "reactor.core.publisher."):
			reactor = true
		}
	}
	for _, imp := range w.importMap {
		check(imp)
	}
	for _, imp := range w.wildcards {
		check(imp + ".")
	}
	return rxjava, reactor
}

// oneValueReactiveCall reports whether call, an iterator with a lambda, is a reactive
// operator on a chain of one value, so its lambda is not a loop.
func (w *astWalker) oneValueReactiveCall(call *sitter.Node) bool {
	nameNode := call.ChildByFieldName("name")
	if nameNode == nil || !javaReactiveOps[nodeText(nameNode, w.src)] {
		return false
	}
	rxjava, reactor := w.reactiveImports()
	if !rxjava && !reactor {
		return false
	}
	recv := call.ChildByFieldName("object")
	// A per-element source anywhere in the receiver: at its start, inside a helper's
	// argument (RxHelper.getObservable(Observable.fromIterable(xs))), or in the lambda
	// of an earlier flatMap (flatMap(x -> Observable.fromIterable(x.items))).
	if w.hasPerElementCall(recv) {
		return false
	}
	// A flatMap whose lambda returns a Flowable is a Flowable's: an Observable's,
	// a Single's and a Maybe's flatMap cannot take one (#897).
	if rxjava && w.lambdaReturnsFlowable(call) {
		return false
	}
	one := false
	var names []string
	for n := recv; n != nil; {
		switch kindOf(n) {
		case "parenthesized_expression":
			n = n.NamedChild(0)
			continue
		case "method_invocation":
			if nn := n.ChildByFieldName("name"); nn != nil {
				names = append(names, nodeText(nn, w.src))
				if javaToOneOps[nodeText(nn, w.src)] {
					one = true
				}
			}
			switch javaReactiveKind(w.receiverType(n)) {
			case kindMany:
				return false
			case kindOne, kindObservable:
				one = true
			}
			n = n.ChildByFieldName("object")
			continue
		case "identifier":
			if javaStreamRoots[nodeText(n, w.src)] || w.localTypes[nodeText(n, w.src)+manyMark] != "" {
				return false
			}
		}
		switch javaReactiveKind(w.receiverType(n)) {
		case kindMany:
			return false
		case kindOne, kindObservable:
			one = true
		}
		n = nil // the start of the chain
	}
	after, end := javaChainAfter(call, w.src)
	for _, name := range after {
		if javaStreamOnlyOps[name] {
			return false
		}
	}
	switch javaReactiveKind(javaDeclaredTypeOf(end, w.src)) {
	case kindMany:
		return false
	case kindObservable:
		one = true
	case kindOne:
		if !javaAnyIn(after, javaCollapsingOps) {
			one = true
		}
	}
	if !one && rxjava && !reactor && (javaAnyIn(names, javaRxJavaOnlyOps) || javaAnyIn(after, javaRxJavaOnlyOps) ||
		w.lambdaReturnsRxJavaOne(call)) {
		one = true
	}
	return one
}

// hasPerElementCall reports whether n holds a call that emits per element.
func (w *astWalker) hasPerElementCall(n *sitter.Node) bool {
	if n == nil {
		return false
	}
	if kindOf(n) == "method_invocation" {
		if nn := n.ChildByFieldName("name"); nn != nil {
			name := nodeText(nn, w.src)
			if javaPerElementCalls[name] || (name == "just" && javaArgCount(n) > 1) {
				return true
			}
		}
		if o := n.ChildByFieldName("object"); o != nil && kindOf(o) == "identifier" && javaStreamRoots[nodeText(o, w.src)] {
			return true
		}
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if w.hasPerElementCall(n.NamedChild(i)) {
			return true
		}
	}
	return false
}

// javaChainAfter returns the names of the calls made on call's result, in order
// (x.flatMap(...).toList().blockingGet() gives toList, blockingGet), and the
// outermost expression of the chain.
func javaChainAfter(call *sitter.Node, src []byte) ([]string, *sitter.Node) {
	var names []string
	cur := call
	for {
		p := cur.Parent()
		for p != nil && kindOf(p) == "parenthesized_expression" {
			cur, p = p, p.Parent()
		}
		if p == nil || kindOf(p) != "method_invocation" {
			return names, cur
		}
		o := p.ChildByFieldName("object")
		if o == nil || o.StartByte() != cur.StartByte() || o.EndByte() != cur.EndByte() {
			return names, cur
		}
		if nn := p.ChildByFieldName("name"); nn != nil {
			names = append(names, nodeText(nn, src))
		}
		cur = p
	}
}

// javaDeclaredTypeOf returns the written type the value of expr is declared as: the
// return type of the method it is returned from, or the type of the variable or
// field it initializes. "" when it is used any other way, returned from a lambda, or
// declared var.
func javaDeclaredTypeOf(expr *sitter.Node, src []byte) string {
	p := expr.Parent()
	if p == nil {
		return ""
	}
	switch kindOf(p) {
	case "return_statement":
		for a := p.Parent(); a != nil; a = a.Parent() {
			switch kindOf(a) {
			case "lambda_expression":
				return ""
			case "method_declaration":
				if t := a.ChildByFieldName("type"); t != nil {
					return nodeText(t, src)
				}
				return ""
			}
		}
	case "variable_declarator":
		if v := p.ChildByFieldName("value"); v != nil && v.StartByte() == expr.StartByte() {
			if d := p.Parent(); d != nil {
				if t := d.ChildByFieldName("type"); t != nil && nodeText(t, src) != "var" {
					return nodeText(t, src)
				}
			}
		}
	}
	return ""
}

func javaAnyIn(names []string, set map[string]bool) bool {
	for _, n := range names {
		if set[n] {
			return true
		}
	}
	return false
}

// lambdaReturnsRxJavaOne reports whether the lambda of call returns an RxJava
// Observable, Single, Maybe or Completable made by a static call
// (flatMap(c -> Observable.just(c))). A Flowable's flatMap could not take it, and a
// Stream's needs a Stream, so the chain is an RxJava chain other than a Flowable.
func (w *astWalker) lambdaReturnsRxJavaOne(call *sitter.Node) bool {
	for _, r := range w.lambdaReturned(call) {
		for kindOf(r) == "method_invocation" {
			o := r.ChildByFieldName("object")
			if o != nil && kindOf(o) == "identifier" {
				if javaRxJavaOneTypes[nodeText(o, w.src)] {
					return true
				}
				break
			}
			r = o
		}
	}
	return false
}

// lambdaReturnsFlowable reports whether call is a flatMap whose lambda returns a
// Flowable: a call ending in toFlowable(), or a chain made by a static Flowable call
// that does not turn it into something else (Flowable.just(x).toObservable()).
func (w *astWalker) lambdaReturnsFlowable(call *sitter.Node) bool {
	if nn := call.ChildByFieldName("name"); nn == nil || nodeText(nn, w.src) != "flatMap" {
		return false
	}
	for _, r := range w.lambdaReturned(call) {
		if kindOf(r) != "method_invocation" {
			continue
		}
		if nn := r.ChildByFieldName("name"); nn != nil && nodeText(nn, w.src) == "toFlowable" {
			return true
		}
		converted := false
		for n := r; kindOf(n) == "method_invocation"; {
			if nn := n.ChildByFieldName("name"); nn != nil {
				name := nodeText(nn, w.src)
				if javaToOneOps[name] || strings.HasPrefix(name, "to") {
					converted = true
				}
			}
			o := n.ChildByFieldName("object")
			if o != nil && kindOf(o) == "identifier" {
				if nodeText(o, w.src) == "Flowable" && !converted {
					return true
				}
				break
			}
			n = o
		}
	}
	return false
}

// lambdaReturned returns the expressions the lambda of call returns: its body, or
// what each return statement of its block returns (not those of nested lambdas or
// anonymous classes).
func (w *astWalker) lambdaReturned(call *sitter.Node) []*sitter.Node {
	lambda := javaStreamLambda(call, w.src)
	if lambda == nil {
		return nil
	}
	body := lambda.ChildByFieldName("body")
	if body == nil {
		return nil
	}
	var returned []*sitter.Node
	if kindOf(body) == "block" {
		var find func(n *sitter.Node)
		find = func(n *sitter.Node) {
			for i := uint(0); i < n.NamedChildCount(); i++ {
				c := n.NamedChild(i)
				switch kindOf(c) {
				case "lambda_expression", "class_body":
					continue // a return there is another function's
				case "return_statement":
					if c.NamedChildCount() > 0 {
						returned = append(returned, c.NamedChild(0))
					}
				}
				find(c)
			}
		}
		find(body)
	} else {
		returned = append(returned, body)
	}
	return returned
}
