package kotlinextractor

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/extractors/detectnames"
	"github.com/enola-labs/enola/internal/extractors/extcoverage"
	"github.com/enola-labs/enola/internal/extractors/ioclosure"
	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/extractors/kafkatopics"
	"github.com/enola-labs/enola/internal/extractors/retrofit"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/linescan"
	"github.com/enola-labs/enola/internal/parallel"
)

// KotlinExtractor extracts architectural facts from Kotlin source code using
// tree-sitter AST parsing (see kotlin_ast.go for the walker implementation).
type KotlinExtractor struct{}

// New creates a new KotlinExtractor.
func New() *KotlinExtractor {
	return &KotlinExtractor{}
}

func (e *KotlinExtractor) Name() string {
	return "kotlin"
}

// Detect returns true if the repository looks like a Kotlin or Android project.
// It recognizes Kotlin regardless of build tool: Gradle (build.gradle[.kts]) and
// Maven (pom.xml declaring the Kotlin plugin/dependency). Build files pin the
// language authoritatively; when none match, a Kotlin source tree under the
// conventional src/main/kotlin root is a sufficient fallback so a repo with an
// unrecognized build setup is still extracted rather than silently skipped.
func (e *KotlinExtractor) Detect(repoPath string) (bool, error) {
	return e.DetectFiles(repoPath, detectnames.Walk(repoPath))
}

// detectByBuild answers from the build definition at the repository root. A
// Gradle or Maven file is shared with Java and Scala, so the plugin or coordinate
// is what names the language; this half stays exactly as conservative as it was.
func (e *KotlinExtractor) detectByBuild(repoPath string) (bool, error) {

	for _, name := range []string{"build.gradle.kts", "build.gradle"} {
		data, err := os.ReadFile(filepath.Join(repoPath, name))
		if err != nil {
			continue
		}
		content := string(data)
		if strings.Contains(content, "kotlin") || strings.Contains(content, "android") {
			return true, nil
		}
	}
	// Maven: a Kotlin project declares the kotlin-maven-plugin / org.jetbrains.kotlin
	// dependency and typically a src/main/kotlin sourceDirectory in its pom.xml.
	if data, err := os.ReadFile(filepath.Join(repoPath, "pom.xml")); err == nil {
		content := string(data)
		if strings.Contains(content, "org.jetbrains.kotlin") ||
			strings.Contains(content, "kotlin-maven-plugin") ||
			strings.Contains(content, "src/main/kotlin") {
			return true, nil
		}
	}
	// Fallback: a conventional Kotlin source root exists even without a recognized
	// build file. Cheap stat, no directory walk.
	if fi, err := os.Stat(filepath.Join(repoPath, "src", "main", "kotlin")); err == nil && fi.IsDir() {
		return true, nil
	}
	return false, nil
}

// DetectFiles implements plugin.FileListDetector.
//
// Everything detectByBuild reads is anchored at the repository ROOT, which is why
// an Android module inside a Flutter plugin never matched: flutterfire declares
// Kotlin in packages/<pkg>/<pkg>/android/build.gradle, and 61 .kt files went
// unindexed for want of a root that would never exist. .kt and .kts are
// unambiguous — the caution that applies to build.gradle does not apply to the
// source extension itself — so membership settles it.
func (e *KotlinExtractor) DetectFiles(repoPath string, files []string) (bool, error) {
	if ok, err := e.detectByBuild(repoPath); ok || err != nil {
		return ok, err
	}
	for _, rel := range files {
		if detectnames.HasAnySegment(rel, "build", "target") {
			continue
		}
		if l := strings.ToLower(rel); strings.HasSuffix(l, ".kt") || strings.HasSuffix(l, ".kts") {
			return true, nil
		}
	}
	return false, nil
}

