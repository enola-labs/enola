package javaextractor

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/extractors/detectnames"
	"github.com/enola-labs/enola/internal/extractors/ioclosure"
	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/extractors/kafkatopics"
	"github.com/enola-labs/enola/internal/extractors/retrofit"
	"github.com/enola-labs/enola/internal/extractors/sqltables"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
)

// JavaExtractor extracts architectural facts from Java source code using
// tree-sitter AST parsing (see java_ast.go for the walker and spring.go for
// Spring/JPA/Dubbo framework specialization).
type JavaExtractor struct{}

// New creates a new JavaExtractor.
func New() *JavaExtractor {
	return &JavaExtractor{}
}

func (e *JavaExtractor) Name() string {
	return "java"
}

// Detect returns true if the repository looks like a Java project: a Maven project
// (pom.xml), or any actual .java source file. A Gradle build file alone is not
// sufficient — Gradle is equally used by Kotlin, Android, and Groovy projects, so
// detecting on it would wrongly claim pure-Kotlin repos. Requiring real .java
// sources keeps the Java extractor off non-Java JVM projects.
func (e *JavaExtractor) Detect(repoPath string) (bool, error) {
	if _, err := os.Stat(filepath.Join(repoPath, "pom.xml")); err == nil {
		return true, nil
	}
	return e.DetectFiles(repoPath, detectnames.Walk(repoPath))
}

// DetectFiles implements plugin.FileListDetector.
//
// The bound this replaces was eight levels, which reads as generous until a real
// repository is measured against it: flutterfire's Java lives at
// packages/<pkg>/<pkg>/android/src/main/java/io/flutter/plugins/... — depth 10 — so
// all 66 of its Java files, and 509 of flutter-packages', were invisible. That is
// the argument against raising a bound rather than deleting it.
func (e *JavaExtractor) DetectFiles(_ string, files []string) (bool, error) {
	for _, rel := range files {
		if detectnames.HasAnySegment(rel, "build", "target") {
			continue
		}
		if isJavaFile(detectnames.Base(rel)) {
			return true, nil
		}
	}
	return false, nil
}

