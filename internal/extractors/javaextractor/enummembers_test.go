package javaextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// An enum's fields, constructors and methods are written after its constants, in a node
// of their own. The constants call the constructor.
func TestEnumMembersAreSymbols(t *testing.T) {
	fs := extractAll(t, map[string]string{
		"src/app/Color.java": `package app;
import com.fasterxml.jackson.annotation.JsonCreator;
public enum Color {
  RED("r") { @Override int weight() { return helper(); } },
  BLUE("b");
  private final String code;
  Color(String code) { this.code = code; }
  public String getCode() { return trim(code); }
  private static String trim(String s) { return s; }
  int helper() { return 1; }
  int weight() { return 0; }
  public static Color of(String c) { return new Parser().parse(c); }
  @JsonCreator static Color fromJson(String c) { return RED; }
  static class Parser { Color parse(String c) { return RED; } }
}
`,
		"src/app/Plain.java": `package app;
public enum Plain { A, B; }
`,
		"src/app/Use.java": `package app;
public class Use {
  String a(Color c) { return c.getCode(); }
  Color b() { return Color.of("r"); }
  int chain() { return Color.of("r").weight(); }
  String ofValueOf() { return Color.valueOf("RED").getCode(); }
  void all() { for (var c : Color.values()) c.helper(); }
  static class Outer { enum Inner { X; int size() { return 1; } } int n() { return Inner.X.size(); } }
}
`,
	})
	kinds := map[string]string{}
	for _, f := range fs {
		if f.Kind == facts.KindSymbol {
			kinds[f.Name] = f.PropString("symbol_kind")
		}
	}
	for name, kind := range map[string]string{
		"src/app.Color.code":           facts.SymbolConstant,
		"src/app.Color.Color":          facts.SymbolMethod,
		"src/app.Color.getCode":        facts.SymbolMethod,
		"src/app.Color.of":             facts.SymbolMethod,
		"src/app.Color.weight":         facts.SymbolMethod,
		"src/app.Color.Parser":         facts.SymbolClass,
		"src/app.Color.Parser.parse":   facts.SymbolMethod,
		"src/app.Use.Outer.Inner.size": facts.SymbolMethod,
	} {
		if kinds[name] != kind {
			t.Errorf("%s: kind %q, want %q", name, kinds[name], kind)
		}
	}
	if f := javaSym(t, fs, "Color.fromJson"); !f.PropBool("framework_registered") {
		t.Error("Jackson calls a @JsonCreator method")
	}
	for from, to := range map[string]string{
		"src/app.Use.all":       "src/app.Color.helper",
		"src/app.Use.a":         "src/app.Color.getCode",
		"src/app.Use.b":         "src/app.Color.of",
		"src/app.Use.chain":     "src/app.Color.weight",
		"src/app.Use.ofValueOf": "src/app.Color.getCode",
		"src/app.Use.Outer.n":   "src/app.Use.Outer.Inner.size",
		"src/app.Color.getCode": "src/app.Color.trim",
		"src/app.Color.of":      "src/app.Color.Parser.parse",
		"src/app.Color":         "src/app.Color.helper",
	} {
		if f := mustFact(t, fs, strings.TrimSpace(from)); !slices.Contains(javaCallTargets(f), to) {
			t.Errorf("no call %s -> %s", from, to)
		}
	}
}
