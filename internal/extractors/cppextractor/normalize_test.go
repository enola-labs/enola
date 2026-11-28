package cppextractor

import (
	"strings"
	"testing"
)

func oldNormalize(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	for _, token := range []string{"*", "&", ",", "<", ">", "(", ")", "[", "]", "::"} {
		s = strings.ReplaceAll(s, " "+token, token)
		s = strings.ReplaceAll(s, token+" ", token)
	}
	return s
}

func TestNormalizeMatchesOld(t *testing.T) {
	cases := []string{"", "  ", "int  *  p", "const std :: string &", "a : b", "a ::b", "x ::: y", "unsigned  int ,  char * *", "std::vector< int > &", "T[ 3 ]", "a ::  :: b", "(int ) const", "f ( a , b )", "a\t&\n& b", ": a", "a :", "a : : b", "A<B>  ::  C", "x  :: ", " ::x"}
	for _, c := range cases {
		if got, want := normalizeCppSignature(c), oldNormalize(c); got != want {
			t.Errorf("normalize(%q) = %q, old %q", c, got, want)
		}
	}
}
