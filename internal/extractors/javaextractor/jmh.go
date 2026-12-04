package javaextractor

import "github.com/enola-labs/enola/internal/facts"

// JMH benchmarks. The harness finds a class by its @Benchmark methods and builds it
// itself, from code its annotation processor generates, and calls the methods and
// their @Setup and @TearDown fixtures: no code of the repository names either. The
// class is a scanned plugin and the methods are the harness's to call, as for
// Kotlin (kotlinextractor/jmh.go).

// jmhMethods are the method annotations the harness calls.
var jmhMethods = []string{"Benchmark", "Setup", "TearDown"}

// jmhMethod marks the method at methodIdx when the harness calls it, and the class
// it is declared in.
func (w *astWalker) jmhMethod(methodIdx int, annotations []javaAnnotation) {
	called := false
	for _, a := range jmhMethods {
		if hasAnnotation(annotations, a) && w.importedAs(a, "org.openjdk.jmh.annotations."+a) {
			called = true
			break
		}
	}
	if !called {
		return
	}
	w.out[methodIdx].SetProp("framework_registered", true)
	if n := len(w.ownerStack); n >= 2 {
		if class := &w.out[w.ownerStack[n-2]]; class.Kind == facts.KindSymbol && class.PropString("symbol_kind") == facts.SymbolClass {
			class.SetProp("scanned_plugin", true)
		}
	}
}
