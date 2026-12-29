package tsextractor

import (
	"slices"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/facts"
)

// svelteBindings are the names a script block binds, for the instance script that
// sees what the module script binds.
type svelteBindings struct {
	importMap, internal, values, memberRoots map[string]string
}

// under adds the bindings of the module script that this block does not bind itself.
func (b svelteBindings) under(outer svelteBindings) {
	for _, m := range []struct{ own, outer map[string]string }{
		{b.importMap, outer.importMap}, {b.internal, outer.internal},
		{b.values, outer.values}, {b.memberRoots, outer.memberRoots},
	} {
		for name, target := range m.outer {
			if _, ok := m.own[name]; !ok {
				m.own[name] = target
			}
		}
	}
}

// svelteScriptRefs returns what the top level of a script block calls, constructs and
// hands on: the script is the component's setup, so these are the component's. A
// function, class or object of functions the script declares is a symbol with a walk
// of its own and is left out; a function written anywhere else (an effect's, a
// derived value's, a handler passed to a call) runs as part of the component.
//
// A rune (`$state(...)`) is the compiler's. Any other `$name` is the value of the
// store the script binds as name, so it names that store.
func svelteScriptRefs(kinds *tsutil.KindTable, root *sitter.Node, ctx *extractCtx, self string) []facts.Relation {
	scope := ctx.callScope(kinds, "", nil)
	w := &tsBodyWalker{callScope: scope, selfName: self, seen: map[string]bool{}, locals: map[string]bool{}}
	c := &svelteScriptWalk{w: w, ctx: ctx}
	for i := range root.NamedChildCount() {
		c.statement(root.NamedChild(i))
	}
	return w.rels
}

type svelteScriptWalk struct {
	w   *tsBodyWalker
	ctx *extractCtx
	// typed are the locals whose type a declaration of the walked code states.
	typed map[string]string
	// members is set in an object whose functions are symbols.
	members bool
}

func (c *svelteScriptWalk) statement(stmt *sitter.Node) {
	kinds := c.w.kinds
	if kindOf(kinds, stmt) == "export_statement" {
		if stmt = stmt.ChildByFieldName("declaration"); stmt == nil {
			return
		}
	}
	switch kindOf(kinds, stmt) {
	case "import_statement", "function_declaration", "generator_function_declaration", "function_signature",
		"class_declaration", "abstract_class_declaration", "type_alias_declaration", "interface_declaration",
		"enum_declaration", "internal_module", "module", "ambient_declaration":
		return
	case "lexical_declaration", "variable_declaration":
		for i := range stmt.NamedChildCount() {
			d := stmt.NamedChild(i)
			if kindOf(kinds, d) != "variable_declarator" {
				continue
			}
			named := kindOf(kinds, d.ChildByFieldName("name")) == "identifier"
			if named && functionValue(kinds, d) != nil {
				continue
			}
			c.types(d)
			if value := d.ChildByFieldName("value"); named && hasObjectMembers(kinds, value, c.w.src) {
				// Its functions are symbols; the rest of it is the component's.
				c.members = true
				c.walk(*value)
				c.members = false
				continue
			}
			c.walk(*d)
		}
		return
	}
	c.types(stmt)
	c.walk(*stmt)
}

// types adds the local types a statement declares to the receivers member calls
// resolve through.
func (c *svelteScriptWalk) types(n *sitter.Node) {
	w := c.w
	local, copies := w.tsLocalTypes(nil, n)
	for i, typ := range copies {
		if w.copies == nil {
			w.copies = map[int32]string{}
		}
		w.copies[i] = typ
	}
	if len(local) == 0 {
		return
	}
	if c.typed == nil {
		c.typed = map[string]string{}
	}
	for name, typ := range local {
		c.typed[name] = typ
	}
	w.memberRoots = withLocalRoots(w.memberRoots, local)
}

