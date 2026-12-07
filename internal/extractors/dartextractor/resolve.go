package dartextractor

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// This file holds the passes that run after every file has been walked, because none of
// them can be decided from one file alone.

// resolveCallTargets rewrites bare reference targets to the canonical symbol they name.
//
// The walker preserves receiver paths and substitutes explicitly declared types.
// This pass binds typed members and top-level functions visible in the library.
// Instance methods without receiver evidence remain unresolved, even if their
// short name happens to be unique elsewhere in the repository.
func resolveCallTargets(all []facts.Fact) []facts.Fact {
	disambiguateDartGetters(all)
	disambiguateConditionalFunctions(all)
	disambiguateDartTypes(all)
	all, count := withSDKIndex(all)
	r := newDartMemberResolver(all)
	alts := r.alternativeResolvers()
	repoFiles := map[string]bool{}
	for i := 0; i < count; i++ {
		repoFiles[all[i].File] = true
	}
	for i := 0; i < count; i++ {
		f := &all[i]
		r.currentValues, _ = f.Props["_dart_value_bindings"].(map[string]dartLocalValue)
		for _, alt := range alts {
			alt.currentValues = r.currentValues
			// Its keys are the fact's own, so nothing in it is read again.
			if len(alt.valueTypeCache) > 0 {
				alt.valueTypeCache = map[dartValueCacheKey]dartValueType{}
			}
		}
		implicit := dartCallSet(f.Props["_dart_implicit_calls"])
		explicit := dartCallSet(f.Props["_dart_this_calls"])
		instances := dartCallSet(f.Props["_dart_instance_calls"])
		constructed := map[string]*facts.Fact{}
		var builds []string
		if names, ok := f.Props["_dart_constructed_types"].([]string); ok {
			for _, name := range names {
				if typ := r.typeNamed(name, f.File); typ != nil {
					constructed[name+"()"] = typ
				}
			}
		}
		var resolved []string
		// alsoCalls holds the further targets of a call: the alternatives one
		// conditional import's files each declare, where the call's own edge goes to
		// the first, and a member also called through `this`.
		var alsoCalls map[string][]string
		also := func(first, further string) {
			if alsoCalls == nil {
				alsoCalls = map[string][]string{}
			}
			alsoCalls[first] = append(alsoCalls[first], further)
		}
		// altNamed is the named constructions each alternative alone resolves.
		var altNamed []map[string]*facts.Fact
		for j, rel := range f.Relations {
			if rel.Kind != facts.RelCalls {
				continue
			}
			if resolved == nil {
				resolved = make([]string, len(f.Relations))
			}
			target := r.call(rel.Target, f, implicit[rel.Target], instances[rel.Target], nil)
			// A bare call in a class body that no member answers is its bare name.
			bare := rel.Target
			if implicit[rel.Target] {
				bare = strings.TrimPrefix(rel.Target, "this.")
			}
			if target == bare && (implicit[rel.Target] || !instances[rel.Target]) {
				if alternatives := r.conditionalTargets(bare, f); len(alternatives) > 0 {
					target = alternatives[0].Name
					for _, alt := range alternatives[1:] {
						also(target, alt.Name)
					}
				}
			}
			if r.members[target].count == 0 {
				if found := inEachAlternative(alts, func(alt *dartMemberResolver, _ int) string {
					return alt.call(rel.Target, f, implicit[rel.Target], instances[rel.Target], nil)
				}); len(found) > 0 {
					target = found[0].Name
					for i, member := range found {
						if member.Name != target {
							also(target, member.Name)
						}
						recordInheritedCall(alts[i], f, rel.Target, member.Name)
						if !member.PropBool("constructor") {
							continue
						}
						if typ := alts[i].lexicalOwner(member); typ != nil {
							if altNamed == nil {
								altNamed = make([]map[string]*facts.Fact, len(alts))
							}
							if altNamed[i] == nil {
								altNamed[i] = map[string]*facts.Fact{}
							}
							altNamed[i][rel.Target+"()"] = typ
							if built := r.namedConstruction(rel.Target, typ, repoFiles); built != "" {
								builds = append(builds, built)
							}
						}
					}
				}
			}
			// `f()` and `this.f()` in one body are one spelling and may be two callees.
			if implicit[rel.Target] && explicit[rel.Target] {
				if member := r.call(rel.Target, f, false, true, nil); member != rel.Target && member != target {
					also(target, member)
				}
			}
			resolved[j] = target
			if ctor := r.members[target].fact; ctor != nil && ctor.PropBool("constructor") {
				if typ := r.lexicalOwner(ctor); typ != nil {
					constructed[rel.Target+"()"] = typ
					if built := r.namedConstruction(rel.Target, typ, repoFiles); built != "" {
						builds = append(builds, built)
					}
				}
			}
		}
		// constructedIn is constructed as each alternative reads it.
		var altConstructed []map[string]*facts.Fact
		constructedIn := func(i int) map[string]*facts.Fact {
			if altConstructed == nil {
				altConstructed = make([]map[string]*facts.Fact, len(alts))
			}
			if altConstructed[i] != nil {
				return altConstructed[i]
			}
			in := maps.Clone(constructed)
			names, _ := f.Props["_dart_constructed_types"].([]string)
			for _, name := range names {
				if typ := alts[i].typeNamed(name, f.File); typ != nil {
					in[name+"()"] = typ
				}
			}
			if altNamed != nil {
				maps.Copy(in, altNamed[i])
			}
			altConstructed[i] = in
			return in
		}
		// alsoTypes are the further alternatives of a type one conditional import's
		// files each declare; the relation itself goes to the first.
		var alsoTypes []facts.Relation
		typesOf := func(rel *facts.Relation, kind string, usable func(*facts.Fact) bool) bool {
			if typ := r.typeNamed(rel.Target, f.File); typ != nil {
				if usable == nil || usable(typ) {
					rel.Kind, rel.Target = kind, typ.Name
					return true
				}
				return false
			}
			bound := false
			for _, typ := range r.conditionalTypes(rel.Target, f.File) {
				if usable != nil && !usable(typ) {
					continue
				}
				if bound {
					alsoTypes = append(alsoTypes, facts.Relation{Kind: kind, Target: typ.Name})
					continue
				}
				rel.Kind, rel.Target, bound = kind, typ.Name, true
			}
			return bound
		}
		inRepo := func(typ *facts.Fact) bool { return repoFiles[typ.File] }
		var replacements map[string]string
		for j := range f.Relations {
			rel := &f.Relations[j]
			switch rel.Kind {
			case facts.RelImplements, facts.RelInjects, facts.RelInstantiates:
				if !typesOf(rel, rel.Kind, nil) {
					// A construction, parameter type or supertype through a prefix
					// that binds nothing keeps the bare class name, never the prefix.
					if prefix, short, ok := strings.Cut(rel.Target, "."); ok && r.importPrefix(prefix, f.File) {
						rel.Target = short
					}
					if len(r.canonicalTypes[rel.Target]) > 0 {
						rel.Target = "(" + rel.Target + ")"
					}
				}
			case facts.RelHandledBy:
				// A navigation route names its widget as its file writes it.
				typesOf(rel, rel.Kind, inRepo)
			case relDartPrefixedCtor:
				// Bound classes become constructions; the rest stay this kind and are
				// dropped below.
				typesOf(rel, facts.RelInstantiates, inRepo)
			case relDartCtorRef:
				// Bound constructors become calls of them; the rest stay this kind and
				// are dropped below.
				spelled := rel.Target
				ctors := []*facts.Fact{r.members[r.call(spelled, f, false, false, nil)].fact}
				if ctors[0] == nil {
					ctors = inEachAlternative(alts, func(alt *dartMemberResolver, _ int) string {
						return alt.call(spelled, f, false, false, nil)
					})
				}
				for _, ctor := range ctors {
					if ctor == nil || !ctor.PropBool("constructor") {
						continue
					}
					if typ := r.lexicalOwner(ctor); typ != nil {
						if built := r.namedConstruction(spelled, typ, repoFiles); built != "" {
							if rel.Kind == relDartCtorRef {
								rel.Kind, rel.Target = facts.RelCalls, ctor.Name
							} else if ctor.Name != rel.Target {
								also(rel.Target, ctor.Name)
							}
							builds = append(builds, built)
						}
					}
				}
			case relDartTypeRef:
				// Bound names become uses; the rest stay this kind and are dropped below.
				typesOf(rel, facts.RelNames, nil)
			case relDartSupertypeArg:
				// Names bound to the repository's types become uses; the rest, and a
				// type naming itself through an import prefix, stay this kind and are
				// dropped below.
				if typesOf(rel, facts.RelNames, inRepo) && rel.Target == f.Name {
					rel.Kind = relDartSupertypeArg
				}
			case facts.RelCalls:
				before := rel.Target
				rel.Target = resolved[j]
				// Only calls on a verified constructor result depend on the completed
				// construction index. Ordinary calls reuse the first pass's result.
				if dot := strings.LastIndexByte(before, '.'); dot >= 0 && constructed[before[:dot]] != nil {
					rel.Target = r.call(before, f, implicit[before], instances[before], constructed)
				} else if dot >= 0 && len(alts) > 0 && r.members[rel.Target].count == 0 && constructedIn(0)[before[:dot]] != nil {
					found := inEachAlternative(alts, func(alt *dartMemberResolver, i int) string {
						return alt.call(before, f, implicit[before], instances[before], constructedIn(i))
					})
					for i, member := range found {
						if i == 0 {
							rel.Target = member.Name
						} else if member.Name != rel.Target {
							also(rel.Target, member.Name)
						}
						recordInheritedCall(alts[i], f, before, member.Name)
					}
				}
				if rel.Target != before {
					if replacements == nil {
						replacements = map[string]string{}
					}
					replacements[before] = rel.Target
					recordInheritedCall(r, f, before, rel.Target)
				}
			}
		}
		for _, rel := range alsoTypes {
			if !slices.Contains(f.Relations, rel) {
				f.Relations = append(f.Relations, rel)
			}
		}
		rewriteDartCallMetrics(f, replacements)
		addAlternativeCalls(f, alsoCalls)
		for _, built := range builds {
			if rel := (facts.Relation{Kind: facts.RelInstantiates, Target: built}); !slices.Contains(f.Relations, rel) {
				f.Relations = append(f.Relations, rel)
			}
		}
		if reads, ok := f.Props["_dart_getter_reads"].(map[string]dartGetterRead); ok {
			candidates := make([]string, 0, len(reads))
			for candidate := range reads {
				candidates = append(candidates, candidate)
			}
			sort.Strings(candidates)
			for _, candidate := range candidates {
				read := reads[candidate]
				targets := []*facts.Fact{r.members[r.valueTarget(candidate, f, constructed)].fact}
				if targets[0] == nil || targets[0].PropString("accessor") != "getter" {
					bound := targets[0] != nil
					if targets = r.conditionalTargets(candidate, f); len(targets) == 0 && !bound {
						targets = inEachAlternative(alts, func(alt *dartMemberResolver, i int) string {
							return alt.valueTarget(candidate, f, constructedIn(i))
						})
					}
				}
				for _, getter := range targets {
					if getter.PropString("accessor") != "getter" {
						continue
					}
					if !strings.Contains(candidate, ".") && getter.File != f.File && !r.libraryValueVisible(candidate, getter, f) {
						continue
					}
					target := getter.Name
					f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: target})
					if read.Loop {
						calls, _ := f.Props["calls_in_loop"].([]string)
						f.Props["calls_in_loop"] = append(calls, target)
					}
					if read.Scaling {
						calls, _ := f.Props["calls_in_scaling_loop"].([]string)
						f.Props["calls_in_scaling_loop"] = append(calls, target)
					}
				}
			}
		}
		if names, ok := f.Props["_dart_value_names"].([]string); ok {
			for _, use := range names {
				kind, name, _ := strings.Cut(use, ":")
				targets := []*facts.Fact{r.members[r.valueTarget(name, f, nil)].fact}
				if targets[0] == nil {
					if targets = r.conditionalTargets(name, f); len(targets) == 0 {
						targets = inEachAlternative(alts, func(alt *dartMemberResolver, _ int) string {
							return alt.valueTarget(name, f, nil)
						})
					}
				}
				for _, fn := range targets {
					// A static method torn off through its class (`p.K.sm`) is a method.
					callable := fn != nil && (fn.PropString("symbol_kind") == facts.SymbolFunc || (fn.PropString("symbol_kind") == facts.SymbolMethod && fn.PropBool("static")))
					if !callable || fn.PropString("accessor") != "" || !r.libraryValueVisible(name, fn, f) {
						continue
					}
					if rel := (facts.Relation{Kind: kind, Target: fn.Name}); !slices.Contains(f.Relations, rel) {
						f.Relations = append(f.Relations, rel)
					}
				}
			}
		}
		delete(f.Props, "_dart_value_names")
		if writes, ok := f.Props["_dart_setter_writes"].([]string); ok {
			for _, name := range writes {
				targets := []string{r.setterWrite(name, f)}
				if targets[0] == "" {
					if found := inEachAlternative(alts, func(alt *dartMemberResolver, _ int) string {
						return alt.setterWrite(name, f)
					}); len(found) > 0 {
						targets = nil
						for _, setter := range found {
							targets = append(targets, setter.Name)
						}
					}
				}
				if targets[0] == "" && !dartStaticSpelling(name) && !strings.HasPrefix(name, "this.") {
					targets = nil
					for _, fn := range r.conditionalTargets(name, f) {
						// Top-level setters have no symbol; the getter stands for its pair.
						if fn.PropString("symbol_kind") == facts.SymbolFunc && fn.PropString("accessor") != "" && r.libraryValueVisible(name, fn, f) {
							targets = append(targets, fn.Name)
						}
					}
				}
				for _, target := range targets {
					if target == "" {
						continue
					}
					if rel := (facts.Relation{Kind: facts.RelCalls, Target: target}); !slices.Contains(f.Relations, rel) {
						f.Relations = append(f.Relations, rel)
					}
				}
			}
		}
		delete(f.Props, "_dart_setter_writes")
		delete(f.Props, "_dart_value_bindings")
		delete(f.Props, "_dart_getter_reads")
		delete(f.Props, "_dart_implicit_calls")
		delete(f.Props, "_dart_this_calls")
		delete(f.Props, "_dart_instance_calls")
		delete(f.Props, "_dart_constructed_types")
		// Different source spellings can resolve to the same declaration.
		seen := map[facts.Relation]bool{}
		relations := f.Relations[:0]
		for _, rel := range f.Relations {
			if rel.Kind == relDartTypeRef || rel.Kind == relDartSupertypeArg || rel.Kind == relDartCtorRef || rel.Kind == relDartPrefixedCtor {
				continue
			}
			if rel.Kind == facts.RelCalls || rel.Kind == facts.RelInstantiates {
				if seen[rel] {
					continue
				}
				seen[rel] = true
			}
			relations = append(relations, rel)
		}
		f.Relations = relations
		for _, prop := range []string{"calls_in_loop", "calls_in_scaling_loop", "io_calls"} {
			if calls, ok := f.Props[prop].([]string); ok {
				sort.Strings(calls)
				f.Props[prop] = slices.Compact(calls)
			}
		}
	}
	// Read by any fact's closures above, so dropped only once every fact is done.
	for i := 0; i < count; i++ {
		delete(all[i].Props, propDartParams)
		delete(all[i].Props, propDartFunctionParams)
	}
	return all[:count]
}

