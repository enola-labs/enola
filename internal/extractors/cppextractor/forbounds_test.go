package cppextractor

import (
	"testing"

	cpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"

	sitter "github.com/enola-labs/enola/internal/treesitter"
)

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

// A loop whose counter indexes a fixed local array every iteration runs at most the
// array's length times: a per-element loop over shape functions bounded by a call.
func TestCppArrayBoundedLoopIsConstant(t *testing.T) {
	constant := map[string]string{
		"shape functions": "int count();\nvoid *node(int j);\nvoid run() {\n  double x = 0, sf[1256];\n  for (int j = 0; j < count(); j++) { x += sf[j] * use(node(j)); }\n}",
		"writes a buffer": "int count();\nvoid run(unsigned *col) {\n  unsigned char r[100];\n  int npe = count();\n  for (int i = 0; i < npe; i++) { r[i] = red(col[i]); }\n}",
		"first dimension": "int count();\nvoid run() {\n  double v[4][3];\n  for (int j = 0; j < count(); j++) { v[j][0] = work(); }\n}",
		"while with step": "bool more();\nvoid run() {\n  int buf[16];\n  int k = 0;\n  while (more()) { buf[k] = work(); k++; }\n}",
	}
	for name, body := range constant {
		if got := intProp(t, cppLoopFn(t, body), "scaling_loop_depth"); got != 0 {
			t.Errorf("%s: scaling_loop_depth = %d, want 0", name, got)
		}
	}
	scales := map[string]string{
		"array is a parameter":     "int count();\nvoid run(double sf[8]) {\n  double x = 0;\n  for (int j = 0; j < count(); j++) { x += sf[j]; }\n}",
		"index only in a branch":   "int count();\nbool ok();\nvoid run() {\n  double sf[8];\n  for (int j = 0; j < count(); j++) { if (ok()) sf[j] = 1; work(); }\n}",
		"continue skips the index": "int count();\nbool skip();\nvoid run() {\n  double sf[8];\n  for (int j = 0; j < count(); j++) { if (skip()) continue; sf[j] = 1; }\n}",
		"index after a short-cut":  "int count();\nbool ok();\nvoid run() {\n  double sf[8];\n  for (int j = 0; j < count(); j++) { if (ok() && sf[j] > 0) work(); }\n}",
		"size is not a number":     "int count();\nvoid run(int n) {\n  double sf[n];\n  for (int j = 0; j < count(); j++) { sf[j] = work(); }\n}",
		"a vector, not an array":   "int count();\nvoid run(int n) {\n  std::vector<double> sf(n);\n  for (int j = 0; j < count(); j++) { sf[j] = work(); }\n}",
		"offset index":             "int count();\nvoid run() {\n  double sf[8];\n  for (int j = 0; j < count(); j++) { sf[j + 1] = work(); }\n}",
		"counter reset":            "int count();\nbool again();\nvoid run() {\n  double sf[8];\n  for (int j = 0; j < count(); j++) { sf[j] = work(); if (again()) j = 0; }\n}",
		"counter handed by ref":    "int count();\nvoid step(int &k);\nvoid run() {\n  double sf[8];\n  for (int j = 0; j < count(); j++) { sf[j] = work(); step(j); }\n}",
		"counter starts anywhere":  "int count();\nvoid run(int s) {\n  double sf[8];\n  for (int j = s; j < count(); j++) { sf[j] = work(); }\n}",
	}
	for name, body := range scales {
		if got := intProp(t, cppLoopFn(t, body), "scaling_loop_depth"); got != 1 {
			t.Errorf("%s: scaling_loop_depth = %d, want 1", name, got)
		}
	}
}

// The functions that write a reference are read once per tree: a second loop of the
// file still sees them, and a second tree gets its own.
func TestCppReferenceWritersAreKeptPerTree(t *testing.T) {
	loop := "  double sf[8];\n  for (int j = 0; j < count(); j++) { sf[j] = work(); step(j); }\n"
	src := "int count();\nvoid step(int &k);\nvoid first() {\n" + loop + "}\nvoid run() {\n" + loop + "}"
	if got := intProp(t, cppLoopFn(t, src), "scaling_loop_depth"); got != 1 {
		t.Errorf("second loop of the file: scaling_loop_depth = %d, want 1", got)
	}

	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(cpp.Language())); err != nil {
		t.Fatal(err)
	}
	var kept cppRefWriters
	for _, c := range []struct {
		src  string
		want bool
	}{{"void step(int &k);", true}, {"void step(int k);", false}} {
		tree := parser.Parse([]byte(c.src), nil)
		defer tree.Close()
		if got := kept.of(kindsFor(langCpp), tree.RootNode(), []byte(c.src))["step"]; got != c.want {
			t.Errorf("%s: step writes its argument = %v, want %v", c.src, got, c.want)
		}
	}
}

func TestCppSizedArrayText(t *testing.T) {
	for _, c := range []struct {
		text, name string
		want       bool
	}{
		{"double pnt[3];", "pnt", true},
		{"int buf [ 100 ] = {0};", "buf", true},
		{"char x[8][3];", "x", true},
		{"int a; double pnt[\n3];", "pnt", true},
		{"int pnts[3]; pnt = q;", "pnt", false},
		{"int npnt[3];", "pnt", false},
		{"std::vector<int> pnt;", "pnt", false},
		{"int pnt[N];", "pnt", false},
		{"p = pnt[i]; int a[2];", "pnt", false},
	} {
		if got := cppSizedArrayText([]byte(c.text), c.name); got != c.want {
			t.Errorf("%q %s: got %v, want %v", c.text, c.name, got, c.want)
		}
	}
}
