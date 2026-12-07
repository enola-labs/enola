package dartextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const closureParamsLib = `class EditorState {}

typedef Handler = Future<void> Function(EditorState state, int a, int b);
typedef void OldHandler(EditorState state);
typedef Generic<T> = void Function(T value);

extension OutlineOps on EditorState {
  Future<void> insertOutline() async {}
}

class MenuItem {
  MenuItem({required this.handler, this.old, void Function(EditorState s)? inline});
  MenuItem.named(this.handler);
  final Handler handler;
  final OldHandler? old;
}

class Box<T> {
  void each(void Function(T item) f) {}
}

void register(void Function(EditorState s) cb, {Handler? h}) {}
void legacy(void cb(EditorState s)) {}
void generic(Generic<EditorState> g) {}
void untyped(Function f) {}
`

// A closure's untyped parameter is typed from the function type the parameter it
// is passed to declares, so a call on it binds as a call on a typed local does.
// Every form Dart spells a function type in is read; a slot whose type cannot be
// known (a type parameter, a generic typedef, a plain Function, an arity that does
// not match) leaves the parameter untyped.
func TestDartUntypedClosureParameterTypedFromCallee(t *testing.T) {
	all := dartRepoFacts(t, map[string]string{
		"pubspec.yaml":  "name: app\n",
		"lib/menu.dart": closureParamsLib,
		"lib/use.dart": `import 'menu.dart';

MenuItem viaFieldFormalTypedef() {
  return MenuItem(handler: (editorState, _, __) async => editorState.insertOutline());
}
MenuItem viaNamedConstructor() => MenuItem.named((e, a, b) async => e.insertOutline());
MenuItem viaNew() => new MenuItem.named((e, a, b) async => e.insertOutline());
MenuItem viaOldTypedefField(Handler h) => MenuItem(handler: h, old: (s) => s.insertOutline());
MenuItem viaInlineNamed(Handler h) => MenuItem(handler: h, inline: (s) { s.insertOutline(); });
void viaPositional() { register((s) => s.insertOutline()); }
void viaNamedTypedef() { register((s) {}, h: (s, a, b) async => s.insertOutline()); }
void viaOldStyleFormal() { legacy((s) => s.insertOutline()); }
void viaNested() { register((outer) => register((inner) => inner.insertOutline())); }

void notGeneric(Box<EditorState> box) { box.each((x) => x.insertOutline()); }
void notGenericTypedef() { generic((x) => x.insertOutline()); }
void notPlainFunction() { untyped((x) => x.insertOutline()); }
void notWrongArity() { register((x, y) => x.insertOutline()); }
void notTypedParam() { register((EditorState x) => x.insertOutline()); }
`,
	})
	const target = "lib.OutlineOps.insertOutline"
	for _, caller := range []string{
		"lib.viaFieldFormalTypedef", "lib.viaNamedConstructor", "lib.viaNew",
		"lib.viaOldTypedefField", "lib.viaInlineNamed", "lib.viaPositional",
		"lib.viaNamedTypedef", "lib.viaOldStyleFormal", "lib.viaNested",
		// A written type was always read; it must still be.
		"lib.notTypedParam",
	} {
		f := findFact(all, facts.KindSymbol, caller)
		if f == nil {
			t.Fatalf("no %s", caller)
		}
		if !hasRelation(f, facts.RelCalls, target) {
			t.Errorf("%s does not call %s: %v", caller, target, f.Relations)
		}
	}
	// The generic slot is not known without inferring the type argument, a plain
	// Function has no parameter types, and an arity mismatch is not this slot.
	for _, caller := range []string{"lib.notGeneric", "lib.notGenericTypedef", "lib.notPlainFunction", "lib.notWrongArity"} {
		f := findFact(all, facts.KindSymbol, caller)
		if f == nil {
			t.Fatalf("no %s", caller)
		}
		if hasRelation(f, facts.RelCalls, target) {
			t.Errorf("%s binds a closure parameter it cannot type: %v", caller, f.Relations)
		}
		if !hasRelation(f, facts.RelCalls, "(x).insertOutline") {
			t.Errorf("%s lost the untyped spelling: %v", caller, f.Relations)
		}
	}
	// The shapes are resolver input only.
	for i := range all {
		for k := range all[i].Props {
			if k == propDartParams || k == propDartFunctionParams {
				t.Errorf("%s keeps %s", all[i].Name, k)
			}
		}
	}
}

// A callee the resolver cannot pin to one declaration types nothing, even when
// every candidate would agree.
func TestDartUntypedClosureParameterNeedsOneCallee(t *testing.T) {
	all := dartRepoFacts(t, map[string]string{
		"pubspec.yaml": "name: app\n",
		"lib/a.dart": `class S {}
extension SX on S { void go() {} }
void register(void Function(S s) cb) {}
`,
		"lib/b.dart": `import 'a.dart';
void register(void Function(S s) cb) {}
`,
		"lib/use.dart": `import 'a.dart';
import 'b.dart';
void caller() { register((s) => s.go()); }
`,
	})
	f := findFact(all, facts.KindSymbol, "lib.caller")
	if f == nil {
		t.Fatal("no lib.caller")
	}
	for _, rel := range f.Relations {
		if rel.Kind == facts.RelCalls && strings.HasSuffix(rel.Target, "SX.go") {
			t.Errorf("ambiguous callee typed the closure: %v", f.Relations)
		}
	}
}

// A closure parameter nothing types reads as an untyped parameter always did: a
// provider read chained on it, or on a local bound from it, is typed by the
// provider, as before, but a local bound from that read stays unknown.
func TestDartUntypedClosureParameterWithoutCalleeStaysUnknown(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/state.dart": `class Manager { void sync() {} }
 final managerProvider = Provider<Manager>((ref) { return Manager(); });
 `,
		"lib/use.dart": `import 'state.dart';
 Widget direct() => Consumer(builder: (context, ref, child) { ref.watch(managerProvider).sync(); });
 Widget viaLocal() => Consumer(builder: (context, ref, child) { final m = ref.watch(managerProvider); m.sync(); });
 Widget localRef() => Consumer(builder: (context, ref, child) { final r = context.ref; r.watch(managerProvider).sync(); });
 `})
	if f := findFact(all, facts.KindSymbol, "lib.localRef"); !hasReviewCall(f, "lib.Manager.sync") {
		t.Errorf("lib.localRef lost the provider read on a local: %+v", f.Relations)
	}
	if f := findFact(all, facts.KindSymbol, "lib.direct"); !hasReviewCall(f, "lib.Manager.sync") {
		t.Errorf("lib.direct lost the inline provider read: %+v", f.Relations)
	}
	if f := findFact(all, facts.KindSymbol, "lib.viaLocal"); hasReviewCall(f, "lib.Manager.sync") {
		t.Errorf("lib.viaLocal typed a local through an unknown closure parameter: %+v", f.Relations)
	}
}
