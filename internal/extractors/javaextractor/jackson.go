package javaextractor

import "github.com/enola-labs/enola/internal/facts"

// jacksonAnnotations are the annotations Jackson calls a method through while it reads
// or writes JSON. An enum's `@JsonCreator static X fromLabel(String s)` often has no
// other caller.
var jacksonAnnotations = []string{
	"JsonCreator", "JsonValue", "JsonAnyGetter", "JsonAnySetter", "JsonGetter", "JsonSetter", "JsonProperty",
}

// jacksonMethod marks a method Jackson calls. It runs inside a read or a write another
// entry began, so it is a callback and no entry point.
func (w *astWalker) jacksonMethod(owner int, annotations []javaAnnotation) {
	for _, a := range jacksonAnnotations {
		if hasAnnotation(annotations, a) && (w.importedFrom(a, "com.fasterxml.jackson.") || w.importedFrom(a, "tools.jackson.")) {
			w.out[owner].SetProp("framework_registered", true)
			w.out[owner].SetProp(facts.PropFrameworkCallback, true)
			return
		}
	}
}