// Extract parses Kotlin files and emits architectural facts.
//
// Each file is parsed with tree-sitter and walked by the AST visitor in
// kotlin_ast.go, which produces declaration symbol facts, import dependency
// facts, Room storage facts, and call-graph relations (RelInstantiates,
// RelInjects) suitable for reverse-dependency queries.
func (e *KotlinExtractor) Extract(ctx context.Context, repoPath string, files []string) ([]facts.Fact, error) {
	var allFacts []facts.Fact

	isAndroid := detectAndroidProject(repoPath)
	sourceRoot := detectKotlinSourceRoot(repoPath, files)
	basePackage := detectKotlinBasePackage(repoPath)
	// Multi-module resolution: map every declared package (across .kt AND .java
	// files) to its real directory so cross-module imports resolve to the module
	// that actually holds the package, instead of collapsing onto the single most
	// common source root. sourceRoot is retained only as a graceful fallback for
	// internal imports whose package we somehow did not index.
	packageDirs := jvmsrc.BuildPackageDirs(repoPath, files)
	packageIndex := jvmsrc.IndexOf(packageDirs)
	// An import of a split package binds to the directory declaring the name.
	declaredNames := jvmsrc.BuildDeclaredNames(repoPath, files, packageDirs)
	// Test code also reaches the packages only test sources declare.
	testIndex := jvmsrc.TestOnlyIndex(packageDirs)
	for pkg, dir := range packageIndex {
		testIndex[pkg] = dir
	}

	var kotlinFiles []string
	for _, relFile := range files {
		if isKotlinFile(relFile) {
			kotlinFiles = append(kotlinFiles, relFile)
		}
	}

	// The detected flags above are read-only, and the per-file extractors are
	// pure, so parse in parallel and merge in file order for deterministic output.
	type fileResult struct {
		facts  []facts.Fact
		read   bool // the file was read and parsed
		inPart bool // its tree held an error node after recovery
	}
	perFile := parallel.MapFiles(ctx, kotlinFiles, func(relFile string) fileResult {
		src, err := os.ReadFile(filepath.Join(repoPath, relFile))
		if err != nil {
			clilog.Warnf("[kotlin-extractor] error reading %s: %v", relFile, err)
			return fileResult{}
		}
		// A test declares fake endpoints to exercise the client; they are not
		// routes the app calls or serves.
		var clients []facts.Fact
		if !jvmsrc.IsTestSource(relFile) && !facts.IsTestPath(relFile) {
			clients = append(extractRetrofitFacts(src, relFile), extractServletRouteFacts(src, relFile)...)
		}
		index := packageIndex
		if jvmsrc.IsTestSource(relFile) {
			index = testIndex
		}
		ff, inPart := extractFileWithClients(src, relFile, isAndroid, sourceRoot, basePackage, index, declaredNames, clients)
		return fileResult{facts: ff, read: true, inPart: inPart}
	})

	modules := make(map[string]bool)
	readWhole := 0
	var readInPart []string
	for i, r := range perFile {
		allFacts = append(allFacts, r.facts...)
		modules[factpath.Dir(kotlinFiles[i])] = true
		switch {
		case r.inPart:
			readInPart = append(readInPart, kotlinFiles[i])
		case r.read:
			readWhole++
		}
	}

	// A Retrofit interface's relative paths joined to its builder's base URL path,
	// the builder read from Kotlin and Java sources alike.
	retrofit.JoinBaseURLs(repoPath, files, allFacts)

	// Calls on a receiver of declared type become edges, and supertypes written by
	// simple name become implements edges, now that every file has been read.
	resolveSplitPackages(allFacts, jvmsrc.SplitSiblings(packageDirs))
	resolveTypedCalls(allFacts)
	resolveOperatorUses(allFacts) // operators.go
	resolveCapitalCalls(allFacts)
	resolveValueRefs(allFacts)
	allFacts = kafkatopics.Link(allFacts, kafkatopics.NewProperties(repoPath, files))
	jvmsrc.ResolveSpringEntryMeta(allFacts) // after the annotation uses are names edges
	// Classes named by their fully qualified name (namedclasses.go).
	allFacts = append(allFacts, resolveNamedClasses(repoPath, files, packageDirs, allFacts)...)

	// Ktor modules EngineMain loads by name from application.conf or .yaml.
	allFacts = append(allFacts, extractKtorModuleRefs(repoPath, kotlinFiles, packageDirs, allFacts)...)

	// The walker marks only the round-trip itself (a Retrofit endpoint, a Room DAO
	// operation). A method with a calls edge to one is I/O through it.
	ioclosure.Propagate(allFacts)

	for dir := range modules {
		props := map[string]any{
			"language":           "kotlin",
			facts.PropModuleRole: jvmsrc.ModuleRole(dir),
		}
		// The Gradle module the package compiles into: Kotlin, like Scala, allows
		// a cycle between packages of one module, and Gradle rejects one between
		// modules, so the cycles explainer reads it to tell the two apart.
		if unit := jvmsrc.BuildModule(dir); unit != "" {
			props["jvm_module"] = unit
		}
		allFacts = append(allFacts, facts.Fact{
			Kind:  facts.KindModule,
			Name:  dir,
			File:  dir,
			Props: props,
		})
	}

	// Top-level functions a Kotlin Multiplatform framework exports to Swift.
	stampKMPExports(repoPath, allFacts)

	// Modules whose build ships them as an artifact others depend on.
	jvmsrc.MarkPublished(repoPath, files, allFacts)

	// The files the parser read only in part, which the census lists as partial.
	if fact, ok := extcoverage.ParseFact(repoPath, "kotlin", readWhole, readInPart); ok {
		allFacts = append(allFacts, fact)
	}

	return allFacts, nil
}

