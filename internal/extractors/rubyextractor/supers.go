package rubyextractor

import (
	"github.com/enola-labs/enola/internal/extractors/supercalls"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// noteSuper records that the method being walked calls its ancestor's.
func (w *rubyWalker) noteSuper(ownerIdx int) {
	if w.metrics == nil || w.selfShort == "" {
		return
	}
	member := w.selfShort
	if _, sep := methodOwner(w.selfName); sep != "." {
		member = "#" + member
	}
	w.out[ownerIdx].AddPropStrings(facts.PropSuperCalls, member)
}

// noteMixins records what `include A, B` mixes into the class or module around it, for
// `super`. An argument that is no constant is kept as written: a module nothing is known
// of may define the method.
func (w *rubyWalker) noteMixins(how string, args *sitter.Node) {
	s := w.cur()
	if s == nil || args == nil {
		return
	}
	idx := s.symFactIdx
	if s.kind == "eigenclass" {
		// `class << self; include A; end` is `extend A`.
		if len(w.scopeStack) < 2 || how != supercalls.Include {
			return
		}
		idx, how = w.scopeStack[len(w.scopeStack)-2].symFactIdx, supercalls.Extend
	}
	if idx < 0 {
		return
	}
	// `include A, B` puts A before B, where `include A` and then `include B` does not.
	for i := int(args.NamedChildCount()) - 1; i >= 0; i-- {
		switch a := args.NamedChild(uint(i)); kindOf(a) {
		case "comment":
		case "self":
			// `extend self` makes a module's own instance methods its module methods.
			if how == supercalls.Extend {
				supercalls.AddMixin(&w.out[idx], how, w.out[idx].Name)
			}
		default:
			supercalls.AddMixin(&w.out[idx], how, rubyText(a, w.src))
		}
	}
}

// bindMixins names the modules noteMixins recorded as they are declared, once the
// constants are known. The call resolution and the lookup of `super` both read them.
func bindMixins(allFacts []facts.Fact, consts *constTable) {
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		written := supercalls.Mixins(f)
		if len(written) == 0 {
			continue
		}
		f.DelProp(facts.PropSuperMixins)
		at := consts.scopeOf(f)
		for _, m := range written {
			full := m.Name
			if full != f.Name { // `extend self`
				if b := consts.bind(m.Name, at); b != "" {
					full = b
				}
			}
			supercalls.AddMixin(f, m.Kind, full)
			if m.Kind != supercalls.Include {
				continue
			}
			// ActiveSupport::Concern, and the `included` hook written by hand, extend the
			// class with the module of this name.
			if cm := consts.bind(m.Name+"::ClassMethods", at); cm != "" {
				supercalls.AddMixin(f, supercalls.Extend, cm)
			}
		}
	}
}

// bindSupers binds `super` to the method it runs. bindMixins has named the modules.
func bindSupers(allFacts []facts.Fact) {
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || f.PropString("superclass") == "" {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelImplements { // bindSupertypes has named it
				f.SetProp(facts.PropSuperBase, r.Target)
				break
			}
		}
		if f.PropString(facts.PropSuperBase) == "" {
			f.SetProp(facts.PropSuperBase, f.PropString("superclass"))
		}
	}
	supercalls.Bind(allFacts, supercalls.Options{})
}
