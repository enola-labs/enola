// Package supercalls binds a call to the parent's method, `parent::save()` in PHP,
// `super` in Ruby, `super.save()` in Swift and TypeScript, to the method it runs.
//
// The file that writes the call shows neither where the parent class is declared nor
// whether it declares the method, so an extractor records what it sees: the member on
// the calling method (facts.PropSuperCalls), and on a class its parent (facts.PropSuperBase)
// and the modules or traits mixed into it (facts.PropSuperMixins). Bind walks up from
// the calling method's class once every file is read, in the order the language does,
// and never looks in that class itself: the override is what the call steps over.
//
// The walk ends without an edge at a parent or a mixin the repository does not declare,
// which may define the method itself. A call from a trait or a module has no parent to
// start from: that is the class using it. A call left without an edge is kept under
// facts.PropUnresolvedSuper when the repository declares another method of its name, so
// that a reader looking for unused methods does not take the ancestor's for one.
//
// An extractor calls this before it propagates I/O along its calls. Python orders a
// class's bases differently and binds super() in the inherited-calls binder.
package supercalls

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Mixin kinds: where a mixin stands in the lookup of the class it is mixed into.
const (
	Prepend = "prepend" // before the class's own methods (Ruby)
	Include = "include" // after them (Ruby)
	Extend  = "extend"  // after its class methods, which it gives instance methods (Ruby)
	Trait   = "trait"   // copied into the class, so not a step of its own parent:: calls (PHP)
)

// AddMixin records that a mixin is mixed into the class f, in the order of the calls:
// where two declare a member, the last one mixed in has it.
func AddMixin(f *facts.Fact, kind, name string) {
	entry := kind + " " + name
	if had := f.PropStrings(facts.PropSuperMixins); !slices.Contains(had, entry) {
		f.SetProp(facts.PropSuperMixins, append(slices.Clone(had), entry))
	}
}

// Options is what differs between the languages.
type Options struct {
	// Written is what the source writes before the member (`parent::`, `super.`), as the
	// extractor puts the call in its in-loop lists. "" when it lists none.
	Written string
	// Resolve names the type a base or mixin written in the type from refers to. nil when
	// the extractor recorded the full names.
	Resolve func(from, name string, isType func(string) bool) string
}

// Bind resolves and removes PropSuperCalls, PropSuperBase and PropSuperMixins.
func Bind(all []facts.Fact, opt Options) {
	if !slices.ContainsFunc(all, func(f facts.Fact) bool { _, ok := f.Prop(facts.PropSuperCalls); return ok }) {
		dropWorkingProps(all)
		return
	}
	x := newIndex(all, opt)
	for i := range all {
		f := &all[i]
		members := f.PropStrings(facts.PropSuperCalls)
		if len(members) == 0 {
			continue
		}
		owner, _ := split(f.Name)
		bound := map[string]string{}
		for _, m := range members {
			decl := ""
			if t := x.types[owner]; t != nil && !t.mixin {
				if d, st := x.after(owner, m, true, map[string]bool{owner: true}); st == found {
					decl = d
				}
			}
			switch {
			case decl != "":
				bound[opt.Written+m] = decl
				if !f.HasRelation(facts.RelCalls, decl) {
					f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: decl})
				}
			case x.elsewhere(m, f.Name):
				f.AddPropStrings(facts.PropUnresolvedSuper, strings.TrimPrefix(m, "#"))
			}
		}
		renameInLoop(f, bound)
	}
	dropWorkingProps(all)
}

func dropWorkingProps(all []facts.Fact) {
	for i := range all {
		all[i].DelProp(facts.PropSuperCalls)
		all[i].DelProp(facts.PropSuperBase)
		all[i].DelProp(facts.PropSuperMixins)
	}
}

// renameInLoop puts the bound method in the in-loop lists, in place: a list and its
// depths are parallel.
func renameInLoop(f *facts.Fact, to map[string]string) {
	if len(to) == 0 {
		return
	}
	for _, key := range []string{"calls_in_loop", "calls_in_scaling_loop", "calls_on_loop_element"} {
		list, changed := slices.Clone(f.PropStrings(key)), false
		for i, c := range list {
			if d := to[c]; d != "" {
				list[i], changed = d, true
			}
		}
		if changed {
			f.SetProp(key, list)
		}
	}
}

type typeNode struct {
	base   string // its parent as recorded, "" for none
	mixins []mixin
	mixin  bool // a trait or a module itself
	// torn is set when two declarations of the name disagree on the parent.
	torn bool
}

type mixin struct{ kind, name string }

