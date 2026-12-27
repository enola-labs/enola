package rubyextractor

import (
	"github.com/enola-labs/enola/internal/extractors/supercalls"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// ActiveSupport::Concern.
//
// A concern hands the class that includes it class methods in three ways: a
// `class_methods do` block, which ActiveSupport evaluates in a module it names
// ClassMethods, that module written out, and an `extend` or a `def self.` in the
// `included do` block, which runs in the class's own body. A concern another concern
// includes hands on its own first.

// classMethodsModule is the module ActiveSupport::Concern extends an including class with.
const classMethodsModule = "ClassMethods"

// hookExtend is the mixin kind of an `extend` in an `included do` block.
const hookExtend = "included-extend"

// propHookMethod marks a class method an `included do` block defines. It does not leave
// the extractor.
const propHookMethod = "rb_hook_method"

// inHook reports whether the walk is in an `included do` block, a `class << self` in it
// included.
func (w *rubyWalker) inHook() bool {
	for i := len(w.scopeStack) - 1; i >= 0; i-- {
		if s := w.scopeStack[i]; s.inHook || s.kind != "eigenclass" {
			return s.inHook
		}
	}
	return false
}

func mixinProps(kind string, inHook bool) map[string]any {
	props := map[string]any{"language": "ruby", "mixin_kind": kind}
	if inHook && kind == supercalls.Extend {
		props[facts.PropMixinHook] = true
	}
	return props
}

// walkBlockBody walks the declarations in the block of a call in a class or module body.
func (w *rubyWalker) walkBlockBody(call, body *sitter.Node) {
	s := w.cur()
	if s == nil || s.kind != "module" || call.ChildByFieldName("receiver") != nil {
		w.walkBody(body)
		return
	}
	switch rubyText(call.ChildByFieldName("method"), w.src) {
	case "class_methods":
		w.walkClassMethods(call, body)
	case "included", "prepended":
		at, had := len(w.scopeStack)-1, s.inHook
		s.inHook = true
		w.walkBody(body)
		w.scopeStack[at].inHook = had
	default:
		w.walkBody(body)
	}
}

// walkClassMethods walks a `class_methods do` block as the module ActiveSupport makes of
// it. A constant written in the block belongs to the scope around it: a block opens none.
func (w *rubyWalker) walkClassMethods(call, body *sitter.Node) {
	qual := w.qualify(classMethodsModule)
	props := map[string]any{
		"symbol_kind": facts.SymbolInterface,
		"exported":    w.exportedByPackwerk,
		"language":    "ruby",
		"abstract":    true,
	}
	if w.isRails {
		props["framework"] = "rails"
	}
	w.out = append(w.out, facts.Fact{
		Kind:      facts.KindSymbol,
		Name:      qual,
		File:      w.relFile,
		Line:      line(call),
		EndLine:   endLine(call),
		Column:    column(call),
		EndColumn: endColumn(call),
		Props:     props,
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: w.dir}},
	})
	idx := len(w.out) - 1
	if concern := &w.out[w.cur().symFactIdx]; !concern.HasRelation(facts.RelNames, qual) {
		concern.Relations = append(concern.Relations, facts.Relation{Kind: facts.RelNames, Target: qual})
	}
	var outer []*sitter.Node
	w.push(rubyScope{name: classMethodsModule, kind: "module", visibility: "public", symFactIdx: idx})
	for i := uint(0); i < body.ChildCount(); i++ {
		switch n := body.Child(i); kindOf(n) {
		case "assignment", "class", "module":
			outer = append(outer, n)
		default:
			w.walkStatement(n)
		}
	}
	w.pop()
	for _, n := range outer {
		w.walkStatement(n)
	}
}

// handedOn lists the modules a class that includes mod is extended with, in the order
// ActiveSupport extends it. own holds the mixins written in each module.
func handedOn(mod string, own map[string][]supercalls.Mixin, isModule func(string) bool, seen map[string]bool) []string {
	if seen[mod] {
		return nil
	}
	seen[mod] = true
	var out []string
	for _, m := range own[mod] {
		if m.Kind == supercalls.Include {
			out = append(out, handedOn(m.Name, own, isModule, seen)...)
		}
	}
	if cm := mod + "::" + classMethodsModule; isModule(cm) {
		out = append(out, cm)
	}
	for _, m := range own[mod] {
		if m.Kind == hookExtend {
			out = append(out, m.Name)
		}
	}
	return out
}
