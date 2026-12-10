package jvmsrc

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Spring reads its annotations through other annotations: an annotation type
// annotated @EventListener is an event listener wherever it is put, and an
// application can name its startup hook `@AfterStartUp` and never write
// @EventListener on a method at all. A walker sees one file and cannot tell what
// an annotation it does not declare stands for, so it marks the annotation types
// that carry an entry annotation with PropSpringEntryMeta, and
// ResolveSpringEntryMeta gives the methods that use one, on a class Spring scans,
// the mark the entry annotation itself would have given them.

// Spring also reads the entry annotations of the methods a bean inherits: a listener
// declared once on an abstract base runs on every bean that extends it, and the
// base is no component itself. A walker cannot see a class's subclasses, so it marks
// an entry-annotated method on a class Spring does not scan with
// PropSpringEntryUnscoped, and ResolveSpringEntryMeta decides it here.

// PropSpringEntryUnscoped marks, until ResolveSpringEntryMeta removes it, a method
// carrying an entry annotation on a class that is no component itself.
const PropSpringEntryUnscoped = "spring_entry_unscoped"

// PropSpringEntryMeta marks an annotation type that carries one of the method
// annotations Spring calls a bean's method through, so a method annotated with it
// is called the same way.
const PropSpringEntryMeta = "spring_entry_meta"

// ResolveSpringEntryMeta runs once every annotation use is a RelNames edge to the
// repository type it names and every supertype an implements edge to the one it
// names. It closes the marks over annotation types annotated with a marked one,
// then marks framework_registered each method that carries an entry annotation,
// directly or through a marked type, on a class Spring scans: a component of any
// stereotype, or a supertype of one at any depth.
func ResolveSpringEntryMeta(all []facts.Fact) {
	meta := map[string]bool{}
	var annotationTypes []int
	components := map[string]bool{}
	supers := map[string][]string{}
	unscoped := false
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if f.PropBool("annotation_class") {
			annotationTypes = append(annotationTypes, i)
			if f.PropBool(PropSpringEntryMeta) {
				meta[f.Name] = true
			}
		}
		if f.PropString("component") != "" {
			components[f.Name] = true
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelImplements {
				supers[f.Name] = append(supers[f.Name], r.Target)
			}
		}
		unscoped = unscoped || f.PropBool(PropSpringEntryUnscoped)
	}
	if len(meta) == 0 && !unscoped {
		return
	}
	scanned := scannedTypes(components, supers)
	// An annotation type annotated with a marked one is marked too, to any depth.
	for changed := true; changed; {
		changed = false
		for _, i := range annotationTypes {
			f := &all[i]
			if meta[f.Name] || !namesAny(f, meta) {
				continue
			}
			f.SetProp(PropSpringEntryMeta, true)
			meta[f.Name] = true
			changed = true
		}
	}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolMethod {
			continue
		}
		entry := f.PropBool(PropSpringEntryUnscoped)
		if entry {
			f.DelProp(PropSpringEntryUnscoped)
		}
		if f.PropBool("framework_registered") {
			continue
		}
		dot := strings.LastIndexByte(f.Name, '.')
		if dot < 0 || !scanned[f.Name[:dot]] || (!entry && !namesAny(f, meta)) {
			continue
		}
		f.SetProp("framework_registered", true)
	}
}

// scannedTypes is every component and every supertype of one, to any depth: the
// types whose methods a bean has.
func scannedTypes(components map[string]bool, supers map[string][]string) map[string]bool {
	scanned := make(map[string]bool, len(components))
	var queue []string
	for c := range components {
		scanned[c] = true
		queue = append(queue, c)
	}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		for _, s := range supers[t] {
			if !scanned[s] {
				scanned[s] = true
				queue = append(queue, s)
			}
		}
	}
	return scanned
}

func namesAny(f *facts.Fact, targets map[string]bool) bool {
	for _, r := range f.Relations {
		if r.Kind == facts.RelNames && targets[r.Target] {
			return true
		}
	}
	return false
}
