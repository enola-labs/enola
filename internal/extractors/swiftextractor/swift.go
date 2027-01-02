package swiftextractor

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/extractors/detectnames"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/linescan"
	"github.com/enola-labs/enola/internal/parallel"
)

// SwiftExtractor extracts architectural facts from Swift source code using
// tree-sitter AST parsing (see swift_ast.go for the walker implementation).
type SwiftExtractor struct{}

// New creates a new SwiftExtractor.
func New() *SwiftExtractor {
	return &SwiftExtractor{}
}

func (e *SwiftExtractor) Name() string {
	return "swift"
}

// Detect returns true if the repository looks like a Swift or iOS project.
func (e *SwiftExtractor) Detect(repoPath string) (bool, error) {
	return e.DetectFiles(repoPath, detectnames.Walk(repoPath))
}

// DetectFiles implements plugin.FileListDetector.
//
// The rule this replaces was a root Package.swift or an .xcodeproj within two
// directory levels. On a Flutter monorepo neither exists near the root:
// flutterfire's projects are at packages/<pkg>/<pkg>/example/ios/Runner.xcodeproj,
// so all 147 of its Swift files were unindexed, and 482 of flutter-packages'. This
// was the single largest miss on that corpus, and it is one the depth-limited
// detectors' story did not cover — root-anchoring is the same bug wearing different
// clothes.
func (e *SwiftExtractor) DetectFiles(_ string, files []string) (bool, error) {
	for _, rel := range files {
		if detectnames.HasAnySegment(rel, "Pods", "Carthage", ".build", "DerivedData") {
			continue
		}
		name := detectnames.Base(rel)
		if name == "Package.swift" || strings.HasSuffix(name, ".swift") {
			return true, nil
		}
		// An Xcode project is a DIRECTORY, so it reaches the name set only through the
		// files inside it; match on the segment rather than the leaf.
		for _, seg := range strings.Split(rel, "/") {
			if matchesXcodeProject(seg) {
				return true, nil
			}
		}
	}
	return false, nil
}

