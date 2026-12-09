package cppextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A member whose stub body only one configuration compiles, cut out of its
// declaration by #if/#endif, stays a member, and so do the members after it, also
// inside an include guard, where the grammar reads the cut as the class's end.
func TestCppMemberWithAConditionalStubBodyStaysAMember(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"num/matrix.h": `#ifndef MATRIX_H
#define MATRIX_H
template <class scalar> class fullMatrix {
 public:
  void mult(const fullMatrix<scalar> &b, fullMatrix<scalar> &c) const
#if !defined(HAVE_BLAS)
  {
    mult_naive(b, c);
  }
#endif
  ;
  bool invertInPlace()
#if !defined(HAVE_LAPACK)
  {
    return false;
  }
#endif
  ;
  bool eig(int sort = 0)
#if !defined(HAVE_LAPACK)
  {
    return false;
  }
#endif
  ;
  scalar determinant() const;
  void reshape(int r, int c) { resize(r, c); }
  void resize(int r, int c) {}
};
#endif
`,
		"num/matrix.cpp": "#include \"matrix.h\"\ntemplate <> double fullMatrix<double>::determinant() const { return 0; }\n",
	})
	for _, name := range []string{"num.fullMatrix::mult", "num.fullMatrix::eig", "num.fullMatrix::invertInPlace", "num.fullMatrix::determinant", "num.fullMatrix::reshape"} {
		mustFact(t, ff, name)
	}
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && (f.Name == "num.eig" || f.Name == "num.reshape" || f.Name == "num.determinant") {
			t.Errorf("a member read as a free function: %s", f.Name)
		}
	}
}

func TestDeclarationBodyConditionalIsNarrow(t *testing.T) {
	for name, src := range map[string]string{
		"statement before":   "int a;\n#if X\n{ b(); }\n#endif\n;\n",
		"no semicolon after": "void f()\n#if X\n{ b(); }\n#endif\nint g;\n",
		"else branch":        "void f()\n#if X\n{ b(); }\n#else\n{ c(); }\n#endif\n;\n",
		"code after block":   "void f()\n#if X\n{ b(); }\nint y;\n#endif\n;\n",
	} {
		if got, _ := blankDeclarationBodyConditionals([]byte(src)); string(got) != src {
			t.Errorf("%s: rewritten to %q", name, got)
		}
	}
	src := "void f()\n#if X\n  { b(); }\n#endif\n;\n"
	want := "void f()\n     \n          \n      \n;\n"
	if got, _ := blankDeclarationBodyConditionals([]byte(src)); string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A function whose branches open and close its loops differently keeps its locals
// local and its calls its own: the first branch of each such group is read.
func TestCppUnbalancedConditionalInAFunctionBodyKeepsLocalsLocal(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"gmm/schwarz.h": `#ifndef SCHWARZ_H
#define SCHWARZ_H
namespace gmm {
  template <typename M> void init(const M &A, int nb_sub) {
#ifdef USES_MPI
    int size, sizepr = 0;
    for (int nproc = 0; nproc < size; ++nproc) {
      for (int i = 0; i < nb_sub; ++i) {
#else
    for (int i = 0; i < nb_sub; ++i) {
#endif
      prepare(A, i);
#ifdef USES_MPI
      }
#else
    }
#endif
#ifdef USES_MPI
      int sizeA = rows(A);
      exchange(sizeA, sizepr);
    }
#endif
    finish(A);
  }
  template <typename M> void prepare(const M &A, int i) {}
  template <typename M> int rows(const M &A) { return 0; }
  inline void exchange(int a, int b) {}
  template <typename M> void finish(const M &A) {}
}
#endif
`,
		"gmm/use.cpp": "#include \"schwarz.h\"\n",
	})
	for _, f := range ff {
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch f.Name {
		case "gmm.sizeA", "gmm.sizepr", "gmm.gmm::sizeA", "gmm.gmm::sizepr", "gmm.size", "gmm.gmm::size":
			t.Errorf("a local became a symbol: %s", f.Name)
		}
	}
	init := mustFact(t, ff, "gmm.gmm::init")
	for _, callee := range []string{"gmm.gmm::prepare", "gmm.gmm::exchange", "gmm.gmm::finish"} {
		if !hasRelation(init, facts.RelCalls, callee) {
			t.Errorf("init calls %s, got %+v", callee, init.Relations)
		}
	}
}