// namedConstruction is the class a call spelled `Foo.named` builds once it bound to a
// constructor of typ: typ's name when the receiver spells the class itself (or the
// class behind an import prefix), so `super.named()` and `this.named()` in an
// initializer list, which run a constructor without building a new object, are not
// constructions. A class from the bundled SDK index is not in the graph and records
// nothing, as with no index.
func (r *dartMemberResolver) namedConstruction(spelled string, typ *facts.Fact, repoFiles map[string]bool) string {
	dot := strings.LastIndexByte(spelled, '.')
	if dot < 0 {
		return ""
	}
	receiver := spelled[:dot]
	receiver = receiver[strings.LastIndexByte(receiver, '.')+1:]
	if receiver != typ.Name[strings.LastIndexByte(typ.Name, '.')+1:] || !repoFiles[typ.File] {
		return ""
	}
	return typ.Name
}

func recordInheritedCall(r *dartMemberResolver, f *facts.Fact, spelled, target string) {
	dot := strings.LastIndexByte(spelled, '.')
	tdot := strings.LastIndexByte(target, '.')
	if dot < 0 || tdot < 0 || spelled[dot+1:] != target[tdot+1:] {
		return
	}
	receiver := spelled[:dot]
	var typ *facts.Fact
	if strings.HasPrefix(receiver, "@value:") {
		if vt := r.expressionType(receiver, f, r.currentValues, map[string]bool{}); vt.Name != "" && !vt.Namespace {
			typ = r.valueOwner(vt)
		}
	} else {
		typ = r.typeNamed(strings.TrimSuffix(receiver, "()"), f.File)
	}
	if typ != nil && typ.Name != target[:tdot] {
		f.AddInheritedCalls(typ.Name + spelled[dot:])
	}
}

