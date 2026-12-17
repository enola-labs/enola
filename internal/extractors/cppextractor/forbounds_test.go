package cppextractor

import "testing"

// A for loop is fixed-count only when it both starts and stops at a constant.
func TestCppDescendingLoopToALiteralStillScales(t *testing.T) {
	scales := map[string]string{
		"descending from a variable": "void run(int n) {\n  for (int i = n - 1; i >= 0; i--) { db_query(); }\n}",
		"assigned from a variable":   "void run(int n) {\n  int k;\n  for (k = n; k > 0; --k) { db_query(); }\n}",
		"no initialiser":             "void run(int i) {\n  for (; i > 0; i--) { db_query(); }\n}",
	}
	for name, body := range scales {
		f := cppLoopFn(t, body)
		if got := intProp(t, f, "scaling_loop_depth"); got != 1 {
			t.Errorf("%s: scaling_loop_depth = %d, want 1", name, got)
		}
		if calls, _ := f.Props["calls_in_scaling_loop"].([]string); len(calls) == 0 {
			t.Errorf("%s: calls_in_scaling_loop is empty; the call runs once per element", name)
		}
	}
	constant := map[string]string{
		"literal to literal":       "void run() {\n  for (int i = 0; i < 3; i++) { work(); }\n}",
		"descending between two":   "void run() {\n  for (int i = 7; i >= 0; i--) { work(); }\n}",
		"two counters, both fixed": "void run() {\n  for (int a = 0, b = 1; a < 4; a++) { work(); }\n}",
	}
	for name, body := range constant {
		if got := intProp(t, cppLoopFn(t, body), "scaling_loop_depth"); got != 0 {
			t.Errorf("%s: scaling_loop_depth = %d, want 0", name, got)
		}
	}
}

// A loop that also stops when a counter reaches a fixed cap runs at most the cap's
// number of times: a Newton iteration `while (err > tol && iter < maxiter)`. Each part
// is checked; a cap or a counter that anything else can move keeps the loop scaling.
func TestCppCappedIterationLoopIsConstant(t *testing.T) {
	constant := map[string]string{
		"local cap":    "void run(double e) {\n  int iter = 1, maxiter = 20;\n  while (e > 1e-6 && iter < maxiter) { work(); e /= 2; iter++; }\n}",
		"literal cap":  "bool more();\nvoid run() {\n  int it = 0;\n  while (more() && it < 50) { work(); ++it; }\n}",
		"do-while":     "bool more();\nvoid run() {\n  int it = 0;\n  do { work(); it += 1; } while (more() && it <= 12);\n}",
		"const cap":    "bool more();\nvoid run() {\n  const int cap = 8;\n  int it = 0;\n  while (it < cap && more()) { work(); it++; }\n}",
		"for with cap": "bool more();\nvoid run() {\n  int it;\n  for (it = 0; more() && it < 10; it++) { work(); }\n}",
	}
	for name, body := range constant {
		if got := intProp(t, cppLoopFn(t, body), "scaling_loop_depth"); got != 0 {
			t.Errorf("%s: scaling_loop_depth = %d, want 0", name, got)
		}
	}
	scales := map[string]string{
		"cap is a parameter":       "bool more();\nvoid run(int n) {\n  int it = 0;\n  while (more() && it < n) { work(); it++; }\n}",
		"cap reassigned":           "bool more();\nint limit();\nvoid run() {\n  int it = 0, cap = 20;\n  cap = limit();\n  while (more() && it < cap) { work(); it++; }\n}",
		"counter starts anywhere":  "bool more();\nvoid run(int s) {\n  int it = s, cap = 20;\n  while (more() && it < cap) { work(); it++; }\n}",
		"conditional step":         "bool more();\nbool ok();\nvoid run() {\n  int it = 0, cap = 20;\n  while (more() && it < cap) { if (ok()) it++; work(); }\n}",
		"counter handed to a call": "bool more();\nvoid step(int &k);\nvoid run() {\n  int it = 0, cap = 20;\n  while (more() && it < cap) { step(it); it++; work(); }\n}",
		"continue skips the step":  "bool more();\nbool skip();\nvoid run() {\n  int it = 0, cap = 20;\n  while (more() && it < cap) { if (skip()) continue; work(); it++; }\n}",
		"cap only in a disjunct":   "bool more();\nvoid run() {\n  int it = 0, cap = 20;\n  while (more() || it < cap) { work(); it++; }\n}",
		// A macro bound is a counted loop's, and the for rule does not read one as fixed.
		"macro cap":     "bool more();\nvoid run() {\n  int it = 0;\n  while (more() && it < MAX_ITER) { work(); it++; }\n}",
		"counted for":   "void run() {\n  int i;\n  for (i = 0; i < HASH_SIZE; ++i) { work(); }\n}",
		"counted while": "void run() {\n  int it = 0, cap = 20;\n  while (it < cap) { work(); it++; }\n}",
	}
	for name, body := range scales {
		if got := intProp(t, cppLoopFn(t, body), "scaling_loop_depth"); got != 1 {
			t.Errorf("%s: scaling_loop_depth = %d, want 1", name, got)
		}
	}
}
