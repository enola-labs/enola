package swiftextractor

import (
	"github.com/enola-labs/enola/internal/extractors/spmmanifest"
	"github.com/enola-labs/enola/internal/facts"
)

// parsePackageManifest parses a Swift Package Manager manifest (Package.swift)
// and emits module facts for each declared target plus dependency facts for the
// inter-target dependency graph. It deliberately does NOT run the normal source
// AST walker, so the manifest's `let package = Package(...)` binding and its
// `import PackageDescription` no longer pollute the graph with junk facts.
//
// dirToFile maps a directory to a representative source file discovered in it;
// it is used so each emitted dependency fact's File lives inside the source
// target's directory, which lets the graph's dependency→module bridge
// (see facts.NewGraph) synthesise a module→module "imports" edge.
//
// cTargets holds the directories of the targets that are C-family, not Swift: the
// C/C++ extractor emits their one module, with the same SwiftPM identity, so a
// Swift module fact here would be a second module of the same name.
func parsePackageManifest(src []byte, manifestRel string, dirToFile map[string]string, cTargets map[string]bool) []facts.Fact {
	m, ok := spmmanifest.Parse(src, manifestRel)
	if !ok {
		return nil
	}
	internalDirs := make(map[string]string, len(m.Targets))
	for _, t := range m.Targets {
		internalDirs[t.Name] = t.Dir
	}

	var out []facts.Fact

	// Module fact per declared target (guarantees even an empty/stub target is a
	// node, and tags it with its SPM identity).
	for _, t := range m.Targets {
		if cTargets[t.Dir] {
			continue
		}
		role := facts.ModuleRoleProduction
		if t.IsTestCode() {
			role = facts.ModuleRoleTest
		}
		out = append(out, facts.Fact{
			Kind: facts.KindModule,
			Name: t.Dir,
			File: t.Dir,
			Props: map[string]any{
				"language":    "swift",
				"spm_target":  t.Name,
				"spm_package": m.Package,
				"module_role": role,
				// A target is a compilation unit: another target's code is used
				// only through an import of it, which resolveImports reads.
				facts.PropImportsComplete: true,
			},
		})
	}

	// Dependency fact per declared edge.
	for _, t := range m.Targets {
		// A test target none of whose source files was indexed (test trees are
		// ignored by default) declares coupling for code that is not in the graph.
		// Its edges have no file of their own to sit in: an invented one inside the
		// directory names a file that does not exist, and the manifest's own path puts
		// the edge in the manifest's directory, a module that does not exist either
		// (`.` for a root Package.swift, which then heads dependency chains).
		if _, ok := dirToFile[t.Dir]; t.IsTest() && !ok {
			continue
		}
		for _, d := range t.Deps {
			targetDir := d.Name
			source := "external"
			if dir, ok := internalDirs[d.Name]; ok && !d.External {
				targetDir = dir
				source = "internal"
			}
			// Filed in a source file of the target, so the module is derived from
			// it; the line of the declaration is the manifest's, a property of its
			// own, as no line of that file states the edge.
			out = append(out, facts.Fact{
				Kind: facts.KindDependency,
				Name: t.Dir + " -> " + targetDir,
				File: representativeFile(t.Dir, dirToFile),
				Props: map[string]any{
					"language":      "swift",
					"source":        source,
					"spm":           true,
					"manifest":      manifestRel,
					"manifest_line": t.Line,
				},
				Relations: []facts.Relation{
					{Kind: facts.RelImports, Target: targetDir},
				},
			})
		}
	}

	return out
}

// manifestTargetRoots parses a Package.swift and returns a map of SPM target
// name -> module directory (repo-relative, slash), without emitting facts. It is
// used to seed the module resolver before the AST walk so package source files
// declare into their SPM target module (e.g. LocalPackages/X/Sources/X) rather
// than their leaf directory. Returns nil when the manifest has no parseable
// Package(...) call.
func manifestTargetRoots(src []byte, manifestRel string) map[string]string {
	m, ok := spmmanifest.Parse(src, manifestRel)
	if !ok {
		return nil
	}
	roots := make(map[string]string, len(m.Targets))
	for _, t := range m.Targets {
		roots[t.Name] = t.Dir
	}
	return roots
}

// representativeFile returns a file path inside dir so that the graph's
// dependency→module bridge (fileDirectory(File) == dir) fires. It prefers a real
// source file discovered in the walk; otherwise it falls back to a synthetic
// Package.swift path inside the directory (used only for module derivation). Test
// targets never reach the fallback: one with no indexed file emits no dependency.
func representativeFile(dir string, dirToFile map[string]string) string {
	if f, ok := dirToFile[dir]; ok {
		return f
	}
	return dir + "/Package.swift"
}
