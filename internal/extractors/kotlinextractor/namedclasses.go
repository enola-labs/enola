package kotlinextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A class can be used by its fully qualified name alone: a resource file registers it
// (jvmsrc.RegistrationFile), or code loads it by name, `Class.forName("a.b.Type")`.

// propNamedClasses lists the fully qualified class names a declaration writes as whole
// string literals. It does not leave the extractor.
const propNamedClasses = "named_classes"

// noteNamedClass records a string literal that is exactly the fully qualified name of
// a class. Test code, an annotation's argument (a condition over classes, not a use of
// them), a part of a longer string and a logger's name are left out.
func (w *astWalker) noteNamedClass(lit *sitter.Node) {
	text := strings.Trim(nodeText(lit, w.src), `"`)
	if strings.Contains(strings.ReplaceAll(text, `\$`, ""), "$") {
		return // a template, whose value is not written here
	}
	fqn, ok := jvmsrc.QualifiedClassName(strings.ReplaceAll(text, `\$`, "$"))
	if !ok || jvmsrc.IsTestSource(w.relFile) || facts.IsTestPath(w.relFile) {
		return
	}
	owner := w.currentOwner()
	if owner == noOwner {
		return
	}
	if p := lit.Parent(); p != nil && kindOf(p) == "binary_expression" {
		return // `"a.b.Type" + suffix` is another string
	}
	for p := lit.Parent(); p != nil && kindOf(p) != "block" && kindOf(p) != "class_body"; p = p.Parent() {
		switch kindOf(p) {
		case "annotation":
			return
		case "call_expression":
			if name, _ := calleeName(firstNamedChild(p), w.src); strings.HasPrefix(name, "getLog") {
				return
			}
		}
	}
	notes, _ := w.out[owner].PropAny(propNamedClasses).([]string)
	w.out[owner].SetProp(propNamedClasses, append(notes, fqn))
}

// resolveNamedClasses gives each declaration a names edge to the classes its string
// literals name, and returns the references of the files that register classes.
func resolveNamedClasses(repoPath string, files []string, packageDirs map[string][]string, all []facts.Fact) []facts.Fact {
	types := make(map[string]bool)
	for i := range all {
		switch all[i].PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolInterface:
			types[all[i].Name] = true
		}
	}
	// The longest declared package that leaves a class it declares.
	resolve := func(fqn string) string {
		for i := strings.LastIndexByte(fqn, '.'); i > 0; i = strings.LastIndexByte(fqn[:i], '.') {
			for _, dir := range packageDirs[fqn[:i]] {
				if name := dir + fqn[i:]; types[name] {
					return name
				}
			}
		}
		return ""
	}
	for i := range all {
		f := &all[i]
		notes, ok := f.PropAny(propNamedClasses).([]string)
		if !ok {
			continue
		}
		f.DelProp(propNamedClasses)
		for _, fqn := range notes {
			t := resolve(fqn)
			// A class naming itself is not used by that.
			if t == "" || t == f.Name || strings.HasPrefix(f.Name, t+".") || f.HasRelation(facts.RelNames, t) {
				continue
			}
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelNames, Target: t})
		}
	}
	return jvmsrc.RegistrationRefs(repoPath, files, "kotlin", resolve)
}