// addAlternativeCalls gives a call an edge to each further target it has, and
// counts those in the loop metrics wherever the first is counted.
func addAlternativeCalls(f *facts.Fact, also map[string][]string) {
	if len(also) == 0 {
		return
	}
	firsts := make([]string, 0, len(also))
	for first := range also {
		firsts = append(firsts, first)
	}
	sort.Strings(firsts)
	for _, first := range firsts {
		for _, alt := range also[first] {
			if rel := (facts.Relation{Kind: facts.RelCalls, Target: alt}); !slices.Contains(f.Relations, rel) {
				f.Relations = append(f.Relations, rel)
			}
		}
	}
	for _, prop := range []string{"calls_in_loop", "calls_in_scaling_loop", "io_calls"} {
		if calls, ok := f.Props[prop].([]string); ok {
			for _, call := range calls {
				calls = append(calls, also[call]...)
			}
			f.Props[prop] = calls
		}
	}
}

func dartCallSet(value any) map[string]bool {
	names, _ := value.([]string)
	if len(names) == 0 {
		return nil
	}
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out
}

// attributeSymbolsToModules gives every symbol a leading `declares` edge to the module
// that declares it.
//
// This is the convention the Go extractor established and that the package-metrics
// explainer depends on: it reads a symbol's FIRST `declares` target as
// the package the symbol belongs to. A Dart class already carries `declares` edges to
// its own members, so without this the explainer read the first MEMBER name as a
// package — minting one phantom package per class. Measured on drift: 1,746 "packages"
// against 199 real modules, which is the same failure the exported-surface explainer
// documents for .NET (`MediaBrowser.Controller/*` collapsing into a phantom
// `MediaBrowser`).
//
// Prepended rather than appended so the module edge reads first, matching the shape
// the Go extractor emits. It is no longer load-bearing: the explainer now resolves a
// symbol's declaring module against the known module set rather than taking the first
// `declares` target, so a member edge arriving first can no longer be mistaken for a
// package. Verified by emitting this edge LAST and confirming the metrics are
// unchanged. The member edges are kept either way: they are what makes a type's own
// surface walkable without relying on the graph's synthesized has_method.
func attributeSymbolsToModules(all []facts.Fact) []facts.Fact {
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.File == "" {
			continue
		}
		dir := factpath.Dir(f.File)
		rels := make([]facts.Relation, 0, len(f.Relations)+1)
		rels = append(rels, facts.Relation{Kind: facts.RelDeclares, Target: dir})
		rels = append(rels, f.Relations...)
		f.Relations = rels
	}
	return all
}

