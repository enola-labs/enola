package dotnetextractor

import (
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Where a query runs.
//
//	_items.Where(i => i.Id > 0).First();                    // one round trip, at First
//	_items.Where(i => !_links.Any(l => l.Id == i.Id));      // none: Any is part of the query
//	_list.Where(i => _links.Any(l => l.Id == i.Id));        // one per element of the list
//
// An operator that composes a query gives another query, so the type travels along the
// chain and through a `var` (resolveCallMarks). A lambda passed to a query is translated
// with it, so a query member called in there makes no round trip of its own. The walker
// does not know which receivers are queries until every file has been read, so it writes
// the receiver's type of each lambda a call is made in onto the call (typedCall.inside).

// csQueryComposes are the members of a query that give a query.
var csQueryComposes = map[string]bool{
	"Where": true, "Select": true, "SelectMany": true, "OfType": true, "Cast": true,
	"OrderBy": true, "OrderByDescending": true, "ThenBy": true, "ThenByDescending": true,
	"Order": true, "OrderDescending": true, "Reverse": true,
	"Skip": true, "SkipLast": true, "SkipWhile": true, "Take": true, "TakeLast": true, "TakeWhile": true,
	"Distinct": true, "DistinctBy": true, "GroupBy": true, "GroupJoin": true, "Join": true,
	"LeftJoin": true, "RightJoin": true, "Zip": true, "DefaultIfEmpty": true,
	"Union": true, "UnionBy": true, "Concat": true, "Except": true, "ExceptBy": true,
	"Intersect": true, "IntersectBy": true, "Append": true, "Prepend": true, "AsQueryable": true,
	// Entity Framework
	"Include": true, "ThenInclude": true, "AsNoTracking": true, "AsNoTrackingWithIdentityResolution": true,
	"AsTracking": true, "AsSplitQuery": true, "AsSingleQuery": true, "IgnoreQueryFilters": true,
	"IgnoreAutoIncludes": true, "TagWith": true, "TagWithCallSite": true,
	"FromSql": true, "FromSqlRaw": true, "FromSqlInterpolated": true,
}

// csRunsLambdas are the members of a query that run their lambda in the program, on each
// row the query gave.
var csRunsLambdas = map[string]bool{
	"ToDictionary": true, "ToDictionaryAsync": true, "ToLookup": true, "ToHashSet": true,
	"ToHashSetAsync": true, "ForEachAsync": true, "AsEnumerable": true, "AsAsyncEnumerable": true,
}

// csQueryRunsSet is csQueryRuns by name.
var csQueryRunsSet = func() map[string]bool {
	out := make(map[string]bool, len(csQueryRuns))
	for _, m := range csQueryRuns {
		out[m] = true
	}
	return out
}()

// isQueryType reports whether a library type, as written, is a query.
func isQueryType(typ string) bool {
	switch csSimpleTypeName(typ) {
	case "IQueryable", "IOrderedQueryable", "DbSet":
		return true
	}
	return false
}

// class is csLibraryCall for a noted call. In the lambda of a query, another query's
// members compose.
func (c typedCall) class(written string) int {
	if c.nested && isQueryType(written) {
		return csCallPure
	}
	return csLibraryCall(written, c.method)
}

// csTranslates reports whether a member of a query translates its lambda.
func csTranslates(method string) bool {
	return csQueryComposes[method] || csQueryRunsSet[method] && !csRunsLambdas[method]
}

// lambdaCall is a call given a lambda: its receiver's type as the walker writes it, and
// the method.
type lambdaCall struct{ recv, method string }

// openCall is an invocation being walked: where its arguments start, and the call itself
// when a lambda is among them.
type openCall struct {
	args uint
	call lambdaCall
}

// hasLambda reports whether an argument is a lambda.
func hasLambda(args *sitter.Node) bool {
	if args == nil {
		return false
	}
	for i := uint(0); i < args.NamedChildCount(); i++ {
		a, ok := args.NamedChildAt(i)
		if !ok || a.NamedChildCount() == 0 {
			continue
		}
		if v, ok := a.NamedChildAt(a.NamedChildCount() - 1); ok && kindOf(&v) == "lambda_expression" {
			return true
		}
	}
	return false
}

func (w *astWalker) openCall(node *sitter.Node) {
	var c openCall
	args := node.ChildByFieldName("arguments")
	if args != nil {
		c.args = args.StartByte()
	}
	if fn := node.ChildByFieldName("function"); fn != nil && kindOf(fn) == "member_access_expression" {
		if name := fn.ChildByFieldName("name"); name != nil && hasLambda(args) {
			c.call = lambdaCall{w.receiverType(fn.ChildByFieldName("expression")), simpleTypeName(nodeText(name, w.src))}
		}
	}
	w.openCalls = append(w.openCalls, c)
}

func (w *astWalker) closeCall() { w.openCalls = w.openCalls[:len(w.openCalls)-1] }

// enterLambda records the query a lambda starting at a byte is an argument of, or that it
// is an expression tree, and returns what insideQueries is to be set back to.
func (w *astWalker) enterLambda(start uint) (saved []lambdaCall) {
	saved = w.insideQueries
	n := len(w.openCalls)
	if n == 0 && w.treeValue {
		w.enterQuery(lambdaCall{libraryMark + "IQueryable", "Where"}) // the query it is given to
	} else if n > 0 && w.openCalls[n-1].call.recv != "" && w.openCalls[n-1].args <= start {
		w.enterQuery(w.openCalls[n-1].call)
	}
	return saved
}

// enterQuery appends to a copy: the calls noted so far share the slice.
func (w *astWalker) enterQuery(c lambdaCall) {
	w.insideQueries = append(w.insideQueries[:len(w.insideQueries):len(w.insideQueries)], c)
}

// queryExpressionType is the type of `from x in xs …`: what the chain it stands for
// gives.
func (w *astWalker) queryExpressionType(n *sitter.Node) string {
	if t := w.receiverType(firstSource(n)); t != "" {
		return t + ".Select" + callMark
	}
	return ""
}

// firstSource returns what the first from clause of a query expression reads.
func firstSource(query *sitter.Node) *sitter.Node {
	from := findChildByKind(query, "from_clause")
	if from == nil || from.NamedChildCount() == 0 {
		return nil
	}
	return from.NamedChild(from.NamedChildCount() - 1)
}

// walkQueryExpression walks `from x in xs where … select …`. What the first from and
// each join read is evaluated once, outside; every other clause is a lambda.
func (w *astWalker) walkQueryExpression(node *sitter.Node) {
	typ := w.receiverType(firstSource(node))
	clause := lambdaCall{typ, "Select"}
	saved := w.insideQueries
	first := true
	for i := uint(0); i < node.ChildCount(); i++ {
		c, ok := node.ChildAt(i)
		if !ok {
			continue
		}
		if typ == "" || first && kindOf(&c) == "from_clause" {
			first = false
			w.walkForCallsAt(c)
			continue
		}
		join, source := kindOf(&c) == "join_clause", false
		if !join {
			w.enterQuery(clause)
			w.walkForCallsAt(c)
			w.insideQueries = saved
			continue
		}
		w.noteTypeNames(c.ChildByFieldName("type"))
		for j := uint(0); j < c.ChildCount(); j++ {
			part, ok := c.ChildAt(j)
			if !ok {
				continue
			}
			if !source {
				w.enterQuery(clause)
			}
			w.walkForCallsAt(part)
			w.insideQueries = saved
			source = kindOf(&part) == "in"
		}
	}
}

// treeType is the type of a lambda that is data: `Expression<Func<Item, bool>> f = i =>
// _links.Any(…)` runs nothing, and a query given f translates it.
const treeType = "Expression"

func (w *astWalker) isTreeType(typ *sitter.Node) bool {
	if typ != nil && kindOf(typ) == "nullable_type" {
		typ = typ.ChildByFieldName("type")
	}
	if typ == nil || kindOf(typ) != "generic_name" {
		return false
	}
	id := findChildByKind(typ, "identifier")
	return id != nil && textIs(id, w.src, treeType)
}

// givesTree reports whether a method, property or local function is declared to give an
// expression tree.
func (w *astWalker) givesTree(decl *sitter.Node) bool {
	return w.isTreeType(decl.ChildByFieldName("returns")) || w.isTreeType(decl.ChildByFieldName("type"))
}

// chainText is a receiver as a short name: `_items.Where(...).Select` for a chain whose
// arguments may be a page of lambdas.
func (w *astWalker) chainText(n *sitter.Node) string {
	switch kindOf(n) {
	case "invocation_expression":
		fn, args := n.ChildByFieldName("function"), n.ChildByFieldName("arguments")
		if fn == nil || args == nil {
			break
		}
		if args.NamedChildCount() == 0 {
			return w.chainText(fn) + "()"
		}
		return w.chainText(fn) + "(...)"
	case "member_access_expression":
		if o, name := n.ChildByFieldName("expression"), n.ChildByFieldName("name"); o != nil && name != nil {
			return w.chainText(o) + "." + nodeText(name, w.src)
		}
	case "parenthesized_expression":
		if inner := n.NamedChild(0); inner != nil && kindOf(inner) == "query_expression" {
			return "(...)"
		}
	}
	return nodeText(n, w.src)
}
