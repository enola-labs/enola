package javaextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

var receiverShapes = map[string]string{
	"src/app/Svc.java": `package app;
public class Svc {
  public Holder owner;
  public int run() { return 1; }
}
`,
	"src/app/Base.java": `package app;
public class Base { protected final Svc inherited = new Svc(); }
`,
	"src/app/Holder.java": `package app;
import java.util.List;
public class Holder extends Base {
  public static final Svc SVC = new Svc();
  public static final Svc[] ALL = {};
  public final Svc inner = new Svc();
  public Svc getInner() { return inner; }
  public static class Nested { public static int parse() { return 1; } }
}
`,
	"src/app/Defaults.java": `package app;
public interface Defaults { Svc SHARED = new Svc(); }
`,
	"src/app/Starter.java": `package app;
public interface Starter { default int start() { return 1; } }
`,
	"src/app/Registry.java": `package app;
public enum Registry implements Starter {
  INSTANCE;
  public final Svc svc = new Svc();
}
`,
	"src/api/Use.java": `package api;
import app.*;
import app.Holder;
public class Use {
  private final Holder h = new Holder();
  int construct() { return new Svc().run(); }
  int cast(Object o) { return ((Svc) o).run(); }
  int constant() { return Holder.SVC.run(); }
  int ofInterface() { return Defaults.SHARED.run(); }
  int chain() { return h.inner.run(); }
  int viaThis() { return this.h.inner.run(); }
  int inherited() { return h.inherited.run(); }
  int deep() { return h.getInner().owner.inner.run(); }
  int singleton() { return Registry.INSTANCE.start(); }
  int ofEnum() { return Registry.INSTANCE.svc.run(); }
  int nested() { return Holder.Nested.parse(); }
  int array() { return Holder.ALL.run(); }
  int missing() { return h.nothing.run(); }
  void library() { System.out.run(); new Thread().run(); Unknown.FIELD.run(); }
}
`,
}

func TestJavaCallOnAConstructionOrAnotherTypesFieldIsAnEdge(t *testing.T) {
	ff := extractAll(t, receiverShapes)
	const run = "src/app.Svc.run"
	for name, want := range map[string]string{
		"Use.construct": run, "Use.cast": run, "Use.constant": run, "Use.ofInterface": run,
		"Use.chain": run, "Use.viaThis": run, "Use.inherited": run, "Use.deep": run,
		"Use.singleton": "src/app.Starter.start", "Use.ofEnum": run,
		"Use.nested": "src/app.Holder.Nested.parse",
	} {
		if f := javaSym(t, ff, name); !slices.Contains(javaCallTargets(f), want) {
			t.Errorf("%s must call %s; calls: %v", name, want, javaCallTargets(f))
		}
	}
	for _, name := range []string{"Use.array", "Use.missing", "Use.library"} {
		if f := javaSym(t, ff, name); f.HasRelation(facts.RelCalls, run) {
			t.Errorf("%s has no receiver known to be a Svc; calls: %v", name, javaCallTargets(f))
		}
	}
}

func TestJavaStaticCallOnATypeNamedInCapitalsIsAnEdge(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/app/URL.java": `package app;
public class URL { public static URL valueOf(String s) { return new URL(); } public int port() { return 1; } }
`,
		"src/app/JRE.java": `package app;
public class JRE { public static JRE current() { return new JRE(); } }
`,
		"src/app/Svc.java": `package app;
public class Svc { public int port() { return 1; } }
`,
		"src/app/Base.java": `package app;
public class Base { protected static final Svc SVC = new Svc(); }
`,
		"src/api/Use.java": `package api;
import app.*;
public class Use extends Base {
  private static final Svc URL = new Svc();
  int own() { return URL.port(); }
  int inherited() { return SVC.port(); }
}
`,
		"src/api/Other.java": `package api;
import app.URL;
import app.JRE;
public class Other {
  int chain() { return URL.valueOf("x").port(); }
  void single() { JRE.current(); }
}
`,
	})
	for name, want := range map[string][]string{
		"Other.chain":  {"src/app.URL.valueOf", "src/app.URL.port"},
		"Other.single": {"src/app.JRE.current"},
		"Use.own":      {"src/app.Svc.port"}, // the field, not the class of its name
	} {
		got := javaCallTargets(javaSym(t, ff, name))
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s calls %v, want %v", name, got, want)
		}
	}
}
