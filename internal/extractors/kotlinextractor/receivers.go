package kotlinextractor

import (
	"maps"
	"slices"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
)

// Calls on a receiver whose type the source declares.
//
//	class OfflineRepo(private val dao: TopicDao) { … }   // a constructor property
//	@Inject lateinit var network: NiaNetwork             // a property
//	fun sync(repo: TopicsRepository) { … }               // a parameter
//	val store: PrefsStore = open()                       // a typed local
//	val cache = MemoryCache()                            // a constructed local
//
// A call on a receiver has only ever been recorded by its bare member name, which
// is enough to say the member is used and says nothing about which one. Where the
// receiver's type is written down there is nothing to guess: `dao.insert(x)` is a
// call on a TopicDao, and an edge to TopicDao.insert is what lets anything that
// follows calls edges get from a repository to the Room or Retrofit method behind
// it.
//
// A type name is resolved the way a bare call is: through the file's imports, and
// otherwise as a declaration of the same package. Neither is checked here, since a
// file cannot see what the others declare; resolveTypedCalls keeps what names a
// type of this repository and drops the rest.

// The walker's notes to resolveTypedCalls. Neither leaves the extractor.
const (
	propTypedCalls = "typed_calls"
	// propSuperCandidates lists, for a type, the canonical name each of its
	// supertypes would have if this repository declares it.
	propSuperCandidates = "super_candidates"
	// propAliasOf holds, on a typealias, the canonical name of the type it stands for.
	propAliasOf = "alias_of"
	// propCapitalCalls lists the canonical names a function's capitalized bare
	// calls would have if this repository declares them (resolveCapitalCalls).
	propCapitalCalls = "capital_calls"
	// propReceiverCalls lists an extension function's bare calls that fell back to a
	// same-package function, with the receiver they may be called on.
	propReceiverCalls = "receiver_calls"
	// propMemberTypes holds, on a class, the canonical names its constructor
	// properties' and properties' declared types would have.
	propMemberTypes = "member_types"
	// propValueType holds, on a top-level property, the canonical name its type
	// would have.
	propValueType = "value_type"
)

// receiverCall is a bare call inside an extension function: `wait(…)` in
// `fun UiDevice.waitFor()` is `this.wait(…)` unless the package declares a wait.
type receiverCall struct {
	target string // the same-package name the walker wrote
	typ    string // the receiver's canonical type, "" when not the repository's
	method string
}

// extensionReceiver returns the receiver type of an extension function, and
// whether the function is one.
func (w *astWalker) extensionReceiver(fn *sitter.Node) (string, bool) {
	name := fn.ChildByFieldName("name")
	for i := uint(0); i < fn.NamedChildCount(); i++ {
		c := fn.NamedChild(i)
		if name != nil && c.Id() == name.Id() {
			break
		}
		switch kindOf(c) {
		case "nullable_type":
			if ut := findChildByKind(c, "user_type"); ut != nil {
				c = ut
			}
			fallthrough
		case "user_type":
			// `DiskLruCache.Snapshot` is the nested type, rooted where its first
			// segment resolves.
			var ids []string
			for j := uint(0); j < c.NamedChildCount(); j++ {
				if id := c.NamedChild(j); kotlinIsIdentifier(id) {
					ids = append(ids, nodeText(id, w.src))
				}
			}
			if len(ids) == 0 {
				return "", true
			}
			base := w.typeCandidate(ids[0])
			if base == "" {
				return "", true
			}
			return strings.Join(append([]string{base}, ids[1:]...), "."), true
		}
	}
	return "", false
}

// noteReceiverCall records a bare call inside an extension function.
func (w *astWalker) noteReceiverCall(owner int, target, method string) {
	notes, _ := w.out[owner].PropAny(propReceiverCalls).([]receiverCall)
	w.out[owner].SetProp(propReceiverCalls, append(notes, receiverCall{target, w.extReceiver, method}))
}