// Extract parses Swift files with tree-sitter and emits architectural facts.
//
// It uses a two-pass approach:
//   - Pass 1: walk each file's AST (extractFileAST) to emit declaration, import,
//     iOS-classification and call-graph facts, while building a type→module index.
//   - A canonicalisation step rewrites bare call/instantiate/inject/depends_on
//     edge targets to canonical "<dir>.<Type>" fact names using that index, so
//     the graph's reverse traversal (impact_analysis) finds Swift dependents.
//   - Pass 2: scan type references to discover cross-module import dependencies.
func (e *SwiftExtractor) Extract(ctx context.Context, repoPath string, files []string) ([]facts.Fact, error) {
	var allFacts []facts.Fact

	modules := make(map[string]bool)
	index := newSwiftIndexes()           // simple-name lookups, see scope.go
	dirToFile := make(map[string]string) // module identity -> a representative source file
	var swiftFiles []string
	var manifestFiles []string // Package.swift manifests, parsed after the walk

	// Pass 1: AST extraction + type index. Package.swift manifests are deferred so
	// that dirToFile is fully populated before the manifest parser resolves each
	// target's representative source file.
	for _, relFile := range files {
		if !isSwiftFile(relFile) {
			continue
		}
		if filepath.Base(relFile) == "Package.swift" {
			manifestFiles = append(manifestFiles, relFile)
			continue
		}
		swiftFiles = append(swiftFiles, relFile)
	}

	// Resolve modules at the target level. Parse the XcodeGen project.yml and the
	// SPM manifest target roots up-front, then build a resolver mapping each file
	// to its owning target module. Both signals are additive: when neither covers
	// a file, moduleForFile falls back to the file's leaf directory, preserving
	// behaviour for loose Swift projects.
	xp, xerr := parseXcodeGenProject(repoPath, projectManifestName)
	if xerr != nil {
		clilog.Warnf("[swift-extractor] project.yml parse error: %v", xerr)
	}
	fromPBXProj := false
	if xp == nil {
		// No XcodeGen spec: the targets of the Xcode projects themselves (pbxproj.go).
		xp = parseXcodeProjects(repoPath)
		fromPBXProj = xp != nil
	}
	spmRoots := map[string]string{}
	for _, relFile := range manifestFiles {
		src, err := os.ReadFile(filepath.Join(repoPath, relFile))
		if err != nil {
			continue
		}
		for name, dir := range manifestTargetRoots(src, relFile) {
			spmRoots[name] = dir
		}
	}
	// An app is known by an Info.plist or asset catalog on disk, or by the application
	// target its project declares: an app whose Info.plist is generated has neither
	// file until it gets an asset catalog.
	isiOS := detectiOSProject(repoPath) || xp.declaresApp()
	if fromPBXProj {
		dropSPMTargets(xp, spmRoots)
	}
	resolver := buildModuleResolver(xp, spmRoots)
	// One read of every Swift source, for what the per-file walk needs from the whole
	// repository: the modules sources import (which folders are targets, by layout)
	// and the request base types.
	pre := prescanSwift(repoPath, swiftFiles)
	declaredTargets := make(map[string]bool, len(resolver.identities))
	for id := range resolver.identities {
		declaredTargets[id] = true
	}
	layoutTargets := conventionTargets(files, pre.imported)
	resolver.addConventionTargets(layoutTargets)
	moduleForFile := func(relFile string) string {
		if id, ok := resolver.moduleFor(relFile); ok {
			return id
		}
		return factpath.Dir(relFile)
	}

	// The repo-wide default urlPrefixComponent (e.g. "v2") that endpoint types
	// inherit when they declare no prefix of their own. The protocol requirement is
	// the evidence, so it applies wherever it is declared: an app with no Info.plist
	// or asset catalog on disk, or a networking package, as much as an iOS target.
	defaultURLPrefix := pre.defaultURLPrefix

	// Request base classes gate their pass: without a type whose initializer takes an
	// `endpoint:` path and a defaulted `method:`, no file emits a request through one.
	requestBases := pre.requestBases

	// extractFileAST/extractURLSessionFacts are pure; parse the source files in
	// parallel. The indices below are rebuilt by iterating the per-file results in
	// file order, so modules, dirToFile and typeIndex match a serial run exactly.
	// moduleForFile is pure and order-independent, so the identity a file resolves
	// to is the same in the parallel walk and the serial fold below.
	var silgen silgenAliases
	perFileFacts := parallel.MapFiles(ctx, swiftFiles, func(relFile string) []facts.Fact {
		src, err := os.ReadFile(filepath.Join(repoPath, relFile))
		if err != nil {
			clilog.Warnf("[swift-extractor] error reading %s: %v", relFile, err)
			return nil
		}
		dir := moduleForFile(relFile)
		silgen.note(relFile, dir, src)
		clients := append(extractURLSessionFactsWithDir(src, relFile, dir), extractEndpointFacts(src, relFile, dir, defaultURLPrefix)...)
		clients = append(clients, routeBaseFacts(string(src), relFile, dir, requestBases)...)
		applyEndpointAnnotations(src, clients)
		return extractFileWithClients(src, relFile, isiOS, dir, clients)
	})

	dropModuleHeads(perFileFacts, moduleForFile)
	for i, fileFacts := range perFileFacts {
		relFile := swiftFiles[i]
		allFacts = append(allFacts, fileFacts...)

		dir := moduleForFile(relFile)
		modules[dir] = true
		if _, ok := dirToFile[dir]; !ok {
			dirToFile[dir] = relFile
		}

		// Index declared types so edge targets and cross-module references resolve,
		// and methods and functions so member calls bind.
		index.add(relFile, dir, fileFacts)
	}
	allFacts = dropRequirementsWithDefaults(allFacts)

	// Some endpoint idioms supply part of the request (verb, or the path itself) at
	// each instantiation site, so the per-file walk cannot resolve them. Index them
	// repo-wide and read the missing init arguments from every call site. Only in an
	// app (isiOS), where the request wrappers and stored-method types live.
	if isiOS {
		allFacts = append(allFacts,
			extractCallSiteEndpointFacts(repoPath, files, defaultURLPrefix, moduleForFile)...)
	}

	// Parse Package.swift manifests: emit SPM target module facts + the inter-target
	// dependency graph, and (by rerouting) keep the manifest's own `let package`
	// binding and `import PackageDescription` out of the symbol/dependency facts.
	manifestModules := make(map[string]bool)
	cTargets := cFamilyTargets(repoPath, spmRoots, dirToFile)
	for _, relFile := range manifestFiles {
		absFile := filepath.Join(repoPath, relFile)
		src, err := os.ReadFile(absFile)
		if err != nil {
			clilog.Warnf("[swift-extractor] error reading %s: %v", relFile, err)
			continue
		}
		mf := parsePackageManifest(src, relFile, dirToFile, cTargets)
		allFacts = append(allFacts, mf...)
		for _, f := range mf {
			if f.Kind == facts.KindModule {
				manifestModules[f.Name] = true
			}
		}
	}

	// Canonicalise bare edge targets to "<dir>.<Type>" so reverse traversal
	// (impact_analysis) connects dependents to their targets.
	vis := newSwiftTypeVisibility(allFacts, resolver.targetIdentity, moduleForFile)
	named := newSwiftNamedTypes(allFacts, moduleForFile)
	canonicalizeTargets(allFacts, index, vis, named)
	resolveInitCalls(allFacts)
	nameAssociatedTypeWitnesses(allFacts, vis, named)
	markSynthesizedCodingKeys(allFacts)
	unmarkExtendedDataHolders(allFacts)

	// Bind the walker's tentative bare-short-name member-call edges to concrete
	// project methods (or drop stdlib/framework calls). Runs after
	// canonicalizeTargets so type-target rewrites are already settled.
	allFacts = resolveRootedCalls(allFacts, index, pre)
	hier := &swiftHierarchies{facts: allFacts}
	resolveTypedCalls(allFacts, hier, index, pre.declared)
	resolveImplicitCalls(allFacts, index)
	resolveMethodCalls(allFacts, index)
	resolveFreeFunctionCalls(allFacts, index, vis)
	fixCallShapes(allFacts, index, vis)

	// Resolve dangling inherited-method calls (a subclass calling a base-class or
	// protocol-extension method) to the declaring ancestor's method fact, so class /
	// protocol hierarchies are traversable. Runs before computePerformsIO so its
	// closure follows the newly-resolved inheritance edges.
	resolveInheritedCalls(allFacts, &swiftHierarchies{facts: allFacts})
	resolveSuperCalls(allFacts, func(f *facts.Fact, typ string) string {
		return declaredType(f, typ, index, vis, named)
	})

	// Functions and methods handed over by name (funcvalues.go). Runs after every
	// call is bound, so a value that is also called here adds nothing.
	allFacts = resolveValueRefs(allFacts, index, &swiftHierarchies{facts: allFacts})
	markConditionalCalls(allFacts)
	markStaticFactoryCalls(allFacts)
	// What the compiler and the linker enter (compilerentry.go).
	bindSilgenCalls(allFacts, &silgen)
	markResultBuilderMethods(allFacts)

	// Classes an Info.plist, storyboard or nib names are entered by the runtime
	// (resourceroots.go).
	markResourceClasses(allFacts, resourceClassNames(repoPath, files))

	recordMetalFunctions(ctx, repoPath, files, swiftFiles, allFacts)

	// Propagate the walk-time io_direct flag up the call graph into a transitive
	// performs_io prop, so callers of I/O methods are discoverable even when the
	// call chain runs through ambiguous (kept-bare) member-call edges.
	computePerformsIO(allFacts, index.all.methods, index.all.funcs)

	// Emit XcodeGen target module facts + declared inter-target dependency edges.
	if fromPBXProj {
		dropUnindexedTestTargets(xp, resolver, dirToFile)
	}
	allFacts = append(allFacts, emitXcodeGenFacts(resolver, xp, spmRoots, dirToFile)...)
	allFacts = append(allFacts, conventionTargetFacts(layoutTargets, declaredTargets)...)

	// Emit module facts for leaf directories not already described by an SPM target
	// or a WHOLE XcodeGen target identity (files that fell back to leaf-directory
	// grouping, plus the per-directory packages of subdivided app targets). A
	// subdivided target's own root identity is deliberately NOT suppressed: files
	// sitting directly at the target root form a real per-directory package.
	for dir := range modules {
		if manifestModules[dir] || (resolver.identities[dir] && !resolver.subdivided[dir]) {
			continue
		}
		allFacts = append(allFacts, facts.Fact{
			Kind: facts.KindModule,
			Name: dir,
			File: dir,
			Props: map[string]any{
				"language":    "swift",
				"module_role": swiftLeafRole(dir),
			},
		})
	}

	// Pass 2: resolve type references to discover cross-module dependencies.
	// Seed the seen-set with the declared (manifest/XcodeGen) edges so a used edge
	// that is also declared isn't emitted twice (which would double coupling
	// counts). Declared-dependency facts anchor File inside the source module dir,
	// so slashDir(File) recovers the source identity.
	type edge struct{ from, to string }
	seenEdges := make(map[edge]bool)
	for _, f := range allFacts {
		if f.Kind != facts.KindDependency {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelImports {
				seenEdges[edge{slashDir(f.File), r.Target}] = true
			}
		}
	}

	namedModules := namedTypeModules(allFacts, moduleForFile)
	for _, relFile := range swiftFiles {
		select {
		case <-ctx.Done():
			return allFacts, ctx.Err()
		default:
		}

		// When the file belongs to a resolved SPM/XcodeGen target, its module-level
		// dependencies are already captured completely and unambiguously by its
		// `import X` statements (resolveImports) plus the declared target graph
		// (emitXcodeGenFacts) — Swift requires an explicit import to use another
		// module's type, so those edges are a superset of every real cross-module
		// use. The type-reference inference below adds nothing correct there and,
		// because it resolves bare short names through a collision-prone index, is
		// the sole source of impossible back-edges (e.g. a Foundation-level target
		// "importing" a feature target) that SPM's acyclic-target guarantee forbids.
		// Skip it for WHOLE target-resolved files (framework/SPM/test); keep it for
		// loose Swift projects AND for the per-directory packages of a SUBDIVIDED app
		// target — within one Swift module nothing is imported, so type references are
		// the only source of the directory→directory coupling those sub-packages need.
		// (Intra-app cycles are legitimate, so the acyclic-graph concern above, which
		// motivated the skip across SPM targets, does not apply here; the typeAmbiguous
		// guard still drops collision-prone bare names.)
		if _, resolved := resolver.moduleFor(relFile); resolved && !resolver.subdividesFile(relFile) {
			continue
		}

		sourceModule := moduleForFile(relFile)
		absFile := filepath.Join(repoPath, relFile)
		refs := extractTypeReferences(absFile)
		ix := index.forFile(relFile)

		var targets []string
		for _, typeName := range refs {
			// An ambiguous short name (defined in >1 module) cannot be resolved to a
			// single owning module by name alone; emitting an edge to the arbitrary
			// index winner fabricates a false dependency. Skip it — the real edge, if
			// any, is still recovered from the file's import statements.
			if ix.ambiguous[typeName] {
				continue
			}
			if targetModule, ok := ix.types[typeName]; ok {
				targets = append(targets, targetModule)
			}
		}
		// The types the file's declarations name, bound as Swift looks them up
		// (typeuses.go): `Store.shared.load()` and `Theme.accent` as well as the
		// annotations the scan above reads.
		targets = append(targets, namedModules[relFile]...)
		for _, targetModule := range targets {
			if targetModule == sourceModule {
				continue
			}
			e := edge{sourceModule, targetModule}
			if seenEdges[e] {
				continue
			}
			seenEdges[e] = true

			// The edge is told by the file that makes the reference, so its evidence
			// names a file that uses the type. slashDir(File) must still be the source
			// module, so a file in a subdirectory of it falls back to the anchor.
			file := relFile
			if slashDir(file) != sourceModule {
				file = moduleAnchorFile(sourceModule, dirToFile)
			}
			allFacts = append(allFacts, facts.Fact{
				Kind: facts.KindDependency,
				Name: sourceModule + " -> " + targetModule,
				File: file,
				Props: map[string]any{
					"language": "swift",
					"internal": true,
				},
				Relations: []facts.Relation{
					{Kind: facts.RelImports, Target: targetModule},
				},
			})
		}
	}

	// Resolve bare `import X` targets to SPM/XcodeGen target module dirs and
	// classify stdlib/external, now that all module facts exist.
	resolveImports(allFacts, spmRoots)
	allFacts = mergeDeclaredImports(allFacts)

	// Members of constrained extensions take their file-qualified names, now that
	// every edge to them is bound (constrainedext.go).
	fileQualifyConstrainedMembers(allFacts)
	canonicalizeConformances(allFacts, index, vis, named)

	return allFacts, nil
}

