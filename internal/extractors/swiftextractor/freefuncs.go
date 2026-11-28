package swiftextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// A bare call `compute()` is written by the walk as a call into the caller's own
// module, `<module>.compute`, which binds when the module declares the function.
// A free function of another target, which the file reaches through `import Lib`,
// is not in the caller's module, so the edge named a function that does not exist.
// resolveFreeFunctionCalls binds such a call to the top-level function of that name
// the file can see, by the rule a type name follows (typevisibility.go): the
// modules the file's module imports first, then the modules those re-export. A name
// that several visible modules declare stays unbound, as written.
func resolveFreeFunctionCalls(allFacts []facts.Fact, index *swiftIndexes, vis *swiftTypeVisibility) {
	declared := make(map[string]bool, len(allFacts))
	for i := range allFacts {
		if allFacts[i].Kind == facts.KindSymbol {
			declared[allFacts[i].Name] = true
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || len(f.Relations) == 0 {
			continue
		}
		own := vis.moduleOf(f.File)
		var renamed map[string]string
		for j := range f.Relations {
			r := &f.Relations[j]
			if r.Kind != facts.RelCalls || declared[r.Target] {
				continue
			}
			name, ok := strings.CutPrefix(r.Target, own+".")
			if !ok || name == "" || strings.Contains(name, ".") {
				continue
			}
			target := visibleFunction(f, name, index.forFile(f.File).funcs[name], vis)
			if target == "" {
				continue
			}
			if renamed == nil {
				renamed = map[string]string{}
			}
			renamed[r.Target] = target
			r.Target = target
		}
		if renamed != nil {
			renameLoopCalls(f, renamed)
		}
	}
}

// visibleFunction returns the one function named name among decls (qualified
// "<module>.<name>" names) that the file declaring from sees, or "".
func visibleFunction(from *facts.Fact, name string, decls []string, vis *swiftTypeVisibility) string {
	if len(decls) == 0 {
		return ""
	}
	sites := make([]swiftTypeDeclSite, 0, len(decls))
	for _, d := range decls {
		dir, ok := strings.CutSuffix(d, "."+name)
		if !ok {
			continue
		}
		sites = append(sites, swiftTypeDeclSite{dir: dir, topLevel: true})
	}
	dir := vis.resolve(from, sites)
	if dir == "" {
		return ""
	}
	return dir + "." + name
}

// renameLoopCalls moves calls_in_loop entries to the function the edge now binds.
func renameLoopCalls(f *facts.Fact, renamed map[string]string) {
	list, ok := f.PropAny("calls_in_loop").([]string)
	if !ok {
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
