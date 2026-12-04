package kotlinextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Container-managed stereotypes. A class the container finds by scanning for its
// annotation is instantiated by the container, and the methods it dispatches to
// (an exception handler, an event listener, a request mapping) are called by it: no
// code of the repository names the class. The props match the Java extractor's
// (javaextractor/spring.go), which the dead-code check reads as an entry point.
//
// Annotations are matched by simple name, and the simple names are common ones: a
// Dagger component is a @Component too, and a project can declare its own @Service.
// So the annotation must be imported from the container's packages, by name or with
// a wildcard; an unimported one is someone else's.

const springPackage = "org.springframework."

// springStereotypes maps a stereotype annotation to its component role, most
// specific first: a @RestController is also a @Controller, and both are components.
var springStereotypes = []struct{ annotation, role string }{
	{"RestController", "controller"},
	{"Controller", "controller"},
	{"Service", "service"},
	{"Repository", "repository"},
	{"Configuration", "configuration"},
	{"SpringBootApplication", "configuration"},
	{"AutoConfiguration", "configuration"},
	{"RestControllerAdvice", "controller_advice"},
	{"ControllerAdvice", "controller_advice"},
	{"Component", "component"},
}

// springDataRepositories are the repository interfaces the container implements
// for an interface extending one.
var springDataRepositories = map[string]bool{
	"JpaRepository": true, "CrudRepository": true, "PagingAndSortingRepository": true,
	"ReactiveCrudRepository": true, "CoroutineCrudRepository": true, "MongoRepository": true,
	"ListCrudRepository": true, "Repository": true,
}

// addSpringProps tags a class or interface with the stereotype it carries, when
// the annotation is the container's.
func (w *astWalker) addSpringProps(f *facts.Fact, symbolKind string, annotations, supertypes []string) {
	if symbolKind == facts.SymbolClass {
		for _, s := range springStereotypes {
			if containsAnnotation(annotations, s.annotation) && w.fromSpring(s.annotation) {
				f.SetProp("framework", "spring")
				f.SetProp("component", s.role)
				// A container's @Component is not a Dagger component.
				f.DelProp("di_component")
				return
			}
		}
	}
	if symbolKind == facts.SymbolInterface {
		for _, st := range supertypes {
			if springDataRepositories[st] && w.fromSpring(st) {
				f.SetProp("framework", "spring")
				f.SetProp("component", "repository")
				return
			}
		}
	}
}

// fromSpring reports whether the file imports simple from the container's
// packages, by its name or through a wildcard.
func (w *astWalker) fromSpring(simple string) bool {
	if q, ok := w.extImports[simple]; ok {
		return strings.HasPrefix(q, springPackage)
	}
	if _, ok := w.importMap[simple]; ok {
		return false // imported from somewhere else, the repository included
	}
	for _, wc := range w.wildcards {
		if strings.HasPrefix(wc+".", springPackage) {
			return true
		}
	}
	return false
}
