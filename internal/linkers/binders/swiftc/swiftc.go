// Package swiftc binds a Swift call of a C function to the C declaration.
//
// A SwiftPM C target is a Clang module: a Swift file that writes `import CShim`
// calls the functions its headers declare by their bare names. The Swift extractor
// does not see C, so it writes such a call as one into the caller's own module
// (`Sources/Lib.shim_flush`), naming a function that does not exist; the C/C++
// extractor names the function by the target's module (`Sources/CShim.shim_flush`),
// which carries spm_target.
//
// A call binds only when its target names no symbol, through a C module the
// calling Swift module imports, and only when exactly one function of the name is
// declared among those modules. The edge is moved, not added beside the
// unresolvable one, and calls_in_loop follows.
package swiftc

import (
	"context"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// Binder implements plugin.Binder.
type Binder struct{}

// New returns the binder.
func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return "swift-c" }

// Stage is post-link: it resolves references within a repository.
func (b *Binder) Stage() plugin.BindStage { return plugin.StagePostLink }

type modKey struct{ repo, module string }

type funcKey struct{ repo, module, name string }

func isCFamily(lang string) bool { return lang == "c" || lang == "cpp" }

func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	all := store.FactsRef()
	cModules := map[modKey]bool{}
	for i := range all {
		f := &all[i]
		if f.Kind == facts.KindModule && isCFamily(f.PropString("language")) && f.PropString("spm_target") != "" {
			cModules[modKey{f.Repo, f.Name}] = true
		}
	}
	if len(cModules) == 0 {
		return nil
	}
	declared := map[modKey]bool{} // (repo, symbol name) of every symbol
	cFuncs := map[funcKey][]string{}
	imports := map[modKey][]string{} // Swift module -> the C modules it imports
	for i := range all {
		f := &all[i]
		switch f.Kind {
		case facts.KindSymbol:
			declared[modKey{f.Repo, f.Name}] = true
			if !isCFamily(f.PropString("language")) || f.PropString("symbol_kind") != facts.SymbolFunc {
				continue
			}
			mod, name, ok := splitLast(f.Name)
			if ok && cModules[modKey{f.Repo, mod}] {
				k := funcKey{f.Repo, mod, name}
				cFuncs[k] = append(cFuncs[k], f.Name)
			}
		case facts.KindDependency:
			if f.PropString("language") != "swift" {
				continue
			}
			from, _, ok := strings.Cut(f.Name, " -> ")
			if !ok {
				continue
			}
			for _, r := range f.Relations {
				if r.Kind == facts.RelImports && cModules[modKey{f.Repo, r.Target}] {
					k := modKey{f.Repo, from}
					if !slices.Contains(imports[k], r.Target) {
						imports[k] = append(imports[k], r.Target)
					}
				}
			}
		}
	}
	if len(cFuncs) == 0 || len(imports) == 0 {
		return nil
	}
	store.UpdateWhere(func(f *facts.Fact) {
		if f.Kind != facts.KindSymbol || f.PropString("language") != "swift" {
			return
		}
		var renamed map[string]string
		for j := range f.Relations {
			r := &f.Relations[j]
			if r.Kind != facts.RelCalls || declared[modKey{f.Repo, r.Target}] {
				continue
			}
			mod, name, ok := splitLast(r.Target)
			if !ok {
				continue
			}
			var hit []string
			for _, cm := range imports[modKey{f.Repo, mod}] {
				for _, t := range cFuncs[funcKey{f.Repo, cm, name}] {
					if !slices.Contains(hit, t) {
						hit = append(hit, t)
					}
				}
			}
			if len(hit) != 1 {
				continue // none, or ambiguous
			}
			if renamed == nil {
				renamed = map[string]string{}
			}
			renamed[r.Target] = hit[0]
			r.Target = hit[0]
		}
		if renamed != nil {
			renameLoopCalls(f, renamed)
		}
	})
	return nil
}

// splitLast splits "Sources/Lib.shim_flush" into its module and simple name. A name
// with a dot after the module's last path segment (a member, "Mod.Type.m") is no
// free function call.
func splitLast(name string) (mod, simple string, ok bool) {
	slash := strings.LastIndexByte(name, '/')
	dot := strings.IndexByte(name[slash+1:], '.')
	if dot < 0 {
		return "", "", false
	}
	dot += slash + 1
	mod, simple = name[:dot], name[dot+1:]
	if simple == "" || strings.Contains(simple, ".") {
		return "", "", false
	}
	return mod, simple, true
}

func renameLoopCalls(f *facts.Fact, renamed map[string]string) {
	// PropStrings, not a []string assertion: a fact read from the cache holds []any.
	list := f.PropStrings("calls_in_loop")
	if len(list) == 0 {
		return
	}
	out := make([]string, 0, len(list))
	for _, t := range list {
		if n, ok := renamed[t]; ok {
			t = n
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	f.SetProp("calls_in_loop", out)
}
