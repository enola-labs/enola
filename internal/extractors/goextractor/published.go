package goextractor

import (
	"go/ast"
	"go/build/constraint"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Published libraries.
//
// A Go module is published by being reachable: nothing in go.mod says whether other
// projects require it. What says it is the module's path, which has to start with a
// host for `go get` to fetch it, and that the repository builds no program. A
// repository with a program is that program's: the modules it is split into (a
// staging tree, the common code of several services, a tooling module) have their
// callers beside them, and an exported function only tests call there is a finding.
// Where the two disagree the module is not published. Read as a library, a program's
// module hides true findings; read as a program's, a library's are only noise.

// publishedPackages returns the packages, by import path, that a project outside the
// repository can import from a published library.
func publishedPackages(parsedPkgs map[string]*parsedPkg, mods goModules) map[string]bool {
	for _, pp := range parsedPkgs {
		if builtByGo(pp.dir) && !mods.isSide(pp.dir) && hasProgram(pp) {
			return nil
		}
	}
	unreleased := mods.unreleased()
	out := map[string]bool{}
	for importPath, pp := range parsedPkgs {
		mod, ok := mods.moduleOf(pp.dir)
		if !ok || !hasHost(mod.path) || unreleased[mod.path] {
			continue
		}
		if builtByGo(pp.dir) && !hasElement(importPath, "internal") && !mods.isSide(pp.dir) && importable(pp) {
			out[importPath] = true
		}
	}
	return out
}

// isSide reports whether a directory holds examples, tools or tests of the module
// around it. The directory is judged by its place in the outermost module that holds
// it: an examples module nested in a library is the library's example, and a
// repository whose own name says example is not an example of anything.
func (m goModules) isSide(dir string) bool {
	outermost := ""
	for _, mod := range m.list {
		if mod.holds(dir) && (outermost == "" || len(mod.dir) < len(outermost)) {
			outermost = mod.dir
		}
	}
	rel := dir
	if outermost != "." && outermost != "" {
		rel = strings.TrimPrefix(strings.TrimPrefix(dir, outermost), "/")
	}
	if rel == "." || rel == "" {
		return false
	}
	return facts.IsTestPath(rel) || facts.IsSidePath(rel+"/x.go")
}

// unreleased returns the modules a module of the repository requires at the version
// that stands for none, which only a replace directive or a go.work can satisfy. An
// examples or tools module replaces the library it belongs to, so its requirements
// say nothing.
func (m goModules) unreleased() map[string]bool {
	out := map[string]bool{}
	for _, mod := range m.list {
		if m.isSide(mod.dir) {
			continue
		}
		for _, r := range mod.unreleased {
			out[r] = true
		}
	}
	return out
}

// isNoRelease reports a version that no release carries: v0.0.0, and the pseudo-version
// `go mod tidy` writes for a module it only finds through a replace.
func isNoRelease(version string) bool {
	return version == "v0.0.0" || version == "v0.0.0-00010101000000-000000000000"
}

// hasHost reports whether a module path starts with a host name a registered domain
// can be. The names RFC 2606 and RFC 6762 reserve never resolve to one.
func hasHost(modulePath string) bool {
	host, _, _ := strings.Cut(modulePath, "/")
	i := strings.LastIndexByte(host, '.')
	if i <= 0 {
		return false
	}
	switch host {
	case "example.com", "example.org", "example.net":
		return false
	}
	switch host[i+1:] {
	case "", "example", "test", "invalid", "localhost", "local":
		return false
	}
	return true
}

// builtByGo reports whether the go command's ./... takes in a directory: it leaves out
// testdata, vendor, and any directory whose name starts with a dot or an underscore.
func builtByGo(dir string) bool {
	if dir == "." {
		return true
	}
	for _, seg := range strings.Split(dir, "/") {
		if seg == "testdata" || seg == "vendor" || strings.HasPrefix(seg, "_") || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

func hasElement(importPath, elem string) bool {
	for _, seg := range strings.Split(importPath, "/") {
		if seg == elem {
			return true
		}
	}
	return false
}

// hasProgram reports whether a directory holds a main a build includes.
func hasProgram(pp *parsedPkg) bool {
	for _, f := range pp.parsedFiles {
		if f.Name.Name != "main" || buildIgnored(f) {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
				return true
			}
		}
	}
	return false
}

// importable reports whether a directory holds a package another one can import.
func importable(pp *parsedPkg) bool {
	for _, f := range pp.parsedFiles {
		if f.Name.Name != "main" && !buildIgnored(f) {
			return true
		}
	}
	return false
}

// buildIgnored reports whether a file's build constraint needs the tag `ignore`, which
// the go command documents as the way to keep a file out of every build: a generator
// run by name with `go run`.
func buildIgnored(f *ast.File) bool {
	for _, group := range f.Comments {
		if group.Pos() > f.Package {
			break
		}
		for _, c := range group.List {
			if !constraint.IsGoBuild(c.Text) && !constraint.IsPlusBuild(c.Text) {
				continue
			}
			if expr, err := constraint.Parse(c.Text); err == nil && needsTag(expr, "ignore") {
				return true
			}
		}
	}
	return false
}

// needsTag reports whether a build constraint holds only where the tag does.
func needsTag(expr constraint.Expr, tag string) bool {
	switch x := expr.(type) {
	case *constraint.TagExpr:
		return x.Tag == tag
	case *constraint.AndExpr:
		return needsTag(x.X, tag) || needsTag(x.Y, tag)
	case *constraint.OrExpr:
		return needsTag(x.X, tag) && needsTag(x.Y, tag)
	}
	return false
}