// --- Regex helpers shared with the AST walker ---

var (
	// packageRe extracts a Kotlin file's package declaration. Used to locate
	// the source-root prefix when resolving internal imports to filesystem paths.
	packageRe = regexp.MustCompile(`^\s*package\s+([\w.]+)`)

	// privateOrInternalRe is used by the AST walker to determine whether a
	// declaration's modifier text contains a visibility keyword that excludes
	// it from the project's exported surface.
	privateOrInternalRe = regexp.MustCompile(`\b(private|internal)\b`)
)

func isKotlinFile(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".kt")
}

// OwnsFile implements plugin.FileOwner for incremental caching.
func (e *KotlinExtractor) OwnsFile(relFile string) bool { return isKotlinFile(relFile) }

// AffectsKey implements plugin.KeyDependent: a .java or .scala file's package
// declaration feeds the cross-language package index used to resolve Kotlin
// imports, so a change to either must invalidate the Kotlin extractor's cache.
func (e *KotlinExtractor) AffectsKey(relFile string) bool {
	if isKtorConfigFile(relFile) {
		return true // Ktor modules named in configuration (ktorconfig.go)
	}
	if jvmsrc.SpringConfigFile(relFile) {
		return true // topics named by a property (kafkatopics.Properties)
	}
	if retrofit.IsBuildScript(relFile) {
		return true // build config fields a Retrofit base URL reads (retrofit.JoinBaseURLs)
	}
	l := strings.ToLower(relFile)
	return strings.HasSuffix(l, ".java") || strings.HasSuffix(l, ".scala") || strings.HasSuffix(l, ".sc")
}

// --- Android & framework detection helpers (called by the AST walker) ---