func TestUnbalancedConditionalOutsideABlockIsLeft(t *testing.T) {
	for name, src := range map[string]string{
		"extern C guard": "#ifdef __cplusplus\nextern \"C\" {\n#endif\nint f(void);\n#ifdef __cplusplus\n}\n#endif\n",
		"function head":  "#ifdef WIN\nstatic int f(int a) {\n#else\nint f(int a) {\n#endif\n  return a;\n}\n",
		"balanced":       "int f(void) {\n#ifdef X\n  if (a) { b(); }\n#else\n  c();\n#endif\n}\n",
	} {
		if got, _ := rewriteUnbalancedGroups([]byte(src), condLinesOf(src)); string(got) != src {
			t.Errorf("%s: rewritten to %q", name, got)
		}
	}
	src := "int f(void) {\n#ifdef X\n  if (a) {\n#else\n  if (b) {\n#endif\n    c();\n  }\n}\n"
	want := "int f(void) {\n        \n  if (a) {\n     \n          \n      \n    c();\n  }\n}\n"
	if got, _ := rewriteUnbalancedGroups([]byte(src), condLinesOf(src)); string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The branch the rewrite leaves out is still code a configuration compiles: its
// calls stay the function's, at their own lines.
func TestUnbalancedConditionalKeepsTheOtherBranchCalls(t *testing.T) {
	src := `int f(int n) {
  for (int i = 0; i < n; i++) {
#ifdef _MSC_VER
    if (a_call(i)) {
#else
    if (b_call(i)) {
#endif
      done();
    }
  }
  return 0;
}
int a_call(int i) { return i; }
int b_call(int i) { return i; }
void done(void) {}
`
	if _, dropped := rewriteUnbalancedGroups([]byte(src), condLinesOf(src)); len(dropped) != 1 {
		t.Fatalf("dropped %v", dropped)
	}
	ff := extractProject(t, map[string]string{"bench/bench.c": src})
	f := mustFact(t, ff, "bench.f")
	for _, callee := range []string{"bench.a_call", "bench.b_call", "bench.done"} {
		if !hasRelation(f, facts.RelCalls, callee) {
			t.Errorf("f calls %s, got %+v", callee, f.Relations)
		}
	}
	for _, g := range ff {
		if g.Kind == facts.KindSymbol && g.Name == "bench.enola_branch" {
			t.Errorf("the reading of a branch became a symbol")
		}
	}
}

// condLinesOf is what extractFileASTIn passes rewriteUnbalancedGroups.
func condLinesOf(src string) []condLine {
	if !strings.Contains(src, "#if") {
		return nil
	}
	return scanCondLines([]byte(src))
}

// An if head the branches each write over several lines, with the body after the
// group, is rewritten like a one-line head, so the function around it is read.
func TestUnbalancedConditionalMultiLineIfHead(t *testing.T) {
	src := `inline int read_banner(FILE *f) {
#ifdef SECURE_CRT
    if (sscanf_s(line, "%s %s", banner, sizeof(banner),
                 mtx, sizeof(mtx)) != 2)
#else
    if (sscanf(line, "%s %s", banner,
               mtx) != 2)
#endif
      return premature_eof();
  return 0;
}
int premature_eof(void) { return -1; }
`
	if got, _ := rewriteUnbalancedGroups([]byte(src), condLinesOf(src)); string(got) == src {
		t.Fatalf("not rewritten")
	}
	ff := extractProject(t, map[string]string{"gmm/gmm_inoutput.h": src})
	f := mustFact(t, ff, "gmm.read_banner")
	if !hasRelation(f, facts.RelCalls, "gmm.premature_eof") {
		t.Errorf("read_banner calls premature_eof, got %+v", f.Relations)
	}
}
