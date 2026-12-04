package kotlinextractor

import "testing"

// A class with JMH benchmarks is the harness's to build, and its benchmarks and
// fixtures are the harness's to call. The same annotations from elsewhere are not.
func TestJMH_BenchmarksAreEntryPoints(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/benchmark/kotlin/app/bench/Browse.kt": `package app.bench

import org.openjdk.jmh.annotations.Benchmark
import org.openjdk.jmh.annotations.Setup

open class BrowseBenchmark : AbstractBenchmark() {
  @Setup
  fun prepare() {}

  @Benchmark
  fun browse() {}

  fun helper() {}
}
`,
		"src/main/kotlin/app/own/Mine.kt": `package app.own

annotation class Benchmark

class NotJmh {
  @Benchmark
  fun timed() {}
}
`,
	})
	if f := kotlinSymbol(ff, ".BrowseBenchmark"); f == nil || !f.PropBool("scanned_plugin") {
		t.Errorf("BrowseBenchmark: want scanned_plugin")
	}
	for _, m := range []string{".BrowseBenchmark.prepare", ".BrowseBenchmark.browse"} {
		if f := kotlinSymbol(ff, m); f == nil || !f.PropBool("framework_registered") {
			t.Errorf("%s: want framework_registered", m)
		}
	}
	for _, m := range []string{".BrowseBenchmark.helper", ".NotJmh.timed"} {
		if f := kotlinSymbol(ff, m); f == nil || f.PropBool("framework_registered") {
			t.Errorf("%s: want a plain method", m)
		}
	}
	if f := kotlinSymbol(ff, ".NotJmh"); f == nil || f.PropBool("scanned_plugin") {
		t.Errorf("NotJmh: want no scanned_plugin")
	}
}