// resolveRoutePathRefs dereferences route paths declared as a constant.
//
// `GoRoute(path: WorkspaceStartScreen.routeName)` is how a large Flutter app keeps a
// screen's path beside the screen, and it means the router file holds no literal at
// all — appflowy declares 30-odd routes this way and exactly one with a literal. The
// constant lives in another file, so this can only be done once every file has been
// walked.
//
// A reference that does not resolve takes its route WITH it. That is the deliberate
// half: the fact's Name is the route path, so an unresolved one would put a node named
// `WorkspaceStartScreen.routeName` into the graph — a path no app navigates to, which
// would then be matched against real routes by the cross-repo linker.
func resolveRoutePathRefs(all []facts.Fact, consts map[string]string) []facts.Fact {
	out := all[:0]
	for _, f := range all {
		ref := f.PropString(pathRefProp)
		if f.Kind != facts.KindRoute || ref == "" {
			out = append(out, f)
			continue
		}
		literal, ok := consts[ref]
		if !ok {
			// Try the bare member name: a route constant is frequently declared on a
			// mixin or a base the reference names differently.
			if _, member, cut := strings.Cut(ref, "."); cut {
				literal, ok = consts[member]
			}
		}
		if !ok || literal == "" {
			continue
		}
		f.Name = composePath(f.PropString(pathPrefixProp), literal)
		f.DelProp(pathRefProp)
		f.DelProp(pathPrefixProp)
		out = append(out, f)
	}
	return out
}

