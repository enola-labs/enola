package cppextractor

import (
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
		if got := blankDeclarationBodyConditionals([]byte(src)); string(got) != src {
			t.Errorf("%s: rewritten to %q", name, got)
		}
	}
	src := "void f()\n#if X\n  { b(); }\n#endif\n;\n"
	want := "void f()\n     \n          \n      \n;\n"
	if got := blankDeclarationBodyConditionals([]byte(src)); string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
