package javaextractor

import (
	"slices"
	"testing"
)

// Reports 551 and 552: a resource, a loop's `var` and a `var` set from a conditional.
func TestJavaVariableOfALoopAResourceOrAConditionalHasAType(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/app/Svc.java": `package app;
public class Svc implements AutoCloseable { public int run() { return 1; } public void close() {} public static Svc open() { return new Svc(); } }
`,
		"src/app/Other.java": `package app;
public class Other { public int run() { return 2; } }
`,
		"src/app/Failure.java": `package app;
public class Failure extends Exception { public int code() { return 2; } }
`,
		"src/app/Holder.java": `package app;
import java.util.*;
public class Holder {
  public final List<Svc> all = new ArrayList<>();
  public Svc[] array() { return null; }
  public Collection<? extends Svc> bounded() { return all; }
  public List<Svc> mixed(int a) { return all; }
  public List<Other> mixed(String a) { return null; }
  public Svc one() { return null; }
}
`,
		"src/app/Use.java": `package app;
import java.util.*;
public class Use {
  private final Holder h = new Holder();
  private final List<Svc> mine = new ArrayList<>();
  private List<Svc> own() { return mine; }
  private Other a;
  private List<Other> xs;
  void tryTyped() { try (Svc s = new Svc()) { s.run(); } }
  void tryVar() { try (var s = Svc.open()) { s.run(); } }
  void loopParam(List<Svc> ys) { for (var s : ys) { s.run(); } }
  void loopArray(Svc[] ys) { for (var s : ys) s.run(); }
  void loopVarargs(Svc... ys) { for (var s : ys) s.run(); }
  void loopField() { for (var s : mine) s.run(); }
  void loopThis() { for (var s : this.mine) s.run(); }
  void loopOwn() { for (var s : own()) s.run(); }
  void loopOtherField() { for (var s : h.all) s.run(); }
  void loopOtherMethod() { for (var s : h.array()) s.run(); }
  void loopBounded() { for (var s : h.bounded()) s.run(); }
  void loopCopy() { var copy = h.all; for (var s : copy) s.run(); }
  void loopNew() { var made = new ArrayList<Svc>(); for (var s : made) s.run(); }
  void ternary(boolean x) { var s = x ? new Svc() : new Svc(); s.run(); }
  void ternaryNull(boolean x) { var s = x ? null : h.one(); s.run(); }
  void ternaryMixed(boolean x) { var s = x ? h.one() : Svc.open(); s.run(); }
  void ternaryDirect(boolean x) { (x ? new Svc() : h.one()).run(); }
  void alias() { var s = h.one(); var t = s; t.run(); }
  void caught() { try { } catch (Failure e) { e.code(); } }

  void ternaryDiffers(boolean x) { var s = x ? new Svc() : new Other(); s.run(); }
  void ternaryUnknown(boolean x) { var s = x ? new Svc() : lib.Lib.get(); s.run(); }
  void loopOverloads() { for (var s : h.mixed(1)) s.run(); }
  void loopMap(Map<String, Svc> m) { for (var s : m.entrySet()) s.run(); }
  void loopNested(Svc[][] ys) { for (var s : ys) s.run(); }
  void hiddenByLoop(List<String> names) { for (var a : names) { a.run(); } }
  void lambdaLikeALocal(List<Svc> ys) { for (Svc s : ys) { } h.each(s -> s.run()); }
  void lambdaLikeAField() { h.each((b, a) -> a.run()); }
  void hiddenElements(List xs) { for (var s : xs) s.run(); }
  void afterTheLoop(List<Svc> ys) { for (var a : ys) { } a.run(); }
  void lambdaTyped() { h.each((Svc s) -> s.run()); }
}
`,
	})
	const svc, other = "src/app.Svc.run", "src/app.Other.run"
	for name, want := range map[string]string{
		"tryTyped": svc, "tryVar": svc, "loopParam": svc, "loopArray": svc, "loopVarargs": svc,
		"loopField": svc, "loopThis": svc, "loopOwn": svc, "loopOtherField": svc, "loopOtherMethod": svc,
		"loopBounded": svc, "loopCopy": svc, "loopNew": svc, "ternary": svc, "ternaryNull": svc,
		"ternaryMixed": svc, "ternaryDirect": svc, "alias": svc, "caught": "src/app.Failure.code",
		"afterTheLoop": other, "lambdaTyped": svc,
		"lambdaLikeALocal": svc, "lambdaLikeAField": other,
		"ternaryDiffers": "", "ternaryUnknown": "", "loopOverloads": "", "loopMap": "", "loopNested": "",
		"hiddenByLoop": "", "hiddenElements": "",
	} {
		got := javaCallTargets(javaSym(t, ff, "Use."+name))
		if want == "" {
			if slices.Contains(got, svc) || slices.Contains(got, other) {
				t.Errorf("%s: its receiver's type is not known; calls %v", name, got)
			}
		} else if !slices.Contains(got, want) {
			t.Errorf("%s calls %v, want %s", name, got, want)
		}
	}
}

// Report 581: calls no method makes, and the parameters of an anonymous class's methods.
func TestJavaCallOutsideAMethodIsAnEdgeFromItsType(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/app/Svc.java": `package app;
public class Svc { public Svc() {} public int a() { return 1; } public int b() { return 1; } public int c() { return 1; } public int d() { return 1; } public int e() { return 1; } }
`,
		"src/app/Use.java": `package app;
import java.nio.file.*;
public class Use {
  private final int first = new Svc().a();
  private static final Runnable R = new Runnable() { public void run() { new Svc().b(); } };
  static { Svc s = new Svc(); s.c(); }
  private final Runnable ref = new Svc()::d;
  private static final byte[] BYTES = Files.readAllBytes(Path.of("x"));
  void anon() { new Handler() { public void handle(Svc u) { u.e(); } }; }
  interface Handler { void handle(Svc u); }
}
`,
	})
	use := javaSym(t, ff, "src/app.Use")
	got := javaCallTargets(use)
	slices.Sort(got)
	if want := []string{"src/app.Svc.a", "src/app.Svc.b", "src/app.Svc.c", "src/app.Svc.d"}; !slices.Equal(got, want) {
		t.Errorf("Use calls %v, want %v", got, want)
	}
	if javaIO(use) {
		t.Error("a class is not what reads the file its initializer reads")
	}
	if anon := javaCallTargets(javaSym(t, ff, "Use.anon")); !slices.Contains(anon, "src/app.Svc.e") {
		t.Errorf("anon calls %v", anon)
	}
}