// typedCall is one call whose receiver type is declared.
type typedCall struct {
	written string // as the in-loop metric records it: `dao.insert`
	typ     string // the canonical name the receiver's type would have
	method  string
	// via names a property of typ the call goes through when the walker could not
	// type the receiver itself: inside `fun ProfileViewModel.sync()`, `bundle.load()`
	// is a call on ProfileViewModel's bundle, whose type another file declares.
	via string
	// above looks the method up from the type's supertypes, not the type:
	// `super.start()` in an override reaches the method it overrides.
	above bool
	// scopes are the types in whose scope the call is written, for a receiver read
	// as a top-level property: a member of that name comes first (values.go).
	scopes []string
}

// typeCandidate returns the canonical name a simple type name would have as a
// declaration of this repository, or "" when it is known to be another's.
func (w *astWalker) typeCandidate(simple string) string {
	if simple == "" || strings.Contains(simple, ".") {
		return ""
	}
	if target, ok := w.importMap[simple]; ok {
		return target // "" for an import from outside the repository
	}
	if kotlinBuiltins[simple] {
		return ""
	}
	return w.dir + "." + simple
}

// typeCandidates returns the names a simple type name may have, in the order Kotlin
// looks it up: an import of it, the file's own package, then each package the file
// imports with a wildcard. The caller keeps the first that names a declaration.
// typeCandidate alone stops at the file's package, so a type a wildcard brought in
// was looked for there and lost.
func (w *astWalker) typeCandidates(simple string) []string {
	var out []string
	if c := w.typeCandidate(simple); c != "" {
		out = append(out, c)
	}
	if simple == "" || strings.Contains(simple, ".") || len(w.wildcards) == 0 {
		return out
	}
	if _, imported := w.importMap[simple]; imported {
		return out // an import by name shadows every wildcard
	}
	for _, wc := range w.wildcards {
		resolved, external := resolveKotlinImport(wc+"."+simple, w.packageIndex, w.declaredNames, w.sourceRoot, w.basePackage)
		if external {
			continue
		}
		if c := symbolNameFromResolvedPath(resolved); !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// declaredType reads the type a declaration states: the written type, or with
// none written, the constructor it is initialised from (`val cache = Cache()`).
func (w *astWalker) declaredType(decl *sitter.Node) string {
	if t := lastTypeIdentifier(firstTypeChild(decl), w.src); t != "" {
		return w.typeCandidate(t)
	}
	return ""
}

// constructedType returns the type of a `Type(…)` initialiser among a
// declaration's children.
func (w *astWalker) constructedType(decl *sitter.Node) string {
	for i := uint(0); i < decl.NamedChildCount(); i++ {
		c := decl.NamedChild(i)
		if kindOf(c) != "call_expression" {
			continue
		}
		if callee := firstNamedChild(c); callee != nil && kotlinIsIdentifier(callee) {
			if name := nodeText(callee, w.src); isCapitalized(name) {
				return w.typeCandidate(name)
			}
		}
	}
	return ""
}

func firstIdentifierChild(n *sitter.Node) *sitter.Node {
	for i := uint(0); i < n.ChildCount(); i++ {
		if c := n.Child(i); kotlinIsIdentifier(c) {
			return c
		}
	}
	return nil
}

// bindProperty records what a property_declaration declares: `val x: T`,
// `val x = T(…)`.
func (w *astWalker) bindProperty(into, ext map[string]string, prop *sitter.Node) {
	vd := findChildByKind(prop, "variable_declaration")
	if vd == nil {
		// `val (a, b) = pair()`: names of no known type.
		for _, d := range declaredVariables(prop) {
			w.bindVariable(into, ext, d, "")
		}
		return
	}
	name := firstIdentifierChild(vd)
	if name == nil {
		return
	}
	t := w.declaredType(vd)
	if t == "" && firstTypeChild(vd) == nil {
		t = w.constructedType(prop)
	}
	if t == "" && firstTypeChild(vd) == nil {
		t = w.initializerCallType(prop)
	}
	if t == "" && firstTypeChild(vd) == nil {
		t = w.receiverType(initializerOf(prop)) // values.go
	}
	w.bindVariable(into, ext, vd, t)
}

// bindMembers fills the innermost type scope with the declared types of a class's
// constructor parameters and properties.
func (w *astWalker) bindMembers(class *sitter.Node) {
	if len(w.memberTypes) == 0 {
		return
	}
	into := w.memberTypes[len(w.memberTypes)-1]
	if pc := findChildByKind(class, "primary_constructor"); pc != nil {
		if cps := findChildByKind(pc, "class_parameters"); cps != nil {
			for i := uint(0); i < cps.NamedChildCount(); i++ {
				cp := cps.NamedChild(i)
				if kindOf(cp) != "class_parameter" {
					continue
				}
				if name := firstIdentifierChild(cp); name != nil {
					w.bindVariable(into, w.memberExt[len(w.memberExt)-1], cp, w.declaredType(cp))
				}
			}
		}
	}
	body := findChildByKind(class, "class_body")
	if body == nil {
		body = findChildByKind(class, "enum_class_body")
	}
	if body == nil {
		return
	}
	// A companion's properties are named through the class, and come after its own.
	for i := uint(0); i < body.NamedChildCount(); i++ {
		companion := body.NamedChild(i)
		if kindOf(companion) != "companion_object" {
			continue
		}
		if cb := findChildByKind(companion, "class_body"); cb != nil {
			for j := uint(0); j < cb.NamedChildCount(); j++ {
				if m := cb.NamedChild(j); kindOf(m) == "property_declaration" {
					w.bindProperty(into, w.memberExt[len(w.memberExt)-1], m)
				}
			}
		}
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		switch m := body.NamedChild(i); kindOf(m) {
		case "property_declaration":
			w.bindProperty(into, w.memberExt[len(w.memberExt)-1], m)
		case "enum_entry":
			// `Mode.FAST.run()`: an entry is of the enum's type.
			if name := firstIdentifierChild(m); name != nil {
				into[nodeText(name, w.src)] = w.dir + "." + w.enclosingType()
			}
		}
	}
}

// bindParameters records a function's typed parameters.
func (w *astWalker) bindParameters(fn *sitter.Node) {
	params := findChildByKind(fn, "function_value_parameters")
	if params == nil {
		return
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if kindOf(p) != "parameter" {
			continue
		}
		if name := firstIdentifierChild(p); name != nil {
			w.bindVariable(w.localTypes, w.localExt, p, w.declaredType(p))
		}
	}
}

// receiverType returns the canonical name the type of a call's receiver would
// have, or "".
func (w *astWalker) receiverType(recv *sitter.Node) string {
	if recv == nil {
		return ""
	}
	// `make().run()`: what the call returns (factoryreturns.go).
	if kindOf(recv) == "call_expression" {
		return w.callResultType(recv)
	}
	if kotlinIsIdentifier(recv) {
		name := nodeText(recv, w.src)
		if t, ok := w.localTypes[name]; ok {
			return t
		}
		for i := len(w.memberTypes) - 1; i >= 0; i-- {
			if t, ok := w.memberTypes[i][name]; ok {
				return t
			}
		}
		// `Analytics.log(…)`: a call on an object names its type.
		if isCapitalized(name) {
			return w.typeCandidate(name)
		}
		// A property of the package, or an imported one (values.go).
		return w.topLevelValue(name)
	}
	if kindOf(recv) == "navigation_expression" {
		member, _ := calleeName(recv, w.src)
		if member == "" || kotlinIsClassLiteral(recv, w.src) || kotlinIsMemberReference(recv, w.src) {
			return ""
		}
		// `this.dao.insert(x)`
		if navReceiverIsThis(recv, w.src) {
			if len(w.memberTypes) == 0 {
				return ""
			}
			return w.memberTypes[len(w.memberTypes)-1][member]
		}
		// `h.inner.run()`: a member of a typed receiver, marked.
		if t := w.receiverType(kotlinUnprefixed(firstNamedChild(recv))); t != "" {
			return t + fieldMark + member
		}
		return ""
	}
	return w.expressionType(recv)
}

// noteTypedCall records a call on a receiver of declared type against the
// function being walked.
func (w *astWalker) noteTypedCall(written, typ, method string) {
	if w.metrics == nil || typ == "" {
		return
	}
	c := typedCall{written: written, typ: typ, method: method}
	if strings.Contains(typ, valueMark) {
		c.scopes = w.memberScopes()
	}
	w.metrics.typedCalls = append(w.metrics.typedCalls, c)
}

// recordMemberTypes writes the innermost type scope's declared member types onto the
// class being walked, for calls other files make through them.
func (w *astWalker) recordMemberTypes() {
	owner := w.currentOwner()
	if owner == noOwner || len(w.memberTypes) == 0 || len(w.memberTypes[len(w.memberTypes)-1]) == 0 {
		return
	}
	m := make(map[string]string, len(w.memberTypes[len(w.memberTypes)-1]))
	for k, v := range w.memberTypes[len(w.memberTypes)-1] {
		if v != "" && !strings.HasSuffix(k, elementMark) {
			m[k] = v
		}
	}
	if len(m) == 0 {
		return
	}
	w.out[owner].SetProp(propMemberTypes, m)
	// For subclasses in other files, which call through these members
	// (facts.PropFieldTypes, read by the inherited-calls binder).
	w.out[owner].SetProp(facts.PropFieldTypes, maps.Clone(m))
}

// untypedMember returns the member a receiver names, `this.x` or a bare `x` that is
// no local, when no enclosing type declares it: one a supertype may. "" otherwise.
func (w *astWalker) untypedMember(recv *sitter.Node) string {
	if len(w.typeStack) == 0 || recv == nil {
		return ""
	}
	var name string
	switch {
	case kotlinIsIdentifier(recv):
		name = nodeText(recv, w.src)
		if _, local := w.localTypes[name]; local || isCapitalized(name) {
			return ""
		}
	case kindOf(recv) == "navigation_expression" && navReceiverIsThis(recv, w.src):
		name, _ = calleeName(recv, w.src)
	default:
		return ""
	}
	for i := len(w.memberTypes) - 1; i >= 0; i-- {
		if _, ok := w.memberTypes[i][name]; ok {
			return ""
		}
	}
	return name
}

// noteExtensionMemberCall notes `bundle.load()` inside an extension function, where
// bundle is no local: it is the receiver's property, typed in the receiver's file.
func (w *astWalker) noteExtensionMemberCall(recv *sitter.Node, method string) {
	if !w.inExtension || w.extReceiver == "" || w.metrics == nil || !kotlinIsIdentifier(recv) {
		return
	}
	name := nodeText(recv, w.src)
	if _, local := w.localTypes[name]; local {
		return
	}
	w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{written: name + "." + method, typ: w.extReceiver, method: method, via: name})
}

// noteInvokedValue notes a bare call on a value of declared type, `loadOrders(id)`
// for a property or parameter holding a use case: a call of the type's operator
// invoke. Inside an extension function a name of no local type may be the
// receiver's property.
func (w *astWalker) noteInvokedValue(name string) {
	if w.metrics == nil {
		return
	}
	if t, ok := w.localTypes[name]; ok {
		if t != "" {
			w.noteTypedCall(name, t, "invoke")
		}
		return
	}
	for i := len(w.memberTypes) - 1; i >= 0; i-- {
		if t := w.memberTypes[i][name]; t != "" {
			w.noteTypedCall(name, t, "invoke")
			return
		}
	}
	if w.inExtension && w.extReceiver != "" {
		w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{written: name, typ: w.extReceiver, method: name})
	}
}

