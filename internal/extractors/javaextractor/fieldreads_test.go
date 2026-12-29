package javaextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

var fieldReadRepo = map[string]string{
	"app/Box.java": `package app;
public class Box extends Base {
  private final int size; private int dead; private int written; private int count; private Box next;
  static final int MAX = 9;
  Box(int s) { this.size = s; this.written = s; }
  int bare() { return size; }
  int own() { return this.size; }
  int constant() { return MAX; }
  int hidden(int count) { return count; }
  void counted() { count++; }
  int other(Box b) { return b.size + b.next.size; }
  int inherited() { return limit + super.limit; }
  void write() { written = 3; this.written = 4; }
  void through() { next.count = 1; }
}
`,
	"app/Base.java": `package app;
public class Base { protected int limit; static int from = Box.MAX; }
`,
	"app/Use.java": `package app;
import static app.Consts.HELD;
public class Use {
  int only; int limit;
  Runnable r = () -> { int only = 1; System.out.println(only); };
  int constant() { return Box.MAX; }
  int held() { return HELD; }
  Object anonymous() { return new Object() { int only = 2; int f() { return only; } }; }
  Object extended() { return new Base() { int f() { return limit; } }; }
  void lambda(java.util.List<Box> xs) { xs.forEach(only -> System.out.println(only)); }
  void pattern(Object o) { if (o instanceof String only) { System.out.println(only); } }
  @Named(Consts.NAME) void annotated() {}
  class In { int outer() { return Use.this.only; } }
}
@interface Named { String value(); }
`,
	"app/Wild.java": `package app;
import static app.Consts.*;
public class Wild { int held(int k) { switch (k) { case HELD: return 1; } return 0; } }
`,
	"app/Consts.java": `package app;
class Consts { static final int HELD = 1; static final String NAME = "n"; }
`,
}

// Each read of a field names the field javac would read, and nothing else: a variable in
// scope hides it, an inherited field comes before an outer one, a plain write is no read.
func TestJavaFieldReadsNameTheField(t *testing.T) {
	ff := extractAll(t, fieldReadRepo)
	want := map[string][]string{
		"app.Box.bare":      {"app.Box.size"},
		"app.Box.own":       {"app.Box.size"},
		"app.Box.constant":  {"app.Box.MAX"},
		"app.Box.hidden":    nil,
		"app.Box.counted":   {"app.Box.count"},
		"app.Box.other":     {"app.Box.next", "app.Box.size"},
		"app.Box.inherited": {"app.Base.limit"},
		"app.Box.write":     nil,
		"app.Box.through":   {"app.Box.next"},
		"app.Base":          {"app.Box.MAX"},
		"app.Use":           nil,
		"app.Use.constant":  {"app.Box.MAX"},
		"app.Use.held":      {"app.Consts.HELD"},
		"app.Use.anonymous": nil,
		"app.Use.extended":  {"app.Base.limit"},
		"app.Use.lambda":    nil,
		"app.Use.pattern":   nil,
		"app.Use.annotated": {"app.Consts.NAME"},
		"app.Use.In.outer":  {"app.Use.only"},
		"app.Wild.held":     {"app.Consts.HELD"},
	}
	fields := map[string]bool{}
	for _, f := range ff {
		if k := f.PropString("symbol_kind"); k == facts.SymbolVariable || k == facts.SymbolConstant {
			fields[f.Name] = true
		}
	}
	for _, f := range ff {
		reads, ok := want[f.Name]
		if !ok || f.Kind != facts.KindSymbol {
			continue
		}
		delete(want, f.Name)
		var got []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelNames && fields[r.Target] {
				got = append(got, r.Target)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, reads) {
			t.Errorf("%s reads %v, want %v", f.Name, got, reads)
		}
		if _, left := f.Prop(propFieldReads); left {
			t.Errorf("%s keeps the working prop", f.Name)
		}
	}
	for name := range want {
		t.Errorf("no symbol %s", name)
	}
}

// A type named by a test, a cast, a pattern, a throws or catch clause, an array creation
// or explicit type arguments is used there.
func TestJavaTypeNamedInAnExpressionIsAUse(t *testing.T) {
	ff := extractAll(t, map[string]string{"app/Use.java": `package app;
public class Use {
  boolean tested(Object a) { return a instanceof Tested; }
  boolean bound(Object a) { return a instanceof Bound b; }
  Object cast(Object a) { return (Cast) a; }
  void thrown() throws Thrown { }
  void caught() { try { hashCode(); } catch (Caught | Other e) { } }
  Object array() { return new Element[3]; }
  Object explicit() { return Use.<Explicit>make(); }
  static <T> T make() { return null; }
  Object constructed() { return new java.util.ArrayList<Argument>(); }
  Object cased(Object o) { return switch (o) { case Cased s -> s; case Pair(Part p, int n) -> p; default -> null; }; }
}
class Tested {} class Bound {} class Cast {} class Thrown extends Exception {} class Caught extends RuntimeException {}
class Other extends RuntimeException {} class Element {} class Explicit {} class Argument {} class Cased {}
class Part {} record Pair(Part p, int n) {}
`})
	assertNames(t, ff, []struct{ owner, target, how string }{
		{"app.Use.tested", "app.Tested", "instanceof"},
		{"app.Use.bound", "app.Bound", "instanceof with a variable"},
		{"app.Use.cast", "app.Cast", "a cast"},
		{"app.Use.thrown", "app.Thrown", "a throws clause"},
		{"app.Use.caught", "app.Caught", "a catch clause"},
		{"app.Use.caught", "app.Other", "a multi-catch"},
		{"app.Use.array", "app.Element", "an array creation"},
		{"app.Use.explicit", "app.Explicit", "explicit type arguments"},
		{"app.Use.constructed", "app.Argument", "a constructor's type argument"},
		{"app.Use.cased", "app.Cased", "a type pattern"},
		{"app.Use.cased", "app.Pair", "a record pattern"},
		{"app.Use.cased", "app.Part", "a record pattern's component"},
	})
}