// namedTypeModules returns, per file, the modules of the repository's types its
// facts name, in the order the facts name them.
func namedTypeModules(allFacts []facts.Fact, moduleForFile func(string) string) map[string][]string {
	typeModule := map[string]string{}
	for _, f := range allFacts {
		if f.Kind != facts.KindSymbol || f.PropString("language") != "swift" {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolStruct, facts.SymbolEnum, facts.SymbolInterface, facts.SymbolType:
			typeModule[f.Name] = moduleForFile(f.File)
		}
	}
	out := map[string][]string{}
	for _, f := range allFacts {
		if f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind != facts.RelNames {
				continue
			}
			if m, ok := typeModule[r.Target]; ok && !slices.Contains(out[f.File], m) {
				out[f.File] = append(out[f.File], m)
			}
		}
	}
	return out
}

// canonicalizeTargets rewrites bare simple-name targets of call-graph relations
// to their canonical "<dir>.<Type>" fact names using the type index the referring
// file sees (production files see production declarations only). Targets that
// already contain "." (resolved methods/functions) or that name an unknown
// (external) type are left unchanged.
func canonicalizeTargets(allFacts []facts.Fact, index *swiftIndexes, vis *swiftTypeVisibility, named *swiftNamedTypes) {
	for i := range allFacts {
		if len(allFacts[i].Relations) == 0 {
			continue
		}
		typeDirs := index.forFile(allFacts[i].File).typeDirs
		rels := allFacts[i].Relations[:0]
		for _, r := range allFacts[i].Relations {
			if r.Kind == facts.RelNames {
				// A type written by name binds as Swift looks it up (typeuses.go); a
				// name the project declares no visible type of records nothing.
				t := named.resolve(&allFacts[i], r.Target, vis)
				if t == "" || slices.ContainsFunc(rels, func(x facts.Relation) bool { return x.Kind == r.Kind && x.Target == t }) {
					continue
				}
				r.Target = t
				rels = append(rels, r)
				continue
			}
			if r.Kind == facts.RelCalls {
				r = underscoreTypeCall(&allFacts[i], r, vis, named)
			}
			switch r.Kind {
			case facts.RelInstantiates, facts.RelInjects, facts.RelCalls, facts.RelDependsOn:
				if strings.Contains(r.Target, ".") {
					break
				}
				// The type of that name the file sees, nested in an enclosing type
				// first (typeuses.go), else top-level (typevisibility.go).
				if t := named.resolve(&allFacts[i], r.Target, vis); t != "" {
					r.Target = t
				} else if dir := vis.resolve(&allFacts[i], typeDirs[r.Target]); dir != "" {
					r.Target = dir + "." + r.Target
				}
			}
			rels = append(rels, r)
		}
		allFacts[i].Relations = rels
	}
}

