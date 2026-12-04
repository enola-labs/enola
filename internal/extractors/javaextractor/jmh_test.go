package javaextractor

import "testing"

// A class with JMH benchmarks is the harness's to build, and its benchmarks and
// fixtures are the harness's to call. The same annotation names from elsewhere are
// not.
func TestJMH_BenchmarksAreEntryPoints(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/bench/BrowseBenchmark.java": `package app.bench;

import org.openjdk.jmh.annotations.Benchmark;
import org.openjdk.jmh.annotations.Setup;
import org.openjdk.jmh.annotations.TearDown;

public class BrowseBenchmark {
    @Setup public void prepare() {}
    @TearDown public void cleanup() {}
    @Benchmark public void browse() {}
    public void helper() {}
}
`,
		"app/bench/Star.java": `package app.bench;

import org.openjdk.jmh.annotations.*;

public class StarBenchmark {
    @Benchmark public void run() {}
}
`,
		"app/own/NotJmh.java": `package app.own;

public class NotJmh {
    @Benchmark public void timed() {}
}
`,
	})
	for _, n := range []string{"app/bench.BrowseBenchmark", "app/bench.StarBenchmark"} {
		if got := propOf(t, ff, n, "scanned_plugin"); got != true {
			t.Errorf("%s scanned_plugin = %v, want true", n, got)
		}
	}
	for _, n := range []string{"app/bench.BrowseBenchmark.prepare", "app/bench.BrowseBenchmark.cleanup", "app/bench.BrowseBenchmark.browse", "app/bench.StarBenchmark.run"} {
		if got := propOf(t, ff, n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
	}
	for _, n := range []string{"app/bench.BrowseBenchmark.helper", "app/own.NotJmh.timed"} {
		if got := propOf(t, ff, n, "framework_registered"); got != nil {
			t.Errorf("%s framework_registered = %v, want none", n, got)
		}
	}
	if got := propOf(t, ff, "app/own.NotJmh", "scanned_plugin"); got != nil {
		t.Errorf("NotJmh scanned_plugin = %v, want none", got)
	}
}
