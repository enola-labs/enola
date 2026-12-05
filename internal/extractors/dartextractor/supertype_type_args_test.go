package dartextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// TestDartSupertypeTypeArgumentsNameTheirType: a type argument of a superclass, a
// mixin, an interface, a mixin's `on` type or a mixin application's base, at any
// depth and through an import prefix, is a use by the declaring type. The
// declaring type's own type parameter, and a name no type of the repository
// declares, name nothing; the supertypes stay implements edges.
func TestDartSupertypeTypeArgumentsNameTheirType(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/types.dart": `abstract class Base<T> {}
abstract class Repository<T, ID> {}
mixin Tagged<T> {}
class Dto {}
class Other {}
class Key {}
class Event {}
class Mixed {}
class Applied {}
class T {}
`,
		"lib/repo.dart": `import 'types.dart' as p;
import 'types.dart';
class DtoRepo<T> extends Base<List<p.Dto>> with Tagged<Mixed> implements Repository<Other, T> {}
mixin Listener on Base<Event> implements Repository<Key, int> {}
class Alias = Base<Applied> with Tagged<int>;
`,
	})
	for _, tc := range []struct{ owner, target, how string }{
		{"lib.DtoRepo", "lib.Dto", "a nested, prefixed type argument of the superclass"},
		{"lib.DtoRepo", "lib.Mixed", "a type argument of a mixin"},
		{"lib.DtoRepo", "lib.Other", "a type argument of an interface"},
		{"lib.Listener", "lib.Event", "a type argument of a mixin's on type"},
		{"lib.Listener", "lib.Key", "a type argument of a mixin's interface"},
		{"lib.Alias", "lib.Applied", "a type argument of a mixin application's base"},
	} {
		f := findFact(all, facts.KindSymbol, tc.owner)
		if f == nil {
			t.Fatalf("no symbol %s", tc.owner)
		}
		if !hasRelation(f, facts.RelNames, tc.target) {
			t.Errorf("%s (%s): want names -> %s, got %v", tc.owner, tc.how, tc.target, f.Relations)
		}
	}
	repo := findFact(all, facts.KindSymbol, "lib.DtoRepo")
	if hasRelation(repo, facts.RelNames, "lib.T") {
		t.Errorf("DtoRepo's own type parameter T named the class T: %v", repo.Relations)
	}
	for _, want := range []string{"lib.Base", "lib.Tagged", "lib.Repository"} {
		if !hasRelation(repo, facts.RelImplements, want) {
			t.Errorf("DtoRepo must implement %s: %v", want, repo.Relations)
		}
	}
	for _, name := range []string{"lib.DtoRepo", "lib.Listener", "lib.Alias"} {
		for _, rel := range findFact(all, facts.KindSymbol, name).Relations {
			if rel.Kind == relDartSupertypeArg || rel.Kind == facts.RelNames && !strings.HasPrefix(rel.Target, "lib.") {
				t.Errorf("%s: only the repository's types are uses, got %v", name, rel)
			}
		}
	}
}

// TestDartWidgetStateDoesNotNameItsWidget: `class _S extends State<W>` names the
// widget that builds the state, not one the state uses, so it records no use of W:
// an unused widget and its state would otherwise keep each other alive. A mixin's
// type argument on the same state is still a use.
func TestDartWidgetStateDoesNotNameItsWidget(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/screen.dart": `import 'package:flutter/widgets.dart';
class Ticker {}
mixin Holds<T> {}
class Screen extends StatefulWidget {
  @override
  State<Screen> createState() => _ScreenState();
}
class _ScreenState extends State<Screen> with Holds<Ticker> {}
`,
	})
	state := findFact(all, facts.KindSymbol, "lib._ScreenState")
	if state == nil {
		t.Fatal("no symbol lib._ScreenState")
	}
	if hasRelation(state, facts.RelNames, "lib.Screen") {
		t.Errorf("a widget state named its own widget: %v", state.Relations)
	}
	if !hasRelation(state, facts.RelNames, "lib.Ticker") {
		t.Errorf("a mixin's type argument on a widget state must stay a use: %v", state.Relations)
	}
}

// TestDartStateThroughABaseDoesNotNameItsWidget: a state that reaches State through
// a generic base of its own (`extends BasePageState<Data, Page>`), in a file that
// imports Flutter only through another package, still names its widget only as the
// widget that builds it: the widget's createState spells the state. Its other type
// arguments stay uses, and a type naming itself (`extends Provider<Self>`, also
// through an import prefix) records no use of itself.
func TestDartStateThroughABaseDoesNotNameItsWidget(t *testing.T) {
	all := dartReviewFacts(t, map[string]string{
		"lib/base.dart": `abstract class BasePageState<T, W> {}
abstract class Provider<T> {}
class Data {}
`,
		"lib/page.dart": `import 'package:ui_kit/ui_kit.dart';
import 'base.dart';
class Page extends StatefulWidget {
  @override
  State<Page> createState() {
    return _PageState();
  }
}
class _PageState extends BasePageState<Data, Page> {}
class Image extends Provider<Image> {}
`,
		"lib/self.dart": `import 'self.dart' as own;
import 'base.dart';
class Row extends Provider<own.Row> {}
`,
	})
	state := findFact(all, facts.KindSymbol, "lib._PageState")
	if state == nil {
		t.Fatal("no symbol lib._PageState")
	}
	if hasRelation(state, facts.RelNames, "lib.Page") {
		t.Errorf("a state named the widget that builds it: %v", state.Relations)
	}
	if !hasRelation(state, facts.RelNames, "lib.Data") {
		t.Errorf("the state's other type argument must stay a use: %v", state.Relations)
	}
	for _, self := range []string{"lib.Image", "lib.Row"} {
		if f := findFact(all, facts.KindSymbol, self); hasRelation(f, facts.RelNames, self) {
			t.Errorf("a type named itself: %v", f.Relations)
		}
	}
}
