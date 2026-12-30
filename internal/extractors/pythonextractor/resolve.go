package pythonextractor

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// resolveImports rewrites, in place, each dependency fact's `imports` relation
// Target so it matches the slash-directory Name of the internal module it refers
// to, and sets Props["source"] = "internal" | "external" | "stdlib".
//
// The Python extractor emits raw dotted import paths as relation Targets
// ("airflow.models.dag"), but module facts are named by slash directory
// ("airflow-core/src/airflow/models"). Downstream consumers (the graph index,
// package metrics, and the explain hotspots) all match the Target against module
// Names, so without this pass Python imports never resolve to internal modules
// and coupling collapses to zero. This mirrors the Go extractor, which resolves
// imports to slash paths at extraction time by stripping the go.mod module path.
func resolveImports(allFacts []facts.Fact, modules map[string]bool, fileModules map[string]bool, layout *pyLayout) {
	idx := buildSuffixIndex(modules, layout)
	fileIdx := buildSuffixIndex(fileModules, layout)
	topPkgs := importableRoots(modules, layout)
	importFiles := newPyImportFiles(fileModules, layout)

	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency {
			continue
		}
		importerDir := fileDir(f.File)
		for j := range f.Relations {
			rel := &f.Relations[j]
			if rel.Kind != facts.RelImports {
				continue
			}

			raw := rel.Target
			source := "external"
			switch {
			case strings.HasPrefix(raw, "."):
				// Relative imports are intra-project by definition.
				if dir, ok := resolveRelative(raw, importerDir); ok && dir != "" && dir != importerDir {
					rel.Target = dir
				}
				source = "internal"
			default:
				dir, internal := resolveAbsolute(raw, idx, topPkgs, importerDir, fileIdx)
				switch {
				case internal:
					// A self-referential import stays first-party even when it
					// binds to no distinct module: the target is left dotted so no
					// self-edge is emitted, but calling it "external" would count
					// this repository's own code as a third-party dependency.
					if dir != "" {
						rel.Target = dir
					}
					source = "internal"
				case pyStdlib[firstSeg(raw)]:
					source = "stdlib"
				}
			}

			if f.Props == nil {
				f.Props = map[string]any{}
			}
			f.SetProp("source", source)
			if file := importFiles.resolve(raw, importerDir); file != "" {
				f.SetProp(facts.PropTargetFile, file)
				f.SetProp("source", "internal")
			}
		}
	}
}

// Resolving call targets rewrites, in place, the dotted call/instantiate targets that
// the walker emits for absolute imports (e.g. "airflow.models.dag.DAG") into the
// canonical slash symbol name ("airflow-core/src/airflow/models/dag.DAG"), and
// drops targets that resolve to stdlib/third-party code.
//
// Absolute intra-project imports are recorded by the walker as raw dotted paths so
// a call edge is emitted at all (relative imports already resolve at walk time).
// This pass — which needs the full file/module set, known only after every file is
// parsed — turns those dotted targets into exact symbol names where possible so the
// dead-code detector and the graph both see the reference. A target whose first
// segment names no internal directory (numpy, sqlalchemy) or a stdlib module is
// external: its edge is removed to avoid short-name collisions that would hide real
// dead code. Same-module and relative targets are already slash paths: only one that
// calls a method on a module-level name still has to be read through that name's type.
// resolveCallTargetsWith does it.

// pyKnown is what the production pass learned about the repository's names: its
// symbols, and the class attributes that have none (see classAttrIndex). The passes
// over test files and notebooks parse no production module, and resolve against it.
type pyKnown struct {
	symbols   map[string]bool
	attrOwner map[string]string
	classes   map[string]bool
	functions map[string]bool
	aliases   map[string]string // see pySymbolIndex.exported
}

