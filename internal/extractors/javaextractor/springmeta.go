package javaextractor

import (
	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
)

// propSpringEntryMeta marks an annotation type standing for an entry annotation
// (jvmsrc.ResolveSpringEntryMeta).
const propSpringEntryMeta = jvmsrc.PropSpringEntryMeta

// markSpringEntryMeta marks an annotation type declaration whose own annotations
// include an entry annotation.
func markSpringEntryMeta(f *facts.Fact, annotations []javaAnnotation) {
	if hasAnnotation(annotations, springBeanHostCalls...) {
		f.SetProp(propSpringEntryMeta, true)
	}
}
