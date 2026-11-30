package dartextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestDartMixinOnIsASupertype(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/src/base.dart": `class Service { void load() {} }
class Root { void deep() {} void hid() {} }
class Base extends Root {
  final Service service = Service();
  set mode(int v) {}
  Service make() => Service();
  void f() {}
}
class Other { void o() {} void shared() {} }
class Third { void shared() {} }
mixin Inner on Base { void hid() {} }
`,
		"lib/m.dart": `import 'src/base.dart' as p;
import 'src/base.dart' show Base, Other, Third, Service, Inner;
mixin M on Base {
  void g() { super.f(); f(); this.f(); deep(); service.load(); make().load(); mode = 1; }
  void own() { g(); }
}
mixin P<T> on p.Base, Other implements Third { void run() { super.f(); o(); } }
mixin Amb on Other, Third { void run() { shared(); super.shared(); } }
mixin Chain on Inner { void run() { f(); hid(); } }
mixin Free { void run() { f(); } }
void use(M m) { m.f(); m.g(); }
`,
	})
	if f := findFact(all, facts.KindSymbol, "lib.M"); !hasRelation(f, facts.RelImplements, "lib/src.Base") || !slices.Contains(toStrings(f.Props["mixin_on"]), "Base") {
		t.Errorf("the on clause is no supertype: %+v", f)
	}
	p := findFact(all, facts.KindSymbol, "lib.P")
	for _, target := range []string{"lib/src.Base", "lib/src.Other", "lib/src.Third"} {
		if !hasRelation(p, facts.RelImplements, target) {
			t.Errorf("P: no implements %s: %+v", target, p)
		}
	}
	for name, calls := range map[string][]string{
		"lib.M.g":       {"lib/src.Base.f", "lib/src.Root.deep", "lib/src.Service.load", "lib/src.Base.make", "lib/src.Base.mode"},
		"lib.M.own":     {"lib.M.g"},
		"lib.P.run":     {"lib/src.Base.f", "lib/src.Other.o"},
		"lib.Chain.run": {"lib/src.Base.f", "lib/src.Inner.hid"},
		"lib.use":       {"lib/src.Base.f", "lib.M.g"},
	} {
		f := findFact(all, facts.KindSymbol, name)
		for _, target := range calls {
			if !hasReviewCall(f, target) {
				t.Errorf("%s: no call of %s: %+v", name, target, f)
			}
		}
	}
	for name, target := range map[string]string{"lib.Amb.run": "shared", "lib.Free.run": "f"} {
		for _, r := range findFact(all, facts.KindSymbol, name).Relations {
			if r.Kind == facts.RelCalls && (r.Target == "lib/src.Base."+target || r.Target == "lib/src.Other."+target || r.Target == "lib/src.Third."+target) {
				t.Errorf("%s guessed %s", name, r.Target)
			}
		}
	}
}

// A class that applies a mixin inherits from its own superclass: the constraint
// says what the mixin may call, not what the class gets.
func TestDartMixinOnDoesNotOverrideTheSuperclass(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{"lib/a.dart": `class Base { void f() {} }
class Mid extends Base { void f() {} }
mixin M on Base { void g() { f(); } }
class C extends Mid with M { void run() { f(); super.f(); g(); } }
`})
	f := findFact(all, facts.KindSymbol, "lib.C.run")
	if !hasReviewCall(f, "lib.Mid.f") || !hasReviewCall(f, "lib.M.g") || hasReviewCall(f, "lib.Base.f") {
		t.Errorf("the mixin's constraint stood in for the superclass: %+v", f)
	}
	if f := findFact(all, facts.KindSymbol, "lib.M.g"); !hasReviewCall(f, "lib.Base.f") {
		t.Errorf("the mixin lost its constraint: %+v", f)
	}
}

// The constraint gives a mixin no role: a mixin on State is not a widget's state,
// and a mixin on Table declares no table.
func TestDartMixinOnGivesNoFrameworkRole(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/ui.dart": `import 'package:flutter/material.dart';
mixin Ticks<T extends StatefulWidget> on State<T> { void initState() { super.initState(); } }
mixin Quiet on ChangeNotifier {}
`,
		"lib/db.dart": "import 'package:drift/drift.dart';\nmixin AutoId on Table { IntColumn get id => integer()(); }\n",
	})
	for _, name := range []string{"lib.Ticks", "lib.Quiet"} {
		if f := findFact(all, facts.KindSymbol, name); f == nil || f.PropString("flutter_role") != "" {
			t.Errorf("a mixin took its constraint's role: %+v", f)
		}
	}
	if s := factsOfKind(all, facts.KindStorage); len(s) != 0 {
		t.Errorf("a mixin on Table is a table: %+v", s)
	}
	if f := findFact(all, facts.KindSymbol, "lib.Ticks.initState"); !hasReviewCall(f, "packages/flutter/lib/src/widgets.State.initState") {
		t.Errorf("super in a mixin on a framework class: %+v", f)
	}
}