// superCandidates returns the canonical names a type's supertypes would have. A path
// is rooted where its first segment resolves: `Holder.Listener` is nested in Holder. A
// path that starts with a package is left alone, as no name of this file says which
// directory declares it.
func (w *astWalker) superCandidates(supertypes [][]string) []string {
	var out []string
	for _, segs := range supertypes {
		if len(segs) > 1 && !isCapitalized(segs[0]) {
			continue
		}
		if c := w.typeCandidate(segs[0]); c != "" {
			out = append(out, strings.Join(append([]string{c}, segs[1:]...), "."))
		}
	}
	return out
}

// resolveTypedCalls turns the walker's notes into edges, keeping what names a
// declaration of this repository.
//
// A supertype written by its simple name becomes an implements edge to the type
// it names, where this repository declares one: until now the target was the bare
// name, which matched no fact. A call on a receiver of declared type becomes a
// calls edge to the method the type, its companion, or one of its supertypes
// declares, and the same name replaces the written text in the in-loop lists.
func resolveTypedCalls(all []facts.Fact) {
	exists := make(map[string]bool, len(all))
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			exists[all[i].Name] = true
		}
	}
	aliases := make(map[string]string)
	for i := range all {
		if t, ok := all[i].PropAny(propAliasOf).(string); ok {
			all[i].DelProp(propAliasOf)
			if exists[t] {
				aliases[all[i].Name] = t
			}
		}
	}
	supers := make(map[string][]string)
	for i := range all {
		f := &all[i]
		cands, ok := f.PropAny(propSuperCandidates).([]string)
		if !ok {
			continue
		}
		f.DelProp(propSuperCandidates)
		for _, c := range cands {
			simple := c[strings.LastIndexByte(c, '.')+1:]
			// A supertype written by a typealias is the type the alias stands for.
			for hops := 0; aliases[c] != "" && hops < 8; hops++ {
				c = aliases[c]
			}
			if !exists[c] || c == f.Name {
				continue
			}
			supers[f.Name] = append(supers[f.Name], c)
			for j := range f.Relations {
				if r := &f.Relations[j]; r.Kind == facts.RelImplements && r.Target == simple {
					r.Target = c
					break
				}
			}
		}
	}
	declaring := func(typ, method string) string {
		seen := map[string]bool{}
		for queue := []string{typ}; len(queue) > 0; {
			t := queue[0]
			queue = queue[1:]
			if seen[t] {
				continue
			}
			seen[t] = true
			for _, owner := range []string{t, t + ".Companion"} {
				if exists[owner+"."+method] {
					return owner + "." + method
				}
			}
			queue = append(queue, supers[t]...)
		}
		return ""
	}

	memberTypes := map[string]map[string]string{}
	returns := map[string]string{}
	classes := map[string]bool{}
	for i := range all {
		if all[i].Kind == facts.KindSymbol && all[i].PropString("symbol_kind") == facts.SymbolClass {
			classes[all[i].Name] = true
		}
		if m, ok := all[i].PropAny(propMemberTypes).(map[string]string); ok {
			memberTypes[all[i].Name] = m
			all[i].DelProp(propMemberTypes)
		}
		if t, ok := all[i].PropAny(propReturnType).(string); ok {
			returns[all[i].Name] = t
			all[i].DelProp(propReturnType)
		}
	}
	rt := returnTypes{returns: returns, exists: exists, classes: classes, declaring: declaring,
		members: memberTypes, supers: supers, values: collectValueTypes(all)}
	// target is the method a call of method on a typ reaches: one the type declares,
	// or, where method names a property of the type, that property's operator
	// invoke: `bundle.loadOrders(id)` on a bundle whose loadOrders is a use case.
	target := func(typ, method string) string {
		if t := declaring(typ, method); t != "" {
			return t
		}
		if pt := rt.typeOf(memberTypes[typ][method]); pt != "" && exists[pt] {
			return declaring(pt, "invoke")
		}
		return ""
	}

	for i := range all {
		resolveReceiverCalls(&all[i], exists, declaring)
	}

	for i := range all {
		f := &all[i]
		calls, ok := f.PropAny(propTypedCalls).([]typedCall)
		if !ok {
			continue
		}
		f.DelProp(propTypedCalls)
		rt.file, rt.from = f.File, f.Name
		rename := make(map[string]string)
		for _, c := range calls {
			if c.via != "" {
				c.typ = memberTypes[c.typ][c.via]
			}
			if rt.shadowed(c) {
				continue
			}
			c.typ = rt.typeOf(c.typ)
			if !exists[c.typ] {
				continue
			}
			target := target(c.typ, c.method)
			if c.above {
				target = ""
				for _, sup := range supers[c.typ] {
					if target = declaring(sup, c.method); target != "" {
						break
					}
				}
			}
			if target == "" || target == f.Name {
				continue
			}
			if !f.HasRelation(facts.RelCalls, target) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
			if !exists[c.written] {
				// The walker's guess for a bare call (a same-package function) names
				// nothing; the member found in its place is the call.
				f.Relations = slices.DeleteFunc(f.Relations, func(r facts.Relation) bool {
					return r.Kind == facts.RelCalls && r.Target == c.written
				})
			}
			if own := c.typ + "." + c.method; target != own && target != c.typ+".Companion."+c.method && !c.above {
				// Inherited: keep the type it was called on (PropInheritedCalls).
				f.AddInheritedCalls(own)
			}
			rename[c.written] = target
		}
		for _, key := range []string{"calls_in_loop", "calls_in_scaling_loop"} {
			if list, ok := f.PropAny(key).([]string); ok {
				for j, c := range list {
					if to, ok := rename[c]; ok {
						list[j] = to
					}
				}
			}
		}
	}
}

