package dartextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestDartMixinApplicationDeclaresAClass(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/src/base.dart": "class Root { void r() {} }\n",
		"lib/a.dart": `import 'src/base.dart' as p;
class Base<T> { void f() {} }
mixin M on Base { void m() {} }
mixin N<T> { void n() {} }
abstract class I {}
class App = Base<int> with M implements I;
abstract class Pre<T> = p.Root with N<T>;
class Sub extends App { void run() { f(); m(); } }
class Deep extends Pre { void run() { r(); n(); } }
void use(App a) { a.m(); App(); }
`,
	})
	app := findFact(all, facts.KindSymbol, "lib.App")
	if app.PropString("symbol_kind") != facts.SymbolClass || app.Line != 6 || app.PropString("extends_type") != "Base" {
		t.Fatalf("App: %+v", app)
	}
	for _, target := range []string{"lib.Base", "lib.M", "lib.I"} {
		if !hasRelation(app, facts.RelImplements, target) {
			t.Errorf("App: no implements %s: %+v", target, app)
		}
	}
	pre := findFact(all, facts.KindSymbol, "lib.Pre")
	if !pre.PropBool("abstract") || !hasRelation(pre, facts.RelImplements, "lib/src.Root") || !hasRelation(pre, facts.RelImplements, "lib.N") {
		t.Errorf("Pre: %+v", pre)
	}
	if !slices.Contains(toStrings(pre.Props["type_parameters"]), "T") {
		t.Errorf("Pre: no type parameter: %+v", pre)
	}
	requireCalls(t, all, map[string][]string{
		"lib.Sub.run":  {"lib.Base.f", "lib.M.m"},
		"lib.Deep.run": {"lib/src.Root.r", "lib.N.n"},
		"lib.use":      {"lib.M.m"},
	})
	if f := findFact(all, facts.KindSymbol, "lib.use"); !hasRelation(f, facts.RelInstantiates, "lib.App") {
		t.Errorf("use builds no App: %+v", f)
	}
}

func TestDartEnumInheritsItsMixins(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/m.dart": "mixin P { void p() {} }\n",
		"lib/a.dart": `import 'm.dart' as q;
class R { void go() {} }
mixin M { final R res = R(); void m() {} set mode(int v) {} }
mixin L { void m() {} }
enum E with L, M, q.P implements Comparable<E> { a, b; void f() { m(); this.m(); p(); res.go(); mode = 1; } }
void use(E e) { e.m(); E.a.p(); }
`,
	})
	requireCalls(t, all, map[string][]string{
		"lib.E.f": {"lib.M.m", "lib.P.p", "lib.R.go", "lib.M.mode"},
		"lib.use": {"lib.M.m", "lib.P.p"},
	})
	if f := findFact(all, facts.KindSymbol, "lib.E.f"); hasRelation(f, facts.RelCalls, "lib.L.m") {
		t.Errorf("the later mixin overrides the earlier: %+v", f)
	}
}

func requireCalls(t *testing.T, all []facts.Fact, want map[string][]string) {
	t.Helper()
	for name, calls := range want {
		f := findFact(all, facts.KindSymbol, name)
		for _, target := range calls {
			if !hasRelation(f, facts.RelCalls, target) {
				t.Errorf("%s: no call to %s: %+v", name, target, f)
			}
		}
	}
}
