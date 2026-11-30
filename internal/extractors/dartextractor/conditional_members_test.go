package dartextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A member, static or named constructor of a type behind a conditional import, and what
// is inherited through such a type, is the one each alternative's type has.
func TestDartMemberOfATypeBehindAConditionalImportIsEachAlternative(t *testing.T) {
	alternative := `class Box extends Base {
  Box();
  Box.named();
  factory Box.make() => Box();
  static void sm() {}
  static int get sg => 1;
  static set ss(int v) {}
  void open() {}
  int get size => 1;
  Lid get lid => Lid();
  void over() {}
}
class Lid { void lift() {} }
class Base { void inherited() {} }
mixin Mix { void mixed() {} }
`
	all := dartReviewFacts(t, map[string]string{
		"lib/io.dart":     alternative + "class Uneven { void even() {} void odd() {} }\n",
		"lib/web.dart":    alternative + "class Uneven { void even() {} }\n",
		"lib/export.dart": "export 'io.dart' if (dart.library.html) 'web.dart';\n",
		"lib/a.dart": `import 'io.dart' if (dart.library.html) 'web.dart';
class Sub extends Box with Mix {
  void bare() { open(); }
  void viaThis() { this.open(); }
  void viaSuper() { super.over(); }
  void fromMixin() { mixed(); }
  void deep() { inherited(); }
  void own() { over(); }
  void over() {}
}
class Holder {
  final Box box;
  Holder(this.box);
  void field() { box.open(); }
  void getter() { print(box.size); }
  void chain() { box.lid.lift(); }
}
void param(Box b) { b.open(); }
void local() { final b = Box(); b.open(); }
void namedLocal() { final b = Box.named(); b.open(); }
void chained() { Box.named().open(); }
void chained2() { Box().inherited(); }
void loop(Box b) { for (var i = 0; i < 3; i++) { b.open(); } }
void stat() { Box.sm(); }
int staticGetter() => Box.sg;
void staticSetter() { Box.ss = 1; }
void tear() { run(Box.sm); }
void run(Object f) {}
Object named() => Box.named();
Object made() => Box.make();
void throughSub(Sub s) { s.open(); }
void even(Uneven u) { u.even(); }
void odd(Uneven u) { u.odd(); }
void missing(Box b) { b.nowhere(); }
`,
		"lib/b.dart": `import 'io.dart' if (dart.library.html) 'web.dart' as p;
void prefixed(p.Box b) { b.open(); p.Box.sm(); }
Object prefixedNamed() => p.Box.named();
`,
		"lib/c.dart": "import 'export.dart';\nvoid exported(Box b) { b.open(); }\n",
		"lib/f.dart": "import 'export.dart';\nclass Fielded { final box = Box.named(); }\n",
		"lib/d.dart": "import 'io.dart';\nimport 'web.dart';\nvoid conflict(Box b) { b.open(); Box.sm(); }\n",
		"lib/e.dart": "import 'a.dart';\nvoid far(Sub s) { s.open(); }\nclass Deep extends Sub { void run2() { open(); } }\n",
	})
	both := func(member string) []string { return []string{"lib/io." + member, "lib/web." + member} }
	for _, c := range []struct {
		name    string
		targets []string
	}{
		{"lib.Sub.bare", both("Box.open")},
		{"lib.Sub.viaThis", both("Box.open")},
		{"lib.Sub.viaSuper", both("Box.over")},
		{"lib.Sub.fromMixin", both("Mix.mixed")},
		{"lib.Sub.deep", both("Base.inherited")},
		{"lib.Sub.own", []string{"lib.Sub.over"}},
		{"lib.Holder.field", both("Box.open")},
		{"lib.Holder.getter", both("Box.size")},
		{"lib.Holder.chain", append(both("Lid.lift"), both("Box.lid")...)},
		{"lib.param", both("Box.open")},
		{"lib.local", both("Box.open")},
		{"lib.namedLocal", append(both("Box.open"), both("Box.Box.named")...)},
		{"lib.chained", append(both("Box.open"), both("Box.Box.named")...)},
		{"lib.chained2", both("Base.inherited")},
		{"lib.loop", both("Box.open")},
		{"lib.stat", both("Box.sm")},
		{"lib.staticGetter", both("Box.sg")},
		{"lib.staticSetter", both("Box.ss")},
		{"lib.named", both("Box.Box.named")},
		{"lib.made", both("Box.Box.make")},
		{"lib.throughSub", both("Box.open")},
		{"lib.prefixed", append(both("Box.open"), both("Box.sm")...)},
		{"lib.prefixedNamed", both("Box.Box.named")},
		{"lib.exported", both("Box.open")},
		{"lib.far", both("Box.open")},
		{"lib.Deep.run2", both("Box.open")},
		{"lib.even", both("Uneven.even")},
	} {
		f := findFact(all, facts.KindSymbol, c.name)
		var got []string
		for _, rel := range f.Relations {
			if rel.Kind != facts.RelCalls || rel.Target == "lib.run" {
				continue
			}
			if strings.HasPrefix(rel.Target, "lib") {
				got = append(got, rel.Target)
			}
		}
		slices.Sort(got)
		slices.Sort(c.targets)
		if !slices.Equal(got, c.targets) {
			t.Errorf("%s calls %v, want %v", c.name, got, c.targets)
		}
	}
	for _, name := range []string{"lib.named", "lib.made", "lib.prefixedNamed"} {
		if f := findFact(all, facts.KindSymbol, name); !hasRelation(f, facts.RelInstantiates, "lib/io.Box") || !hasRelation(f, facts.RelInstantiates, "lib/web.Box") {
			t.Errorf("%s builds neither or one alternative: %+v", name, f.Relations)
		}
	}
	fields := findFact(all, facts.KindFileRef, "lib/f.dart")
	for _, want := range both("Box") {
		if !hasRelation(fields, facts.RelInstantiates, want) || !hasRelation(fields, facts.RelCalls, want+".Box.named") {
			t.Errorf("a field initializer's construction misses %s: %+v", want, fields.Relations)
		}
	}
	if f := findFact(all, facts.KindSymbol, "lib.tear"); !hasRelation(f, facts.RelNames, "lib/io.Box.sm") || !hasRelation(f, facts.RelNames, "lib/web.Box.sm") {
		t.Errorf("tear: %+v", f.Relations)
	}
	// A call that reaches an ancestor's member is also a call on the type it is made on.
	if inherited, _ := findFact(all, facts.KindSymbol, "lib.chained2").Props["inherited_calls"].([]string); !slices.Equal(inherited, both("Box.inherited")) {
		t.Errorf("inherited calls %v", inherited)
	}
	if calls, _ := findFact(all, facts.KindSymbol, "lib.loop").Props["calls_in_loop"].([]string); !slices.Equal(calls, both("Box.open")) {
		t.Errorf("loop calls %v", calls)
	}
	// A member one alternative alone declares, or none, and two plain imports of one
	// name, decide nothing.
	for _, name := range []string{"lib.odd", "lib.missing", "lib.conflict"} {
		for _, rel := range findFact(all, facts.KindSymbol, name).Relations {
			if rel.Kind == facts.RelCalls && (strings.HasPrefix(rel.Target, "lib/io.") || strings.HasPrefix(rel.Target, "lib/web.")) {
				t.Errorf("%s bound %s", name, rel.Target)
			}
		}
	}
}