func (c *svelteScriptWalk) walk(node sitter.Node) {
	w, n := c.w, &node
	kind := kindOf(w.kinds, n)
	if c.members && tsIsFunctionLike(kind) {
		return
	}
	switch kind {
	case "call_expression":
		c.call(n)
	case "new_expression":
		w.noteInstantiation(n)
	case "identifier", "shorthand_property_identifier":
		c.value(n)
	}
	for i := range n.NamedChildCount() {
		if child, ok := n.NamedChildAt(i); ok {
			c.walk(child)
		}
	}
}

// call records a call of a name the script binds, or of a member of one. A bare name
// it does not bind is a global's, and a receiver a function binds is not the import.
func (c *svelteScriptWalk) call(n *sitter.Node) {
	w := c.w
	fn := n.ChildByFieldName("function")
	switch kindOf(w.kinds, fn) {
	case "identifier":
		name := nodeText(fn, w.src)
		if _, bound := w.bound.call(fn); !bound && w.importMap[name] == "" && w.values[name] == "" {
			return
		}
	case "member_expression":
		if obj := fn.ChildByFieldName("object"); kindOf(w.kinds, obj) == "identifier" {
			if _, bound := w.bound.call(obj); bound && c.typed[nodeText(obj, w.src)] == "" {
				return
			}
		}
	}
	w.walkCall(n)
}

func (c *svelteScriptWalk) value(n *sitter.Node) {
	w := c.w
	if _, bound := w.bound.call(n); bound {
		return
	}
	name := nodeText(n, w.src)
	if store, ok := strings.CutPrefix(name, "$"); ok && w.values[name] == "" {
		target := w.values[store]
		if target != "" && target != w.selfName && !w.seen["names:"+target] {
			w.seen["names:"+target] = true
			w.rels = append(w.rels, facts.Relation{Kind: facts.RelNames, Target: target})
		}
		return
	}
	w.noteValueRef(n)
}

// withoutOwnState drops what a component names of its own data: a variable of its script
// (`let open = $state(false)`) is the component's state, not something it uses. An object
// of functions stays.
func withoutOwnState(rels []facts.Relation, own []facts.Fact) []facts.Relation {
	state := map[string]bool{}
	for i := range own {
		if f := &own[i]; f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolVariable {
			state[f.Name] = !slices.ContainsFunc(f.Relations, func(r facts.Relation) bool { return r.Kind == facts.RelHasMethod })
		}
	}
	return slices.DeleteFunc(rels, func(r facts.Relation) bool { return r.Kind == facts.RelNames && state[r.Target] })
}

// svelteTakenNames are the names the top level of a script takes off an object
// (`const { load } = useItems()`), other than its props, which are the caller's.
func svelteTakenNames(kinds *tsutil.KindTable, root *sitter.Node, src []byte) map[string]bool {
	out := map[string]bool{}
	for i := range root.NamedChildCount() {
		stmt := root.NamedChild(i)
		for j := range stmt.NamedChildCount() {
			d := stmt.NamedChild(j)
			if kindOf(kinds, d) != "variable_declarator" || kindOf(kinds, d.ChildByFieldName("name")) != "object_pattern" {
				continue
			}
			value := d.ChildByFieldName("value")
			if kindOf(kinds, value) == "call_expression" && nodeText(value.ChildByFieldName("function"), src) == "$props" {
				continue
			}
			tsBindPattern(kinds, d.ChildByFieldName("name"), src, func(name string) { out[name] = true })
		}
	}
	return out
}

// svelteFileRef merges what the script blocks and the markup of a component refer to
// into the one file reference of the file.
func svelteFileRef(relFile string, refs []facts.Fact) []facts.Fact {
	if len(refs) == 0 {
		return nil
	}
	out := facts.Fact{
		Kind:  facts.KindFileRef,
		Name:  relFile,
		File:  relFile,
		Line:  1,
		Props: map[string]any{"language": "typescript"},
	}
	for _, ref := range refs {
		for key, value := range ref.Props {
			out.SetProp(key, value)
		}
		for _, r := range ref.Relations {
			if !out.HasRelation(r.Kind, r.Target) {
				out.Relations = append(out.Relations, r)
			}
		}
	}
	return []facts.Fact{out}
}
