package rubyextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Constant resolution.
//
// A file writes a constant relative to where it stands: `Action::Daily` inside
// `module Reports` is Reports::Action::Daily when that is declared. Ruby looks the
// first segment up in each scope the reference is written in, innermost first
// (Module.nesting), then in the ancestors of the innermost one, then at the top
// level. Every later segment is looked up in what the one before it names, and
// nowhere else. `module A::B` is one scope, so A's constants are not visible in it.
//
// The scopes are the spans of the class and module symbols, which are the bodies
// Ruby nests constants by: a block (`included do`, `Class.new do`) opens none. A
// constant the repository does not declare keeps the name it was written with.

// constKey is a constant by the scope that holds it ("" is the top level).
type constKey struct{ scope, name string }

// constBody is one class or module body in a file. parent is the index of the body
// around it, or -1.
type constBody struct {
	line, column, endLine, endColumn int
	name                             string
	parent                           int
}

// scopeRef is a place in a file: the scope at index at of scopes, -1 for the top
// level. singleton marks code that runs in a `class << self` body, whose ancestors
// are the singleton's and not the class's.
type scopeRef struct {
	scopes    []constBody
	at        int
	singleton bool
}

// constTable is every constant the repository declares.
type constTable struct {
	// children maps a scope and a name in it to the constant's full name. A
	// namespace no file declares (a directory, under an autoloader) is one too.
	children map[constKey]string
	// factName maps a full name to the fact that declares it.
	factName map[string]string
	files    map[string][]constBody
	// modules holds the full name of every module.
	modules map[string]bool
	// assigned holds the full name of every constant that is assigned a value and has
	// no fact. aliases maps a constant assigned another constant (`Filters = Search::Filters`)
	// to what it stands for.
	assigned map[string]bool
	aliases  map[string]string
	// bodies holds where a class or module is first declared.
	bodies  map[string]scopeRef
	parents map[string][]string
	mro     map[string][]string
}

// constFullName is the full name a declaration's fact name stands for: the fact of
// `class ::Post` inside a module is named with its scope ("Plugin::::Post").
func constFullName(name string) string {
	if i := strings.LastIndex(name, "::::"); i >= 0 {
		name = name[i+4:]
	}
	return stripLeadingColons(name)
}

// isConstPath reports whether s is a constant as source writes it: `A`, `A::B`,
// `::A`.
func isConstPath(s string) bool {
	s = stripLeadingColons(s)
	start := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case start:
			if c < 'A' || c > 'Z' {
				return false
			}
			start = false
		case c == ':':
			if i+1 >= len(s) || s[i+1] != ':' {
				return false
			}
			i++
			start = true
		case c == '_' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		default:
			return false
		}
	}
	return !start
}

func buildConstTable(allFacts []facts.Fact) *constTable {
	t := &constTable{
		children: map[constKey]string{}, factName: map[string]string{},
		files: map[string][]constBody{}, bodies: map[string]scopeRef{},
		modules: map[string]bool{}, assigned: map[string]bool{}, aliases: map[string]string{},
		parents: map[string][]string{}, mro: map[string][]string{},
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		body := false
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass:
			body = true
		case facts.SymbolInterface:
			body = true
			t.modules[constFullName(f.Name)] = true
		case facts.SymbolConstant:
		default:
			continue
		}
		full := constFullName(f.Name)
		if !isConstPath(full) {
			continue
		}
		if prior, seen := t.factName[full]; !seen || f.Name == full && prior != full {
			t.factName[full] = f.Name
		}
		t.declare(full)
		if list, ok := f.PropAny(propAssignedConsts).([]string); ok {
			for _, e := range list {
				name, _, _ := strings.Cut(e, "=")
				t.declare(full + "::" + name)
				t.assigned[full+"::"+name] = true
			}
		}
		if body {
			t.files[f.File] = append(t.files[f.File], constBody{
				line: f.Line, column: f.Column, endLine: f.EndLine, endColumn: f.EndColumn, name: full, parent: -1,
			})
		}
	}
	for _, scopes := range t.files {
		nestScopes(scopes)
	}
	// Two passes: where a class inherits or includes may itself be a constant an
	// ancestor of the enclosing scope holds. The second reads what the first found,
	// so the result does not depend on the order of the facts.
	for range 2 {
		next := map[string][]string{}
		for i := range allFacts {
			t.noteParents(&allFacts[i], next)
		}
		for name, ps := range next {
			next[name] = ancestorOrder(ps)
		}
		t.parents, t.mro = next, map[string][]string{}
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if list, ok := f.PropAny(propAssignedConsts).([]string); ok {
			delete(f.Props, propAssignedConsts)
			t.noteAliases(f, list)
		}
		if k := f.PropString("symbol_kind"); k != facts.SymbolClass && k != facts.SymbolInterface {
			continue
		}
		if _, seen := t.bodies[f.Name]; !seen {
			t.bodies[f.Name] = t.scopeOf(f)
		}
	}
	return t
}

