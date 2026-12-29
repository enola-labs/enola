package tsextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// Calls through more than one member.
//
//	class Fields {
//	    constructor(private readonly h: Holder) {}
//	    chain() { return this.h.inner.run(); }    // Holder.inner is a Svc: Svc.run
//	}
//
// The type of each member is declared on the one before it, often in another file, so
// the walker writes the whole chain down against the first type the file shows,
// "<class>::h::inner.run", and resolveMemberTypedCalls follows it one member at a time.
// The first member without a known type ends it, and the call is left as it was: named
// in no edge, and in the in-loop lists by its text.

const (
	// maxMemberSteps bounds the members one call is followed through.
	maxMemberSteps = 8
	// writtenSep separates a deferred call in an in-loop list from the text the list
	// keeps when the call resolves to nothing.
	writtenSep = "\x00"
)

// memberChain returns the deferred target of a call through members of `this` or of a
// name with a known type, or "".
func (w *tsBodyWalker) memberChain(call *sitter.Node) string {
	fn := call.ChildByFieldName("function")
	if fn == nil || kindOf(w.kinds, fn) != "member_expression" {
		return ""
	}
	method := fn.ChildByFieldName("property")
	if method == nil || kindOf(w.kinds, method) != "property_identifier" {
		return ""
	}
	var steps [maxMemberSteps]string
	n := 0
	at := w.unwrapped(fn.ChildByFieldName("object"))
	for at != nil && kindOf(w.kinds, at) == "member_expression" {
		member := at.ChildByFieldName("property")
		if member == nil || kindOf(w.kinds, member) != "property_identifier" || n == maxMemberSteps {
			return ""
		}
		steps[n] = nodeText(member, w.src)
		n++
		at = w.unwrapped(at.ChildByFieldName("object"))
	}
	if at == nil {
		return ""
	}
	root := ""
	switch kindOf(w.kinds, at) {
	case "this":
		if w.className != "" && n > 0 {
			root = w.dir + "." + w.className
		}
	case "identifier":
		if root = w.copiedType(at); root == "" && n > 0 {
			root = w.memberRoots[nodeText(at, w.src)]
		}
	case "as_expression":
		root = w.assertedType(at)
	}
	if root == "" {
		return ""
	}
	if n == 0 {
		root += memberSep + sameStep
	}
	var b strings.Builder
	b.WriteString(root)
	for n--; n >= 0; n-- {
		b.WriteString(memberSep)
		b.WriteString(steps[n])
	}
	b.WriteByte('.')
	b.WriteString(nodeText(method, w.src))
	return b.String()
}

// unwrapped returns the expression inside parentheses and non-null assertions.
func (s callScope) unwrapped(n *sitter.Node) *sitter.Node {
	for n != nil && n.NamedChildCount() > 0 {
		if k := kindOf(s.kinds, n); k != "parenthesized_expression" && k != "non_null_expression" {
			break
		}
		n = n.NamedChild(0)
	}
	return n
}

// typeTree reads the members and results of a type off the declarations, following a
// name a package's index re-exports and the classes a class extends.
type typeTree struct {
	exists  map[string]bool
	barrels map[string]string
	base    map[string]string // class -> the class it extends
	alias   map[string]string // constant -> the class it renames (copytypes.go)
}

// declared returns the declaration a type's name stands for.
func (t typeTree) declared(name string) string {
	if !t.exists[name] {
		if to := t.barrels[name]; to != "" {
			name = to
		}
	}
	for range 8 { // an alias of an alias; a cycle ends here
		to := t.alias[name]
		if to == "" {
			break
		}
		name = to
	}
	return name
}

// renamed returns the method a call on an instance of a renamed class names: Svc.run
// for Exported.run, where `const Exported = Svc`. "" for any other target.
func (t typeTree) renamed(target string) string {
	dot := strings.LastIndexByte(target, '.')
	if dot < 0 || t.exists[target] {
		return ""
	}
	class := t.declared(target[:dot])
	if class == target[:dot] || t.find(class, func(c string) string {
		if t.exists[c+target[dot:]] {
			return c
		}
		return ""
	}) == "" {
		return ""
	}
	return class + target[dot:]
}

// find calls f on a type and on each class it extends, until f answers.
func (t typeTree) find(typ string, f func(typ string) string) string {
	for range 32 { // a longer chain is a cycle
		typ = t.declared(typ)
		if got := f(typ); got != "" {
			return got
		}
		if typ = t.base[typ]; typ == "" {
			return ""
		}
	}
	return ""
}

// dropUnresolvedOnElement drops, from the calls made on a loop's element, those a
// member chain does not resolve: such a call was never listed there.
func dropUnresolvedOnElement(f *facts.Fact, resolve func(string) string) {
	calls, _ := f.PropAny("calls_on_loop_element").([]string)
	args, _ := f.PropAny("calls_on_loop_element_arg").([]int)
	if len(calls) != len(args) {
		return
	}
	kept, keptArgs := calls[:0], args[:0]
	for i, c := range calls {
		if deferred, _, chain := strings.Cut(c, writtenSep); chain && resolve(deferred) == "" {
			continue
		}
		kept, keptArgs = append(kept, c), append(keptArgs, args[i])
	}
	switch {
	case len(kept) == len(calls):
	case len(kept) == 0:
		f.DelProp("calls_on_loop_element")
		f.DelProp("calls_on_loop_element_arg")
	default:
		f.SetProp("calls_on_loop_element", kept)
		f.SetProp("calls_on_loop_element_arg", keptArgs)
	}
}