// underscoreTypeCall returns the call r of a name led by an underscore
// (`<dir>._Encoder`, as resolveCall writes `_Encoder()`) as the construction of the
// type of that name the scope sees, when there is one; else r unchanged.
func underscoreTypeCall(from *facts.Fact, r facts.Relation, vis *swiftTypeVisibility, named *swiftNamedTypes) facts.Relation {
	short := lastDotComponent(r.Target)
	if !strings.HasPrefix(short, "_") || !isTypeName(short) || r.Target != vis.moduleOf(from.File)+"."+short {
		return r
	}
	if t := named.resolve(from, short, vis); t != "" {
		return facts.Relation{Kind: facts.RelInstantiates, Target: t}
	}
	return r
}

// resolveMethodCalls binds the walker's tentative bare-short-name RelCalls edges
// (member calls whose receiver type was unknown at walk time — self?.x() to a
// method in another extension, coordinator?.y(), delegate?.tap()) against the
// project-wide method index. A tentative edge is a RelCalls target with no "." and
// a non-capitalized head; every resolved edge the walker emits directly is either
// dir-qualified or a capitalized type, so this shape is unambiguous. Unique match
// -> rewrite to the qualified dir.Type.method name (a resolved graph edge, good for
// impact_analysis); ambiguous -> keep the bare name (still short-name matched by
// the dead-code detector, which is all that clears the false positive); no match
// -> drop the edge (a stdlib/framework call such as .map()/.dismissAnimated()).
//
// Both indexes are the ones the calling file sees (scope.go): a production caller
// binds only to production declarations.
//
// funcIndex (top-level function short name -> qualified names) is a fallback used
// only when methodIndex has no entry: when a type fails to parse (tree-sitter error
// recovery flattens its body to top level), its methods are emitted as top-level
// functions, so a member call on such a type has no method to bind to. Falling back
// to the function index recovers those edges. The precision cost — a member call
// whose short name coincides with an unrelated top-level free function resolves to
// it — is a false negative (a missed dead-code lead), the safe direction, and
// top-level free functions are rare in Swift.
func resolveMethodCalls(allFacts []facts.Fact, index *swiftIndexes) {
	for i := range allFacts {
		rels := allFacts[i].Relations
		if len(rels) == 0 {
			continue
		}
		ix := index.forFile(allFacts[i].File)
		methodIndex, funcIndex := ix.methods, ix.funcs
		out := rels[:0]
		for _, r := range rels {
			if r.Kind == facts.RelCalls && r.Target != "" &&
				!strings.Contains(r.Target, ".") && !isCapitalized(r.Target) {
				cands := methodIndex[r.Target]
				if len(cands) == 0 {
					cands = funcIndex[r.Target] // fallback: flattened/top-level function
				}
				switch len(cands) {
				case 0:
					continue // drop: no project method or function by this name
				case 1:
					r.Target = cands[0]
					// default (>1): keep the bare ambiguous name
				}
			}
			out = append(out, r)
		}
		allFacts[i].Relations = out
	}
}

