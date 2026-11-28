package cppextractor

import (
	"path"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// Every .metal file is a program of its own until it is linked into a library, and a
// repository has more than one library: two shaders of a module can both declare a
// vertexMain, or both define a VertexOut. Named alike they would be one symbol with
// the calls of both. Such a name is qualified with its file, as a C file's static is,
// and a reference to it is the one the referring file declares or includes.

// metalNames renames the symbols several files of one module declare.
type metalNames struct {
	moduleOf func(relFile string) string
	inc      *includeGraph
	declared map[string][]metalDecl // "<module>.<scoped name>" -> its declarations
	visible  map[string]map[string]bool
}

type metalDecl struct{ file, name string }

// qualifyMetalNames renames in place, per file, over the facts of the whole pass.
func qualifyMetalNames(perFile [][]facts.Fact, files []string, moduleOf func(string) string, inc *includeGraph) {
	n := &metalNames{moduleOf: moduleOf, inc: inc, declared: map[string][]metalDecl{}, visible: map[string]map[string]bool{}}
	for i, ff := range perFile {
		for j := range ff {
			n.declare(files[i], &ff[j])
		}
	}
	// What collides by its simple name, for a reference written without the module.
	byScoped := map[string][]metalDecl{}
	for key, decls := range n.declared {
		if !severalFiles(decls) {
			delete(n.declared, key)
			continue
		}
		_, scoped, _ := cutFactDir(key)
		byScoped[scoped] = append(byScoped[scoped], decls...)
	}
	if len(byScoped) == 0 {
		return
	}
	for i, ff := range perFile {
		for j := range ff {
			n.rename(files[i], &ff[j], byScoped)
		}
	}
}

func (n *metalNames) key(file, name string) (string, bool) {
	scoped, ok := strings.CutPrefix(name, factpath.Dir(file)+".")
	return n.moduleOf(file) + "." + scoped, ok
}

func (n *metalNames) declare(file string, f *facts.Fact) {
	if f.Kind != facts.KindSymbol || isPrototype(f) || !cfamily.IsMetal(file) {
		return
	}
	if _, internal := splitInternal(f.Name); internal {
		return
	}
	if key, ok := n.key(file, f.Name); ok {
		n.declared[key] = append(n.declared[key], metalDecl{file, f.Name})
	}
}

func isPrototype(f *facts.Fact) bool {
	k := f.PropString("symbol_kind")
	return (k == facts.SymbolFunc || k == facts.SymbolMethod) && f.PropAny("has_body") == nil
}

func severalFiles(decls []metalDecl) bool {
	for _, d := range decls {
		if d.file != decls[0].file {
			return true
		}
	}
	return false
}

// rename qualifies a fact that declares a name several files do, and points its
// references at the declaration its file sees.
func (n *metalNames) rename(file string, f *facts.Fact, byScoped map[string][]metalDecl) {
	if key, ok := n.key(file, f.Name); ok && f.Kind == facts.KindSymbol && len(n.declared[key]) > 0 && cfamily.IsMetal(file) && !isPrototype(f) {
		f.Name += n.qualifier(file)
	}
	prefix := factpath.Dir(file) + "."
	for i := range f.Relations {
		r := &f.Relations[i]
		if r.Kind == facts.RelDeclares || r.Kind == facts.RelImports {
			continue
		}
		if target := n.seen(file, byScoped[strings.TrimPrefix(r.Target, prefix)]); target != "" {
			r.Target = target
			if r.Kind == relCapitalizedCallCandidate {
				r.Kind = facts.RelInstantiates
			}
		}
	}
	for _, p := range []string{"calls_in_loop", "calls_in_scaling_loop"} {
		names, _ := f.PropAny(p).([]string)
		for i := range names {
			if target := n.seen(file, byScoped[strings.TrimPrefix(names[i], prefix)]); target != "" {
				names[i] = target
			}
		}
	}
}

// seen is the one declaration a file declares or includes, or "".
func (n *metalNames) seen(file string, decls []metalDecl) string {
	found := ""
	for _, d := range decls {
		if d.file == file {
			return d.name + n.qualifier(d.file)
		}
		if n.visible[file] == nil {
			n.visible[file] = n.inc.closure([]string{file})
		}
		if n.visible[file][d.file] {
			if found != "" && found != d.name+n.qualifier(d.file) {
				return ""
			}
			found = d.name + n.qualifier(d.file)
		}
	}
	return found
}

// qualifier is the `@<file>` a name gets: the file's path within its module, since a
// shader library names its files alike in directory after directory.
func (n *metalNames) qualifier(file string) string {
	rel := strings.TrimPrefix(file, n.moduleOf(file)+"/")
	rel = strings.TrimSuffix(rel, path.Ext(rel)) + strings.ReplaceAll(path.Ext(rel), ".", "_")
	return "@" + strings.NewReplacer("/", "_", ".", "_").Replace(rel)
}