// resolveCapitalCalls makes a capitalized bare call a calls edge where the name it
// would have is a function this repository declares: `NiaApp(state)` calls the
// @Composable fun NiaApp. Where it is a class this repository declares, the
// instantiates edge the walker wrote by simple name is given the class's name.
func resolveCapitalCalls(all []facts.Fact) {
	funcs := make(map[string]bool)
	classes := make(map[string]bool)
	for i := range all {
		if all[i].Kind != facts.KindSymbol {
			continue
		}
		switch all[i].PropString("symbol_kind") {
		case facts.SymbolFunc:
			funcs[all[i].Name] = true
		case facts.SymbolClass:
			classes[all[i].Name] = true
		}
	}
	for i := range all {
		f := &all[i]
		cands, ok := f.PropAny(propCapitalCalls).([]string)
		if !ok {
			continue
		}
		f.DelProp(propCapitalCalls)
		// The candidates of one simple name come in lookup order (typeCandidates):
		// the first that names a declaration is the one, and the rest are not.
		found := map[string]bool{}
		for _, c := range cands {
			simple := c[strings.LastIndexByte(c, '.')+1:]
			if found[simple] || (!funcs[c] && !classes[c]) {
				continue
			}
			found[simple] = true
			if funcs[c] && !f.HasRelation(facts.RelCalls, c) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: c})
			}
			if classes[c] {
				for j := range f.Relations {
					if r := &f.Relations[j]; r.Kind == facts.RelInstantiates && r.Target == simple {
						r.Target = c
					}
				}
			}
		}
	}
}

