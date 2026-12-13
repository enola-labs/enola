package pythonextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// What a class keeps a service client in, where the source says how it was made.
//
//	def start(self):
//	    self.batch = BatchClientHook(aws_conn_id=conn).conn
//	    self.ecs = hook.get_client_type(region_name=region)
//
//	def _submit_job(self, job):
//	    return self.batch.submit_job(**job)      # a request
//
// The client is built at run time by an SDK, so no annotation or constructor of
// the repository types the attribute, and a call on it named nothing and carried
// no I/O: the wrapper that sends one request per job read as in-memory.
//
// An attribute is a client when every assignment to it in the class is a client
// factory: `boto3.client(…)` or `.resource(…)`, a session's `.client("s3")`
// (the service named by a string), or what a hook hands out, `<hook>.conn`,
// `<hook>.get_conn()` or `<hook>.get_client_type(…)`, where the hook is a name
// ending in "hook" or a constructor ending in "Hook". Any method called on a
// client is a request.

// collectSelfClientAttrs returns the attributes of a class that hold a client.
func collectSelfClientAttrs(body *sitter.Node, src []byte) map[string]bool {
	if body == nil {
		return nil
	}
	clients := make(map[string]bool)
	other := make(map[string]bool)
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		switch kindOf(n) {
		case "class_definition", "lambda":
			return
		case "assignment":
			if name := selfAttrName(n.ChildByFieldName("left"), src); name != "" {
				if n.ChildByFieldName("type") == nil && pyIsClientFactory(n.ChildByFieldName("right"), src) {
					clients[name] = true
				} else {
					other[name] = true
				}
			}
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		if kindOf(member) == "decorated_definition" {
			member = member.ChildByFieldName("definition")
		}
		if member != nil && kindOf(member) == "function_definition" {
			walk(member.ChildByFieldName("body"))
		}
	}
	for name := range other {
		delete(clients, name)
	}
	if len(clients) == 0 {
		return nil
	}
	return clients
}

// pyIsClientFactory reports a value that is a service client an SDK builds.
func pyIsClientFactory(v *sitter.Node, src []byte) bool {
	v = pyUnwrapValue(v)
	if v == nil {
		return false
	}
	switch kindOf(v) {
	case "attribute": // <hook>.conn
		attr := v.ChildByFieldName("attribute")
		return attr != nil && pyText(attr, src) == "conn" && pyIsHook(v.ChildByFieldName("object"), src)
	case "call":
		fn := v.ChildByFieldName("function")
		if fn == nil || kindOf(fn) != "attribute" {
			return false
		}
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if obj == nil || attr == nil {
			return false
		}
		switch pyText(attr, src) {
		case "get_conn", "get_client_type":
			return pyIsHook(obj, src)
		case "client", "resource":
			if pyText(obj, src) == "boto3" {
				return true
			}
			// session.client("s3"): the service is named by a string.
			args := v.ChildByFieldName("arguments")
			return args != nil && args.NamedChildCount() > 0 && kindOf(args.NamedChild(0)) == "string"
		}
	}
	return false
}

// pyIsHook reports an expression that is a hook: a name ending in "hook", or a
// constructor call whose class name ends in "Hook".
func pyIsHook(n *sitter.Node, src []byte) bool {
	if n == nil {
		return false
	}
	switch kindOf(n) {
	case "identifier", "attribute":
		return strings.HasSuffix(strings.ToLower(lastComponent(pyText(n, src))), "hook")
	case "call":
		fn := n.ChildByFieldName("function")
		if fn == nil {
			return false
		}
		name := lastComponent(pyText(fn, src))
		return pyCapitalized(name) && strings.HasSuffix(name, "Hook")
	}
	return false
}

// isSelfClientCall reports a call of a method on `self.<attr>` where the
// innermost class keeps a client in attr.
func (w *pyWalker) isSelfClientCall(fn *sitter.Node) bool {
	if fn == nil || kindOf(fn) != "attribute" || len(w.clientAttrs) == 0 {
		return false
	}
	return w.isSelfClient(fn.ChildByFieldName("object"))
}

// isSelfClient reports `self.<attr>` where the innermost class keeps a client in attr.
func (w *pyWalker) isSelfClient(obj *sitter.Node) bool {
	if len(w.clientAttrs) == 0 || w.selfRebound > 0 {
		return false
	}
	name := selfAttrName(obj, w.src)
	return name != "" && w.clientAttrs[len(w.clientAttrs)-1][name]
}