// resolveCallTargetsWith resolves call targets as above. idx, when not nil, is the
// merged symbol index: the declared types of the repository's module-level names (see
// collectGlobalTypes),
// through which a call on an imported global resolves to a method of its type,
// and the return types of its functions and methods, through which a call on what
// one returned does (see factoryreturns.go).
//
// prior, when not nil, is the production pass's pyKnown, joined to what allFacts
// declare. It returns what this pass knew, for the passes after it.
func resolveCallTargetsWith(allFacts []facts.Fact, fileModules map[string]bool, layout *pyLayout, idx *pySymbolIndex, prior *pyKnown) *pyKnown {
	var globals map[string]string
	if idx != nil {
		globals = idx.globals
	}
	fileIdx := buildSuffixIndex(fileModules, layout)
	topPkgs := importableRoots(fileModules, layout)
	var aliases map[string]string
	switch {
	case idx != nil:
		aliases = idx.exported
	case prior != nil:
		aliases = prior.aliases
	}
	reexports := buildReexportIndex(allFacts, layout, aliases)

	// Every symbol name in the snapshot, so a class-qualified chain can only bind to
	// a name that really exists (see resolveDottedTarget step 3).
	symbols := make(map[string]bool)
	if prior != nil {
		maps.Copy(symbols, prior.symbols)
	}
	// The repository's classes, so a call through a class that inherits the member
	// can be told from a call on a module's attribute (see inheritedMemberTarget).
	classes := make(map[string]bool)
	if prior != nil {
		maps.Copy(classes, prior.classes)
	}
	// The repository's functions and methods, which a dispatch table's values must
	// all be (see resolveDispatchSites).
	functions := make(map[string]bool)
	if prior != nil {
		maps.Copy(functions, prior.functions)
	}
	for i := range allFacts {
		if allFacts[i].Kind == facts.KindSymbol {
			symbols[allFacts[i].Name] = true
			switch allFacts[i].PropString("symbol_kind") {
			case facts.SymbolClass:
				classes[allFacts[i].Name] = true
			case facts.SymbolFunc, facts.SymbolMethod:
				functions[allFacts[i].Name] = true
			}
		}
	}
	// A target `Cls.attr` naming an attribute the class body assigns links to the
	// class. members is symbols plus those names, so a class-qualified chain can bind
	// to them.
	attrOwner, members := classAttrIndex(allFacts, symbols, prior)
	// classOf is the class a calls or names target reads an attribute of, or the
	// target itself.
	classOf := func(kind, target string) string {
		if kind == facts.RelCalls || kind == facts.RelNames {
			if cls, ok := attrOwner[target]; ok {
				return cls
			}
		}
		return target
	}
	var returns *returnResolver
	if idx != nil {
		returns = &returnResolver{returns: idx.returns, symbols: symbols, classes: classes, fileIdx: fileIdx, topPkgs: topPkgs, reexports: reexports, globals: globals, fields: classFields(allFacts),
			bases: pyClassBases(allFacts, symbols, fileIdx, topPkgs, reexports)}
	}

	for i := range allFacts {
		f := &allFacts[i]
		switch f.Kind {
		case facts.KindSymbol, facts.KindFileRef, facts.KindTestRef:
		default:
			continue
		}
		if len(f.Relations) == 0 {
			continue
		}
		resolveMarkedRelations(f, returns, idx)
		importerDir := fileDir(f.File)
		// throughType resolves a method of a module-level name's declared type. ok is
		// false when it names nothing: a value read through the global
		// (`settings.DEBUG` as an argument) goes on as before.
		throughType := func(typed string) (target string, keep, ok bool) {
			if typed == "" {
				return "", false, false
			}
			if symbols[typed] {
				return typed, true, true // a type of the global's own module, already a symbol path
			}
			// A method the type inherits is named on the type, which the
			// inherited-calls binder looks up through its bases.
			li := strings.LastIndexByte(typed, '.')
			cls, method := typed[:li], typed[li+1:]
			if !classes[cls] {
				if c, k := resolveDottedTarget(cls, fileIdx, topPkgs, importerDir, reexports, symbols); k {
					cls = c
				}
			}
			if classes[cls] && returns.inherited(cls, method) != "" {
				return cls + "." + method, true, true
			}
			r, k := resolveDottedTarget(typed, fileIdx, topPkgs, importerDir, reexports, symbols)
			if !k {
				// The type is a library's: the call leaves the repository, as that
				// type's method.
				return typed, false, true
			}
			return r, true, symbols[r]
		}
		// resolve is resolveDottedTarget, and where that lands on no symbol, the
		// same for the target read as a method of a module-level name's declared
		// type: `pkg.security_manager.can_access` as `SecurityManager.can_access`.
		resolveTyped := func(target string) (string, bool) {
			resolved, keep := resolveDottedTarget(target, fileIdx, topPkgs, importerDir, reexports, members)
			if !keep {
				if local := besideImporter(target, importerDir, fileModules, symbols); local != "" {
					return local, true
				}
			}
			if !keep || symbols[resolved] || len(globals) == 0 {
				return resolved, keep
			}
			if typed, keep, ok := throughType(methodOfGlobal(target, globals, fileIdx, topPkgs, importerDir, reexports)); ok {
				return typed, keep
			}
			return resolved, keep
		}
		resolve := func(target string) (string, bool) {
			if !isDottedCallTarget(target) {
				// A relative import named the module already.
				if len(globals) == 0 || members[target] || symbols[reexports.follow(target, symbols)] {
					return target, true
				}
				if typed, keep, ok := throughType(methodOfPathGlobal(target, globals, reexports)); ok {
					return typed, keep
				}
				return target, true
			}
			resolved, keep := resolveTyped(target)
			if keep && resolved == target && !symbols[resolved] {
				if m := inheritedMemberTarget(target, fileIdx, topPkgs, importerDir, reexports, symbols, classes); m != "" {
					return m, true
				}
			}
			return resolved, keep
		}
		// The calls that leave the repository are classed before their edges are
		// dropped: this is the one place that knows a target is a library's and
		// not a like-named module of this repository. See ioprim.go.
		var lib pyLibraryCalls
		through := stringSliceProp(f.Props, propCallsThroughModule)
		f.DelProp(propCallsThroughModule)
		var outside []string
		out := f.Relations[:0]
		for _, rel := range f.Relations {
			var literal bool
			rel.Target, literal = strings.CutSuffix(rel.Target, pyLiteralMark)
			if target, written, ok := strings.Cut(rel.Target, pyConstructedMark); ok {
				rel.Target = written
				if isDottedCallTarget(target) {
					if resolved, keep := resolve(target); keep {
						target = resolved
					} else {
						outside = append(outside, outsideRef(rel.Kind, target, written)...)
						target = ""
					}
				}
				target = reexports.follow(target, symbols)
				// Without the production symbols (a test file's references) a module
				// path is as far as a class can be followed.
				if symbols[target] || idx == nil && strings.ContainsRune(target, '/') {
					rel.Target = target
				}
				out = append(out, rel)
				continue
			}
			if rel.Kind == facts.RelCalls && strings.ContainsRune(rel.Target, ':') {
				path := configuredPythonSymbol(rel.Target)
				if path == "" {
					continue
				}
				resolved, keep := resolveDottedTarget(path, fileIdx, topPkgs, importerDir, reexports, symbols)
				if !keep || !symbols[resolved] {
					continue // factory strings must name a declared symbol
				}
				rel.Target = resolved
			}
			if rel.Kind == facts.RelCalls && slices.Contains(through, rel.Target) &&
				!moduleMemberIsClass(rel.Target, classes, globals, fileIdx, topPkgs, importerDir, reexports) {
				continue
			}
			if (rel.Kind == facts.RelCalls || rel.Kind == facts.RelInstantiates || rel.Kind == facts.RelNames) && strings.IndexByte(rel.Target, '.') >= 0 {
				resolved, keep := resolve(rel.Target)
				if !keep {
					if rel.Kind == facts.RelCalls {
						lib.note(pyLibraryTarget(rel.Target, resolved), false)
					}
					kind := rel.Kind
					if literal {
						kind = facts.RelNames // a path in a string is no call
					}
					outside = append(outside, outsideRef(kind, rel.Target, "")...)
					continue // external/stdlib → drop the edge
				}
				// A library whose import root is also a directory of this
				// repository (`providers/google/…` beside `google.cloud`) reads as
				// internal, and its targets are kept dotted. One that named no
				// symbol here is still the library's member.
				if rel.Kind == facts.RelCalls && resolved == rel.Target && isDottedCallTarget(resolved) && !symbols[resolved] {
					lib.note(resolved, false)
				}
				rel.Target = resolved
			}
			if !literal && (rel.Kind == facts.RelCalls || rel.Kind == facts.RelInstantiates || rel.Kind == facts.RelNames) {
				followed := reexports.follow(rel.Target, symbols)
				if rel.Target = classOf(rel.Kind, followed); rel.Target != followed {
					// Reading `Model.column` is not constructing Model: a calls edge
					// would hand the class's I/O to every reader of a column.
					rel.Kind = facts.RelNames
					if slices.Contains(out, rel) {
						continue // a second attribute of the same class
					}
				}
			}
			out = append(out, rel)
		}
		f.Relations = out
		addOutsideRefs(f, outside)
		resolveDispatchSites(f, func(target string) string {
			if strings.IndexByte(target, '.') >= 0 {
				resolved, keep := resolve(target)
				if !keep {
					return ""
				}
				target = resolved
			}
			return reexports.follow(target, symbols)
		}, functions)

		// The in-loop lists repeat the call targets, and have to be resolved with
		// them. They were left in dotted form, so the performance analyzer, which
		// looks a callee up by its canonical name, found one only where the dotted
		// path and the file path happened to coincide: not under a source root
		// (`providers/amazon/src/airflow/…`), and not through a re-export. A target
		// of another distribution keeps its dotted form, which is how it is told
		// from one of this repository.
		// A call recorded as the source writes it (`conn.execute`) is dotted and is
		// no import path: resolving it would bind a local that shares a package's
		// name to that package.
		written := stringSliceProp(f.Props, propCallsAsWritten)
		f.DelProp(propCallsAsWritten)
		for _, key := range inLoopCallProps {
			list, ok := f.PropAny(key).([]string)
			if !ok {
				continue
			}
			for j, c := range list {
				if slices.Contains(written, c) {
					continue
				}
				if strings.IndexByte(c, '.') < 0 {
					list[j] = reexports.follow(c, symbols)
					continue
				}
				resolved, keep := resolve(c)
				if !keep {
					if t := pyLibraryTarget(c, resolved); t != c {
						list[j] = t
					}
					lib.note(list[j], true)
				} else if resolved != "" {
					list[j] = reexports.follow(resolved, symbols)
					if resolved == c && isDottedCallTarget(c) && !symbols[resolved] {
						lib.note(resolved, true) // see the relations loop
					}
				}
			}
		}
		if f.Kind == facts.KindSymbol {
			lib.mark(f)
		}
	}
	return &pyKnown{symbols: symbols, attrOwner: attrOwner, classes: classes, functions: functions, aliases: aliases}
}

// outsideRef is the facts.PropOutsideRefs entry of a reference that leaves the
// repository, none for the standard library and pytest. written is the name the relation keeps.
func outsideRef(kind, dotted, written string) []string {
	if top := firstSeg(dotted); !isDottedCallTarget(dotted) || pyStdlib[top] || top == "pytest" {
		return nil
	}
	entry := kind + " " + dotted
	if written != "" {
		entry += " " + written
	}
	return []string{entry}
}

// addOutsideRefs adds entries to a fact's facts.PropOutsideRefs, sorted.
func addOutsideRefs(f *facts.Fact, entries []string) {
	if len(entries) == 0 {
		return
	}
	entries = append(entries, f.PropStrings(facts.PropOutsideRefs)...)
	slices.Sort(entries)
	f.SetProp(facts.PropOutsideRefs, slices.Compact(entries))
}

// classAttrIndex reads the attributes classes assign in their bodies (propClassAttrs,
// removed here), each of which has no symbol: attrOwner maps `Cls.attr` to `Cls`, and
// members is symbols with those names added, or symbols itself when there are none.
func classAttrIndex(allFacts []facts.Fact, symbols map[string]bool, prior *pyKnown) (attrOwner map[string]string, members map[string]bool) {
	attrOwner = map[string]string{}
	if prior != nil {
		maps.Copy(attrOwner, prior.attrOwner)
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		for _, a := range stringSliceProp(f.Props, propClassAttrs) {
			if name := f.Name + "." + a; !symbols[name] {
				attrOwner[name] = f.Name
			}
		}
		f.DelProp(propClassAttrs)
	}
	if len(attrOwner) == 0 {
		return attrOwner, symbols
	}
	members = maps.Clone(symbols)
	for name := range attrOwner {
		members[name] = true
	}
	return attrOwner, members
}

// classFields maps each class symbol to what it declares its attributes hold
// (facts.PropFieldTypes), for the attribute steps of a marked receiver.
func classFields(allFacts []facts.Fact) map[string]pyFields {
	out := make(map[string]pyFields)
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if types := stringMapProp(f.Props, facts.PropFieldTypes); len(types) > 0 {
			out[f.Name] = pyFields{types: types, dir: fileDir(f.File)}
		}
	}
	return out
}