// resolveSplitPackages re-homes the names an import resolved into the wrong
// directory of a package declared in several (see jvmsrc.SplitTarget): a call to
// an imported function, a receiver's type, a constructor candidate, and the
// import's own dependency edge.
func resolveSplitPackages(all []facts.Fact, siblings map[string][]string) {
	if len(siblings) == 0 {
		return
	}
	names := make(map[string]bool, len(all))
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			names[all[i].Name] = true
		}
	}
	exists := func(name string) bool { return names[name] }
	split := func(target string) string { return jvmsrc.SplitTarget(target, siblings, exists) }
	// A marked type (factoryreturns.go) is re-homed by the function it starts from.
	splitType := func(t string) string {
		at := len(t)
		for _, mark := range []string{callMark, fieldMark, valueMark} {
			if i := strings.Index(t, mark); i > 0 && i < at {
				at = i
			}
		}
		return split(t[:at]) + t[at:]
	}
	for i := range all {
		f := &all[i]
		for j := range f.Relations {
			r := &f.Relations[j]
			switch r.Kind {
			case facts.RelImports:
				// "dir/guarded": the path form of "dir.guarded".
				slash := strings.LastIndexByte(r.Target, '/')
				if slash < 0 {
					continue
				}
				dotted := r.Target[:slash] + "." + r.Target[slash+1:]
				if to := split(dotted); to != dotted {
					dot := strings.LastIndexByte(to, '.')
					moved := to[:dot] + "/" + to[dot+1:]
					f.Name = strings.Replace(f.Name, " -> "+r.Target, " -> "+moved, 1)
					r.Target = moved
				}
			default:
				r.Target = split(r.Target)
			}
		}
		if calls, ok := f.PropAny(propTypedCalls).([]typedCall); ok {
			for k := range calls {
				calls[k].typ = splitType(calls[k].typ)
			}
		}
		if t, ok := f.PropAny(propReturnType).(string); ok {
			f.SetProp(propReturnType, split(t))
		}
		if t, ok := f.PropAny(propValueType).(string); ok {
			f.SetProp(propValueType, splitType(t))
		}
		if cands, ok := f.PropAny(propCapitalCalls).([]string); ok {
			for k := range cands {
				cands[k] = split(cands[k])
			}
		}
		if t, ok := f.PropAny(propAliasOf).(string); ok {
			f.SetProp(propAliasOf, split(t))
		}
		// A supertype written by its simple name, in the same package but another
		// module (an interface in a public module, its implementation in another), is
		// a candidate in the implementation's own directory until it is re-homed: left
		// there, the implements edge stayed the bare name and a walk up from the
		// implementation never reached the interface's callers.
		if cands, ok := f.PropAny(propSuperCandidates).([]string); ok {
			for k := range cands {
				cands[k] = split(cands[k])
			}
		}
		if notes, ok := f.PropAny(propReceiverCalls).([]receiverCall); ok {
			for k := range notes {
				notes[k].typ = split(notes[k].typ)
			}
		}
		for _, prop := range []string{propValueRefs, propReceiverRefs} {
			if refs, ok := f.PropAny(prop).([][]string); ok {
				for _, cands := range refs {
					for k := range cands {
						cands[k] = split(cands[k])
					}
				}
			}
		}
	}
}

