package pythonextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A SQLAlchemy Query runs its statement when one of its terminals is called:
//
//	db.session.query(Chart).filter_by(id=x).first()
//	query = cls._query(); …; return query.all()
//
// Most terminals are common names (`all`, `first`, `count`), so they are I/O only on
// a value known to be a Query: a chain built from a session's `query(…)` or from a
// method of the class annotated to return a SQLAlchemy Query, through Query builders,
// or a local some binding of which is such a chain. ioprim.go already names
// `Query.all` and the rest as I/O where resolution typed the receiver; this is the
// chain nothing types, which ioprim.go's comment on `Session.query` leaves to the
// name lists.

// pyQueryTerminals run the statement a Query holds.
var pyQueryTerminals = map[string]bool{
	"all": true, "first": true, "one": true, "one_or_none": true, "scalar": true,
	"count": true, "get": true, "delete": true, "update": true, "exists": true,
}

// pyQueryLocalTerminals are the terminals read on a local, called with no argument:
// `query.count()` on a local some binding made a Query, never `name.count("x")`.
var pyQueryLocalTerminals = map[string]bool{
	"all": true, "first": true, "one": true, "one_or_none": true, "scalar": true, "count": true,
}

// pyQueryBuilders are the Query methods that return a Query.
var pyQueryBuilders = map[string]bool{
	"filter": true, "filter_by": true, "options": true, "order_by": true, "group_by": true,
	"having": true, "join": true, "outerjoin": true, "limit": true, "offset": true,
	"distinct": true, "execution_options": true, "populate_existing": true,
	"with_entities": true, "select_from": true, "params": true, "enable_eagerloads": true,
	"yield_per": true, "correlate": true, "union": true, "union_all": true, "with_for_update": true,
}

// isQueryRun reports a call that runs a Query: a terminal at the end of a Query
// chain, or a terminal with no argument on a local bound to one.
func (w *pyWalker) isQueryRun(call, fn *sitter.Node) bool {
	if kindOf(fn) != "attribute" {
		return false
	}
	attr, obj := fn.ChildByFieldName("attribute"), fn.ChildByFieldName("object")
	if attr == nil || obj == nil {
		return false
	}
	name := pyText(attr, w.src)
	if !pyQueryTerminals[name] {
		return false
	}
	if w.isQueryChain(obj) {
		return true
	}
	if kindOf(obj) != "identifier" || !w.queryLocals[pyText(obj, w.src)] || !pyQueryLocalTerminals[name] {
		return false
	}
	args := call.ChildByFieldName("arguments")
	return args == nil || args.NamedChildCount() == 0
}

// recordQueryRunInLoop records a Query run in a loop as the library member it is,
// `sqlalchemy.orm.Query.first`: the resolve pass classes it with the library's other
// members (ioprim.go), so a query per iteration is named like one on a typed
// receiver.
func (w *pyWalker) recordQueryRunInLoop(fn *sitter.Node) {
	if attr := fn.ChildByFieldName("attribute"); attr != nil {
		w.recordInLoopCall("sqlalchemy.orm.Query." + pyText(attr, w.src))
	}
}

// isQueryChain reports a Query built in the expression: a Query origin followed by
// builder calls.
func (w *pyWalker) isQueryChain(n *sitter.Node) bool {
	for n != nil && kindOf(n) == "call" {
		fn := n.ChildByFieldName("function")
		if fn == nil || kindOf(fn) != "attribute" {
			return false
		}
		attr, obj := fn.ChildByFieldName("attribute"), fn.ChildByFieldName("object")
		if attr == nil || obj == nil {
			return false
		}
		name := pyText(attr, w.src)
		switch {
		case name == "query" && pyIsSessionName(obj, w.src):
			return true
		case w.returnsQuery(obj, name):
			return true
		case pyQueryBuilders[name]:
			n = obj
		default:
			return false
		}
	}
	return false
}

// returnsQuery reports `cls.m(…)` or `self.m(…)` where the enclosing class's m is
// annotated to return a SQLAlchemy Query.
func (w *pyWalker) returnsQuery(obj *sitter.Node, method string) bool {
	if kindOf(obj) != "identifier" || len(w.returnTypes) == 0 {
		return false
	}
	if recv := pyText(obj, w.src); recv != "cls" && recv != "self" {
		return false
	}
	return pyIsQueryType(w.returnTypes[len(w.returnTypes)-1][method])
}

// pyIsQueryType reports SQLAlchemy's Query type, by any of its import paths.
func pyIsQueryType(t string) bool {
	return strings.HasPrefix(t, "sqlalchemy.") && strings.HasSuffix(t, ".Query")
}

// pyIsSessionName reports a receiver named as a database session: the last segment
// is `session` or ends in `_session` (`db.session`, `self.session`, `db_session`),
// which is how Flask-SQLAlchemy and SQLAlchemy code spell it.
func pyIsSessionName(n *sitter.Node, src []byte) bool {
	var last string
	switch kindOf(n) {
	case "identifier":
		last = pyText(n, src)
	case "attribute":
		if a := n.ChildByFieldName("attribute"); a != nil {
			last = pyText(a, src)
		}
	}
	return last == "session" || strings.HasSuffix(last, "_session")
}

// collectQueryLocals names the locals of a function body some assignment binds to a
// Query chain. One binding is enough: the others are, in practice, the same query
// passed through helpers that filter it (`query = cls._apply_base_filter(query)`),
// whose annotations say Any. Nested scopes are their own.
func (w *pyWalker) collectQueryLocals(body *sitter.Node) map[string]bool {
	var out map[string]bool
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		switch kindOf(n) {
		case "function_definition", "class_definition", "lambda":
			return
		case "assignment":
			left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
			if left != nil && kindOf(left) == "identifier" && w.isQueryChain(pyUnwrapValue(right)) {
				if out == nil {
					out = map[string]bool{}
				}
				out[pyText(left, w.src)] = true
			}
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(body)
	return out
}