// methodOfGlobal reads a dotted target as a method call on a module-level name
// and returns it as a method of that name's declared type, or "" when the target
// does not go through one.
func methodOfGlobal(target string, globals map[string]string, fileIdx suffixIndex, topPkgs map[string]bool, importerDir string, reexports reexportIndex) string {
	mi := strings.LastIndexByte(target, '.')
	if mi <= 0 {
		return ""
	}
	holder, method := target[:mi], target[mi+1:]
	ni := strings.LastIndexByte(holder, '.')
	if ni <= 0 {
		return ""
	}
	prefix, name := holder[:ni], holder[ni+1:]
	// The holder's module is a file (`pkg/mod.py`) or a package, whose names are
	// those of its __init__.
	for _, module := range []string{prefix, prefix + ".__init__"} {
		if dir := resolveModuleExact(module, fileIdx, topPkgs, importerDir); dir != "" {
			if typ, ok := globals[dir+"."+name]; ok {
				return typ + "." + method
			}
		}
	}
	if mod := reexports.lookup(prefix, name, topPkgs, importerDir); mod != "" {
		if typ, ok := globals[mod+"."+name]; ok {
			return typ + "." + method
		}
	}
	return ""
}

// methodOfPathGlobal is methodOfGlobal for a target whose module is already a path,
// as a relative import leaves it (`app/svc/base.repo.get_one`).
func methodOfPathGlobal(target string, globals map[string]string, reexports reexportIndex) string {
	mi := strings.LastIndexByte(target, '.')
	if mi <= 0 {
		return ""
	}
	holder, method := target[:mi], target[mi+1:]
	ni := strings.LastIndexByte(holder, '.')
	if ni <= strings.LastIndexByte(holder, '/') {
		return "" // a module's own member: no name between the module and the method
	}
	module, name := holder[:ni], holder[ni+1:]
	for _, mod := range []string{module, module + "/__init__", reexports.byDir[module][name]} {
		if typ, ok := globals[mod+"."+name]; ok && mod != "" {
			return typ + "." + method
		}
	}
	return ""
}

// moduleMemberIsClass says, for a call `pkg.mod.Name.method` the walker bound through
// a module only because Name is capitalized, whether Name may be a class. A class the
// module defines or re-exports by name is, and a module-level name whose declared type
// gives the method its owner is kept for that type. Otherwise a CONSTANT_CASE name is a
// constant: the module's definitions cannot rule a class out, since a star import or a
// module __getattr__ supplies names no index here lists.
func moduleMemberIsClass(target string, classes map[string]bool, globals map[string]string, fileIdx suffixIndex, topPkgs map[string]bool, importerDir string, reexports reexportIndex) bool {
	holder := target[:max(strings.LastIndexByte(target, '.'), 0)]
	ni := strings.LastIndexByte(holder, '.')
	if ni <= 0 {
		return true
	}
	prefix, name := holder[:ni], holder[ni+1:]
	if !pyConstantName(name) || methodOfGlobal(target, globals, fileIdx, topPkgs, importerDir, reexports) != "" {
		return true
	}
	if mod := reexports.lookup(prefix, name, topPkgs, importerDir); mod != "" && classes[mod+"."+name] {
		return true
	}
	for _, module := range []string{prefix, prefix + ".__init__"} {
		if dir := resolveModuleExact(module, fileIdx, topPkgs, importerDir); dir != "" && classes[dir+"."+name] {
			return true
		}
	}
	return false
}

// pyLibraryTarget names a call that left the repository. resolveDottedTarget
// reports such a target as "" and the caller keeps what was written, unless the
// call went through a module-level name whose declared type is a library's: then
// it is that type's method.
func pyLibraryTarget(written, resolved string) string {
	if resolved != "" {
		return resolved
	}
	return written
}

// inLoopCallProps are the props that repeat a function's call targets.
var inLoopCallProps = []string{"calls_in_loop", "calls_in_scaling_loop", "calls_on_loop_element"}

func resolveImplementsTargets(allFacts []facts.Fact, fileModules map[string]bool, layout *pyLayout, aliases map[string]string) {
	fileIdx := buildSuffixIndex(fileModules, layout)
	topPkgs := importableRoots(fileModules, layout)
	reexports := buildReexportIndex(allFacts, layout, aliases)
	symbols := make(map[string]bool)
	byShortName := make(map[string][]string)
	importedByFile := make(map[string]map[string]string)
	for i := range allFacts {
		if allFacts[i].Kind == facts.KindDependency && allFacts[i].PropAny("from") == true {
			var module string
			for _, rel := range allFacts[i].Relations {
				if rel.Kind == facts.RelImports {
					module = rel.Target
					break
				}
			}
			if module != "" {
				if importedByFile[allFacts[i].File] == nil {
					importedByFile[allFacts[i].File] = make(map[string]string)
				}
				for local, imported := range stringMapProp(allFacts[i].Props, "bindings") {
					target := module + "." + imported
					if previous, exists := importedByFile[allFacts[i].File][local]; exists && previous != target {
						importedByFile[allFacts[i].File][local] = ""
					} else {
						importedByFile[allFacts[i].File][local] = target
					}
				}
			}
		}
		if allFacts[i].Kind != facts.KindSymbol {
			continue
		}
		name := allFacts[i].Name
		symbols[name] = true
		short := name
		if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
			short = name[dot+1:]
		}
		byShortName[short] = append(byShortName[short], name)
	}
	for i := range allFacts {
		if allFacts[i].Kind == facts.KindDependency && allFacts[i].Props != nil {
			allFacts[i].DelProp("bindings")
		}
	}

	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		// The declared base order is spelled as the relations are, so it is
		// rewritten alongside them.
		var written []string
		if _, ok := f.Prop(facts.PropBaseOrder); ok {
			written = make([]string, len(f.Relations))
			for j, r := range f.Relations {
				written[j] = r.Target
			}
		}
		for j := range f.Relations {
			rel := &f.Relations[j]
			if rel.Kind != facts.RelImplements {
				continue
			}
			if symbols[rel.Target] {
				continue
			}
			if strings.ContainsRune(rel.Target, '.') {
				resolved, keep := resolveDottedTarget(rel.Target, fileIdx, topPkgs, fileDir(f.File), reexports, symbols)
				if keep && symbols[resolved] {
					rel.Target = resolved
				} else if !keep {
					addOutsideRefs(f, outsideRef(rel.Kind, rel.Target, rel.Target))
				}
				continue
			}
			if imported := importedByFile[f.File][rel.Target]; imported != "" {
				// The composed name is "<import target>.<symbol>", and that import
				// target is a slash module path whenever resolveImports bound it to
				// one (every relative import, and now same-package absolute ones).
				// Such a name is already canonical — handing it to the DOTTED
				// resolver, which cannot read a slash path, drops the edge.
				if followed := reexports.follow(imported, symbols); symbols[followed] {
					rel.Target = followed
					continue
				}
				resolved, keep := resolveDottedTarget(imported, fileIdx, topPkgs, fileDir(f.File), reexports, symbols)
				if keep && symbols[resolved] {
					rel.Target = resolved
				} else if !keep {
					addOutsideRefs(f, outsideRef(rel.Kind, imported, rel.Target))
				}
				continue
			}
			candidates := byShortName[rel.Target]
			if len(candidates) == 1 {
				rel.Target = candidates[0]
			}
		}
		if written != nil {
			order := f.PropStrings(facts.PropBaseOrder)
			for j, r := range f.Relations {
				if k := slices.Index(order, written[j]); k >= 0 && r.Kind == facts.RelImplements {
					order[k] = r.Target
				}
			}
			f.SetProp(facts.PropBaseOrder, order)
		}
	}
}

// inheritedMemberTarget is the slash name of `pkg.mod.Cls.m` when Cls is a class of
// the repository that declares no m: `ChartDAO.find_by_id`, a classmethod ChartDAO
// inherits from BaseDAO. resolveDottedTarget confirms a class-qualified chain only
// against a declared symbol, so the target stayed dotted and named nothing; written
// as the class's member, the inherited-calls binder looks m up through the class's
// bases once the class tree is assembled. Only a single member after the class: a
// longer chain reads attributes this pass cannot type.
func inheritedMemberTarget(dotted string, fileIdx suffixIndex, topPkgs map[string]bool, importerDir string, reexports reexportIndex, symbols, classes map[string]bool) string {
	li := strings.LastIndexByte(dotted, '.')
	if li <= 0 || len(classes) == 0 {
		return ""
	}
	cls, keep := resolveDottedTarget(dotted[:li], fileIdx, topPkgs, importerDir, reexports, symbols)
	if !keep || !classes[cls] {
		return ""
	}
	return cls + dotted[li:]
}

