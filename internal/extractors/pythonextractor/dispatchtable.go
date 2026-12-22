package pythonextractor

import (
	"cmp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A dispatch table is a dict literal whose values are functions, picked from by key
// and called:
//
//	HANDLERS = {"sample": _sample, "batch": _batch}
//	handler = HANDLERS.get(kind)    # or HANDLERS[kind]
//	if handler is not None:
//	    handler(payload)            # or HANDLERS[kind](...), HANDLERS.get(kind)(...)
//
// Which function runs is decided by the key, so the call reaches each function the
// dict holds. The rule is the class registry's (classregistry.go): the dict is a
// literal assigned once, in the function or at module level, every value is a
// function of the repository (one value that is not, or a `**spread`, binds
// nothing), and the local the pick is held in is assigned once. A dict of classes is
// the class registry's and is not read here, so nothing it binds changes.
//
// Each call site is recorded on the caller in dispatch_sites, bound or not: the
// targets are only known once every file is resolved (resolveDispatchSites), and a
// table the rule refuses is still a fact about the code a reviewer can follow.

// propDispatchPending carries the call sites a body dispatched from, with their
// targets as written by the walker, until resolveCallTargetsWith turns them into
// dispatch_sites and edges. It is never written out.
const propDispatchPending = "dispatch_pending"

const (
	propDispatchSites  = facts.PropDispatchSites
	dispatchResolved   = "resolved"
	dispatchUnresolved = "unresolved"
)

// pyDispatchEntry is one value a dispatch can call: a pair of the literal (key as
// written), the `.get` default, or a `**spread`. target is the call target the
// value names, before resolution; "" when it names none.
type pyDispatchEntry struct {
	key       string
	value     string
	target    string
	isDefault bool
	spread    bool
}

// pyDispatchDict is a dict literal that may be a dispatch table, by the name the
// code reads it by.
type pyDispatchDict struct {
	name    string
	entries []pyDispatchEntry
}

// pyDispatchPick is `d.get(k)` or `d[k]`, d a dispatch table: the key expression as
// written and the `.get` default, when one is given and is not None.
type pyDispatchPick struct {
	dict *pyDispatchDict
	key  string
	def  *pyDispatchEntry
}

// pyDispatchSite is one call through a pick.
type pyDispatchSite struct {
	line     int
	registry string
	key      string
	guarded  bool
	entries  []pyDispatchEntry
}

// pyDispatchScope is where a dict literal's values were written, which decides what
// a name in them refers to: the body being walked (the zero value), module scope,
// or an instance table's `__init__`, whose own names are init.
type pyDispatchScope struct {
	module bool
	init   map[string]bool
}

// dispatchDict reads a dict literal as a possible dispatch table: every member a
// pair or a spread, and at least one value naming a call target. A dict the class
// registry binds is not one. Whether each target is a function is known only once
// every file is resolved.
func (w *pyWalker) dispatchDict(name string, dict *sitter.Node, sc pyDispatchScope) *pyDispatchDict {
	if w.registryClasses(dict) != nil {
		return nil
	}
	d := &pyDispatchDict{name: name}
	var named bool
	for i := uint(0); i < uint(dict.NamedChildCount()); i++ {
		pair := dict.NamedChild(i)
		switch kindOf(pair) {
		case "comment":
			continue
		case "pair":
			v := pair.ChildByFieldName("value")
			e := pyDispatchEntry{key: pyText(pair.ChildByFieldName("key"), w.src), value: pyText(v, w.src), target: w.dispatchTarget(v, sc)}
			named = named || e.target != ""
			d.entries = append(d.entries, e)
		case "dictionary_splat":
			d.entries = append(d.entries, pyDispatchEntry{value: pyText(pair, w.src), spread: true})
		default:
			return nil
		}
	}
	if !named {
		return nil
	}
	return d
}

// dispatchTarget is the call target a dict value names: a function of this module,
// an imported name, or `mod.f` through an imported module; "" for anything else. A
// module-level dict's values are read in module scope, so a local of the function
// reading the dict does not hide them; an instance table's are read in `__init__`,
// whose locals do.
func (w *pyWalker) dispatchTarget(v *sitter.Node, sc pyDispatchScope) string {
	switch kindOf(v) {
	case "identifier":
		name := pyText(v, w.src)
		hidden := w.localBound[name]
		if sc.module || sc.init != nil {
			hidden = sc.init[name]
		}
		if pyBuiltins[name] || hidden {
			return ""
		}
		if t, ok := w.imported(name); ok {
			return t
		}
		if w.idx != nil && w.idx.moduleDefs[w.module][name] {
			return w.module + "." + name
		}
	case "attribute":
		// As a call through the same receiver resolves (emitCallEdge): a method of
		// the enclosing class through self or cls, else the receiver's type or
		// module and the attribute.
		objNode, attrNode := v.ChildByFieldName("object"), v.ChildByFieldName("attribute")
		if objNode == nil || attrNode == nil {
			return ""
		}
		obj, attr := pyText(objNode, w.src), pyText(attrNode, w.src)
		if obj == "self" || obj == "cls" {
			if !sc.module && w.currentMethods()[attr] {
				return w.module + "." + w.enclosingType() + "." + attr
			}
			return ""
		}
		// The receiver is typed in the body being walked (resolveVarType), so a
		// local of it hides a module name the dict was written against.
		head := firstSeg(obj)
		if !isPyDottedName(obj) || (sc.module || sc.init != nil) && w.localBound[head] || sc.init[head] {
			return ""
		}
		if t := w.resolveVarType(obj); t != "" && !isCallMarked(t+".") {
			return t + "." + attr
		}
	}
	return ""
}

// dispatchNamed is the dispatch table a name reads: a dict local of the body, or,
// when no local binds the name, a module-level one.
func (w *pyWalker) dispatchNamed(name string, local map[string]*pyDispatchDict) *pyDispatchDict {
	if d, ok := local[name]; ok {
		return d
	}
	if w.localBound[name] {
		return nil
	}
	if dict := w.moduleRegistries[name]; dict != nil {
		return w.dispatchDict(name, dict, pyDispatchScope{module: true})
	}
	return nil
}

// dispatchReceiver is the dispatch table an expression reads: a name (see
// dispatchNamed) or `self.X`, an instance table of the class.
func (w *pyWalker) dispatchReceiver(n *sitter.Node, local map[string]*pyDispatchDict) *pyDispatchDict {
	switch kindOf(n) {
	case "identifier":
		return w.dispatchNamed(pyText(n, w.src), local)
	case "attribute":
		if name, t := w.instanceTable(n); t != nil {
			return w.dispatchDict("self."+name, t.dict, pyDispatchScope{init: t.initBound})
		}
	}
	return nil
}

// dispatchPick reads `R.get(k)` or `R[k]`, R a dispatch table. A `.get` default
// other than None is one more value the call may reach.
func (w *pyWalker) dispatchPick(n *sitter.Node, local map[string]*pyDispatchDict) (pyDispatchPick, bool) {
	switch kindOf(n) {
	case "subscript":
		d := w.dispatchReceiver(n.ChildByFieldName("value"), local)
		if d == nil {
			return pyDispatchPick{}, false
		}
		return pyDispatchPick{dict: d, key: pyText(n.ChildByFieldName("subscript"), w.src)}, true
	case "call":
		fn := n.ChildByFieldName("function")
		if kindOf(fn) != "attribute" {
			return pyDispatchPick{}, false
		}
		obj, attr := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
		if pyText(attr, w.src) != "get" {
			return pyDispatchPick{}, false
		}
		args := n.ChildByFieldName("arguments")
		if args == nil || args.NamedChildCount() == 0 || args.NamedChildCount() > 2 {
			return pyDispatchPick{}, false
		}
		for i := uint(0); i < uint(args.NamedChildCount()); i++ {
			switch kindOf(args.NamedChild(i)) {
			case "keyword_argument", "list_splat", "dictionary_splat", "comment":
				return pyDispatchPick{}, false
			}
		}
		d := w.dispatchReceiver(obj, local)
		if d == nil {
			return pyDispatchPick{}, false
		}
		p := pyDispatchPick{dict: d, key: pyText(args.NamedChild(0), w.src)}
		if args.NamedChildCount() == 2 {
			if def := args.NamedChild(1); kindOf(def) != "none" {
				p.def = &pyDispatchEntry{value: pyText(def, w.src), target: w.dispatchTarget(def, pyDispatchScope{}), isDefault: true}
			}
		}
		return p, true
	}
	return pyDispatchPick{}, false
}

// recordDispatch notes a call through a pick on the body being walked. local is the
// name the pick is held in, "" for a pick called in place.
func (w *pyWalker) recordDispatch(fn *sitter.Node, p pyDispatchPick, local string) {
	if w.metrics == nil || w.currentOwnerIdx() < 0 {
		return
	}
	call := fn.Parent()
	if call == nil {
		return
	}
	guard := local
	if guard == "" {
		guard = p.dict.name // `if kind in HANDLERS: HANDLERS[kind](...)`
	}
	entries := p.dict.entries
	if p.def != nil {
		entries = append(entries[:len(entries):len(entries)], *p.def)
	}
	w.metrics.dispatchSites = append(w.metrics.dispatchSites, pyDispatchSite{
		line:     int(call.StartPosition().Row) + 1,
		registry: p.dict.name,
		key:      p.key,
		guarded:  pyGuardedBy(call, guard, w.src),
		entries:  entries,
	})
}

// pyGuardedBy says whether n sits in a branch of an `if` (or of a conditional
// expression, or right of an `and`) whose test names name, or after an `if` in an
// enclosing block that tests name and leaves (`if h is None: raise ...`), within n's
// own scope.
func pyGuardedBy(n *sitter.Node, name string, src []byte) bool {
	for child, p := n, n.Parent(); p != nil; child, p = p, p.Parent() {
		switch kindOf(p) {
		case "function_definition", "lambda", "class_definition", "module":
			return false
		case "block":
			for prev := child.PrevNamedSibling(); prev != nil; prev = prev.PrevNamedSibling() {
				if pyExitGuard(prev, name, src) {
					return true
				}
			}
		case "if_statement", "elif_clause":
			if cond := p.ChildByFieldName("condition"); cond != nil && !cond.Equals(*child) && pyNamesIdent(cond, name, src) {
				return true
			}
		case "conditional_expression":
			// body if test else other
			if p.NamedChildCount() == 3 && !p.NamedChild(1).Equals(*child) && pyNamesIdent(p.NamedChild(1), name, src) {
				return true
			}
		case "boolean_operator":
			left := p.ChildByFieldName("left")
			if op := p.ChildByFieldName("operator"); op != nil && pyText(op, src) == "and" &&
				left != nil && !left.Equals(*child) && pyNamesIdent(left, name, src) {
				return true
			}
		}
	}
	return false
}

// pyExitGuard says whether stmt is an `if` with no other branch that tests name and
// whose body ends by leaving: return, raise, continue or break.
func pyExitGuard(stmt *sitter.Node, name string, src []byte) bool {
	if kindOf(stmt) != "if_statement" || stmt.ChildByFieldName("alternative") != nil {
		return false
	}
	cond, body := stmt.ChildByFieldName("condition"), stmt.ChildByFieldName("consequence")
	if cond == nil || body == nil || body.NamedChildCount() == 0 || !pyNamesIdent(cond, name, src) {
		return false
	}
	switch kindOf(body.NamedChild(body.NamedChildCount() - 1)) {
	case "return_statement", "raise_statement", "continue_statement", "break_statement":
		return true
	}
	return false
}

// pyNamesIdent says whether an identifier spelled name occurs in n, or, for a
// dotted name such as `self.table`, that attribute expression.
func pyNamesIdent(n *sitter.Node, name string, src []byte) bool {
	switch kindOf(n) {
	case "identifier":
		return string(src[n.StartByte():n.EndByte()]) == name
	case "attribute":
		if strings.Contains(name, ".") && string(src[n.StartByte():n.EndByte()]) == name {
			return true
		}
	}
	for i := uint(0); i < uint(n.ChildCount()); i++ {
		if pyNamesIdent(n.Child(i), name, src) {
			return true
		}
	}
	return false
}

// resolveDispatchSites turns a fact's pending dispatch call sites into its
// dispatch_sites record and, where every value is a function of the repository and
// no spread hides one, into calls edges to each. resolve maps a target as the
// walker wrote it to a symbol name, or "" when it leaves the repository. A site
// none of whose values is a function of the repository is no dispatch table, and
// is not recorded.
func resolveDispatchSites(f *facts.Fact, resolve func(string) string, functions map[string]bool) {
	sites, ok := f.PropAny(propDispatchPending).([]pyDispatchSite)
	f.DelProp(propDispatchPending)
	if !ok || len(sites) == 0 {
		return
	}
	var records []map[string]any
	for _, s := range sites {
		targets := make([]map[string]any, 0, len(s.entries))
		bound := make([]string, 0, len(s.entries))
		all, some := true, false
		for _, e := range s.entries {
			entry := map[string]any{"value": e.value}
			switch {
			case e.spread:
				entry["spread"] = true
			case e.isDefault:
				entry["default"] = true
			default:
				entry["key"] = e.key
			}
			var target string
			if !e.spread && e.target != "" {
				target = resolve(e.target)
			}
			if target != "" && functions[target] {
				entry["target"] = target
				bound = append(bound, target)
				some = true
			} else {
				all = false
			}
			targets = append(targets, entry)
		}
		if !some {
			continue
		}
		slices.SortStableFunc(targets, func(a, b map[string]any) int {
			return cmp.Or(
				cmp.Compare(dispatchEntryRank(a), dispatchEntryRank(b)),
				cmp.Compare(stringOf(a["key"]), stringOf(b["key"])),
				cmp.Compare(stringOf(a["value"]), stringOf(b["value"])),
			)
		})
		resolution := dispatchUnresolved
		if all {
			resolution = dispatchResolved
			slices.Sort(bound)
			for _, t := range slices.Compact(bound) {
				rel := facts.Relation{Kind: facts.RelCalls, Target: t}
				if !slices.Contains(f.Relations, rel) {
					f.Relations = append(f.Relations, rel)
				}
			}
		}
		records = append(records, map[string]any{
			"line":       s.line,
			"registry":   s.registry,
			"key":        s.key,
			"guarded":    s.guarded,
			"resolution": resolution,
			"targets":    targets,
		})
	}
	if len(records) == 0 {
		return
	}
	slices.SortStableFunc(records, func(a, b map[string]any) int {
		return cmp.Compare(a["line"].(int), b["line"].(int))
	})
	if f.Props == nil {
		f.Props = map[string]any{}
	}
	f.Props[propDispatchSites] = records
}

// dispatchEntryRank orders a record's targets: the literal's pairs, then the `.get`
// default, then spreads.
func dispatchEntryRank(e map[string]any) int {
	switch {
	case e["spread"] == true:
		return 2
	case e["default"] == true:
		return 1
	}
	return 0
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}
