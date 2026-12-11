// Package ioclosure turns an extractor's direct-I/O marks into the transitive fact.
//
// An extractor's walker sets io_direct on a function whose body calls a network,
// file or database primitive. What a consumer asks is wider: does calling this
// function reach I/O at all. Propagate answers that over the call graph and writes
// performs_io. It was written once per extractor, seven times in the same words,
// and none of the copies followed a call through an interface.
package ioclosure

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// What kind of I/O a function does. An extractor that can tell writes io_kind beside
// io_direct, the kinds of its body's own seeds; the closure writes io_kinds, the union
// over everything a function reaches. A seed with no kind is KindUnknown, and a symbol
// whose set holds nothing but KindUnknown gets no io_kinds at all, so a language that
// writes no kinds keeps exactly the facts it had.
//
// It is there so a reader can tell a database round trip per element, which batches,
// from a request per element to a different destination, which does not.
const (
	PropIOKind  = "io_kind"
	PropIOKinds = "io_kinds"

	KindDB      = "db"
	KindNet     = "net"
	KindFile    = "file"
	KindUnknown = "unknown"
)

const (
	propIODirect   = "io_direct"
	propPerformsIO = "performs_io"
	propAbstract   = "abstract"
	propIOMembers  = "io_members"
	// propCallsOnce lists the callees a function reaches only from inside a
	// run-once guard (Go's sync.Once). The call happens once per process, so what
	// it does is not what the function does each time it is called.
	propCallsOnce = "calls_once"
	// propValueRefs lists the calls edges that hand a function over as a value
	// (`w.Register(h.Expire)`): the function is reachable, not run.
	propValueRefs = "value_refs"
)

// Propagate sets performs_io on every symbol in all that is io_direct or reaches
// an io_direct symbol over calls edges between symbols in all.
//
// A call on a method that has no body of its own continues to the methods that
// supply one: a method of an interface, or an abstract method, performs I/O when
// an implementer's method of that name does. Without that the closure stops at the
// first injected dependency, one hop short of the I/O it was looking for.
//
// A concrete method is NOT continued into its overrides. `Base.save` with a body
// says what a call resolved to it does, and a subclass that overrides it with a
// query does not change that; such a call is as often the subclass's own
// `super.save()`.
//
// Names key the result, as they key the graph: facts that share a name share the
// answer.
func Propagate(all []facts.Fact) {
	PropagateWith(all, Options{})
}

// Options are what a language adds to Propagate.
type Options struct {
	// Declared maps an interface to the types the source states implement it, for
	// a language whose facts do not say. It is read beside the implements edges.
	Declared map[string][]string
	// Opaque names the functions the closure does not pass through: they neither
	// inherit I/O from what they call nor hand theirs to their callers. It is for
	// code whose I/O is a side channel and not what a caller asked for: a logger
	// writes a file, and a function is not doing file I/O per iteration for
	// logging in its loop. An opaque function that is io_direct is still marked.
	Opaque func(name string) bool
	// BodilessMembers keeps a call to a member of an interface that has no fact of its
	// own as a node of the closure, so the implementers' methods reach it. Only a
	// language whose interface members are not facts (TypeScript) sets it.
	BodilessMembers bool
	// Apart reports a fact whose I/O is its own and not its name's: a setter that
	// shares its name with a getter. Its direct I/O and its calls do not reach the
	// facts and callers of the name; it is marked when it reaches I/O itself.
	Apart func(f facts.Fact) bool
}