// resolveInheritedCalls rewrites a caller's DANGLING call-graph edges — a phantom
// `dir.name` (a bare call to an inherited method, mis-shaped as a top-level function
// by resolveCall) or a resolver-kept ambiguous bare name — to the qualified method
// fact of the nearest ancestor (superclass or conformed protocol's extension) that
// declares it. This makes class / protocol hierarchies traversable: a subclass method
// calling an inherited base method now points at `dir.Base.method`.
//
// Conservative and additive: only targets that are NOT already a fact and whose short
// name IS declared by an ancestor of the caller's type are rewritten; every resolved
// edge (and thus dead-code short-name matching and coupling) is left untouched. The
// extractor does not distinguish a superclass from a protocol in `implements`, and it
// need not here — both put their methods in facts under `dir.Ancestor.method`, so the
// ancestry walk treats them uniformly. Nearest-first BFS matches Swift override order.
func resolveInheritedCalls(allFacts []facts.Fact, hier *swiftHierarchies) {
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if sk, _ := f.PropAny("symbol_kind").(string); sk != facts.SymbolMethod {
			continue
		}
		h := hier.forFile(f.File)
		recv, _ := f.PropAny("receiver").(string)
		callerType := lastDotComponent(recv)
		if callerType == "" || len(h.typeSupers[callerType]) == 0 {
			continue // no supertypes → nothing to inherit; skip the common leaf case
		}
		for j := range f.Relations {
			r := &f.Relations[j]
			if r.Kind != facts.RelCalls || h.factNames[r.Target] {
				continue // not a call, or already resolved to a real fact
			}
			if q := h.resolve(callerType, lastDotComponent(r.Target), f.Name); q != "" && q != f.Name {
				r.Target = q
			}
		}
	}
}

// ioFanoutCap bounds how many candidate methods an ambiguous (kept-bare) call
// target is expanded to during the performs_io closure. A small cap keeps the
// derived flag from over-propagating along very common method names (a bare `save`
// with dozens of candidates) while still crossing the narrow 2–3-way ambiguities
// that legitimately reach the network layer (e.g. `dataModel.updateMembershipRequest`).
const ioFanoutCap = 6

// computePerformsIO derives a transitive `performs_io` prop over the resolved call
// graph: a method performs I/O if its body directly invokes an I/O primitive
// (the walk-time `io_direct` flag) or it transitively calls a method that does.
//
// Ambiguous call targets — which resolveMethodCalls leaves as a bare short name
// because 2+ methods share it — are expanded through the methodIndex/funcIndex
// candidate sets DURING this closure only, so the closure can cross them without
// adding false edges to the shared call graph (dead-code / impact stay precise).
// A bounded fixpoint (correct under call cycles) replaces a memoized DFS to avoid
// the cycle-back-edge false negatives that a visiting-guard DFS would introduce.
func computePerformsIO(allFacts []facts.Fact, methodIndex, funcIndex map[string][]string) {
	// name -> indices of the method/func symbol facts with that name.
	byName := make(map[string][]int)
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if sk, _ := f.PropAny("symbol_kind").(string); sk == facts.SymbolMethod || sk == facts.SymbolFunc {
			byName[f.Name] = append(byName[f.Name], i)
		}
	}

	// resolveTargets maps a call target to the candidate callee names to follow: the
	// target itself when it names a known method/func, else its (capped) methodIndex/
	// funcIndex candidates for the ambiguous bare case.
	resolveTargets := func(target string) []string {
		if _, ok := byName[target]; ok {
			return []string{target}
		}
		cands := methodIndex[target]
		if len(cands) == 0 {
			cands = funcIndex[target]
		}
		if len(cands) == 0 || len(cands) > ioFanoutCap {
			return nil
		}
		return cands
	}

	// Seed io[name] from the io_direct flag, and build name->callee-names adjacency.
	io := make(map[string]bool, len(byName))
	adj := make(map[string][]string, len(byName))
	for name, idxs := range byName {
		seen := make(map[string]bool)
		for _, i := range idxs {
			if b, _ := allFacts[i].PropAny("io_direct").(bool); b {
				io[name] = true
			}
			handedOver := valueRefSet(&allFacts[i])
			for _, r := range allFacts[i].Relations {
				if r.Kind != facts.RelCalls || handedOver[r.Target] {
					continue
				}
				for _, c := range resolveTargets(r.Target) {
					if c != name && !seen[c] {
						seen[c] = true
						adj[name] = append(adj[name], c)
					}
				}
			}
		}
	}

	// Fixpoint: a method performs I/O if any callee does. Iterate to stability.
	for changed := true; changed; {
		changed = false
		for name, callees := range adj {
			if io[name] {
				continue
			}
			for _, c := range callees {
				if io[c] {
					io[name] = true
					changed = true
					break
				}
			}
		}
	}

	// Emit the prop on every fact whose name reaches I/O (covers all overloads of a
	// name) and on any io_direct property/observer leaf not indexed above.
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		direct, _ := f.PropAny("io_direct").(bool)
		if io[f.Name] || direct {
			if f.Props == nil {
				f.Props = map[string]any{}
			}
			f.SetProp("performs_io", true)
		}
	}
}