// isDottedCallTarget reports whether a call target is an unresolved dotted path
// (e.g. "a.b.c") rather than an already-resolved slash symbol name
// ("dir/mod.sym") or a bare short name ("Foo").
func isDottedCallTarget(t string) bool {
	return strings.IndexByte(t, '.') >= 0 && strings.IndexByte(t, '/') < 0
}

// reexportIndex answers "package P re-exports name N — which module defines it?".
//
// It exists because a package is a DIRECTORY, and directories are not modules. For
// `from pkg.sub import thing` the call target is "pkg.sub.thing", whose module
// prefix "pkg.sub" matches no file: the module set holds "pkg/sub/__init__" and
// "pkg/sub/thing", never "pkg/sub". Absolute resolution therefore fails and the
// target stays a dotted string matching no node — a dangling edge. A real corpus
// had 674 such targets carrying 4,660 call edges, including every one of the 34
// router factories its API composition root wires up, leaving that file connected
// to nothing internal in the graph.
type reexportIndex struct {
	// byDir maps a package dir to each re-exported name's defining module.
	byDir map[string]map[string]string
	// byModule maps an ordinary module to each name it imports at module level,
	// as the imported definition's path ("pkg/turn.Turn"): the module's attribute
	// of that name, which another module can import from it.
	byModule map[string]map[string]string
	// dirs indexes those package dirs by dotted suffix, so a dotted module prefix
	// can be matched the same way resolveAbsolute matches module paths (import
	// paths are relative to a source root, so dots do not map 1:1 onto slashes).
	dirs suffixIndex
	// files are the module files ("pkg/mod" for pkg/mod.py), so a lookup can tell
	// a prefix that ends in a module of the package from one that does not.
	files map[string]bool
	// dirsOnDisk are the repository's directories (see pyLayout).
	dirsOnDisk map[string]bool
	// aliases maps a module's `Alias = Class` name ("pkg/mod.Alias") to the class as the
	// module knows it ("pkg/mod.Class", which follow takes to where it is declared).
	aliases map[string]string
}

// buildReexportIndex reads the re-export data the walker already emits on every
// __init__.py from-import: Props["reexports"] (the imported short names) plus the
// relation Target naming the module they come from. resolveImports has run by now,
// so that Target is already a slash module path — only internal, resolved ones are
// indexed, since an unresolved or external source cannot name an internal symbol.
//
// A name re-exported from two DIFFERENT modules in the same package is dropped
// rather than resolved arbitrarily: binding a call to the wrong definition would
// fabricate an edge, and a missing edge is the safer error (the same rule the
// dotted/bare-name paths follow).
//
// exported are the class aliases of the modules (pySymbolIndex.exported), nil for a
// caller that looks no class up.
func buildReexportIndex(allFacts []facts.Fact, layout *pyLayout, exported map[string]string) reexportIndex {
	byDir := map[string]map[string]string{}
	ambiguous := map[string]bool{}

	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency || !isInitFile(f.File) {
			continue
		}
		names := stringSliceProp(f.Props, "reexports")
		if len(names) == 0 {
			continue
		}
		var source string
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelImports {
				source = rel.Target
				break
			}
		}
		// Only a resolved internal module can define an internal symbol. An
		// unresolved dotted path or a third-party package is not usable here.
		if source == "" || !strings.ContainsRune(source, '/') {
			continue
		}
		dir := fileDir(f.File)
		if byDir[dir] == nil {
			byDir[dir] = map[string]string{}
		}
		for _, n := range names {
			if n == "" {
				continue
			}
			key := dir + "\x00" + n
			if prev, ok := byDir[dir][n]; ok && prev != source {
				ambiguous[key] = true
				continue
			}
			if !ambiguous[key] {
				byDir[dir][n] = source
			}
		}
	}
	for key := range ambiguous {
		dir, n, _ := strings.Cut(key, "\x00")
		delete(byDir[dir], n)
	}

	// `from .mod import *` hands on every public name mod defines. A name an
	// explicit import of the package binds keeps that binding, and one two star
	// sources both define is dropped, as above.
	addStarReexports(allFacts, byDir)

	// A package's __init__.py also DEFINES symbols, not only re-exports them, and
	// those were invisible here. `from pkg import helper` emits the call target
	// "pkg.helper", whose module prefix "pkg" names a directory rather than a
	// module, so absolute resolution fails exactly as it does for a re-export. The
	// difference is that the symbol lives in this file, so the defining module is
	// the __init__ module itself and the fact is already named
	// "pkg/__init__.helper".
	//
	// Registered after the re-export pass and unconditionally: a name a package
	// both defines and imports is shadowed by the local definition at runtime, so
	// the local one is the correct binding rather than an ambiguity to drop.
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || !isInitFile(f.File) {
			continue
		}
		module := strings.TrimSuffix(f.File, ".py")
		rest, ok := strings.CutPrefix(f.Name, module+".")
		if !ok || rest == "" {
			continue
		}
		// The call site looks up the FIRST dotted segment, so a method binds
		// through the class name that owns it.
		name := firstSeg(rest)
		dir := fileDir(f.File)
		if byDir[dir] == nil {
			byDir[dir] = map[string]string{}
		}
		byDir[dir][name] = module
	}

	aliases := make(map[string]string, len(exported))
	for alias, class := range exported {
		slash := strings.LastIndexByte(alias, '/')
		dot := slash + 1 + strings.IndexByte(alias[slash+1:], '.')
		module, name := alias[:dot], alias[dot+1:]
		aliases[alias] = module + "." + class
		if !isInitFile(module + ".py") {
			continue
		}
		// The package binds the alias, and may import the class it stands for.
		dir := fileDir(module)
		if from := byDir[dir][class]; from != "" {
			aliases[alias] = from + "." + class
		}
		if byDir[dir] == nil {
			byDir[dir] = map[string]string{}
		}
		byDir[dir][name] = module
	}

	dirs := make(map[string]bool, len(byDir))
	for d := range byDir {
		if len(byDir[d]) > 0 {
			dirs[d] = true
		}
	}
	r := reexportIndex{byDir: byDir, byModule: moduleImports(allFacts), dirs: buildSuffixIndex(dirs, layout), aliases: aliases}
	if layout != nil {
		r.files, r.dirsOnDisk = layout.modules, layout.dirs
	}
	return r
}

// addStarReexports adds to byDir the names each package's star imports hand on: the
// top-level names, not private ones, that the source module's symbols declare. A
// module's __all__ is not read: a name it leaves out is one no caller imports
// through the package.
func addStarReexports(allFacts []facts.Fact, byDir map[string]map[string]string) {
	stars := map[string][]string{} // package dir -> star source modules
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency || !isInitFile(f.File) || f.PropAny(propReexportsStar) != true {
			continue
		}
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelImports && strings.ContainsRune(rel.Target, '/') {
				dir := fileDir(f.File)
				stars[dir] = append(stars[dir], rel.Target)
				break
			}
		}
	}
	if len(stars) == 0 {
		return
	}
	sources := map[string]bool{}
	for _, mods := range stars {
		for _, m := range mods {
			sources[m] = true
		}
	}
	defined := map[string]map[string]bool{} // source module -> public top-level names
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		module := strings.TrimSuffix(f.File, ".py")
		if !sources[module] {
			continue
		}
		rest, ok := strings.CutPrefix(f.Name, module+".")
		if !ok || rest == "" {
			continue
		}
		name := firstSeg(rest)
		if strings.HasPrefix(name, "_") {
			continue
		}
		if defined[module] == nil {
			defined[module] = map[string]bool{}
		}
		defined[module][name] = true
	}
	for dir, mods := range stars {
		from := map[string]string{}
		ambiguous := map[string]bool{}
		for _, m := range mods {
			for name := range defined[m] {
				if prev, ok := from[name]; ok && prev != m {
					ambiguous[name] = true
				}
				from[name] = m
			}
		}
		for name, m := range from {
			if ambiguous[name] {
				continue
			}
			if _, explicit := byDir[dir][name]; explicit {
				continue
			}
			if byDir[dir] == nil {
				byDir[dir] = map[string]string{}
			}
			byDir[dir][name] = m
		}
	}
}

