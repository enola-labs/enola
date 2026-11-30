package dartextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestDartSameNamedTypesKeepFileNames(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/api/common.dart": `abstract class Verifier {
  factory Verifier() = _Only;
  void check();
}
class _Only implements Verifier { void check() {} }
enum Mode { on, off }
mixin Logs { void log() {} }
extension Words on String { void shout() {} }
extension type Id(int v) { void show() {} }
typedef Callback = void Function();
void runCommon(Verifier v) { v.check(); }
`,
		"lib/api/native.dart": `import 'common.dart' as common;
abstract class Verifier implements common.Verifier {
  static const kind = 'native';
  final Logger logger = Logger();
  Verifier.named();
  void check() { _help(); logger.write(); for (final x in [1]) { _help(); } }
  void _help() {}
  Function tear() => _help;
}
class Logger { void write() {} }
enum Mode { fast }
mixin Logs { void log() {} }
extension Words on String { void shout() {} }
extension type Id(int v) { void show() {} }
typedef Callback = int Function();
Object build() => Verifier.named();
`,
		"lib/api/api.dart":   "export 'native.dart' hide Words;\n",
		"lib/api/other.dart": "class Alone { void go() {} }\n",
		"lib/use.dart": `import 'api/common.dart';
class Uses extends Object with Logs implements Verifier {
  Uses(Verifier v);
  void check() {}
  void run(Verifier v, String s) { v.check(); s.shout(); log(); }
}
`,
		"lib/viaexport.dart": `import 'api/api.dart';
class Sub extends Verifier { Sub() : super.named(); void go(Verifier v) { v.check(); } }
Object make() => Verifier.named();
`,
	})
	for name, rels := range map[string][]facts.Relation{
		"lib/api/native.Verifier": {
			{Kind: facts.RelImplements, Target: "lib/api/common.Verifier"},
			{Kind: facts.RelDeclares, Target: "lib/api/native.Verifier.check"},
		},
		"lib/api._Only":                          {{Kind: facts.RelImplements, Target: "lib/api/common.Verifier"}},
		"lib/api/common.Verifier.Verifier":       {{Kind: facts.RelInstantiates, Target: "lib/api._Only"}},
		"lib/api.runCommon":                      {{Kind: facts.RelCalls, Target: "lib/api/common.Verifier.check"}},
		"lib/api/native.Verifier.check":          {{Kind: facts.RelCalls, Target: "lib/api/native.Verifier._help"}, {Kind: facts.RelCalls, Target: "lib/api.Logger.write"}},
		"lib/api/native.Verifier.tear":           {{Kind: facts.RelNames, Target: "lib/api/native.Verifier._help"}},
		"lib/api.build":                          {{Kind: facts.RelCalls, Target: "lib/api/native.Verifier.Verifier.named"}, {Kind: facts.RelInstantiates, Target: "lib/api/native.Verifier"}},
		"lib.Uses":                               {{Kind: facts.RelImplements, Target: "lib/api/common.Verifier"}, {Kind: facts.RelImplements, Target: "lib/api/common.Logs"}},
		"lib.Uses.Uses":                          {{Kind: facts.RelInjects, Target: "lib/api/common.Verifier"}},
		"lib.Uses.run":                           {{Kind: facts.RelCalls, Target: "lib/api/common.Verifier.check"}, {Kind: facts.RelCalls, Target: "lib/api/common.Words.shout"}, {Kind: facts.RelCalls, Target: "lib/api/common.Logs.log"}},
		"lib.Sub":                                {{Kind: facts.RelImplements, Target: "lib/api/native.Verifier"}},
		"lib.Sub.go":                             {{Kind: facts.RelCalls, Target: "lib/api/native.Verifier.check"}},
		"lib.make":                               {{Kind: facts.RelInstantiates, Target: "lib/api/native.Verifier"}},
		"lib/api.Alone.go":                       nil,
		"lib/api/common.Mode.on":                 nil,
		"lib/api/native.Mode":                    nil,
		"lib/api/native.Verifier.Verifier.named": nil,
		"lib/api/common.Callback":                nil,
		"lib/api/native.Id.show":                 nil,
	} {
		f := findFact(all, facts.KindSymbol, name)
		if f == nil {
			t.Errorf("no symbol %s", name)
			continue
		}
		for _, rel := range rels {
			if !hasRelation(f, rel.Kind, rel.Target) {
				t.Errorf("%s: no %s edge to %s: %+v", name, rel.Kind, rel.Target, f)
			}
		}
	}
	for i := range all {
		f := &all[i]
		for _, r := range f.Relations {
			if r.Kind == facts.RelImplements && r.Target == f.Name {
				t.Errorf("%s implements itself", f.Name)
			}
		}
		switch f.Name {
		case "lib/api.Verifier", "lib/api.Verifier.check", "lib/api.Mode", "lib/api.Logs", "lib/api.Words", "lib/api.Id", "lib/api.Callback":
			t.Errorf("%s still carries the directory name", f.Name)
		}
	}
	if f := findFact(all, facts.KindSymbol, "lib/api/native.Verifier.check"); !slices.Contains(toStrings(f.Props["calls_in_loop"]), "lib/api/native.Verifier._help") {
		t.Errorf("loop metric kept the directory name: %+v", f)
	}
	if f := findFact(all, facts.KindFileRef, "lib/api/native.dart"); f == nil {
		t.Error("no file_ref for native.dart")
	} else {
		for _, d := range dartValueDeclarations(f.Props["dart_values"]) {
			if d.Owner != "lib/api/native.Verifier" {
				t.Errorf("declared value %s is owned by %s", d.Name, d.Owner)
			}
		}
	}
}

func toStrings(v any) []string {
	s, _ := v.([]string)
	return s
}

// A private class is visible in its own library alone, parts included.
func TestDartSameNamedPrivateTypesBindInTheirLibrary(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/a.dart":      "import 'b.dart';\npart 'a_part.dart';\nclass _State { void go() {} }\nvoid runA() { final s = _State(); s.go(); }\n",
		"lib/a_part.dart": "part of 'a.dart';\nvoid runPart() { final s = _State(); s.go(); }\n",
		"lib/b.dart":      "class _State { void go() {} }\nvoid runB() { final s = _State(); s.go(); }\n",
		"lib/c.dart":      "import 'a.dart';\nvoid runC() { _State(); }\n",
	})
	for name, file := range map[string]string{"lib.runA": "a", "lib.runPart": "a", "lib.runB": "b"} {
		f := findFact(all, facts.KindSymbol, name)
		if !hasRelation(f, facts.RelInstantiates, "lib/"+file+"._State") || !hasRelation(f, facts.RelCalls, "lib/"+file+"._State.go") {
			t.Errorf("%s did not bind its own library's class: %+v", name, f)
		}
	}
	for _, r := range findFact(all, facts.KindSymbol, "lib.runC").Relations {
		if r.Target == "lib/a._State" || r.Target == "lib/b._State" {
			t.Errorf("a private class was visible through an import: %+v", r)
		}
	}
}

// The names do not depend on file order, and a name another directory already
// uses is not taken.
func TestDartSameNamedTypeNamesAreStable(t *testing.T) {
	a := walkSource(t, "lib/a.dart", "class Box { void open() {} }\n")
	b := walkSource(t, "lib/b.dart", "class Box { void open() {} }\n")
	taken := walkSource(t, "lib/a/box.dart", "class Box { void open() {} }\n")
	names := func(files ...[]facts.Fact) []string {
		var all []facts.Fact
		for _, f := range files {
			for _, x := range f {
				x.Relations = slices.Clone(x.Relations)
				all = append(all, x)
			}
		}
		var out []string
		for _, f := range resolveCallTargets(all) {
			if f.Kind == facts.KindSymbol {
				out = append(out, f.File+" "+f.Name)
			}
		}
		slices.Sort(out)
		return out
	}
	want := []string{
		"lib/a.dart lib/a.dart.Box", "lib/a.dart lib/a.dart.Box.open",
		"lib/a/box.dart lib/a.Box", "lib/a/box.dart lib/a.Box.open",
		"lib/b.dart lib/b.Box", "lib/b.dart lib/b.Box.open",
	}
	if got := names(a, b, taken); !slices.Equal(got, want) {
		t.Errorf("names = %v", got)
	}
	if got := names(taken, b, a); !slices.Equal(got, want) {
		t.Errorf("names in another order = %v", got)
	}
}

func TestDartSameNamedTypesFollowInFrameworkFacts(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/db/a.dart": "import 'package:drift/drift.dart';\nclass Todos extends Table { IntColumn get id => integer()(); }\n",
		"lib/db/b.dart": "import 'package:drift/drift.dart';\nclass Todos extends Table {}\n",
		"lib/ui/a.dart": `import 'package:flutter/material.dart';