// Extract parses Java files and emits architectural facts.
//
// Two passes: pass 1 walks each file's AST (extractFileAST) to emit declaration,
// import, route, storage and call-graph facts while indexing every declared type by
// its fully-qualified name. Pass 2 (canonicalizeTargets) rewrites type-reference
// edge targets (implements/instantiates/injects) and import targets from FQNs to
// canonical "<dir>.<Type>" / module-dir names so reverse traversal connects
// dependents. Module facts are emitted per directory.
func (e *JavaExtractor) Extract(ctx context.Context, repoPath string, files []string) ([]facts.Fact, error) {
	var allFacts []facts.Fact

	var javaFiles []string
	for _, relFile := range files {
		if isJavaFile(relFile) {
			javaFiles = append(javaFiles, relFile)
		}
	}

	// extractFileAST is a pure function of (src, relFile); parse files in parallel
	// and merge in file order for deterministic output.
	type javaFileResult struct {
		ff     []facts.Fact
		pkgDoc string
	}
	perFileFacts := parallel.MapFiles(ctx, javaFiles, func(relFile string) javaFileResult {
		src, err := os.ReadFile(filepath.Join(repoPath, relFile))
		if err != nil {
			clilog.Warnf("[java-extractor] error reading %s: %v", relFile, err)
			return javaFileResult{}
		}
		r := javaFileResult{ff: extractFileAST(src, relFile)}
		if isPackageInfo(relFile) {
			r.pkgDoc = javaPackageDoc(src)
		}
		return r
	})

	modules := make(map[string]bool)
	pkgDocs := make(map[string]string)
	for i, r := range perFileFacts {
		allFacts = append(allFacts, r.ff...)
		modules[factpath.Dir(javaFiles[i])] = true
		if r.pkgDoc != "" {
			pkgDocs[factpath.Dir(javaFiles[i])] = r.pkgDoc
		}
	}

	// A Retrofit interface's relative paths joined to its builder's base URL path,
	// the builder read from Java and Kotlin sources alike.
	retrofit.JoinBaseURLs(repoPath, files, allFacts)

	// Cross-language package index (.kt AND .java) so a Java import of a Kotlin
	// type resolves to the module that declares it, instead of being dropped as
	// external. Java→Java imports still resolve via the in-facts FQN index below;
	// this only fills the cross-language gap.
	packageDirs := jvmsrc.BuildPackageDirs(repoPath, files)
	packageIndex := jvmsrc.IndexOf(packageDirs)
	typeIndex := canonicalizeTargets(allFacts, packageIndex, jvmsrc.BuildDeclaredNames(repoPath, files, packageDirs))
	allFacts = dropEmptyFileRefs(allFacts)
	resolveTableConstants(allFacts)
	jvmsrc.ResolveSpringEntryMeta(allFacts)

	// Calls on a receiver of declared type become edges here, now that every type
	// of the repository is known and the implements targets are canonical.
	markMyBatisMappers(allFacts)
	resolveTypedCalls(allFacts, typeIndex, packageDirs)
	sqltables.LinkConstants(allFacts)
	allFacts = sqltables.Link(allFacts, modules)
	allFacts = kafkatopics.Link(allFacts, kafkatopics.NewProperties(repoPath, files))

	// After the targets are canonical: the closure follows calls edges by name. The
	// walker marks only the round-trip itself (a repository or client method), and
	// the edges above carry it from there through the services that hold one.
	ioclosure.Propagate(allFacts)

	// Classes ServiceLoader, Dubbo's ExtensionLoader and Spring instantiate by the name
	// a resource file lists, never called in code.
	allFacts = append(allFacts, extractRegisteredClasses(repoPath, files, typeIndex)...)
	// Classes XML configuration loads by name (xmltyperefs.go).
	allFacts = append(allFacts, extractXMLTypeRefs(repoPath, files, typeIndex)...)

	for dir := range modules {
		props := map[string]any{
			"language":           "java",
			facts.PropModuleRole: jvmsrc.ModuleRole(dir),
		}
		if doc := pkgDocs[dir]; doc != "" {
			facts.SetDocProp(props, doc)
		}
		// The build module the package compiles into: a cycle between packages
		// of one module is legal, one between modules the build rejects.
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

	// Modules whose build ships them as an artifact others depend on.
	jvmsrc.MarkPublished(repoPath, files, allFacts)

	return allFacts, nil
}

// canonicalizeTargets resolves FQN-based edge targets to canonical fact names.
//
//   - implements/instantiates/injects targets that match a declared type's FQN are
//     rewritten to that type's "<dir>.<Type>" fact name; unresolved targets (external
//     libraries) are left as written.
//   - import dependency facts whose target FQN resolves to a declared type — or whose
//     value names a known source package — are marked source="internal" and pointed at
//     the owning module dir.
//
// canonicalizeTargets returns the FQN -> "<dir>.<Type>" index it builds, so callers
// (e.g. the SPI service-file fold) can resolve implementation FQNs to canonical
// fact names without rebuilding it.
func canonicalizeTargets(allFacts []facts.Fact, crossLangIndex, declaredNames map[string]string) map[string]string {
	typeIndex := make(map[string]string) // FQN -> "<dir>.<Type>" canonical name
	typeDir := make(map[string]string)   // FQN -> dir
	packageDir := make(map[string]string)
	// Seed with cross-language packages (e.g. Kotlin modules) so a Java import of
	// a package we didn't index from .java files still resolves. Java-declared
	// packages below take precedence (they overwrite these entries).
	for pkg, dir := range crossLangIndex {
		packageDir[pkg] = dir
	}
	for _, f := range allFacts {
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch f.PropAny("symbol_kind") {
		case facts.SymbolClass, facts.SymbolInterface, facts.SymbolEnum:
			fqn, _ := f.PropAny("fqn").(string)
			if fqn == "" {
				continue
			}
			dir := f.File
			if i := strings.LastIndex(dir, "/"); i >= 0 {
				dir = dir[:i]
			} else {
				dir = "."
			}
			typeIndex[fqn] = f.Name
			typeDir[fqn] = dir
			if pkg := parentName(fqn); pkg != "" {
				packageDir[pkg] = dir
			}
		}
	}

	resolveTypeChoices(allFacts, typeIndex)
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind == facts.KindDependency {
			resolveImport(f, typeDir, packageDir, crossLangIndex, declaredNames)
			continue
		}
		resolveTypeRefs(f, typeIndex)
		for j := range f.Relations {
			r := &f.Relations[j]
			switch r.Kind {
			case facts.RelImplements, facts.RelInstantiates, facts.RelInjects:
				if canon, ok := typeIndex[r.Target]; ok {
					r.Target = canon
				}
			}
		}
	}
	return typeIndex
}

// extractRegisteredClasses emits one KindFileRef per file that registers classes by
// name (jvmsrc.RegistrationFile), with a RelCalls edge to each one that is a type of
// this repository, found through typeIndex (FQN -> "<dir>.<Type>"). The fact is named
// by the file's path, which never equals a symbol name, so it introduces no
// self-reference, as the KindFileRef contract the orphan detector folds in requires.
func extractRegisteredClasses(repoPath string, files []string, typeIndex map[string]string) []facts.Fact {
	return jvmsrc.RegistrationRefs(repoPath, files, "java", func(fqn string) string { return typeIndex[fqn] })
}