type index struct {
	opt     Options
	types   map[string]*typeNode
	members map[string]bool     // declared methods, by full name
	other   map[string]bool     // members a type declares that are no method
	named   map[string][]string // up to two methods per member name
}

func newIndex(all []facts.Fact, opt Options) *index {
	x := &index{opt: opt, types: map[string]*typeNode{}, members: map[string]bool{}, other: map[string]bool{}, named: map[string][]string{}}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolInterface, facts.SymbolEnum:
			t := x.types[f.Name]
			if t == nil {
				t = &typeNode{}
				x.types[f.Name] = t
			}
			if b := f.PropString(facts.PropSuperBase); b != "" {
				t.torn = t.torn || t.base != "" && t.base != b
				t.base = b
			}
			for _, e := range f.PropStrings(facts.PropSuperMixins) {
				kind, name, _ := strings.Cut(e, " ")
				t.mixins = append(t.mixins, mixin{kind, name})
			}
			t.mixin = t.mixin || f.PropBool("trait") || f.PropString("symbol_kind") == facts.SymbolInterface
		case facts.SymbolMethod, facts.SymbolFunc, facts.SymbolGetter:
			x.members[f.Name] = true
			if _, m := split(f.Name); len(x.named[m]) < 2 && !slices.Contains(x.named[m], f.Name) {
				x.named[m] = append(x.named[m], f.Name)
			}
		default:
			x.other[f.Name] = true
		}
	}
	return x
}

// split is a member's owner and its name; a Ruby instance method keeps its `#`.
func split(name string) (owner, member string) {
	at, width := -1, 0
	for _, sep := range [...]string{"::", "#", "."} {
		if i := strings.LastIndex(name, sep); i > at {
			at, width = i, len(sep)
		}
	}
	if at <= 0 {
		return "", name
	}
	if name[at] == '#' {
		return name[:at], name[at:]
	}
	return name[:at], name[at+width:]
}

// elsewhere says whether a method other than self declares the member's name.
func (x *index) elsewhere(member, self string) bool {
	return slices.ContainsFunc(x.named[member], func(n string) bool { return n != self })
}

type state int

const (
	absent  state = iota // nothing on this way declares it
	found                // declared
	unknown              // the way leaves the repository
)

// declares looks the member up in the type alone.
func (x *index) declares(t, member string) (string, state) {
	seps := []string{"::", "."}
	if strings.HasPrefix(member, "#") {
		seps = []string{""}
	}
	for _, sep := range seps {
		if n := t + sep + member; x.members[n] {
			return n, found
		} else if x.other[n] {
			return "", unknown
		}
	}
	return "", absent
}

// in looks the member up in a type and what the type's lookup continues to.
func (x *index) in(t, member string, seen map[string]bool) (string, state) {
	if seen[t] {
		return "", absent
	}
	seen[t] = true
	if x.types[t] == nil {
		return "", unknown
	}
	if d, st := x.mixed(t, member, Prepend, seen); st != absent {
		return d, st
	}
	if d, st := x.declares(t, member); st != absent {
		return d, st
	}
	return x.after(t, member, false, seen)
}

// after is the lookup from t with t's own methods left behind: what a call to the
// parent written in t (own) runs, or where a miss in t goes on.
func (x *index) after(t, member string, own bool, seen map[string]bool) (string, state) {
	if !own {
		if d, st := x.mixed(t, member, Trait, seen); st != absent {
			return d, st
		}
	}
	kind := Include
	if !strings.HasPrefix(member, "#") {
		kind = Extend
	}
	if d, st := x.mixed(t, member, kind, seen); st != absent {
		return d, st
	}
	n := x.types[t]
	switch {
	case n.torn:
		return "", unknown
	case n.base == "":
		return "", absent
	}
	return x.in(x.resolve(t, n.base), member, seen)
}

// mixed looks the member up in the type's mixins of a kind, the last one first.
func (x *index) mixed(t, member, kind string, seen map[string]bool) (string, state) {
	for _, m := range slices.Backward(x.types[t].mixins) {
		if m.kind != kind {
			continue
		}
		look := member
		switch {
		case kind == Extend:
			look = "#" + member
		case kind == Prepend && !strings.HasPrefix(member, "#"):
			continue // it changes instance methods only
		}
		if d, st := x.in(x.resolve(t, m.name), look, seen); st != absent {
			return d, st
		}
	}
	return "", absent
}

func (x *index) resolve(from, name string) string {
	isType := func(n string) bool { return x.types[n] != nil }
	if isType(name) || x.opt.Resolve == nil {
		return name
	}
	return x.opt.Resolve(from, name, isType)
}