import 'package:http/http.dart' as http;
class Page extends StatefulWidget { void load() {} State<Page> createState() => _PageState(); }
class _PageState extends State<Page> {
  void run() { widget.load(); http.get(Uri.parse('/api/a')); }
}
`,
		"lib/ui/router.dart": `import 'package:go_router/go_router.dart';
import 'b.dart';
final router = GoRouter(routes: [GoRoute(path: '/page', builder: (c, s) => Page())]);
`,
		"lib/ui/b.dart": `import 'package:flutter/material.dart';
class Page extends StatefulWidget { void load() {} State<Page> createState() => _PageState(); }
class _PageState extends State<Page> { void run() { widget.load(); } }
`,
	})
	classes := map[string]bool{}
	for _, f := range factsOfKind(all, facts.KindStorage) {
		classes[f.PropString("class")] = true
	}
	if !classes["lib/db/a.Todos"] || !classes["lib/db/b.Todos"] {
		t.Errorf("storage classes = %v", classes)
	}
	for _, file := range []string{"a", "b"} {
		if f := findFact(all, facts.KindSymbol, "lib/ui/"+file+".Page"); f == nil || f.PropString("flutter_role") != "widget" {
			t.Errorf("widget role lost in %s: %+v", file, f)
		}
		if f := findFact(all, facts.KindSymbol, "lib/ui/"+file+"._PageState.run"); !hasReviewCall(f, "lib/ui/"+file+".Page.load") {
			t.Errorf("State<Page>.widget lost its own file's Page in %s: %+v", file, f)
		}
	}
	callers := 0
	for _, f := range factsOfKind(all, facts.KindRoute) {
		if f.Name == "/page" && !hasRelation(&f, facts.RelHandledBy, "lib/ui/b.Page") {
			t.Errorf("the route does not name the Page its file imports: %+v", f)
		}
		if f.PropString(facts.PropCaller) == "lib/ui/a._PageState.run" {
			callers++
		}
	}
	if callers != 1 {
		t.Errorf("client routes naming the renamed caller = %d", callers)
	}
}
