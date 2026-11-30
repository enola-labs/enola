package dartextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// disambiguateDartTypes gives a class, mixin, enum, extension, extension type or
// typedef its file's namespace when another file of its directory declares a type of
// the same name. A directory is no Dart namespace, so the two are distinct
// declarations of distinct libraries (routinely a private `_State` per screen, or the
// alternatives of a conditional import), and one name would make them one node. Every
// declaration of such a name is renamed, so the result does not depend on file order
// and no other file changes it. Members follow their type.
func disambiguateDartTypes(all []facts.Fact) {
	first := map[string]string{}
	shared := map[string]bool{}
	for i := range all {
		f := &all[i]
		if !dartTypeSymbol(f) {
			continue
		}
		if prior, ok := first[f.Name]; !ok {
			first[f.Name] = f.File
		} else if prior != f.File {
			shared[f.Name] = true
		}
	}
	if len(shared) == 0 {
		return
	}
	renamed := map[string]map[string]string{}
	taken := map[string]bool{}
	for i := range all {
		f := &all[i]
		if !dartTypeSymbol(f) || !shared[f.Name] {
			continue
		}
		short, ok := strings.CutPrefix(f.Name, dartDirName(f.File))
		if !ok || strings.Contains(short, ".") {
			continue
		}
		if renamed[f.File] == nil {
			renamed[f.File] = map[string]string{}
		}
		name := strings.TrimSuffix(f.File, ".dart") + "." + short
		renamed[f.File][short], taken[name] = name, false
	}
	// `lib/a.Box`, the Box of lib/a.dart, is also what a Box in the directory lib/a is
	// named; where one is, the file name keeps its extension.
	for i := range all {
		if f := &all[i]; f.Kind == facts.KindSymbol && !shared[f.Name] {
			if _, wanted := taken[f.Name]; wanted {
				taken[f.Name] = true
			}
		}
	}
	for file, names := range renamed {
		for short, name := range names {
			if taken[name] {
				names[short] = file + "." + short
			}
		}
	}
	for i := range all {
		if f := &all[i]; renamed[f.File] != nil {
			renameDartTypes(f, renamed[f.File])
		}
	}
}

func dartTypeSymbol(f *facts.Fact) bool {
	if f.Kind != facts.KindSymbol {
		return false
	}
	switch f.PropString("symbol_kind") {
	case facts.SymbolClass, facts.SymbolInterface, facts.SymbolEnum, facts.SymbolType:
		return true
	}
	return false
}

// renameDartTypes rewrites what the walker named under the directory in a file that
// declares renamed types: the types and their members, and the file's own bound
// references to those. A spelled name (`Box`, `this.open`, `p.Box`) is left alone; it
// binds to the renamed declaration by scope.
func renameDartTypes(f *facts.Fact, names map[string]string) {
	dir := dartDirName(f.File)
	rename := func(s string) string {
		short, ok := strings.CutPrefix(s, dir)
		if !ok {
			return s
		}
		rest := ""
		if dot := strings.IndexByte(short, '.'); dot >= 0 {
			short, rest = short[:dot], short[dot:]
		}
		if to, ok := names[short]; ok {
			return to + rest
		}
		return s
	}
	bound := func(s string) string {
		if target, lexical := strings.CutPrefix(s, "@lexical:"); lexical {
			return "@lexical:" + rename(target)
		}
		return s
	}
	switch f.Kind {
	case facts.KindSymbol:
		f.Name = rename(f.Name)
	case facts.KindStorage:
		if class := f.PropString("class"); class != "" {
			f.SetProp("class", rename(class))
		}
	case facts.KindRoute:
		if caller := f.PropString(facts.PropCaller); caller != "" {
			f.SetProp(facts.PropCaller, rename(caller))
		}
	case facts.KindFileRef:
		values, _ := f.Props["dart_values"].([]any)
		for _, v := range values {
			if decl, ok := v.(map[string]any); ok {
				if owner, _ := decl["owner"].(string); owner != "" {
					decl["owner"] = rename(owner)
				}
			}
		}
	}
	for j := range f.Relations {
		rel := &f.Relations[j]
		switch rel.Kind {
		case facts.RelDeclares, facts.RelNames:
			rel.Target = rename(rel.Target)
		default:
			rel.Target = bound(rel.Target)
		}
	}
	for _, prop := range []string{"calls_in_loop", "calls_in_scaling_loop", "io_calls"} {
		if calls, ok := f.Props[prop].([]string); ok {
			for k := range calls {
				calls[k] = bound(calls[k])
			}
		}
	}
	if paths, ok := f.Props["call_receivers"].(map[string][]string); ok {
		rewritten := make(map[string][]string, len(paths))
		for target, aliases := range paths {
			rewritten[bound(target)] = aliases
		}
		f.Props["call_receivers"] = rewritten
	}
}