func seedRetrofitIO(all []facts.Fact) {
	type member struct{ file, name string }
	declared := make(map[member]bool)
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindRoute || f.PropString(facts.PropRole) != facts.RoleClient ||
			f.PropString(facts.PropSource) != facts.RouteSourceDartHTTPClient {
			continue
		}
		if h := f.PropString("handler"); h != "" {
			declared[member{f.File, h}] = true
		}
	}
	if len(declared) == 0 {
		return
	}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if abstract, _ := f.PropAny("abstract_member").(bool); !abstract {
			continue
		}
		name := f.Name[strings.LastIndexByte(f.Name, '.')+1:]
		if declared[member{f.File, name}] {
			f.SetProp("io_direct", true)
			f.SetProp("performs_io", true)
		}
	}
}

// computeDartPerformsIO propagates io_direct up the call graph into a transitive
// performs_io prop.
//
// The seed is a body that invokes an I/O API directly; the closure is what makes a
// per-iteration network call detectable when the I/O sits two wrapper layers down,
// which in a Flutter app it almost always does — a widget calls a repository which
// calls a data source which calls http. Without the closure the performance analyzer
// sees a loop calling `loadPage` and has no way to know that `loadPage` reaches the
// network.
//
// The fixpoint is monotone and therefore cycle-safe: a prop is only ever turned on, so
// a mutually recursive pair converges instead of oscillating.
func computeDartPerformsIO(all []facts.Fact) {
	seedRetrofitIO(all)
	for i := range all {
		if all[i].Kind == facts.KindSymbol && all[i].PropBool("io_direct") {
			all[i].SetProp("performs_io", true)
		}
	}
	idx := map[string]dartMemberEntry{}
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			idx[all[i].Name] = idx[all[i].Name].add(&all[i])
		}
	}

	performsIO := func(f *facts.Fact) bool {
		if f.Props == nil {
			return false
		}
		if v, _ := f.PropAny("io_direct").(bool); v {
			return true
		}
		v, _ := f.PropAny("performs_io").(bool)
		return v
	}

	for changed := true; changed; {
		changed = false
		for i := range all {
			f := &all[i]
			if f.Kind != facts.KindSymbol || performsIO(f) {
				continue
			}
			for _, r := range f.Relations {
				if r.Kind != facts.RelCalls {
					continue
				}
				target := idx[r.Target].readable()

				if target != nil && performsIO(target) {
					if f.Props == nil {
						f.Props = map[string]any{}
					}
					f.SetProp("performs_io", true)
					changed = true
					break
				}
			}
		}
	}
}