// detectAndroidProject checks for AndroidManifest.xml.
func detectAndroidProject(repoPath string) bool {
	candidates := []string{
		filepath.Join(repoPath, "app", "src", "main", "AndroidManifest.xml"),
		filepath.Join(repoPath, "src", "main", "AndroidManifest.xml"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	// A multi-module build names its application module anything
	// (`application/`), and its feature modules sit deeper
	// (`app-features/cart/impl/`). Any module's manifest says the repository is
	// an Android one.
	for _, g := range []string{"*/src/main/AndroidManifest.xml", "*/*/src/main/AndroidManifest.xml", "*/*/*/src/main/AndroidManifest.xml"} {
		m, _ := filepath.Glob(filepath.Join(repoPath, g))
		for _, p := range m {
			rel, err := filepath.Rel(repoPath, p)
			if err == nil && !underSampleDir(factpath.Slash(rel)) {
				return true
			}
		}
	}
	return false
}

// sampleDirs are the directories a repository keeps example apps in. An Android
// sample beside a web product (examples/<name>/app/) makes no module of the
// repository an Android one.
var sampleDirs = map[string]bool{
	"example": true, "examples": true, "sample": true, "samples": true, "demo": true, "demos": true,
}

// underSampleDir reports whether a repository-relative path lies in a sample directory.
func underSampleDir(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if sampleDirs[strings.ToLower(seg)] {
			return true
		}
	}
	return false
}

// addAndroidProps classifies a class/interface declaration as an Android component.
func addAndroidProps(f *facts.Fact, name string, annotations []string, supertypes string) {
	if containsAnnotation(annotations, "HiltAndroidApp") {
		f.SetProp("android_component", "application")
		f.SetProp("framework", "android")
		return
	}
	if containsAnnotation(annotations, "HiltViewModel") {
		f.SetProp("android_component", "viewmodel")
		f.SetProp("framework", "android")
		return
	}
	if containsAnnotation(annotations, "AndroidEntryPoint") {
		f.SetProp("framework", "android")
		if supertypeMatches(supertypes, "Activity", "ComponentActivity", "AppCompatActivity", "FragmentActivity") {
			f.SetProp("android_component", "activity")
		} else if supertypeMatches(supertypes, "Fragment") {
			f.SetProp("android_component", "fragment")
		} else if supertypeMatches(supertypes, "Service") {
			f.SetProp("android_component", "service")
		} else if supertypeMatches(supertypes, "BroadcastReceiver") {
			f.SetProp("android_component", "broadcast_receiver")
		}
		return
	}
	if containsAnnotation(annotations, "Component") || containsAnnotation(annotations, "Subcomponent") {
		// Dagger/Hilt DI component interface — infrastructure, not domain code.
		f.SetProp("di_component", true)
		f.SetProp("framework", "android")
		return
	}
	if containsAnnotation(annotations, "Module") {
		f.SetProp("android_component", "di_module")
		f.SetProp("di_module", true)
		f.SetProp("framework", "android")
		// Hilt installs every @InstallIn module itself; nothing names one. A plain
		// Dagger module is listed in its component (`@Component(modules = [M::class])`),
		// which is a reference, so it stays reportable when no component lists it.
		if containsAnnotation(annotations, "InstallIn") {
			f.SetProp("framework_registered", true)
		}
		return
	}

	if strings.HasSuffix(name, "ViewModel") || supertypeMatches(supertypes, "ViewModel") {
		f.SetProp("android_component", "viewmodel")
		f.SetProp("framework", "android")
		return
	}
	if supertypeMatches(supertypes, "Application") {
		f.SetProp("android_component", "application")
		f.SetProp("framework", "android")
		return
	}
	if supertypeMatches(supertypes, "Activity", "ComponentActivity", "AppCompatActivity") {
		f.SetProp("android_component", "activity")
		f.SetProp("framework", "android")
		return
	}
	if supertypeMatches(supertypes, "Fragment") {
		f.SetProp("android_component", "fragment")
		f.SetProp("framework", "android")
		return
	}
	if supertypeMatches(supertypes, "Service", "FirebaseMessagingService", "IntentService", "JobIntentService") {
		f.SetProp("android_component", "service")
		f.SetProp("framework", "android")
		return
	}
	if supertypeMatches(supertypes, "BroadcastReceiver") {
		f.SetProp("android_component", "broadcast_receiver")
		f.SetProp("framework", "android")
		return
	}
	if supertypeMatches(supertypes, "ContentProvider") {
		f.SetProp("android_component", "content_provider")
		f.SetProp("framework", "android")
		return
	}
	if supertypeMatches(supertypes, "Worker", "CoroutineWorker", "ListenableWorker") {
		f.SetProp("android_component", "worker")
		f.SetProp("framework", "android")
		return
	}
	if strings.HasSuffix(name, "Repository") || strings.HasSuffix(name, "RepositoryImpl") {
		f.SetProp("android_component", "repository")
		f.SetProp("framework", "android")
		return
	}
	if strings.HasSuffix(name, "UseCase") {
		f.SetProp("android_component", "usecase")
		f.SetProp("framework", "android")
		return
	}
}

// detectRoomStorage emits a storage fact for Room-annotated classes/interfaces.
func detectRoomStorage(name string, annotations []string, relFile string, line int, dir string) *facts.Fact {
	var storageKind string
	switch {
	case containsAnnotation(annotations, "Entity"):
		storageKind = "entity"
	case containsAnnotation(annotations, "Dao"):
		storageKind = "dao"
	case containsAnnotation(annotations, "Database"):
		storageKind = "database"
	default:
		return nil
	}
	return &facts.Fact{
		Kind: facts.KindStorage,
		Name: dir + "." + name,
		File: relFile,
		Line: line,
		Props: map[string]any{
			"storage_kind": storageKind,
			"language":     "kotlin",
			"framework":    "room",
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: dir},
		},
	}
}