// importRe matches a Swift import statement and captures the module it names, past
// attributes (`@testable`) and an import kind (`import enum Module.Type` imports from
// Module). Used by the AST walker to render import dependency facts.
var importRe = regexp.MustCompile(`^\s*(?:@\w+\s+)*import\s+(?:(?:class|struct|enum|protocol|func|typealias|var|let)\s+)?(\w+)`)

// typeRefRe matches type annotations like "name: TypeName" in property declarations and parameters.
var typeRefRe = regexp.MustCompile(`:\s*([A-Z][A-Za-z0-9_]+)`)

// extractTypeReferences scans a Swift file for type references (property types, parameter types).
func extractTypeReferences(absFile string) []string {
	f, err := os.Open(absFile)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	seen := make(map[string]bool)
	var refs []string

	scanner := linescan.New(f)

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		// Skip comments and blank lines.
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}

		matches := typeRefRe.FindAllStringSubmatch(line, -1)
		for _, m := range matches {
			typeName := m[1]
			// Skip common Swift/system types.
			if isSystemType(typeName) {
				continue
			}
			if !seen[typeName] {
				seen[typeName] = true
				refs = append(refs, typeName)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		clilog.Warnf("[swift-extractor] error reading %s: %v", absFile, err)
	}

	return refs
}

// isSystemType returns true for built-in Swift and framework types that should not be resolved.
func isSystemType(name string) bool {
	switch name {
	case "String", "Int", "Int8", "Int16", "Int32", "Int64",
		"UInt", "UInt8", "UInt16", "UInt32", "UInt64",
		"Float", "Double", "Bool", "Void", "Any", "AnyObject",
		"Data", "Date", "URL", "UUID", "Error",
		"Array", "Dictionary", "Set", "Optional",
		"Published", "State", "Binding", "ObservedObject", "StateObject", "EnvironmentObject", "Environment",
		"View", "App", "Scene", "Body",
		"Color", "Image", "Text", "Button", "NavigationView", "NavigationLink", "NavigationStack",
		"VStack", "HStack", "ZStack", "List", "ScrollView", "LazyVStack", "LazyHStack",
		"CGFloat", "CGPoint", "CGSize", "CGRect",
		"NSObject", "NSLock", "NSError",
		"URLRequest", "URLResponse", "HTTPURLResponse", "URLSession", "URLComponents", "URLQueryItem",
		"JSONDecoder", "JSONEncoder", "CodingKey", "CodingKeys",
		"AnyPublisher", "CurrentValueSubject", "PassthroughSubject", "AnyCancellable",
		"Task", "MainActor",
		"ObservableObject", "Identifiable", "Equatable", "Hashable", "Comparable",
		"Codable", "Decodable", "Encodable", "Sendable",
		"LocalizedError", "CustomStringConvertible",
		"Never":
		return true
	}
	return false
}

// lastDotComponent returns the part after the last "." in a name.
func lastDotComponent(name string) string {
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		return name[idx+1:]
	}
	return name
}

// --- iOS detection helpers ---