// moduleImports reads the module-level from-imports of every ordinary module. An
// import in a function or class body, or under `if TYPE_CHECKING:`, is no attribute
// of the module at runtime, and a name bound to two sources is dropped.
func moduleImports(allFacts []facts.Fact) map[string]map[string]string {
	out := map[string]map[string]string{}
	dropped := map[string]bool{}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindDependency || isInitFile(f.File) || f.PropAny("from") != true || f.PropAny("deferred") == true {
			continue
		}
		var source string
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelImports {
				source = rel.Target
				break
			}
		}
		if source == "" || !strings.ContainsRune(source, '/') {
			continue
		}
		module := strings.TrimSuffix(f.File, ".py")
		for local, imported := range stringMapProp(f.Props, "bindings") {
			key := module + "\x00" + local
			if dropped[key] {
				continue
			}
			target := source + "." + imported
			if prev, ok := out[module][local]; ok && prev != target {
				delete(out[module], local)
				dropped[key] = true
				continue
			}
			if out[module] == nil {
				out[module] = map[string]string{}
			}
			out[module][local] = target
		}
	}
	return out
}

// lookup resolves a dotted package prefix plus a symbol to the module that
// actually defines it, or "" when the package re-exports no such name.
func (r reexportIndex) lookup(modulePrefix, symbol string, topPkgs map[string]bool, importerDir string) string {
	if len(r.byDir) == 0 {
		return ""
	}
	// `from pkg import Name` in a module of pkg. resolveAbsolute gives an import of the
	// importer's own package no target, so as to draw no edge from it to itself.
	if slices.Contains(r.dirs.mods[modulePrefix], importerDir) {
		return r.byDir[importerDir][symbol]
	}
	// empty fileIdx: this index is keyed by package DIRECTORY, so the sibling-file
	// fallback has nothing to bind against here.
	dir, _ := resolveAbsolute(modulePrefix, r.dirs, topPkgs, importerDir, suffixIndex{})
	if dir == "" {
		return ""
	}
	// resolveAbsolute drops trailing segments it cannot place. A dropped tail that
	// is a module file of the package (`pkg.mod` for pkg/mod.py) reaches the name
	// the package re-exports from it; any other tail, a class (`pkg.mod.Cls`), a
	// variable or a subpackage, would read a member of it as the package's
	// like-named re-export.
	if !r.namesPackageModule(dir, modulePrefix) {
		return ""
	}
	return r.byDir[dir][symbol]
}

// namesPackageModule says whether a dotted prefix that resolveAbsolute placed at
// package dir names that package, or a module of it, with the segments it dropped:
// a module file, or one name that is neither a file, a directory, a class nor a name
// the package binds, which is a module it installs at runtime (a deprecation
// shim's).
func (r reexportIndex) namesPackageModule(dir, prefix string) bool {
	segs := strings.Split(prefix, ".")
	for end := len(segs); end >= 1; end-- {
		kept := strings.Join(segs[:end], "/")
		if dir != kept && !strings.HasSuffix(dir, "/"+kept) {
			continue
		}
		if end == len(segs) {
			return true
		}
		mod := dir + "/" + strings.Join(segs[end:], "/")
		if r.files[mod] {
			return true
		}
		return end == len(segs)-1 && !pyCapitalized(segs[end]) && !r.dirsOnDisk[mod] && r.byDir[dir][segs[end]] == ""
	}
	return false
}

// shadowsSubmodule reports whether module file mod (`pkg/User` for pkg/User.py) is,
// read as an attribute of its package, what the package's __init__ binds to that name
// instead: `from .User import User` rebinds the attribute once __init__ has run, so
// `pkg.User.id` is the class's attribute. Only a binding that lands on a symbol counts,
// so a package handing on the submodule itself leaves the module reading. The package
// is the file's own directory, never a dotted lookup, which may settle on an outer
// package that re-exports a like-named thing.
func (r reexportIndex) shadowsSubmodule(mod string, symbols map[string]bool) bool {
	i := strings.LastIndexByte(mod, '/')
	if i <= 0 || len(symbols) == 0 {
		return false
	}
	pkg, name := mod[:i], mod[i+1:]
	def := r.byDir[pkg][name]
	return def != "" && symbols[def+"."+name]
}

// follow takes a resolved target that names a member of a package directory
// ("pkg/sub.helper", which is what a relative import of a re-exported name gives)
// to the symbol the package re-exports, through any number of packages. A target
// that is a symbol, or that leads to none, is returned unchanged.
func (r reexportIndex) follow(target string, symbols map[string]bool) string {
	for at, hops := target, 0; hops < 8; hops++ {
		if symbols[at] {
			return at
		}
		slash := strings.LastIndexByte(at, '/')
		dot := strings.IndexByte(at[slash+1:], '.')
		if slash >= 0 && dot < 0 {
			// A submodule path (`from .models import Entry` beside models/Entry.py).
			// When the package re-exports a name like it, that name is the
			// package's attribute once its __init__ has run.
			dir, name := at[:slash], at[slash+1:]
			mod := r.byDir[dir][name]
			if mod == "" {
				return target
			}
			at = mod + "." + name
			continue
		}
		if slash < 0 || dot <= 0 {
			return target
		}
		dot += slash + 1
		name := firstSeg(at[dot+1:])
		if class := r.aliases[at[:dot+1+len(name)]]; class != "" {
			at = class + at[dot+1+len(name):]
			continue
		}
		if imported := r.byModule[at[:dot]][name]; imported != "" {
			at = imported + at[dot+1+len(name):]
			continue
		}
		mod := r.byDir[at[:dot]][name]
		if mod == "" || mod == at[:dot] {
			return target
		}
		at = mod + at[dot:]
	}
	return target
}

// aliased takes a target named through a module's class alias (`pkg/mod.Alias`, or a
// member of it) to the class, and returns any other target unchanged.
func (r reexportIndex) aliased(target string, symbols map[string]bool) string {
	if len(r.aliases) == 0 || symbols[target] {
		return target
	}
	slash := strings.LastIndexByte(target, '/')
	dot := strings.IndexByte(target[slash+1:], '.')
	if dot < 0 {
		return target
	}
	dot += slash + 1
	class := r.aliases[target[:dot+1+len(firstSeg(target[dot+1:]))]]
	if class == "" {
		return target
	}
	followed := class + target[dot+1+len(firstSeg(target[dot+1:])):]
	if followed = r.follow(followed, symbols); symbols[followed] {
		return followed
	}
	return target
}

// isInitFile reports whether a repo-relative path is a package __init__.py.
func isInitFile(f string) bool {
	return f == "__init__.py" || strings.HasSuffix(f, "/__init__.py")
}