// containsAnnotation reports whether the simple-name list contains `name`.
func containsAnnotation(annotations []string, name string) bool {
	for _, a := range annotations {
		if a == name {
			return true
		}
	}
	return false
}

// supertypeMatches reports whether any of the comma-joined supertype names
// matches one of the provided candidates. Used by addAndroidProps to classify
// Android components by their parent type.
func supertypeMatches(supertypes string, names ...string) bool {
	if supertypes == "" {
		return false
	}
	for _, st := range parseSupertypes(supertypes) {
		for _, name := range names {
			if st == name {
				return true
			}
		}
	}
	return false
}

// parseSupertypes splits a supertype clause like "Foo(), Bar, Baz<T>" into type
// names. It tolerates nested generic and constructor-argument parentheses.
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

// extractTypeName strips generic parameters and constructor calls off a
// supertype entry like "Foo()" or "Bar<T>" and returns the simple type name.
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
	return s
}

// --- Source-root and import resolution (project-level) ---

// detectKotlinSourceRoot derives the source-root directory shared by the
// project's production Kotlin files, by stripping each file's package path from
// its directory. For "app/src/main/java/com/foo/Bar.kt" declaring `package
// com.foo`, the per-file root is "app/src/main/java/".
//
// It deliberately ignores test source sets (src/test, src/androidTest) and picks
// the MOST COMMON production root rather than the first file seen. File order is
// not guaranteed: with the old "first file wins" logic, a project whose first
// walked file was a test ("app/src/androidTest/java/…") resolved every internal
// import under that test root, so the targets never matched the real (main)
// module dirs and coupling collapsed to zero.
func detectKotlinSourceRoot(repoPath string, files []string) string {
	counts := make(map[string]int) // production source root -> file count
	fallback := ""                 // any root seen, used only if all files are tests
	haveFallback := false

	for _, relFile := range files {
		if !isKotlinFile(relFile) {
			continue
		}
		root, ok := kotlinFileSourceRoot(repoPath, relFile)
		if !ok {
			continue
		}
		if !haveFallback {
			fallback, haveFallback = root, true
		}
		if isKotlinTestSource(relFile) {
			continue
		}
		counts[root]++
	}

	best, bestN, found := "", 0, false
	for root, n := range counts {
		if !found || n > bestN || (n == bestN && root < best) {
			best, bestN, found = root, n, true
		}
	}
	if found {
		return best
	}
	return fallback
}