// A top-level variable of the library, or one an import gives, hides a function of the
// same name an import of the SDK gives; nothing is known of what the call runs.
func TestDartVariableHidesAnSDKFunction(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/utils.dart": "typedef Out = void Function(Object? line);\nOut print = other;\nvoid other(Object? line) {}\n",
		"lib/a.dart":     "import 'utils.dart';\nvoid imported() { print('x'); }\n",
		"lib/b.dart":     "import 'utils.dart' hide print;\nvoid hidden() { print('x'); }\n",
		"lib/c.dart":     "void Function(Object?) print = (o) {};\nvoid own() { print('x'); }\n",
		"lib/d.dart":     "class K { void inMethod() { print('x'); } }\n",
	})
	plain := callsOf(findFact(all, facts.KindSymbol, "lib.hidden"))
	if len(plain) != 1 || plain[0] == "print" {
		t.Fatalf("the SDK's print is not bound where nothing hides it: %v", plain)
	}
	if got := callsOf(findFact(all, facts.KindSymbol, "lib.K.inMethod")); !slices.Equal(got, plain) {
		t.Errorf("method calls %v, want %v", got, plain)
	}
	for _, name := range []string{"lib.imported", "lib.own"} {
		if got := callsOf(findFact(all, facts.KindSymbol, name)); slices.Contains(got, plain[0]) {
			t.Errorf("%s calls the SDK's print: %v", name, got)
		}
	}
}

func callsOf(f *facts.Fact) []string {
	var out []string
	for _, rel := range f.Relations {
		if rel.Kind == facts.RelCalls {
			out = append(out, rel.Target)
		}
	}
	return out
}