// PropagateWith is Propagate with a language's additions.
func PropagateWith(all []facts.Fact, opts Options) {
	declared := opts.Declared
	exists := make(map[string]bool)
	bodiless := make(map[string]bool) // an interface, or an abstract method
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		exists[f.Name] = true
		if kind, _ := f.PropAny("symbol_kind").(string); kind == facts.SymbolInterface {
			bodiless[f.Name] = true
		}
		if b, _ := f.PropAny(propAbstract).(bool); b {
			bodiless[f.Name] = true
		}
	}

	interfaceMember := func(target string) bool {
		if !opts.BodilessMembers {
			return false
		}
		owner, _, _ := splitMember(target)
		return owner != "" && bodiless[owner]
	}
	virtual := make(map[string]bool)

	io := make(map[string]bool)
	kinds := make(map[string]kindSet)    // what the I/O a name reaches is
	callers := make(map[string][]string) // callee → the names whose answer depends on it
	implementers := make(map[string][]string)
	var apart []int
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if opts.Apart != nil && opts.Apart(*f) {
			apart = append(apart, i)
			continue
		}
		if b, _ := f.PropAny(propIODirect).(bool); b {
			io[f.Name] = true
			kinds[f.Name] = kinds[f.Name].with(directKinds(*f))
		}
		seen := make(map[string]bool)
		if once, ok := f.PropAny(propCallsOnce).([]string); ok {
			for _, c := range once {
				seen[c] = true // never followed
			}
		}
		// A function handed over as a value is not run by the one handing it.
		if values, ok := f.PropAny(propValueRefs).([]string); ok {
			for _, c := range values {
				seen[c] = true
			}
		}
		for _, r := range f.Relations {
			switch r.Kind {
			case facts.RelCalls:
				if r.Target == f.Name || seen[r.Target] {
					continue
				}
				if !exists[r.Target] {
					if !interfaceMember(r.Target) {
						continue
					}
					virtual[r.Target] = true
				}
				seen[r.Target] = true
				callers[r.Target] = append(callers[r.Target], f.Name)
			case facts.RelImplements:
				if exists[r.Target] {
					implementers[r.Target] = append(implementers[r.Target], f.Name)
				}
			}
		}
	}

	for iface, impls := range declared {
		for _, impl := range impls {
			if exists[iface] && exists[impl] {
				implementers[iface] = append(implementers[iface], impl)
			}
		}
	}

	// A bodiless method depends on each implementer's method of the same name, the
	// way a caller depends on its callee.
	if len(implementers) > 0 {
		names := make([]string, 0, len(exists)+len(virtual))
		for name := range exists {
			names = append(names, name)
		}
		for name := range virtual {
			names = append(names, name)
		}
		for _, name := range names {
			owner, sep, member := splitMember(name)
			if owner == "" || len(implementers[owner]) == 0 || (!bodiless[owner] && !bodiless[name]) {
				continue
			}
			for _, impl := range transitive(owner, implementers) {
				if m := impl + sep + member; exists[m] && m != name {
					callers[m] = append(callers[m], name)
				}
			}
		}
	}

	// Backwards from the direct I/O. A name is visited again only when the kinds it
	// reaches grew, which is at most once per kind.
	work := make([]string, 0, len(io))
	for name := range io {
		work = append(work, name)
	}
	slices.Sort(work)
	for len(work) > 0 {
		name := work[len(work)-1]
		work = work[:len(work)-1]
		if opts.Opaque != nil && opts.Opaque(name) {
			continue
		}
		for _, c := range callers[name] {
			if opts.Opaque != nil && opts.Opaque(c) {
				continue
			}
			grown := kinds[c].with(kinds[name])
			if !io[c] || grown != kinds[c] {
				io[c] = true
				kinds[c] = grown
				work = append(work, c)
			}
		}
	}

	ioMembers := make(map[string][]string)
	for name := range virtual {
		if io[name] {
			owner, _, member := splitMember(name)
			ioMembers[owner] = append(ioMembers[owner], member)
		}
	}

	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		delete(f.Props, PropIOKind)
		if io[f.Name] {
			f.SetProp(propPerformsIO, true)
			if l := kinds[f.Name].list(); l != nil {
				f.SetProp(PropIOKinds, l)
			}
		}
		if members := ioMembers[f.Name]; len(members) > 0 {
			slices.Sort(members)
			f.SetProp(propIOMembers, members)
		}
	}
	for _, i := range apart {
		f := &all[i]
		reached, ks := reachesIO(*f, io, kinds, opts.Opaque)
		delete(f.Props, PropIOKind)
		if reached {
			f.SetProp(propPerformsIO, true)
			if l := ks.list(); l != nil {
				f.SetProp(PropIOKinds, l)
			}
		}
	}
}

// reachesIO reports whether a fact held apart is direct I/O or calls a name that
// performs it.
func reachesIO(f facts.Fact, io map[string]bool, kinds map[string]kindSet, opaque func(string) bool) (bool, kindSet) {
	var ks kindSet
	reached := false
	if b, _ := f.PropAny(propIODirect).(bool); b {
		reached, ks = true, directKinds(f)
	}
	if opaque != nil && opaque(f.Name) {
		return reached, ks
	}
	once, _ := f.PropAny(propCallsOnce).([]string)
	values, _ := f.PropAny(propValueRefs).([]string)
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls && r.Target != f.Name && io[r.Target] &&
			!slices.Contains(once, r.Target) && !slices.Contains(values, r.Target) &&
			(opaque == nil || !opaque(r.Target)) {
			reached, ks = true, ks.with(kinds[r.Target])
		}
	}
	return reached, ks
}

// kindSet is a set of I/O kinds as bits, so a comparison says whether it grew.
type kindSet uint8

var kindBits = []struct {
	name string
	bit  kindSet
}{{KindDB, 1}, {KindFile, 2}, {KindNet, 4}, {KindUnknown, 8}}

func (k kindSet) with(o kindSet) kindSet { return k | o }

// list is the set's names, sorted, or nil when it says nothing a reader could use:
// empty, or only KindUnknown.
func (k kindSet) list() []string {
	if k&^8 == 0 {
		return nil
	}
	var out []string
	for _, b := range kindBits {
		if k&b.bit != 0 {
			out = append(out, b.name)
		}
	}
	return out
}

// directKinds is the kind set of a function's own I/O seeds, KindUnknown when its
// extractor wrote none.
func directKinds(f facts.Fact) kindSet {
	var ks kindSet
	var names []string
	switch l := f.PropAny(PropIOKind).(type) {
	case []string:
		names = l
	case []any:
		for _, x := range l {
			if s, ok := x.(string); ok {
				names = append(names, s)
			}
		}
	}
	for _, n := range names {
		for _, b := range kindBits {
			if b.name == n {
				ks |= b.bit
			}
		}
	}
	if ks == 0 {
		ks = 8
	}
	return ks
}

// splitMember splits a method's name into its owning type, the separator the
// language joins them with, and the member: `pkg.Type.Save` and `Ns\Type::save`.
// A name with no separator has no owner.
func splitMember(name string) (owner, sep, member string) {
	if i := strings.LastIndex(name, "::"); i > 0 {
		return name[:i], "::", name[i+2:]
	}
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return name[:i], ".", name[i+1:]
	}
	return "", "", name
}

// transitive returns every type that implements root, directly or through a type
// that does: an interface extended by another interface is implemented by that
// one's implementers too.
func transitive(root string, implementers map[string][]string) []string {
	var out []string
	seen := map[string]bool{root: true}
	queue := implementers[root]
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
		queue = append(queue, implementers[t]...)
	}
	return out
}