// propAssignedConsts holds, on a class or module, "Name=Value" for each constant its
// body assigns that is no symbol of its own (`Result = Struct.new(:a)`), with the
// value where it is another constant. It does not leave the extractor.
const propAssignedConsts = "rb_assigned_consts"

// noteAliases records which of the constants a body assigns stand for another one.
func (t *constTable) noteAliases(f *facts.Fact, list []string) {
	at, scope := t.scopeOf(f), constFullName(f.Name)
	for _, e := range list {
		name, value, _ := strings.Cut(e, "=")
		full := scope + "::" + name
		if value == "" || t.factName[full] != "" {
			continue
		}
		// `Base = Base` copies the constant around it.
		if to := t.resolve(value, at, full); t.factName[to] != "" {
			t.aliases[full] = to
		}
	}
}

// declare records full and every namespace it is written under.
func (t *constTable) declare(full string) {
	for {
		i := strings.LastIndex(full, "::")
		key := constKey{name: full}
		if i >= 0 {
			key = constKey{full[:i], full[i+2:]}
		}
		if _, seen := t.children[key]; seen {
			return
		}
		t.children[key] = full
		if i < 0 {
			return
		}
		full = full[:i]
	}
}

// nestScopes sorts the bodies of one file by where they start and links each to the
// one around it.
func nestScopes(scopes []constBody) {
	slices.SortStableFunc(scopes, func(a, b constBody) int {
		if a.line != b.line {
			return a.line - b.line
		}
		return a.column - b.column
	})
	for i := range scopes {
		p := i - 1
		for p >= 0 && !scopes[p].holds(scopes[i].line, scopes[i].column) {
			p = scopes[p].parent
		}
		scopes[i].parent = p
	}
}

// holds reports whether a position at or after the scope's start is inside it.
func (s *constBody) holds(line, column int) bool {
	return line < s.endLine || line == s.endLine && column < s.endColumn
}

// scopeOf returns the scope a fact's position stands in. A class's own fact stands
// in its body.
func (t *constTable) scopeOf(f *facts.Fact) scopeRef {
	scopes := t.files[f.File]
	if len(scopes) == 0 || f.Line == 0 {
		return scopeRef{at: -1}
	}
	n, _ := slices.BinarySearchFunc(scopes, f, func(s constBody, f *facts.Fact) int {
		if s.line < f.Line || s.line == f.Line && s.column <= f.Column {
			return -1
		}
		return 1
	})
	at := n - 1
	for at >= 0 && !scopes[at].holds(f.Line, f.Column) {
		at = scopes[at].parent
	}
	return scopeRef{scopes: scopes, at: at, singleton: f.PropBool(propSingletonBody)}
}

// outer is the scope around a class's body, where its superclass is written.
func (r scopeRef) outer() scopeRef {
	if r.at >= 0 {
		r.at = r.scopes[r.at].parent
	}
	return r
}

// noteParents records in next what one fact says a class or module inherits or
// mixes in. A module it only extends itself with adds no constants.
func (t *constTable) noteParents(f *facts.Fact, next map[string][]string) {
	var child string
	var at scopeRef
	switch f.Kind {
	case facts.KindSymbol:
		super := f.PropString("superclass")
		if super == "" || !isConstPath(super) {
			return
		}
		child, at = constFullName(f.Name), t.scopeOf(f).outer()
		if p := t.resolve(super, at, child); p != "" {
			// After the mixins, whichever file names them.
			next[child] = append(next[child], "<"+p)
		}
	case facts.KindDependency:
		if k := f.PropString("mixin_kind"); k != "include" && k != "prepend" {
			return
		}
		at = t.scopeOf(f)
		if at.at < 0 {
			return
		}
		child = at.scopes[at.at].name
		for _, r := range f.Relations {
			if r.Kind != facts.RelImplements || !isConstPath(r.Target) {
				continue
			}
			if p := t.resolve(r.Target, at, child); p != "" {
				next[child] = append(next[child], p)
			}
		}
	}
}

// ancestorOrder puts what noteParents collected in the order Ruby searches: the last
// module mixed in first, the superclass after them.
func ancestorOrder(ps []string) []string {
	out := make([]string, 0, len(ps))
	for i := len(ps) - 1; i >= 0; i-- {
		if ps[i][0] != '<' && !slices.Contains(out, ps[i]) {
			out = append(out, ps[i])
		}
	}
	for _, p := range ps {
		if p[0] == '<' && !slices.Contains(out, p[1:]) {
			out = append(out, p[1:])
		}
	}
	return out
}

