package dartextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestDartBareNameIsLookedUpLexicallyFirst(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/src/base.dart": `class Res { void go() {} }
class Base {
  Res get res => Res();
  Res make() => Res();
  void f() {}
  void own() {}
  void part_() {}
  void hidden() {}
  void shown() {}
  void prefixed() {}
  void both() {}
  void value() {}
  void _private() {}
}
`,
		"lib/src/fns.dart": `export 'more.dart';
class Other { void go() {} }
Other res = Other();
Other make() => Other();
void f() {}
void hidden() {}
void shown() {}
void both() {}
void Function() value = f;
`,
		"lib/src/more.dart":   "void exported() {}\n",
		"lib/src/pre.dart":    "void prefixed() {}\n",
		"lib/src/hidden.dart": "void notShown() {}\nvoid shown2() {}\n",
		"lib/base2.dart": `class Base2 { void exported() {} void notShown() {} void shown2() {} }
`,
		"lib/d.dart": `import 'src/base.dart';
import 'src/fns.dart' hide hidden;
import 'src/pre.dart' as p;
import 'src/hidden.dart' show shown2;
import 'base2.dart';
part 'd_part.dart';
void own() {}
class D extends Base {
  void shown() {}
  void h() { f(); }
  void i() { own(); }
  void j() { part_(); }
  void k() { hidden(); }
  void l() { shown(); }
  void m() { prefixed(); }
  void n() { both(); this.both(); }
  void o() { value(); }
  void q() { res.go(); }
  void r() { make().go(); }
  void s() { super.f(); }
}
class X extends Base2 {
  void a() { exported(); }
  void b() { notShown(); }
  void c() { shown2(); }
}
extension on Base { void e() { f(); } }
`,
		"lib/d_part.dart": "part of 'd.dart';\nvoid part_() {}\nclass P extends Base { void g() { f(); own(); } }\n",
	})
	for name, calls := range map[string][]string{
		"lib.D.h": {"lib/src.f"},
		"lib.D.i": {"lib.own"},
		"lib.D.j": {"lib.part_"},
		"lib.D.k": {"lib/src.Base.hidden"},
		"lib.D.l": {"lib.D.shown"},
		"lib.D.m": {"lib/src.Base.prefixed"},
		"lib.D.n": {"lib/src.both", "lib/src.Base.both"},
		"lib.D.q": {"lib/src.Other.go"},
		"lib.D.r": {"lib/src.make", "lib/src.Other.go"},
		"lib.D.s": {"lib/src.Base.f"},
		"lib.P.g": {"lib/src.f", "lib.own"},
		"lib.X.a": {"lib/src.exported"},
		"lib.X.b": {"lib.Base2.notShown"},
		"lib.X.c": {"lib/src.shown2"},
	} {
		f := findFact(all, facts.KindSymbol, name)
		var got []string
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelCalls {
				got = append(got, rel.Target)
			}
		}
		slices.Sort(got)
		slices.Sort(calls)
		if !slices.Equal(got, calls) {
			t.Errorf("%s calls %v, want %v", name, got, calls)
		}
	}
	if f := findFact(all, facts.KindSymbol, "lib.D.o"); hasRelation(f, facts.RelCalls, "lib/src.Base.value") {
		t.Errorf("an imported variable hides the inherited method: %+v", f)
	}
}

func TestDartConditionalFunctionHidesAnInheritedMember(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/base.dart": "class Base { void open() {} int get mode => 1; }\n",
		"lib/io.dart":   "void open() {}\nint get mode => 2;\n",
		"lib/web.dart":  "void open() {}\nint get mode => 3;\n",
		"lib/d.dart": `import 'base.dart';
import 'io.dart' if (dart.library.html) 'web.dart';
class D extends Base { void run() { open(); print(mode); } }
class C { void run() { open(); } }
`,
	})
	requireCalls(t, all, map[string][]string{
		"lib.D.run": {"lib/io.open", "lib/web.open", "lib/io.mode", "lib/web.mode"},
		"lib.C.run": {"lib/io.open", "lib/web.open"},
	})
	if f := findFact(all, facts.KindSymbol, "lib.D.run"); hasRelation(f, facts.RelCalls, "lib.Base.open") {
		t.Errorf("the import scope comes first: %+v", f)
	}
}