// Loop metrics use the same target as the call edge, so downstream analysis does
// not recover a different callee by matching only its method segment.
// Rewrite each original target once. Sequential substitutions both scan every
// metric repeatedly and can incorrectly remap a canonical name a second time.
func rewriteDartCallMetrics(f *facts.Fact, replacements map[string]string) {
	if len(replacements) == 0 {
		return
	}
	if paths, ok := f.Props["call_receivers"].(map[string][]string); ok {
		rewritten := make(map[string][]string, len(paths))
		for target, aliases := range paths {
			if replacement, ok := replacements[target]; ok {
				target = replacement
			}
			rewritten[target] = append(rewritten[target], aliases...)
		}
		for target, aliases := range rewritten {
			sort.Strings(aliases)
			rewritten[target] = slices.Compact(aliases)
		}
		f.Props["call_receivers"] = rewritten
	}
	for _, prop := range []string{"calls_in_loop", "calls_in_scaling_loop", "io_calls"} {
		if calls, ok := f.Props[prop].([]string); ok {
			for i, before := range calls {
				if after, ok := replacements[before]; ok {
					calls[i] = after
				}
			}
		}
	}
}

// Newly represented top-level getters must not make an existing function's
// name ambiguous. Use the getter's file namespace only for these collisions.
func disambiguateDartGetters(all []facts.Fact) {
	files := map[string]string{}
	collisions := map[string]bool{}
	for _, f := range all {
		if f.Kind != facts.KindSymbol {
			continue
		}
		if prior, ok := files[f.Name]; ok && prior != f.File {
			collisions[f.Name] = true
		} else {
			files[f.Name] = f.File
		}
	}
	for i := range all {
		f := &all[i]
		if collisions[f.Name] && f.PropString("symbol_kind") == facts.SymbolFunc && f.PropString("accessor") == "getter" {
			short := f.Name[strings.LastIndexByte(f.Name, '.')+1:]
			f.Name = strings.TrimSuffix(f.File, ".dart") + "." + short
		}
	}
}

