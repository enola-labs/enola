package kotlinextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// requireSymbols fails unless every name is a symbol of all.
func requireSymbols(t *testing.T, all []facts.Fact, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, ok := findFact(all, name); !ok {
			t.Fatalf("no %s in %v", name, symbolNames(all))
		}
	}
}

// A multi-dollar string, where `${x}` is text, no longer costs the file its
// declarations; the rewrite leaves other strings, and a `$$` that opens none, alone.
func TestNewSyntax_MultiDollarStrings(t *testing.T) {
	src := "package app\n" +
		"@Component\n" +
		"class Converter(\n" +
		"  private val settings: Settings,\n" +
		"  @param:Value($$\"${app.tool-path:#{null}}\") val toolPath: String?,\n" +
		") {\n" +
		"  fun convert() = settings.load()\n" +
		"}\n" +
		"class After\n"
	all := extractAST(t, src, false)
	requireSymbols(t, all, "pkg.Converter", "pkg.Converter.convert", "pkg.After")

	in := `f($$"a ${b} $$c"); r($$"""${d}"""); g("$x"); h(a$$"b")`
	want := `f(  "a  {b}   c"); r(  """ {d}"""); g("$x"); h(a$$"b")`
	if got, _ := rewriteNewSyntax([]byte(in)); string(got) != want {
		t.Errorf("rewrote\n%q\nwant\n%q", got, want)
	}
}