// kotlinFileSourceRoot returns a single file's source root: its directory with
// its package path stripped. ok is false when the file has no package decl.
func kotlinFileSourceRoot(repoPath, relFile string) (string, bool) {
	absFile := filepath.Join(repoPath, relFile)
	f, err := os.Open(absFile)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	scanner := linescan.New(f)
	for scanner.Scan() {
		m := packageRe.FindStringSubmatch(scanner.Text())
		if m == nil {
			continue
		}
		pkgPath := strings.ReplaceAll(m[1], ".", "/")
		dir := factpath.Dir(relFile)
		if strings.HasSuffix(dir, pkgPath) {
			return strings.TrimSuffix(dir, pkgPath), true
		}
		return "", true // package found but dir doesn't mirror it — root is ""
	}
	if err := scanner.Err(); err != nil {
		clilog.Warnf("[kotlin-extractor] error reading %s: %v", relFile, err)
	}
	return "", false
}

// isKotlinTestSource reports whether a file lives in a Gradle test source set
// (src/test or src/androidTest), which must not drive source-root detection.
func isKotlinTestSource(relFile string) bool {
	p := filepath.ToSlash(relFile)
	return strings.Contains(p, "/src/test/") || strings.HasPrefix(p, "src/test/") ||
		strings.Contains(p, "/src/androidTest/") || strings.HasPrefix(p, "src/androidTest/")
}

// detectKotlinBasePackage reads the Android namespace from build.gradle.kts so
// that internal imports (matching the project's package) can be resolved to
// filesystem paths rather than being treated as external library imports.
func detectKotlinBasePackage(repoPath string) string {
	candidates := []string{
		filepath.Join(repoPath, "app", "build.gradle.kts"),
		filepath.Join(repoPath, "app", "build.gradle"),
		filepath.Join(repoPath, "build.gradle.kts"),
		filepath.Join(repoPath, "build.gradle"),
	}
	// Match both Kotlin-DSL (`namespace = "x"`) and Groovy (`namespace 'x'`)
	// build scripts — Groovy uses single quotes and omits the `=`, so a
	// double-quote-only pattern silently fails on `.gradle` files, leaving the base
	// package empty and making every in-repo import resolve as external.
	nsRe := regexp.MustCompile(`namespace\s*=?\s*['"]([^'"]+)['"]`)
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if m := nsRe.FindSubmatch(data); m != nil {
			return string(m[1])
		}
	}
	return ""
}

// resolveKotlinImport normalizes a Kotlin import path. Internal imports
// (matching the project's base package) become filesystem-relative paths so
// the graph can connect them to module facts; everything else is treated as
// an external dependency.
//
// Resolution is package-index first: an import is mapped to the directory that
// actually declares its package (across all modules and both .kt/.java files),
// so cross-module imports in a multi-module Gradle project land on the right
// module rather than collapsing onto the single most common source root. Only
// when the package is not in the index do we fall back to the base-package +
// single-source-root heuristic, so behaviour degrades gracefully instead of
// dropping an otherwise-internal edge.
func resolveKotlinImport(importPath string, packageIndex, declaredNames map[string]string, sourceRoot, basePackage string) (string, bool) {
	// Generated code is checked first: the base-package fallback below would
	// otherwise rebuild the same wrong path (`….ui.R` under the app's source root)
	// that the package index just refused.
	if jvmsrc.GeneratedImport(importPath, packageIndex) {
		return importPath, true
	}
	if resolved, ok := jvmsrc.ResolveImportNamed(importPath, packageIndex, declaredNames); ok {
		return resolved, false
	}
	if basePackage != "" && sourceRoot != "" && strings.HasPrefix(importPath, basePackage+".") {
		asPath := strings.ReplaceAll(importPath, ".", "/")
		return factpath.Clean(sourceRoot + asPath), false
	}
	return importPath, true
}