// disambiguateConditionalFunctions gives a top-level function its file's namespace
// when its file is one alternative of a conditional import or export and another
// file of its directory declares the same name. Alternatives are distinct
// declarations the build picks between by platform, and they routinely sit beside
// the library that dispatches to them under the same name; one directory name
// would make them one node. Any other collision keeps the shared name.
func disambiguateConditionalFunctions(all []facts.Fact) {
	alternative := map[string]bool{}
	for i := range all {
		if all[i].Kind != facts.KindDependency || !all[i].PropBool("conditional_import") {
			continue
		}
		files, _ := all[i].Props["resolved_files"].([]string)
		for _, file := range files {
			alternative[file] = true
		}
	}
	if len(alternative) == 0 {
		return
	}
	files := map[string]map[string]bool{}
	for i := range all {
		if f := &all[i]; f.Kind == facts.KindSymbol {
			if files[f.Name] == nil {
				files[f.Name] = map[string]bool{}
			}
			files[f.Name][f.File] = true
		}
	}
	renamed := map[string]map[string]string{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || !alternative[f.File] || len(files[f.Name]) < 2 ||
			f.PropString("symbol_kind") != facts.SymbolFunc || f.PropString("accessor") == "getter" {
			continue
		}
		short := f.Name[strings.LastIndexByte(f.Name, '.')+1:]
		if f.Name != dartDirName(f.File)+short {
			continue
		}
		if renamed[f.File] == nil {
			renamed[f.File] = map[string]string{}
		}
		renamed[f.File][f.Name] = strings.TrimSuffix(f.File, ".dart") + "." + short
	}
	// The walker already bound names the file declares to the directory name; in
	// that file they mean its own declaration.
	for i := range all {
		f := &all[i]
		names := renamed[f.File]
		if names == nil {
			continue
		}
		rename := func(s string) string {
			lexical := strings.HasPrefix(s, "@lexical:")
			if to, ok := names[strings.TrimPrefix(s, "@lexical:")]; ok {
				if lexical {
					return "@lexical:" + to
				}
				return to
			}
			return s
		}
		if to, ok := names[f.Name]; ok && f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolFunc {
			f.Name = to
		}
		for j := range f.Relations {
			f.Relations[j].Target = rename(f.Relations[j].Target)
		}
		for _, prop := range []string{"calls_in_loop", "calls_in_scaling_loop", "io_calls"} {
			if calls, ok := f.Props[prop].([]string); ok {
				for k := range calls {
					calls[k] = rename(calls[k])
				}
			}
		}
		if paths, ok := f.Props["call_receivers"].(map[string][]string); ok {
			rewritten := make(map[string][]string, len(paths))
			for target, aliases := range paths {
				rewritten[rename(target)] = append(rewritten[rename(target)], aliases...)
			}
			f.Props["call_receivers"] = rewritten
		}
	}
}

// dartDirName is the `<dir>.` a top-level declaration of file is named under.
func dartDirName(file string) string {
	dir := factpath.Dir(file)
	if dir == "" || dir == "." {
		return ""
	}
	return dir + "."
}

// valueTarget resolves a name read, written or torn off outside a call.
// `p.name` spelled through an import prefix binds through the library's imports
// under that prefix alone, as a prefixed call does, and like a bare name never
// to a bundled SDK signature; `p.K.sm` and `K.sm` bind to a static member K
// itself declares, the class found through the prefix or as the library sees
// it. Anything else resolves as a call.
func (r *dartMemberResolver) valueTarget(spelled string, from *facts.Fact, constructed map[string]*facts.Fact) string {
	if qualified, ok := strings.CutPrefix(spelled, dartStaticValue); ok {
		class, member, _ := strings.Cut(qualified, ".")
		return r.staticMember(class, member, from)
	}
	if qualified, ok := strings.CutPrefix(spelled, dartPrefixedValue); ok {
		prefix, name, _ := strings.Cut(qualified, ".")
		if class, member, static := strings.Cut(name, "."); static {
			return r.staticMember(prefix+"."+class, member, from)
		}
		if r.importPrefix(prefix, from.File) {
			if fn := uniqueDartFact(r.importedFunctions(prefix, name, from.File)); fn != nil && !r.sdkHosts[r.libraryFile(fn.File)] {
				return fn.Name
			}
		}
		return ""
	}
	return r.call(spelled, from, false, true, constructed)
}

// staticMember is the static member a class of the repository the reading
// library sees by the spelling class declares itself: static members are not
// inherited, so K's own declaration or nothing.
func (r *dartMemberResolver) staticMember(class, member string, from *facts.Fact) string {
	if typ := r.typeNamed(class, from.File); typ != nil && !r.sdkHosts[r.libraryFile(typ.File)] {
		if entry := r.members[typ.Name+"."+member]; entry.fact != nil && entry.fact.PropBool("static") && r.sameDartLibrary(entry.fact, typ) {
			return entry.fact.Name
		}
	}
	return ""
}

// dartStaticSpelling reports a value spelled as a class's static member,
// `K.x` or `p.K.x`.
func dartStaticSpelling(spelled string) bool {
	if strings.HasPrefix(spelled, dartStaticValue) {
		return true
	}
	qualified, ok := strings.CutPrefix(spelled, dartPrefixedValue)
	return ok && strings.Count(qualified, ".") == 2
}