func resolveImport(f *facts.Fact, typeDir, packageDir, crossLangIndex, declaredNames map[string]string) {
	imp, _ := f.PropAny("import").(string)
	if imp == "" {
		return
	}
	// `import com.example.app.BuildConfig` names a class the build generates; the
	// parent-package fallback below would otherwise attach it to the app's package.
	if jvmsrc.GeneratedImport(imp, packageDir) {
		return
	}
	var dir string
	var ok bool
	if dir, ok = typeDir[imp]; !ok {
		// A type of another JVM language in a package split across directories
		// (a library's shared source set and its testing-support module): the
		// directory declaring it, not the package's preferred one.
		dir, ok = jvmsrc.DeclaringDir(imp, crossLangIndex, declaredNames)
	}
	if !ok {
		// Wildcard / package import (e.g. "com.example.foo").
		dir, ok = packageDir[imp]
	}
	if !ok {
		// Parent-FQN fallback for static-member imports
		// ("com.foo.Constants.MAX" -> declaring type "com.foo.Constants") and
		// imports of internal types we didn't index ("com.foo.Bar" -> package
		// "com.foo"). Skipped for wildcards, whose import string is already the
		// package — walking to the grandparent would mis-resolve. Only our own
		// types/packages are in the indices, so this never flags an external import.
		if wc, _ := f.PropAny("wildcard").(bool); !wc {
			if parent := parentName(imp); parent != "" {
				if dir, ok = typeDir[parent]; !ok {
					dir, ok = packageDir[parent]
				}
			}
		}
	}
	if !ok {
		return // external dependency
	}
	f.SetProp("source", "internal")
	for j := range f.Relations {
		if f.Relations[j].Kind == facts.RelImports {
			f.Relations[j].Target = dir
		}
	}
}

// resolveTableConstants rewrites storage facts whose "table" prop names a string
// constant (e.g. @Table(name = ADMIN_SETTINGS_TABLE_NAME)) to that constant's
// literal value. Constants are indexed by simple name across all files, since the
// table-name constants typically live in a shared ModelConstants class. When the
// same simple name maps to conflicting values it is left unresolved (ambiguous).
func resolveTableConstants(allFacts []facts.Fact) {
	values := make(map[string]string)
	ambiguous := make(map[string]bool)
	for _, f := range allFacts {
		if f.Kind != facts.KindSymbol {
			continue
		}
		v, ok := f.PropAny("value").(string)
		if !ok {
			continue
		}
		simple := f.Name
		if i := strings.LastIndex(simple, "."); i >= 0 {
			simple = simple[i+1:]
		}
		if existing, seen := values[simple]; seen && existing != v {
			ambiguous[simple] = true
			continue
		}
		values[simple] = v
	}

	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindStorage {
			continue
		}
		tbl, ok := f.PropAny("table").(string)
		if !ok {
			continue
		}
		if ambiguous[tbl] {
			continue
		}
		if v, ok := values[tbl]; ok {
			f.SetProp("table", v)
			f.SetProp("table_constant", tbl)
		}
	}
}

func parentName(fqn string) string {
	if i := strings.LastIndex(fqn, "."); i >= 0 {
		return fqn[:i]
	}
	return ""
}

func isJavaFile(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".java")
}

// OwnsFile implements plugin.FileOwner for incremental caching.
func (e *JavaExtractor) OwnsFile(relFile string) bool { return isJavaFile(relFile) }

// AffectsKey implements plugin.KeyDependent: a .kt or .scala file's package
// declaration feeds the cross-language package index used to resolve Java imports
// of Kotlin and Scala types, so a change to either must invalidate the Java
// extractor's cache. A .kt file may also hold the Retrofit builder of a Java
// interface, and a Gradle build script the BuildConfig field its base URL reads. Scala matters here in practice, not only in principle —
// apache/spark and apache/pekko both hold hundreds of .java files beside their
// Scala sources, in the same packages. A Spring configuration file gives the topics
// that placeholders name.
func (e *JavaExtractor) AffectsKey(relFile string) bool {
	if retrofit.IsBuildScript(relFile) || jvmsrc.SpringConfigFile(relFile) {
		return true
	}
	l := strings.ToLower(relFile)
	return strings.HasSuffix(l, ".kt") || strings.HasSuffix(l, ".scala") || strings.HasSuffix(l, ".sc")
}