// stringSliceProp reads a []string prop, tolerating the []any shape a fact takes
// on after a JSON round-trip.
func stringSliceProp(props map[string]any, key string) []string {
	switch v := props[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func stringMapProp(props map[string]any, key string) map[string]string {
	out := make(map[string]string)
	switch v := props[key].(type) {
	case map[string]string:
		for k, value := range v {
			out[k] = value
		}
	case map[string]any:
		for k, value := range v {
			if s, ok := value.(string); ok {
				out[k] = s
			}
		}
	}
	return out
}

// resolveDottedTarget maps a dotted call target ("a.b.c.sym") to a canonical slash
// symbol name when its module prefix resolves to an internal file or to a package
// that re-exports the symbol, keeps it dotted when the prefix is internal but
// neither of those, and reports keep=false when the prefix is stdlib/third-party
// (drop the edge).
//
// The three attempts are ordered cheapest-and-most-certain first, so adding the
// re-export step can only rescue targets that previously dangled — a target the
// module lookup already resolved never reaches it.
func resolveDottedTarget(dotted string, fileIdx suffixIndex, topPkgs map[string]bool, importerDir string, reexports reexportIndex, symbols map[string]bool) (string, bool) {
	li := strings.LastIndexByte(dotted, '.')
	if li <= 0 {
		return dotted, true
	}
	modulePrefix := dotted[:li]

	// Walk the module/symbol split point leftwards, longest module prefix first, so
	// the symbol part grows: "pkg.mod.Cls.method" is tried as (pkg.mod.Cls, method)
	// and then (pkg.mod, Cls.method). The walker qualifies symbols as
	// module.Class.method, so the second shape is the one that names a real symbol.
	//
	// The lookup is EXACT at each position. resolveAbsolute drops trailing segments
	// on failure, which is right for an import (a.b.c may name a symbol inside
	// package a.b) but wrong here: the segments it drops are the class the symbol
	// hangs off, so it silently turned "mod.Cls.method" into "mod.method" — not a
	// dangling target but a WRONG one, pointing at whatever else happens to bear
	// that name.
	//
	// A multi-segment symbol part is a weaker claim than a single one, so it must be
	// CONFIRMED against the snapshot's symbol names before being accepted; otherwise
	// a shorter prefix would mint a plausible-but-wrong edge, which is worse than
	// leaving the target dangling. symbols may be nil, which disables confirmation
	// and therefore the multi-segment shapes entirely.
	//
	// A module file whose package binds its name to something else (`from .User import
	// User` beside User.py) is read as that only when the module has no such symbol: an
	// import statement (`from pkg.User import UserCreate`) reaches the module through
	// sys.modules, an attribute read (`pkg.User.id`) gets what __init__ bound. Where the
	// re-exported reading confirms nothing either, the module reading stands.
	var shadowed string
	for cut := li; cut > 0; cut = strings.LastIndexByte(dotted[:cut], '.') {
		prefix, symbolPath := dotted[:cut], dotted[cut+1:]
		confirmed := strings.IndexByte(symbolPath, '.') < 0 // single segment: legacy shape

		if dir := resolveModuleExact(prefix, fileIdx, topPkgs, importerDir); dir != "" {
			cand := reexports.aliased(dir+"."+symbolPath, symbols)
			switch {
			case symbols[cand]:
				return cand, true
			case confirmed && shadowed == "" && reexports.shadowsSubmodule(dir, symbols):
				shadowed = cand
			case confirmed && shadowed == "":
				return cand, true
			}
		}
		// The prefix may name a PACKAGE whose __init__.py re-exports the symbol; bind
		// to the module that actually defines it.
		if mod := reexports.lookup(prefix, firstSeg(symbolPath), topPkgs, importerDir); mod != "" {
			if cand := reexports.aliased(mod+"."+symbolPath, symbols); confirmed || symbols[cand] {
				return cand, true
			}
		}
	}

	if shadowed != "" {
		return shadowed, true
	}
	// Internal, but nothing more precise is known: keep the dotted target so
	// downstream short-name matching still marks the symbol used. This carries no
	// graph edge — it only feeds the dead-code heuristic.
	seg0 := firstSeg(modulePrefix)
	if topPkgs[seg0] && !pyStdlib[seg0] && fileIdx.mayImport(modulePrefix, importerDir) {
		return dotted, true
	}
	return "", false
}

// suffixIndex maps a dotted-suffix key ("a.b.c", "b.c", "c") to the module dirs
// whose trailing path segments produce that key. Buckets are pre-sorted so the
// nearest source root (shortest physical path) is first.
type suffixIndex struct {
	mods   map[string][]string
	layout *pyLayout
}

// insidePackage reports whether dir or any directory above it is a package.
func (idx suffixIndex) insidePackage(dir string) bool {
	for d := dir; d != ""; {
		if idx.layout.isPackage(d) && idx.layout.sourceRoots[d] == nil {
			return true
		}
		i := strings.LastIndexByte(d, '/')
		if i < 0 {
			break
		}
		d = d[:i]
	}
	return false
}

// pyLayout is what the file list says about where imports start: the packages, and the
// projects that install separately. A nil one says nothing, and no rule that reads it
// fires.
type pyLayout struct {
	// packages are the directories containing an __init__.py. buildSuffixIndex uses
	// them to tell a genuine top-level package from a like-named directory nested
	// inside another package.
	packages map[string]bool
	// projects are the directories holding a file that makes them a distribution.
	projects map[string]bool
	// modules are the module files ("pkg/mod" for pkg/mod.py, "pkg/__init__").
	modules map[string]bool
	// dirs are the directories that hold a file, at any depth.
	dirs map[string]bool
	// sourceRoots are packages whose names imports start from all the same, with those
	// names (see findSourceRoots).
	sourceRoots map[string]map[string]bool
}

// pyProjectFiles make their directory a project that is installed as one unit.
var pyProjectFiles = map[string]bool{"pyproject.toml": true, "setup.py": true, "setup.cfg": true}

// readLayout reads the layout of a repository's files, not only its Python ones.
func readLayout(files []string) *pyLayout {
	l := &pyLayout{packages: make(map[string]bool), projects: make(map[string]bool), modules: make(map[string]bool), dirs: make(map[string]bool)}
	for _, f := range files {
		for d := fileDir(f); d != "." && d != "" && !l.dirs[d]; d = fileDir(d) {
			l.dirs[d] = true
		}
		if strings.HasSuffix(f, ".py") {
			l.modules[strings.TrimSuffix(f, ".py")] = true
		}
		dir := fileDir(f)
		if dir == "." {
			dir = ""
		}
		if isInitFile(f) {
			l.packages[dir] = true
		}
		if pyProjectFiles[f[strings.LastIndexByte(f, '/')+1:]] {
			l.projects[dir] = true
		}
	}
	return l
}

// ownUsePackages are top-level packages a repository keeps for itself. Many have one, and
// importing it elsewhere means that repository's own.
var ownUsePackages = map[string]bool{
	"test": true, "tests": true, "testing": true, "scripts": true, "script": true,
	"examples": true, "example": true, "docs": true, "doc": true, "tools": true, "benchmarks": true,
}

// installedPackage is the name other projects import the package at dir by, "" when it is
// inside another package or its project does not install it.
func (l *pyLayout) installedPackage(dir string) string {
	root, name := "", dir
	if i := strings.LastIndexByte(dir, '/'); i >= 0 {
		root, name = dir[:i], dir[i+1:]
	}
	if !l.packages[dir] || dir == "" || dir == "." || !l.startsImport(root, name) || ownUsePackages[name] {
		return ""
	}
	if !installRoots[strings.TrimPrefix(strings.TrimPrefix(root, l.projectOf(root)), "/")] {
		return ""
	}
	return name
}

func (l *pyLayout) isPackage(dir string) bool { return l != nil && l.packages[dir] }

// projectOf returns the innermost project holding dir, or "" when that is the
// repository itself.
func (l *pyLayout) projectOf(dir string) string {
	if l == nil || len(l.projects) == 0 {
		return ""
	}
	for d := dir; d != "" && d != "."; d = fileDir(d) {
		if l.projects[d] {
			return d
		}
	}
	return ""
}

// installRoots are the directories of a project its installed modules start from.
var installRoots = map[string]bool{"": true, "src": true, "lib": true, "python": true}

// reachable reports whether a file in importerDir can import mod by the dotted path
// that ends it. Code of another project is reached by what that project installs, and a
// bare module deep inside one is not: a plugin's `provider/acme.py` is
// `provider.acme` there, and `import acme` elsewhere is a library of that name.
//
// A package keeps its name wherever it lies, since a project says in its build
// configuration where its packages are.
func (l *pyLayout) reachable(mod, dotted, importerDir string) bool {
	rootLen := max(len(mod)-len(dotted)-1, 0)
	if l == nil || rootLen == 0 {
		return true
	}
	root := mod[:rootLen]
	project := l.projectOf(root)
	if project == "" || importerDir == project || strings.HasPrefix(importerDir, project+"/") {
		return true
	}
	if installRoots[strings.TrimPrefix(root[len(project):], "/")] {
		return true
	}
	return l.packages[root+"/"+firstSeg(dotted)]
}

// mayImport reports whether the top-level name of a dotted path can be this
// repository's for a file in importerDir. It is not when modules of that name exist
// and none is reachable, unless the path's first two names are a module that is.
func (idx suffixIndex) mayImport(dotted, importerDir string) bool {
	name := firstSeg(dotted)
	if len(idx.mods[name]) == 0 || idx.reaches(name, importerDir) {
		return true
	}
	second := firstSeg(strings.TrimPrefix(dotted[len(name):], "."))
	return second != "" && idx.reaches(name+"."+second, importerDir)
}

// reaches reports whether a file in importerDir can import a module of this path.
func (idx suffixIndex) reaches(dotted, importerDir string) bool {
	for _, mod := range idx.mods[dotted] {
		if idx.layout.reachable(mod, dotted, importerDir) {
			return true
		}
	}
	return false
}

// buildSuffixIndex indexes every module dir by its trailing-segment suffixes, so
// an import written relative to a source root ("airflow.models.dag") finds the
// module at "airflow-core/src/airflow/models/dag".
//
// A suffix is only registered where it is genuinely importable. Python's rule is
// that a directory is a top-level package only if its PARENT is not itself a
// package: "airflow-core/src/airflow" qualifies because "src" holds no
// __init__.py, but a nested "…/relational/sqlalchemy" does not, because
// "relational" is a package and so that directory is only reachable as
// relational.sqlalchemy.
//
// Registering every suffix unconditionally let an internal directory that merely
// SHARES A NAME with a third-party package capture its imports: a repo with
// "…/databases/relational/sqlalchemy" and "cognee/alembic" had plain
// `import sqlalchemy` resolve internally, marking those dependencies source:
// internal and keeping ~500 third-party call edges in the graph as if they were
// first-party.
//
// layout is the set of directories containing an __init__.py. When it is empty
// (a caller with no package information) the rule cannot fire and the index keeps
// its historical permissive shape, so this only ever tightens where there is
// evidence to tighten on.
func buildSuffixIndex(modules map[string]bool, layout *pyLayout) suffixIndex {
	idx := suffixIndex{mods: make(map[string][]string), layout: layout}
	for dir := range modules {
		if dir == "" || dir == "." {
			continue
		}
		segs := strings.Split(dir, "/")
		for i := range segs {
			// i == 0 is the full repo-relative path, always addressable. Beyond that,
			// the match starts at segs[i], so segs[:i] must not be a package.
			if i > 0 && !layout.startsImport(strings.Join(segs[:i], "/"), segs[i]) {
				continue
			}
			key := strings.Join(segs[i:], ".")
			idx.mods[key] = append(idx.mods[key], dir)
		}
	}
	// Pre-sort each bucket: shortest physical path first (nearest source root),
	// then lexicographic — deterministic regardless of map iteration order.
	for key, dirs := range idx.mods {
		sort.Slice(dirs, func(a, b int) bool {
			sa := strings.Count(dirs[a], "/")
			sb := strings.Count(dirs[b], "/")
			if sa != sb {
				return sa < sb
			}
			return dirs[a] < dirs[b]
		})
		idx.mods[key] = dirs
	}
	return idx
}

// importableRoots returns the segment names an absolute import may START with —
// the names reachable on sys.path rather than every directory name in the tree.
//
// It gates resolveAbsolute (an import whose first segment names no internal root
// cannot be internal) and resolveDottedTarget's keep-dotted branch. Both formerly
// used every path segment at any depth, which is why a nested
// "…/relational/sqlalchemy" made `sqlalchemy.Column` look internal even after
// suffix matching was tightened: the fix has to hold in both places or the edge is
// merely retained one step later.
//
// A segment qualifies under the same package-boundary rule buildSuffixIndex uses:
// it is at the repo root, or the path above it is not itself a package. With
// layout empty the rule cannot fire and every segment qualifies, preserving the
// historical permissive behaviour.
func importableRoots(modules map[string]bool, layout *pyLayout) map[string]bool {
	roots := make(map[string]bool)
	for dir := range modules {
		segs := strings.Split(dir, "/")
		for i, s := range segs {
			if s == "" || s == "." {
				continue
			}
			// Each position is judged on its own: "deeper" does not mean "still inside
			// a package". A directory without an __init__.py breaks the package chain
			// and starts a new source root, so a segment below a package can itself be
			// importable — a scripts directory nested in a package (no __init__.py)
			// puts its own siblings on sys.path, and `from corpus import read_source`
			// between two files there is a real internal import. Stopping the scan at
			// the first package parent instead classified all of them external, which
			// is how a whole analysis package read as dead. buildSuffixIndex applies
			// the identical rule per position; the two must agree.
			if i > 0 && !layout.startsImport(strings.Join(segs[:i], "/"), segs[i]) {
				continue
			}
			roots[s] = true
		}
	}
	return roots
}

// resolveModuleExact maps a dotted path to a module dir WITHOUT dropping trailing
// segments, the difference from resolveAbsolute that matters for a call target:
// shortening is correct for an import (a.b.c may name a symbol inside package a.b)
// but for a call it discards the class the symbol belongs to.
func resolveModuleExact(dotted string, idx suffixIndex, topPkgs map[string]bool, importerDir string) string {
	if dotted == "" {
		return ""
	}
	seg0 := firstSeg(dotted)
	if pyStdlib[seg0] || !topPkgs[seg0] {
		return ""
	}
	if mod := idx.enclosing(dotted, importerDir); mod != "" {
		return mod
	}
	for _, dir := range idx.mods[dotted] {
		if dir != importerDir && idx.layout.reachable(dir, dotted, importerDir) {
			return dir // pre-sorted: nearest source root wins
		}
	}
	return ""
}

// enclosing returns the module file a dotted path names under the innermost source
// root holding the importing file, or "" when no root holding it has that file.
//
// A script's own directory is the first entry of its sys.path, and an application's
// root holds the files that import from it. So where several roots have one module (a
// `_common.py` copied into each of several script directories), the importer means its
// own, whichever root sorts first.
//
// Only for an index of module files. A package may be spread over several roots
// (a `ns/__init__.py` in each), and then which root's is meant depends
// on the name taken from it. buildSuffixIndex leaves out a root that is itself a
// package; one nested anywhere inside a package (`llms/openai/` without an
// __init__.py) is no sys.path entry either, and `import openai` there is a library.
func (idx suffixIndex) enclosing(dotted, importerDir string) string {
	bucket := idx.mods[dotted]
	if len(bucket) < 2 {
		return "" // nothing to choose between
	}
	best, bestLen := "", -1
	for _, mod := range bucket {
		root := max(len(mod)-len(dotted)-1, 0) // without the separator
		if root <= bestLen || root > 0 && importerDir != mod[:root] && !strings.HasPrefix(importerDir, mod[:root+1]) {
			continue
		}
		if !idx.insidePackage(mod[:root]) {
			best, bestLen = mod, root
		}
	}
	return best
}

// resolveAbsolute maps a dotted absolute import ("airflow.models.dag") to the
// slash dir of the nearest matching internal module, or "" if none. importerDir
// is used only to skip a self-match. It tries the most specific dotted path
// first, then drops trailing segments (so "from a.b import c" — Target "a.b" —
// and "import a.b.c" both resolve to the package dir).
// It reports whether the import is internal at all, separately from the module it
// binds to: an import that names the importer's OWN package is first-party even
// when it yields no distinct target to point at. Collapsing the two — returning
// only a dir, and reading "" as "not internal" — is what made same-package
// absolute imports (`from app.db import x` inside app/) report as third-party
// dependencies.
//
// fileIdx, when not empty, is a suffix index over file modules ("app/db" for
// app/db.py). It is consulted only after the directory index yields nothing but a
// self-match, so directory resolution keeps its existing precedence everywhere it
// already works; the fallback exists because a dotted path whose last segment
// names a MODULE in the importer's own package has no directory to match.
func resolveAbsolute(dotted string, idx suffixIndex, topPkgs map[string]bool, importerDir string, fileIdx suffixIndex) (string, bool) {
	if dotted == "" {
		return "", false
	}
	segs := strings.Split(dotted, ".")
	if pyStdlib[segs[0]] {
		// A stdlib top-level name (e.g. "typing", "abc") is never an internal
		// import, even if some internal directory happens to share that name
		// (e.g. a tests/.../typing dir). Suffix-matching such names produces
		// phantom couplings, so classify as stdlib instead.
		return "", false
	}
	if !topPkgs[segs[0]] {
		return "", false // first segment is not an internal directory → not internal
	}
	for end := len(segs); end >= 1; end-- {
		cand := strings.Join(segs[:end], ".")
		// A Python import addresses a MODULE or a package, and `from a.b.c import X`
		// where a/b/c.py exists names the module — so bind to it rather than falling
		// through to the package directory that also matches, one segment shorter.
		// Resolving to the directory answers a coarser question than the import
		// asked, and disagrees with this extractor's own relative-import handling,
		// which has always produced file paths. (A module and a package of the same
		// name cannot coexist in one directory, so this competes with the directory
		// pass only across separate source roots, where the same nearest-root
		// ordering breaks the tie.)
		if f := fileIdx.enclosing(cand, importerDir); f != "" {
			return f, true
		}
		for _, f := range fileIdx.mods[cand] {
			if f != importerDir && fileIdx.layout.reachable(f, cand, importerDir) {
				return f, true
			}
		}
		self := false
		for _, dir := range idx.mods[cand] {
			if dir == importerDir {
				self = true
			} else if idx.layout.reachable(dir, cand, importerDir) {
				return dir, true // pre-sorted: nearest source root wins
			}
		}
		if !self {
			continue
		}
		// Only a self-match at this candidate: the import names the importer's own
		// package. Bind it to the sibling file module the dotted path names, which
		// is a distinct node (app/api.py -> app/db, not app/ -> app/). Failing
		// that, report internal with no target rather than emitting a self-edge.
		if f := resolveSelfFileModule(segs, fileIdx, importerDir); f != "" {
			return f, true
		}
		return "", true
	}
	return "", false
}

// resolveSelfFileModule binds a dotted path to a file module under the importer's
// own directory — the `from app.db import x` written inside app/ that names
// app/db.py. Only a match strictly below importerDir is accepted, so this can
// never reintroduce the self-edge the directory pass just declined to emit.
func resolveSelfFileModule(segs []string, fileIdx suffixIndex, importerDir string) string {
	if len(fileIdx.mods) == 0 {
		return ""
	}
	for end := len(segs); end >= 1; end-- {
		for _, f := range fileIdx.mods[strings.Join(segs[:end], ".")] {
			if f != importerDir && strings.HasPrefix(f, importerDir+"/") {
				return f
			}
		}
	}
	return ""
}

// resolveRelative maps a relative import (".", ".models", "..models.dag") to a
// slash dir, computed against importerDir. N leading dots means: start at the
// importer's dir, then go up (N-1) levels; the remaining dotted tail becomes
// slash segments. The returned dir need not be a known module — graph.go walks
// up to the nearest real ancestor.
func resolveRelative(raw, importerDir string) (string, bool) {
	n := countLeadingDots(raw)
	if n == 0 {
		return "", false
	}
	tail := strings.TrimLeft(raw, ".")
	base := importerDir
	if base == "" {
		base = "."
	}
	for i := 0; i < n-1; i++ {
		base = parentDir(base)
	}
	if tail != "" {
		tailSlash := strings.ReplaceAll(tail, ".", "/")
		if base == "." {
			base = tailSlash
		} else {
			base = base + "/" + tailSlash
		}
	}
	if base == "" {
		base = "."
	}
	return base, true
}

// --- small helpers (kept local; do not import explain's equivalents) ---

// fileDir returns the directory portion of a slash file path, or "." for a
// bare filename.
func fileDir(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return "."
}

// parentDir returns the parent of a slash dir path, clamped at ".".
func parentDir(p string) string {
	if p == "" || p == "." {
		return "."
	}
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return "."
}

// firstSeg returns the first dotted segment ("json.decoder" -> "json").
func firstSeg(dotted string) string {
	if i := strings.IndexByte(dotted, '.'); i >= 0 {
		return dotted[:i]
	}
	return dotted
}

// countLeadingDots counts the leading '.' characters of a relative import.
func countLeadingDots(s string) int {
	n := 0
	for n < len(s) && s[n] == '.' {
		n++
	}
	return n
}

// pyStdlib is the set of Python standard-library top-level module names. Used to
// split non-internal imports into "stdlib" vs "external" in the dependency
// breakdown (mirrors the Go extractor's stdlib classification).
var pyStdlib = map[string]bool{
	"__future__": true, "abc": true, "argparse": true, "array": true, "ast": true,
	"asyncio": true, "base64": true, "bisect": true, "builtins": true, "bz2": true,
	"calendar": true, "cgi": true, "cmath": true, "cmd": true, "codecs": true,
	"collections": true, "concurrent": true, "configparser": true, "contextlib": true,
	"contextvars": true, "copy": true, "copyreg": true, "csv": true, "ctypes": true,
	"dataclasses": true, "datetime": true, "decimal": true, "difflib": true, "dis": true,
	"doctest": true, "email": true, "encodings": true, "enum": true, "errno": true,
	"faulthandler": true, "fcntl": true, "filecmp": true, "fileinput": true, "fnmatch": true,
	"fractions": true, "ftplib": true, "functools": true, "gc": true, "getopt": true,
	"getpass": true, "gettext": true, "glob": true, "graphlib": true, "gzip": true,
	"hashlib": true, "heapq": true, "hmac": true, "html": true, "http": true,
	"imaplib": true, "importlib": true, "inspect": true, "io": true, "ipaddress": true,
	"itertools": true, "json": true, "keyword": true, "linecache": true, "locale": true,
	"logging": true, "lzma": true, "mailbox": true, "marshal": true, "math": true,
	"mimetypes": true, "mmap": true, "multiprocessing": true, "numbers": true, "operator": true,
	"os": true, "pathlib": true, "pdb": true, "pickle": true, "pickletools": true,
	"pkgutil": true, "platform": true, "plistlib": true, "posixpath": true, "pprint": true,
	"profile": true, "pstats": true, "pty": true, "pwd": true, "py_compile": true,
	"queue": true, "quopri": true, "random": true, "re": true, "reprlib": true,
	"resource": true, "runpy": true, "sched": true, "secrets": true, "select": true,
	"selectors": true, "shelve": true, "shlex": true, "shutil": true, "signal": true,
	"site": true, "smtplib": true, "socket": true, "socketserver": true, "sqlite3": true,
	"ssl": true, "stat": true, "statistics": true, "string": true, "stringprep": true,
	"struct": true, "subprocess": true, "symtable": true, "sys": true, "sysconfig": true,
	"tarfile": true, "tempfile": true, "termios": true, "textwrap": true, "threading": true,
	"time": true, "timeit": true, "tkinter": true, "token": true, "tokenize": true,
	"tomllib": true, "trace": true, "traceback": true, "tracemalloc": true, "tty": true,
	"types": true, "typing": true, "unicodedata": true, "unittest": true, "urllib": true,
	"uuid": true, "venv": true, "warnings": true, "wave": true, "weakref": true,
	"webbrowser": true, "xml": true, "xmlrpc": true, "zipapp": true, "zipfile": true,
	"zipimport": true, "zlib": true, "zoneinfo": true,
	// Completed against Python's own sys.stdlib_module_names. A stdlib module absent
	// from this set is classified as a third-party dependency, so it showed up in
	// dependency breakdowns and on import paths as if the project had taken on a
	// package it never depended on.
	"antigravity": true, "atexit": true, "bdb": true, "binascii": true, "cProfile": true,
	"code": true, "codeop": true, "colorsys": true, "compileall": true, "curses": true,
	"dbm": true, "ensurepip": true, "genericpath": true, "grp": true, "idlelib": true,
	"modulefinder": true, "msvcrt": true, "netrc": true, "nt": true, "ntpath": true,
	"nturl2path": true, "opcode": true, "optparse": true, "poplib": true, "posix": true,
	"pyclbr": true, "pydoc": true, "pydoc_data": true, "pyexpat": true, "readline": true,
	"rlcompleter": true, "sre_compile": true, "sre_constants": true, "sre_parse": true, "syslog": true,
	"tabnanny": true, "this": true, "turtle": true, "turtledemo": true, "winreg": true,
	"winsound": true, "wsgiref": true,
}

// besideImporter resolves a dotted target read as a library's to a module next to
// the importing file, or next to one of the directories above it. A script puts its
// own directory on sys.path, so `from reports import scoring` in a file run from
// src/ imports src/reports/scoring.py, whether or not src/ is itself a package (in
// which case importableRoots does not count reports as a root). Only a target naming
// a symbol of such a module counts: a library of the same name as a local directory
// keeps its calls.
func besideImporter(dotted, importerDir string, fileModules, symbols map[string]bool) string {
	// The importer's directory, each directory above it, and the repository root.
	var dirs []string
	for d := importerDir; d != "" && d != "."; d = fileDir(d) {
		dirs = append(dirs, d)
		if !strings.Contains(d, "/") {
			break
		}
	}
	dirs = append(dirs, ".")
	for _, dir := range dirs {
		for cut := strings.LastIndexByte(dotted, '.'); cut > 0; cut = strings.LastIndexByte(dotted[:cut], '.') {
			mod := strings.ReplaceAll(dotted[:cut], ".", "/")
			if dir != "." {
				mod = dir + "/" + mod
			}
			if !fileModules[mod] {
				continue
			}
			if cand := mod + "." + dotted[cut+1:]; symbols[cand] {
				return cand
			}
		}
	}
	return ""
}
