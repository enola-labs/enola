package cppextractor

import (
	"slices"
	"testing"
)

// Each in-loop call records how many arguments it passes, so the analyzer can tell
// which overload it reaches; a target called with two counts records none.
func TestCppScalingLoopCallsRecordTheirArgumentCount(t *testing.T) {
	f := cppLoopFn(t, "void pnt(double u, double v, double w, double *p);\nvoid pnt(const double *sf, double *p);\nvoid mix(int a);\nvoid mix(int a, int b);\n"+
		"void run(int n) {\n  double p[3];\n  for (int i = 0; i < n; i++) { pnt(1, 2, 3, p); work(); mix(i); mix(i, i); }\n}")
	calls := f.PropStrings("calls_in_scaling_loop")
	args, _ := f.PropAny("calls_in_scaling_loop_args").([]int)
	if len(args) != len(calls) {
		t.Fatalf("calls_in_scaling_loop %v and calls_in_scaling_loop_args %v are not parallel", calls, args)
	}
	want := map[string]int{"pkg.pnt": 4, "pkg.work": 0, "pkg.mix": -1}
	for name, n := range want {
		i := slices.Index(calls, name)
		if i < 0 {
			t.Errorf("%s not in calls_in_scaling_loop %v", name, calls)
			continue
		}
		if args[i] != n {
			t.Errorf("%s: %d arguments recorded, want %d", name, args[i], n)
		}
	}
}

// A declaration records the fewest arguments a call can pass where that is not its
// parameter count: defaults, a C-style `...`, or a pack.
func TestCppCallableRecordsItsFewestArguments(t *testing.T) {
	ff := extractProject(t, map[string]string{"pkg/p.cpp": "void plain(int a, int b) {}\n" +
		"void defaults(int a, int b = 1, int c = 2) {}\n" +
		"void cstyle(const char *f, ...) {}\n" +
		"template <typename... Ts> void pack(int a, Ts... rest) {}\n"})
	for _, tc := range []struct {
		name     string
		min      int // -1: no parameter_min
		variadic bool
	}{
		{"pkg.plain", -1, false},
		{"pkg.defaults", 1, false},
		{"pkg.cstyle", 1, true},
		{"pkg.pack", 1, true},
	} {
		f, ok := findFact(ff, tc.name)
		if !ok {
			t.Fatalf("missing %s; got %v", tc.name, factNames(ff))
		}
		v, has := f.PropAny("parameter_min").(int)
		if tc.min < 0 && has {
			t.Errorf("%s: parameter_min %d, want none", tc.name, v)
		}
		if tc.min >= 0 && (!has || v != tc.min) {
			t.Errorf("%s: parameter_min %v (present %v), want %d", tc.name, v, has, tc.min)
		}
		if got := f.PropBool("parameter_variadic"); got != tc.variadic {
			t.Errorf("%s: parameter_variadic %v, want %v", tc.name, got, tc.variadic)
		}
	}
}
