package kotlinextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// JMH benchmarks. The harness finds a class by its @Benchmark methods and builds it
// itself, from code its annotation processor generates, and calls the methods and
// their @Setup and @TearDown fixtures: no code of the repository names either. The
// class is a scanned plugin and the methods are the harness's to call, the props the
// dead-code check reads as entry points (as javaextractor/jmh.go sets them).

const jmhPackage = "org.openjdk.jmh."

// jmhMethods are the method annotations the harness calls.
var jmhMethods = []string{"Benchmark", "Setup", "TearDown"}

// jmhMethod marks a method the harness calls, and the class it is in.
func (w *astWalker) jmhMethod(f *facts.Fact, annotations []string) {
	if !slices.ContainsFunc(jmhMethods, func(a string) bool {
		return containsAnnotation(annotations, a) && w.fromPackage(a, jmhPackage)
	}) {
		return
	}
	f.SetProp("framework_registered", true)
	owner := w.currentOwner()
	if owner == noOwner || w.out[owner].Kind != facts.KindSymbol {
		return
	}
	if w.out[owner].PropString("symbol_kind") == facts.SymbolClass {
		w.out[owner].SetProp("scanned_plugin", true)
	}
}

// fromPackage reports whether the file imports simple from under prefix, by its
// name or through a wildcard.
func (w *astWalker) fromPackage(simple, prefix string) bool {
	if q, ok := w.extImports[simple]; ok {
		return strings.HasPrefix(q, prefix)
	}
	if _, ok := w.importMap[simple]; ok {
		return false // imported from somewhere else, the repository included
	}
	for _, wc := range w.wildcards {
		if strings.HasPrefix(wc+".", prefix) {
			return true
		}
	}
	return false
}
