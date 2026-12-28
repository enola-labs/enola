package dotnetextractor

import (
	"slices"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// What a factory returns.
//
//	var engine = EngineFactory.Make();               // declared: Engine Make()
//	var conn = await _connections.OpenAsync();       // declared: Task<Connection> OpenAsync()
//	engine.Run();                                    // Engine.Run
//
// A `var` was typed only by the `new` it is initialised with, so a call on what a
// method returned had a bare name and no receiver type. The method's return type
// is in its declaration, often in another file and namespace, so the walker writes
// the receiver's type as the method's owner, as written, and its name, followed by
// callMark or awaitMark (`EngineFactory.Make()`, `_connections.OpenAsync(await)`).
// Each method records its return type as written, with its namespace, and the
// type a `Task<T>` or `ValueTask<T>` gives once awaited. resolveCallMarks reads a
// mark as the type it names before any typed call is resolved: a type of the
// repository as its symbol, prefixed boundMark; a library's as written, prefixed
// libraryMark, so it is classed by its name and never bound from the caller's
// namespace.
//
// A member of another type is written the same way, with memberMark before its name
// (`Holder#Shared`, `_connections.Open()#Session`), and read from the declared types of
// the members of the type or the nearest base that declares it.

const (
	callMark  = "()"
	awaitMark = "(await)"
	// memberMark precedes a field or property a receiver is.
	memberMark = "#"
	// orType precedes, after a memberMark, a name that is a type's when no half of the
	// `partial` type before the mark, and no base, declares a member of it.
	orType = "?"
	// boundMark prefixes a receiver type already bound to its symbol, libraryMark
	// one the repository does not declare.
	boundMark   = "@"
	libraryMark = "!"
	// propReturnType and propAwaitedType hold, on a method, its return type as
	// written and what awaiting it gives. Neither leaves the extractor.
	propReturnType  = "return_type_written"
	propAwaitedType = "awaited_type_written"
	// propElementTypes holds, on a half of a `partial` type, the element types of the
	// collections it declares (elementMark). It does not leave the extractor.
	propElementTypes = "element_types_written"
)

// taskTypes are the types whose awaited value is their type argument.
var taskTypes = map[string]bool{"Task": true, "ValueTask": true}

// recordReturns writes a method's return types onto its props.
func (w *astWalker) recordReturns(props map[string]any, method *sitter.Node) {
	ret := method.ChildByFieldName("returns")
	if ret == nil {
		return
	}
	if kindOf(ret) == "generic_name" {
		if id := findChildByKind(ret, "identifier"); id != nil && taskTypes[nodeText(id, w.src)] {
			if args := findChildByKind(ret, "type_argument_list"); args != nil && args.NamedChildCount() == 1 {
				if t := w.receiverTypeOf(args.NamedChild(0)); t != "" {
					props[propAwaitedType] = t
				}
			}
			return
		}
	}
	if t := w.receiverTypeOf(ret); t != "" {
		props[propReturnType] = t
		props[propAwaitedType] = t
	}
}

// callResultType returns the marked type of what an invocation yields, awaited
// or not: a method of the enclosing type, of a typed receiver, or a static method
// of a type named as written. "" for anything else.
func (w *astWalker) callResultType(n *sitter.Node) string {
	mark := callMark
	n = unwrapParens(n)
	if n != nil && kindOf(n) == "await_expression" {
		mark = awaitMark
		n = unwrapParens(n.NamedChild(0))
	}
	if n == nil || kindOf(n) != "invocation_expression" {
		return ""
	}
	fn := n.ChildByFieldName("function")
	if fn == nil {
		return ""
	}
	switch kindOf(fn) {
	case "identifier", "generic_name":
		name := simpleTypeName(nodeText(fn, w.src))
		if target, ok := w.resolveOwnMember(name); ok {
			if dot := strings.LastIndexByte(target, '.'); dot > 0 {
				return boundMark + target[:dot] + "." + name + mark
			}
		}
	case "member_access_expression":
		nameNode, recvNode := fn.ChildByFieldName("name"), fn.ChildByFieldName("expression")
		if nameNode == nil || recvNode == nil {
			return ""
		}
		name := simpleTypeName(nodeText(nameNode, w.src))
		if name == "CreateDbContext" || name == "CreateDbContextAsync" {
			// `IDbContextFactory<Db>`: the context is its type argument.
			if t := w.collectionElement(recvNode); t != "" && !isMarked(t) {
				return t
			}
		}
		recv := w.receiverType(recvNode)
		if recv == "" && isTypeNameShaped(recvNode, nodeText(recvNode, w.src)) {
			recv = nodeText(recvNode, w.src) // `EngineFactory.Make()`: static
			if slices.Contains(w.typeParams, recv) {
				return ""
			}
			if t := w.otherHalfMember(orType + recv); t != "" && kindOf(recvNode) == "identifier" {
				recv = t
			}
		}
		if recv != "" {
			return recv + "." + name + mark
		}
	}
	return ""
}

func unwrapParens(n *sitter.Node) *sitter.Node {
	for n != nil && kindOf(n) == "parenthesized_expression" {
		n = n.NamedChild(0)
	}
	return n
}

// isMarked reports whether a receiver type is a call's result or a member.
func isMarked(t string) bool {
	return strings.HasSuffix(t, callMark) || strings.HasSuffix(t, awaitMark) || strings.Contains(t, memberMark)
}

// resolveCallMarks replaces each marked receiver type in the walker's notes by
// the type the method returns or the member has, and drops the notes whose type is not known.
func resolveCallMarks(all []facts.Fact, supers map[string][]string, resolve func(target, fromNS string) (string, bool), declaring func(typ, method string) string) {
	type ret struct{ typ, awaited, ns string }
	returns := make(map[string]ret)
	type memberSet struct {
		types map[string]string
		ns    string
	}
	members := make(map[string]memberSet)
	elements := make(map[string]map[string]string)
	// The repository's extensions of a query, by method name: whether every one gives a
	// query (`IQueryable<T> WhereOneOrMany<T>(this IQueryable<T> q, …)`).
	extensions := make(map[string]bool)
	for i := range all {
		f := &all[i]
		if m, ok := f.PropAny(facts.PropFieldTypes).(map[string]string); ok {
			members[f.Name] = memberSet{m, f.PropString("namespace")}
		}
		if m, ok := f.PropAny(propElementTypes).(map[string]string); ok {
			elements[f.Name] = m
			f.DelProp(propElementTypes)
		}
		t, _ := f.PropAny(propReturnType).(string)
		a, _ := f.PropAny(propAwaitedType).(string)
		if isQueryType(f.PropString("extends_type")) {
			method := f.Name[strings.LastIndexByte(f.Name, '.')+1:]
			all, seen := extensions[method]
			extensions[method] = isQueryType(t) && (all || !seen)
		}
		if t == "" && a == "" {
			continue
		}
		ns, _ := f.PropAny("namespace").(string)
		returns[f.Name] = ret{t, a, ns}
		f.DelProp(propReturnType)
		f.DelProp(propAwaitedType)
	}
	// memberType is the type of a field or property of sym, its own or the nearest
	// base's.
	memberType := func(sym, member string) (written, ns string) {
		if strings.HasSuffix(member, elementMark) {
			return elements[sym][member], members[sym].ns
		}
		if m := members[sym]; m.types[member] != "" {
			return m.types[member], m.ns
		}
		seen := map[string]bool{}
		for queue := []string{sym}; len(queue) > 0; {
			t := queue[0]
			queue = queue[1:]
			if seen[t] {
				continue
			}
			seen[t] = true
			if m := members[t]; m.types[member] != "" {
				return m.types[member], m.ns
			}
			queue = append(queue, supers[t]...)
		}
		return "", ""
	}
	// bind returns a receiver type's symbol, or "".
	var typeOf, follow func(t, fromNS string) string
	bind := func(t, fromNS string) string {
		switch {
		case isMarked(t):
			if r := typeOf(t, fromNS); strings.HasPrefix(r, boundMark) {
				return strings.TrimPrefix(r, boundMark)
			}
			return ""
		case strings.HasPrefix(t, boundMark):
			return strings.TrimPrefix(t, boundMark)
		case strings.HasPrefix(t, libraryMark):
			return ""
		}
		sym, ok := resolve(t, fromNS)
		if !ok {
			return ""
		}
		return sym
	}
	// isLibraryQuery reports whether a receiver is a query of the library's.
	isLibraryQuery := func(t, fromNS string) bool {
		if isMarked(t) {
			if t = typeOf(t, fromNS); t == "" {
				return false
			}
		}
		_, written, known := boundType(t, fromNS, resolve)
		return !known && isQueryType(written)
	}
	// Each step asks for its receiver more than once, and a query's chain is long.
	known := make(map[[2]string]string)
	typeOf = func(t, fromNS string) string {
		if !isMarked(t) {
			return t
		}
		key := [2]string{t, fromNS}
		r, ok := known[key]
		if !ok {
			r = follow(t, fromNS)
			known[key] = r
		}
		return r
	}
	// follow reads the last step of a marked type. What it asks of typeOf is shorter.
	follow = func(t, fromNS string) string {
		awaited := strings.HasSuffix(t, awaitMark)
		path := strings.TrimSuffix(strings.TrimSuffix(t, awaitMark), callMark)
		if path == t {
			at := strings.LastIndex(t, memberMark)
			owner := bind(t[:at], fromNS)
			if owner == "" {
				return ""
			}
			name, mayBeType := strings.CutPrefix(t[at+len(memberMark):], orType)
			written, ns := memberType(owner, name)
			if written == "" && mayBeType {
				written, ns = name, fromNS
			}
			if written == "" {
				return ""
			}
			if sym, ok := resolve(written, ns); ok {
				return boundMark + sym
			}
			return libraryMark + written
		}
		dot := strings.LastIndexByte(path, '.')
		if dot <= 0 {
			return ""
		}
		recv, method := path[:dot], path[dot+1:]
		if strings.HasPrefix(method, "CreateDbContext") && strings.HasPrefix(recv, boundMark) && strings.Contains(recv, memberMark) {
			// `_factory.CreateDbContext()` of a factory another half declares.
			if db := typeOf(recv+elementMark, fromNS); db != "" {
				return db
			}
		}
		owner := bind(recv, fromNS)
		if owner == "" {
			if (csQueryComposes[method] || extensions[method]) && isLibraryQuery(recv, fromNS) {
				return libraryMark + "IQueryable"
			}
			return ""
		}
		m := declaring(owner, method)
		r, known := returns[m]
		if m == "" || !known {
			return ""
		}
		written := r.typ
		if awaited {
			written = r.awaited
		}
		if written == "" {
			return ""
		}
		if sym, ok := resolve(written, r.ns); ok {
			return boundMark + sym
		}
		return libraryMark + written
	}
	for i := range all {
		f := &all[i]
		calls, ok := f.PropAny(propTypedCalls).([]typedCall)
		if !ok {
			continue
		}
		fromNS, _ := f.PropAny("namespace").(string)
		kept := calls[:0]
		for _, c := range calls {
			if !c.base && isMarked(c.typ) {
				if c.typ = typeOf(c.typ, fromNS); c.typ == "" {
					continue
				}
			}
			for _, q := range c.inside {
				c.nested = c.nested || (csTranslates(q.method) || extensions[q.method]) && isLibraryQuery(q.recv, fromNS)
			}
			c.inside = nil
			kept = append(kept, c)
		}
		f.SetProp(propTypedCalls, kept)
	}
}

// boundType reads a typed call's receiver type: bound already, a library's, or
// as written and resolved from the caller's namespace.
func boundType(typ, fromNS string, resolve func(target, fromNS string) (string, bool)) (sym, written string, known bool) {
	switch {
	case strings.HasPrefix(typ, boundMark):
		return strings.TrimPrefix(typ, boundMark), "", true
	case strings.HasPrefix(typ, libraryMark):
		return "", strings.TrimPrefix(typ, libraryMark), false
	}
	sym, known = resolve(typ, fromNS)
	return sym, typ, known
}