// detectiOSProject checks for Info.plist or other iOS markers.
func detectiOSProject(repoPath string) bool {
	// Walk up to two levels looking for Info.plist or Assets.xcassets
	entries, err := os.ReadDir(repoPath)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Name() == "Info.plist" || entry.Name() == "Assets.xcassets" {
			return true
		}
		if entry.IsDir() {
			subEntries, _ := os.ReadDir(filepath.Join(repoPath, entry.Name()))
			for _, sub := range subEntries {
				if sub.Name() == "Info.plist" || sub.Name() == "Assets.xcassets" {
					return true
				}
				if sub.IsDir() {
					deepEntries, _ := os.ReadDir(filepath.Join(repoPath, entry.Name(), sub.Name()))
					for _, deep := range deepEntries {
						if deep.Name() == "Info.plist" || deep.Name() == "Assets.xcassets" {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// addIOSProps classifies a declaration as an iOS component.
func addIOSProps(f *facts.Fact, name string, annotations []string, supertypes string) {
	// SwiftUI App entry point.
	if containsAnnotation(annotations, "main") && supertypeMatches(supertypes, "App") {
		f.SetProp("ios_component", "swiftui_app")
		f.SetProp("framework", "swiftui")
		return
	}

	// SwiftUI Views.
	if supertypeMatches(supertypes, "View") {
		f.SetProp("ios_component", "swiftui_view")
		f.SetProp("framework", "swiftui")
		return
	}

	// SwiftUI Scene.
	if supertypeMatches(supertypes, "Scene") {
		f.SetProp("ios_component", "swiftui_scene")
		f.SetProp("framework", "swiftui")
		return
	}

	// Combine ViewModels (ObservableObject conformance).
	if supertypeMatches(supertypes, "ObservableObject") {
		f.SetProp("ios_component", "viewmodel")
		f.SetProp("framework", "combine")
		return
	}

	// Swift 5.9+ Observable ViewModels.
	if containsAnnotation(annotations, "Observable") {
		f.SetProp("ios_component", "viewmodel")
		f.SetProp("framework", "observation")
		return
	}

	// UIKit ViewControllers.
	if supertypeMatches(supertypes, "UIViewController", "UITableViewController",
		"UICollectionViewController", "UINavigationController", "UITabBarController",
		"UIPageViewController") {
		f.SetProp("ios_component", "viewcontroller")
		f.SetProp("framework", "uikit")
		return
	}

	// UIKit Views.
	if supertypeMatches(supertypes, "UIView", "UITableViewCell", "UICollectionViewCell",
		"UIStackView", "UIScrollView") {
		f.SetProp("ios_component", "uiview")
		f.SetProp("framework", "uikit")
		return
	}

	// NSObject subclasses acting as delegates.
	if supertypeMatches(supertypes, "NSObject") {
		f.SetProp("framework", "foundation")
	}

	// Name-based architectural classification.
	if strings.HasSuffix(name, "ViewModel") {
		f.SetProp("ios_component", "viewmodel")
		return
	}
	if strings.HasSuffix(name, "Repository") || strings.HasSuffix(name, "RepositoryImpl") {
		f.SetProp("ios_component", "repository")
		return
	}
	if strings.HasSuffix(name, "UseCase") {
		f.SetProp("ios_component", "usecase")
		return
	}
	if strings.HasSuffix(name, "Coordinator") {
		f.SetProp("ios_component", "coordinator")
		return
	}
	if strings.HasSuffix(name, "APIService") || (strings.HasSuffix(name, "Service") && !strings.HasSuffix(name, "ServiceInterface")) {
		f.SetProp("ios_component", "service")
		return
	}
	if name == "DIContainer" || strings.HasSuffix(name, "Container") {
		f.SetProp("ios_component", "di_container")
		return
	}
}

// --- Parsing helpers ---

// parseSupertypes splits a supertype clause like "Foo, Bar, Baz<T>" into type names.
func parseSupertypes(clause string) []string {
	var result []string
	depth := 0
	start := 0
	for i, ch := range clause {
		switch ch {
		case '<', '(':
			depth++
		case '>', ')':
			depth--
		case ',':
			if depth == 0 {
				if t := extractTypeName(clause[start:i]); t != "" {
					result = append(result, t)
				}
				start = i + 1
			}
		}
	}
	if t := extractTypeName(clause[start:]); t != "" {
		result = append(result, t)
	}
	return result
}

// extractTypeName extracts the simple type name from a supertype entry like "Foo" or "Bar<T>".
func extractTypeName(s string) string {
	s = strings.TrimSpace(s)
	for i, ch := range s {
		if ch == '<' || ch == '(' || ch == ' ' {
			s = s[:i]
			break
		}
	}
	s = strings.TrimSpace(s)
	if idx := strings.LastIndex(s, "."); idx >= 0 {
		s = s[idx+1:]
	}
	if s == "" {
		return ""
	}
	return s
}

func containsAnnotation(annotations []string, name string) bool {
	for _, a := range annotations {
		if a == name {
			return true
		}
	}
	return false
}

func supertypeMatches(supertypes string, names ...string) bool {
	if supertypes == "" {
		return false
	}
	parsed := parseSupertypes(supertypes)
	for _, st := range parsed {
		for _, name := range names {
			if st == name {
				return true
			}
		}
	}
	return false
}

func isSwiftFile(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".swift")
}

// OwnsFile implements plugin.FileOwner for incremental caching.
func (e *SwiftExtractor) OwnsFile(relFile string) bool { return isSwiftFile(relFile) }

func matchesXcodeProject(name string) bool {
	return strings.HasSuffix(name, ".xcodeproj") || strings.HasSuffix(name, ".xcworkspace")
}

// swiftHierarchy indexes the methods each type declares, its extensions' included,
// and the supertypes it names, by simple type name.
type swiftHierarchy struct {
	factNames    map[string]bool
	typeSupers   map[string][]string            // simple type -> supertype simple names
	methodByType map[string]map[string][]string // simple type -> (method short -> qualified names)
	typeNames    map[string][]string            // simple type -> its qualified names
	// requirements holds the qualified names of protocol requirements (requirements.go).
	requirements map[string]bool
}

// newSwiftHierarchy indexes allFacts, or with prodOnly the facts outside test
// targets alone.
func newSwiftHierarchy(allFacts []facts.Fact, prodOnly bool) *swiftHierarchy {
	h := &swiftHierarchy{
		factNames:    make(map[string]bool, len(allFacts)),
		typeSupers:   make(map[string][]string),
		methodByType: make(map[string]map[string][]string),
		typeNames:    make(map[string][]string),
		requirements: make(map[string]bool),
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || prodOnly && isSwiftTestTarget(f.File) {
			continue
		}
		h.factNames[f.Name] = true
		sk, _ := f.PropAny("symbol_kind").(string)
		switch sk {
		case facts.SymbolClass, facts.SymbolStruct, facts.SymbolInterface:
			simple := lastDotComponent(f.Name)
			if !slices.Contains(h.typeNames[simple], f.Name) {
				h.typeNames[simple] = append(h.typeNames[simple], f.Name)
			}
			for _, r := range f.Relations {
				if r.Kind == facts.RelImplements {
					h.typeSupers[simple] = append(h.typeSupers[simple], r.Target)
				}
			}
		case facts.SymbolMethod:
			recv, _ := f.PropAny("receiver").(string)
			if recv == "" || isInitName(lastDotComponent(f.Name)) { // an init (memberbodies.go)
				continue
			}
			if f.PropBool(propRequirement) {
				h.requirements[f.Name] = true
			}
			t := lastDotComponent(recv)
			if h.methodByType[t] == nil {
				h.methodByType[t] = make(map[string][]string)
			}
			// Overloads share a name and one target suffices; a type of one name
			// declared in several modules keeps each module's declaration.
			short := lastDotComponent(f.Name)
			if names := h.methodByType[t][short]; len(names) == 0 || ownerOf(names[len(names)-1]) != ownerOf(f.Name) {
				h.methodByType[t][short] = append(names, f.Name)
			}
		}
	}
	return h
}

// resolve returns the qualified method fact for short declared by the nearest
// ancestor of typ (inclusive), or "" if none declares it, as called from the fact
// named from. Nearest-first BFS matches Swift override order. A type declared under
// one name in several modules (a client generated into each feature that uses it)
// resolves to the declaration nearest the caller.
//
// A call through a value typed by a protocol binds to the requirement, however many
// types conform. It used to bind to the conformer when exactly one outside the tests
// declared the method, which was a guess about dispatch: the edge pointed into a
// target the caller need not import (the very dependency a contract target exists to
// cut), and it moved when a second conformer appeared, though the call had not
// changed. impact, traverse and flows cross from a requirement to every
// implementation, so what reaches the implementation is still answered.
func (h *swiftHierarchy) resolve(typ, short, from string) string {
	return h.resolveUp(typ, short, from)
}

// inheritedSpelling returns a call of short on typ spelled through typ's own
// qualified name, nearest the caller, when the declaration resolveUp finds is a
// supertype's (PropInheritedCalls); "" when typ declares it or it is not found.
func (h *swiftHierarchy) inheritedSpelling(typ, short, from string) string {
	q := h.resolveUp(typ, short, from)
	if q == "" || lastDotComponent(ownerOf(q)) == typ || len(h.typeNames[typ]) == 0 {
		return ""
	}
	return nearestName(h.typeNames[typ], from) + "." + short
}

// resolveUp is resolve over typ and its supertypes alone.
func (h *swiftHierarchy) resolveUp(typ, short, from string) string {
	visited := map[string]bool{}
	queue := []string{typ}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if visited[t] {
			continue
		}
		visited[t] = true
		if names := h.methodByType[t][short]; len(names) > 0 {
			return nearestName(names, from)
		}
		queue = append(queue, h.typeSupers[t]...)
	}
	return ""
}

// extendedDeclaration returns the method of the same name on the type that q's owner
// extends, when q belongs to an extension of a type declared elsewhere. `extension
// Session { func request(_ e: Endpoint) }` in a test target adds overloads to the
// library's Session, and which of them a call means depends on its argument's type,
// which is not read here. Both are kept: an extra edge overstates a call, and a
// missing one hides its callers from whoever changes the declaration. A second
// declaration of the type, as opposed to an extension, has no such link.
func (h *swiftHierarchy) extendedDeclaration(q, from string) string {
	owner := ownerOf(q)
	if owner == "" || h.factNames[owner] {
		return ""
	}
	var declared []string
	for _, n := range h.methodByType[lastDotComponent(owner)][lastDotComponent(q)] {
		if h.factNames[ownerOf(n)] {
			declared = append(declared, n)
		}
	}
	if len(declared) == 0 {
		return ""
	}
	return nearestName(declared, from)
}

// ownerOf returns the qualified type a qualified method name belongs to.
func ownerOf(method string) string {
	if i := strings.LastIndexByte(method, '.'); i > 0 {
		return method[:i]
	}
	return ""
}

// nearestName returns the name sharing the longest path prefix with from, the first
// of them on a tie.
func nearestName(names []string, from string) string {
	best, bestN := names[0], -1
	for _, n := range names {
		i := 0
		for i < len(n) && i < len(from) && n[i] == from[i] {
			i++
		}
		if i > bestN {
			best, bestN = n, i
		}
	}
	return best
}