// importPrefix reports an `as` prefix of an import of file's library.
func (r *dartMemberResolver) importPrefix(prefix, file string) bool {
	for _, dep := range r.imports[r.libraryFile(file)] {
		if !dep.PropBool("reexport") && dep.PropString("import_prefix") == prefix {
			return true
		}
	}
	return false
}

// libraryValueVisible reports whether a bare name the walker could not bind
// reaches target, a top-level declaration found through the library's parts or
// imports. A top-level variable of the reading library hides any import, and a
// bundled SDK signature is no node of the graph.
func (r *dartMemberResolver) libraryValueVisible(name string, target, from *facts.Fact) bool {
	if r.sdkHosts[r.libraryFile(target.File)] {
		return false
	}
	return len(r.globalValues[dartGlobalValueKey{r.libraryFile(from.File), name}]) == 0
}

// dartHasSetter reports a member entry that holds a setter: alone, or paired
// with its getter (a pair is the only two-declaration entry that keeps a fact).
func dartHasSetter(e dartMemberEntry) bool {
	if e.fact == nil {
		return false
	}
	return e.fact.PropString("accessor") == "setter" || (e.count == 2 && e.fact.PropString("accessor") == "getter")
}

// setterWrite resolves a plain assignment to the setter it runs. "this.<name>"
// is the writing class's own accessor; a bare name is a top-level accessor of
// the library or an import, else a setter the writing class inherits. A field, or no
// setter, records nothing: assigning a field runs no code.
func (r *dartMemberResolver) setterWrite(spelled string, from *facts.Fact) string {
	name, own := strings.CutPrefix(spelled, "this.")
	if !own {
		// Top-level setters emit no symbol of their own, so a written top-level
		// getter name stands for its setter: a getter alone cannot be assigned.
		target := r.valueTarget(name, from, nil)
		if dartStaticSpelling(name) {
			// A static setter, alone or beside its getter; a static field runs nothing.
			if entry := r.members[target]; dartHasSetter(entry) {
				return entry.fact.Name
			}
			return ""
		}
		if entry := r.members[target]; entry.fact != nil && entry.fact.PropString("symbol_kind") == facts.SymbolFunc && entry.fact.PropString("accessor") != "" {
			if entry.fact.File == from.File || r.libraryValueVisible(name, entry.fact, from) {
				return entry.fact.Name
			}
			return ""
		}
		if strings.HasPrefix(name, dartPrefixedValue) || len(r.globalValues[dartGlobalValueKey{r.libraryFile(from.File), name}]) > 0 {
			return ""
		}
	}
	return r.setterMember(r.lexicalOwner(from), name, map[*facts.Fact]bool{})
}

// setterMember finds the setter a type or its mixins and superclass declare. The
// nearest declaration of the name decides: a field or method there hides any
// setter further up. A getter alone hides nothing, since getters and setters
// are separate members: an overriding getter leaves the inherited setter, or
// field, in force.
func (r *dartMemberResolver) setterMember(owner *facts.Fact, name string, seen map[*facts.Fact]bool) string {
	target, _ := r.setterIn(owner, name, seen)
	return target
}

// setterIn reports the setter found from owner up, and whether a declaration
// on the way decided the answer.
func (r *dartMemberResolver) setterIn(owner *facts.Fact, name string, seen map[*facts.Fact]bool) (string, bool) {
	if owner == nil || seen[owner] {
		return "", false
	}
	seen[owner] = true
	asked := len(seen) == 1
	if entry, ok := r.members[owner.Name+"."+name]; ok && (entry.fact == nil || r.sameDartLibrary(entry.fact, owner)) {
		if dartHasSetter(entry) {
			return entry.fact.Name, true
		}
		if entry.count != 1 || entry.fact.PropString("accessor") != "getter" {
			return "", true
		}
	} else if _, field := r.fieldValues[dartMemberKey{owner, name}]; field {
		return "", true
	}
	mixins, _ := owner.Props["mixin_types"].([]string)
	for i := len(mixins) - 1; i >= 0; i-- {
		if target, decided := r.setterIn(r.typeNamed(mixins[i], owner.File), name, seen); decided {
			return target, true
		}
	}
	if asked {
		for _, on := range r.mixinConstraints(owner) {
			if target, decided := r.setterIn(on, name, seen); decided {
				return target, true
			}
		}
	}
	return r.setterIn(r.typeNamed(owner.PropString("extends_type"), owner.File), name, seen)
}