// ancestors lists what name inherits constants from, nearest first.
func (t *constTable) ancestors(name string) []string {
	if len(t.parents[name]) == 0 {
		return nil
	}
	if a, ok := t.mro[name]; ok {
		return a
	}
	var out []string
	seen := map[string]bool{name: true}
	var walk func(string)
	walk = func(n string) {
		for _, p := range t.parents[n] {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
				walk(p)
			}
		}
	}
	walk(name)
	t.mro[name] = out
	return out
}

// member returns the constant name holds under seg, its own or an ancestor's.
func (t *constTable) member(name, seg string) string {
	if c := t.children[constKey{name, seg}]; c != "" {
		return c
	}
	for _, a := range t.ancestors(name) {
		if c := t.children[constKey{a, seg}]; c != "" {
			return c
		}
	}
	return ""
}

// resolve returns the full name of the constant ref written at a place, or "" when
// the repository does not declare it. except is the class a superclass is being read
// for, which does not exist yet when Ruby reads it.
func (t *constTable) resolve(ref string, at scopeRef, except string) string {
	path := stripLeadingColons(ref)
	first, rest, more := strings.Cut(path, "::")
	cur := ""
	if len(path) == len(ref) && at.at >= 0 {
		for i := at.at; i >= 0 && cur == ""; i = at.scopes[i].parent {
			if c := t.children[constKey{at.scopes[i].name, first}]; c != except {
				cur = c
			}
		}
		if cur == "" && !at.singleton {
			for _, a := range t.ancestors(at.scopes[at.at].name) {
				if c := t.children[constKey{a, first}]; c != "" && c != except {
					cur = c
					break
				}
			}
		}
	}
	if cur == "" {
		if c := t.children[constKey{"", first}]; c != except {
			cur = c
		}
	}
	cur = t.follow(cur)
	for more && cur != "" {
		first, rest, more = strings.Cut(rest, "::")
		next := t.member(cur, first)
		for i := at.at; i >= 0 && next == ""; i = at.scopes[i].parent {
			// A module of the same path in a namespace around the reference is mixed
			// in by code that computes its name.
			if mixin := at.scopes[i].name + "::" + cur; t.modules[mixin] {
				next = t.member(mixin, first)
			}
		}
		cur = t.follow(next)
	}
	return cur
}

// follow returns the constant an alias stands for, or the constant itself.
func (t *constTable) follow(full string) string {
	if to, ok := t.aliases[full]; ok {
		return to
	}
	return full
}

// bind returns the name of the fact declaring ref as written at a place, or "". A
// namespace no file declares has none.
func (t *constTable) bind(ref string, at scopeRef) string {
	if !isConstPath(ref) {
		return ""
	}
	return t.factName[t.resolve(ref, at, "")]
}

// bindSupertypes rewrites the implements relations of classes and mixins to the names
// they are declared under. The superclass prop stays as the source wrote it, which is
// what a constraint selecting on it reads.
func (t *constTable) bindSupertypes(allFacts []facts.Fact) {
	for i := range allFacts {
		f := &allFacts[i]
		var at scopeRef
		except := ""
		switch f.Kind {
		case facts.KindSymbol:
			if f.PropString("superclass") == "" {
				continue
			}
			at, except = t.scopeOf(f).outer(), constFullName(f.Name)
		case facts.KindDependency:
			if f.PropString("mixin_kind") == "" {
				continue
			}
			at = t.scopeOf(f)
		default:
			continue
		}
		for j := range f.Relations {
			r := &f.Relations[j]
			if r.Kind != facts.RelImplements || !isConstPath(r.Target) {
				continue
			}
			full := t.factName[t.resolve(r.Target, at, except)]
			if full != "" {
				r.Target = full
			}
		}
	}
}

// bindCall returns a calls target with its constant replaced by the name it is
// declared under, or the target as the walker wrote it.
func (t *constTable) bindCall(target string, at scopeRef) string {
	if !startsUpper(stripLeadingColons(target)) {
		return target
	}
	ref, method := target, ""
	if i := strings.LastIndexAny(target, ".#"); i > 0 {
		ref, method = target[:i], target[i:]
	}
	full := t.bind(ref, at)
	if full == "" && len(t.assigned) > 0 && isConstPath(ref) {
		// Named in full, so it is not taken for a namesake that has a fact.
		if c := t.resolve(ref, at, ""); t.assigned[c] {
			full = c
		}
	}
	switch {
	case full == "":
		// `::Gem::Thing.call` keeps its colons, as a value or an instance call
		// never did.
		if method == "" || method[0] == '#' {
			return stripLeadingColons(target)
		}
		return target
	case full == ref:
		return target
	case method != "":
		return constFullName(full) + method
	}
	return full
}
