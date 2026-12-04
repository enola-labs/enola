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

// An empty collection literal, as a default or an annotation argument, no longer
// costs the file its declarations. A file with it and a multi-dollar string keeps
// them too. An index is not a literal.
func TestNewSyntax_EmptyCollectionLiterals(t *testing.T) {
	src := "package app\n" +
		"@ConstraintComposition(CompositionType.OR)\n" +
		"@Constraint(validatedBy = [])\n" +
		"annotation class NullOrBlank(\n" +
		"  val message: String = \"x\",\n" +
		"  val groups: Array<KClass<out Any>> = [],\n" +
		")\n" +
		"class Settings(@param:Value($$\"${a.b}\") val ids: List<String> = listOf()) {\n" +
		"  fun load(m: Map<String, Int>) = m[\"a\"]\n" +
		"}\n"
	all := extractAST(t, src, false)
	requireSymbols(t, all, "pkg.NullOrBlank", "pkg.Settings", "pkg.Settings.load")

	in := "f(a = [], b = [ ], c = x[], d = \"[]\") // []"
	want := "f(a = {}, b = { }, c = x[], d = \"[]\") // []"
	if got, _ := rewriteNewSyntax([]byte(in)); string(got) != want {
		t.Errorf("rewrote\n%q\nwant\n%q", got, want)
	}
}

// A trailing comma in type arguments, with annotated arguments over several lines,
// no longer costs the file its declarations. A lambda's trailing comma is left.
func TestNewSyntax_TrailingTypeArgumentCommas(t *testing.T) {
	src := "package app\n" +
		"private const val KEY = \"\"\"^[a-z]*$\"\"\"\n" +
		"@RestController\n" +
		"class Settings(private val dao: Dao) {\n" +
		"  @GetMapping(\"list\")\n" +
		"  fun list(): Map<String, Dto> = dao.findAll()\n" +
		"\n" +
		"  fun save(\n" +
		"    @RequestBody updates: Map<\n" +
		"      @Pattern(regexp = KEY)\n" +
		"      String,\n" +
		"      @Valid\n" +
		"      Dto,\n" +
		"    >,\n" +
		"  ) {\n" +
		"    updates.forEach { (key, value) -> dao.save(key, value) }\n" +
		"  }\n" +
		"}\n"
	all := extractAST(t, src, false)
	requireSymbols(t, all, "pkg.Settings", "pkg.Settings.list", "pkg.Settings.save")

	in := "val m: Map<A, B, /* c */ > = f { a, b, -> a }"
	want := "val m: Map<A, B  /* c */ > = f { a, b, -> a }"
	if got, _ := rewriteNewSyntax([]byte(in)); string(got) != want {
		t.Errorf("rewrote\n%q\nwant\n%q", got, want)
	}
}
