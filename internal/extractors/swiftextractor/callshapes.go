package swiftextractor

import (
	"path"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Three call shapes the walk records before it can know what a name is.
//
//   - `Digest(3)`: a capitalized callee is recorded as an instantiation, because a
//     type is what such a name almost always is. When no type of that name is
//     declared and a function the file sees is, the call is a call to it.
//   - `clock()` inside a type whose stored property `clock` holds a closure: the
//     walk binds a bare call to the module's free function of that name, which does
//     not exist. Swift looks the name up in the type first, so the call goes
//     through the property.
//   - `Lib.compute(1)`, `Swift.max(1, 2)`: the walk records the receiver of a
//     static-looking member call as a callee, which for a module name is no
//     declaration at all. The member call itself is resolved as before.
//
// fixCallShapes runs after the free-function pass, so a name it binds is one
// nothing else resolved.
func fixCallShapes(allFacts []facts.Fact, index *swiftIndexes, vis *swiftTypeVisibility) {
	declared := make(map[string]string, len(allFacts))
	types := map[string]bool{}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		kind := f.PropString("symbol_kind")
		declared[f.Name] = kind
		switch kind {
		case facts.SymbolClass, facts.SymbolStruct, facts.SymbolInterface, facts.SymbolType, facts.SymbolEnum:
			types[lastDotComponent(f.Name)] = true
		}
	}
	modules := swiftModuleNames(allFacts)
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef || len(f.Relations) == 0 {
			continue
		}
		own := vis.moduleOf(f.File)
		var renamed map[string]string
		out := f.Relations[:0]
		for _, r := range f.Relations {
			if _, known := declared[r.Target]; known {
				out = append(out, r)
				continue
			}
			switch r.Kind {
			case facts.RelInstantiates:
				name := strings.TrimPrefix(r.Target, own+".")
				if !strings.Contains(name, ".") && !types[name] {
					// A function calling its own name is a wrapper over a framework
					// overload (XCTUnwrap over XCTest's) far more often than recursion;
					// the call is left as written.
					if target := visibleFunction(f, name, index.forFile(f.File).funcs[name], vis); target != "" && target != f.Name {
						r = facts.Relation{Kind: facts.RelCalls, Target: target}
					}
				}
			case facts.RelCalls:
				if modules[r.Target] && !types[r.Target] {
					continue
				}
				if name, ok := strings.CutPrefix(r.Target, own+"."); ok && !strings.Contains(name, ".") {
					if prop := storedProperty(f, name, declared); prop != "" {
						if renamed == nil {
							renamed = map[string]string{}
						}
						renamed[r.Target] = prop
						r.Target = prop
					}
				}
			}
			if !containsRelation(out, r) {
				out = append(out, r)
			}
		}
		f.Relations = out
		if renamed != nil {
			renameLoopCalls(f, renamed)
		}
	}
}

// storedProperty returns the property named name of the type that declares the
// method f, or "" when f is no method or the type has no such property.
func storedProperty(f *facts.Fact, name string, declared map[string]string) string {
	if f.PropString("receiver") == "" {
		return ""
	}
	prop := ownerOf(f.Name) + "." + name
	switch declared[prop] {
	case facts.SymbolVariable, facts.SymbolConstant, facts.SymbolGetter:
		return prop
	}
	return ""
}

func containsRelation(rels []facts.Relation, r facts.Relation) bool {
	for _, x := range rels {
		if x == r {
			return true
		}
	}
	return false
}

// swiftPlatformModules are modules a Swift file names without importing them, or
// imports from the toolchain rather than the repository.
var swiftPlatformModules = []string{"Swift", "Darwin", "Glibc", "Musl", "WinSDK", "Foundation", "Dispatch", "_Concurrency", "ObjectiveC", "CoreFoundation"}

// swiftModuleNames returns the names a Swift file can qualify a call with: every
// module an import names, every target the repository declares, and the
// platform's own.
func swiftModuleNames(allFacts []facts.Fact) map[string]bool {
	out := map[string]bool{}
	for _, m := range swiftPlatformModules {
		out[m] = true
	}
	for i := range allFacts {
		f := &allFacts[i]
		switch f.Kind {
		case facts.KindDependency:
			for _, r := range f.Relations {
				if r.Kind == facts.RelImports {
					out[path.Base(r.Target)] = true
				}
			}
		case facts.KindModule:
			for _, p := range []string{"spm_target", "xcode_target"} {
				if name := f.PropString(p); name != "" {
					out[name] = true
				}
			}
		}
	}
	return out
}