// resolveReceiverCalls settles an extension function's bare calls: a function the
// package declares keeps the edge; otherwise the call is on the receiver, and goes
// to the receiver type's method, or, on a type that is not the repository's (a
// library's `UiDevice.wait`), is dropped rather than left naming a package function
// that does not exist.
func resolveReceiverCalls(f *facts.Fact, exists map[string]bool, declaring func(typ, method string) string) {
	notes, ok := f.PropAny(propReceiverCalls).([]receiverCall)
	if !ok {
		return
	}
	f.DelProp(propReceiverCalls)
	rename := make(map[string]string)
	for _, n := range notes {
		if exists[n.target] {
			continue
		}
		to := ""
		if n.typ != "" && exists[n.typ] {
			to = declaring(n.typ, n.method)
		}
		kept := f.Relations[:0]
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && r.Target == n.target {
				if to == "" || f.HasRelation(facts.RelCalls, to) {
					continue
				}
				r.Target = to
			}
			kept = append(kept, r)
		}
		f.Relations = kept
		if to == "" {
			to = n.method
		}
		rename[n.target] = to
	}
	for _, key := range []string{"calls_in_loop", "calls_in_scaling_loop"} {
		if list, ok := f.PropAny(key).([]string); ok {
			for j, c := range list {
				if to, ok := rename[c]; ok {
					list[j] = to
				}
			}
		}
	}
}

// scopeFunctionReceiver returns the declared type of the receiver a scope function
// call hands its lambda as `this`: `with(x) { … }`, `x.apply { … }`, `x.run { … }`;
// "" for any other call, or a receiver of no declared type. The grammar reads
// `with(x) { … }` as the call `with(x)` called again with the lambda.
func (w *astWalker) scopeFunctionReceiver(call *sitter.Node) string {
	if findChildByKind(call, "annotated_lambda") == nil {
		return ""
	}
	callee := kotlinUnprefixed(firstNamedChild(call))
	if callee == nil {
		return ""
	}
	if kindOf(callee) == "call_expression" {
		inner := kotlinUnprefixed(firstNamedChild(callee))
		if inner == nil || !kotlinIsIdentifier(inner) || nodeText(inner, w.src) != "with" {
			return ""
		}
		if args := findChildByKind(callee, "value_arguments"); args != nil {
			if arg := findChildByKind(args, "value_argument"); arg != nil {
				return w.receiverType(kotlinUnprefixed(firstNamedChild(arg)))
			}
		}
		return ""
	}
	if name, isNav := calleeName(callee, w.src); isNav && (name == "apply" || name == "run") {
		return w.receiverType(kotlinUnprefixed(firstNamedChild(callee)))
	}
	return ""
}
