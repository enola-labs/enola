package kotlinextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func ktImplements(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelImplements {
			out = append(out, r.Target)
		}
	}
	return out
}

// A supertype is the type written, never the type argument it is applied to.
func TestKotlinGenericSupertypeIsTheTypeNotItsArgument(t *testing.T) {
	cases := map[string]struct {
		src  string
		want []string
	}{
		"class":             {"class X : Base<D8>()", []string{"Base"}},
		"interface":         {"class X : L<D8>", []string{"L"}},
		"nested argument":   {"class X : Base<List<D8>>()", []string{"Base"}},
		"several arguments": {"class X : Base<(D8) -> Unit>(), Q<in D8, out D8>, M<*>", []string{"Base", "Q", "M"}},
		"package qualified": {"class X : com.acme.lib.Base<D8>()", []string{"Base"}},
		"generic outer":     {"class X : Outer<D8>.Inner<D8>()", []string{"Inner"}},
		"nested type":       {"class X : Map.Entry<D8, D8>", []string{"Entry"}},
		"constructor args":  {"class X(y: L<D8>) : Base<D8>(y, D8()), Z", []string{"Base", "Z"}},
		"delegation":        {"class X(y: L<D8>) : L<D8> by y", []string{"L"}},
		"object":            {"object X : L<D8>", []string{"L"}},
		"object with body":  {"object X : Base<D8>(1) {\n fun f() {}\n}", []string{"Base"}},
		"sealed interface":  {"sealed interface X<out T> : L<T>", []string{"L"}},
		"enum":              {"enum class X(val n: Int) : L<X> {\n A(1),\n B(2);\n}", []string{"L"}},
		"annotated":         {"class X : @Ann(\"a\") Base<D8>(1), @Ann L<D8>", []string{"Base", "L"}},
		"comments":          {"class X : /* a */ Base<D8>() /* b */, // c\n    L<D8>", []string{"Base", "L"}},
		"new line":          {"class X(\n    val a: D8,\n) : Base<\n    D8\n>(), L<D8> {\n}", []string{"Base", "L"}},
		"space before args": {"class X : Base <D8> (3)", []string{"Base"}},
		"parenthesized":     {"class X : (L<D8>)", []string{"L"}},
		"function type":     {"class X : (Int) -> D8, L<D8>", []string{"L"}},
		"suspend function":  {"class X : suspend (Int) -> D8", nil},
		"where clause":      {"class X<T> : Base<T>(), L<T> where T : D8, T : Z", []string{"Base", "L"}},
		"nullable":          {"class X : L<D8>?", []string{"L"}},
		"not generic":       {"class X : Base(), L, a.b.C", []string{"Base", "L", "C"}},
	}
	for name, tc := range cases {
		ff := extractAST(t, "package pkg\n\n"+tc.src+"\n", false)
		x, ok := findFact(ff, "pkg.X")
		if !ok {
			t.Errorf("%s: no pkg.X", name)
			continue
		}
		if got := ktImplements(x); !slices.Equal(got, tc.want) {
			t.Errorf("%s: implements %v, want %v", name, got, tc.want)
		}
	}
}

func TestKotlinGenericSupertypeResolvesAcrossTheRepository(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"app/src/main/kotlin/com/acme/core/Base.kt": `package com.acme.core

open class Base<T> {
    fun start() {}
}

class Holder {
    interface Listener<T>
}

class Entry
`,
		"app/src/main/kotlin/com/acme/ui/Screen.kt": `package com.acme.ui

import com.acme.core.Base
import com.acme.core.Holder
import com.acme.lib.Outside

class State

class Entry

class Screen : Base<State>() {
    fun open() {
        start()
    }
}

typealias Root<T> = Base<T>

class Aliased : Root<State>()

class Listening : Holder.Listener<State>

class Keyed : Map.Entry<State, State>

class Foreign : com.acme.lib.Entry<State>()
`,
	})
	for sym, want := range map[string]string{
		"ui.Screen":    "core.Base",
		"ui.Aliased":   "core.Base",
		"ui.Listening": "core.Holder.Listener",
	} {
		if f := ktSym(t, ff, sym); !ktRelSuffix(f, facts.RelImplements, want) || len(ktImplements(f)) != 1 {
			t.Errorf("%s implements %v, want only %s", sym, ktImplements(f), want)
		}
	}
	// A nested type of another package, and a type of a library package, are not the
	// same-named class beside them.
	for _, sym := range []string{"ui.Keyed", "ui.Foreign"} {
		if got := ktImplements(ktSym(t, ff, sym)); !slices.Equal(got, []string{"Entry"}) {
			t.Errorf("%s implements %v, want the unresolved Entry", sym, got)
		}
	}
	for _, f := range ff {
		if _, kept := f.Prop(propAliasOf); kept {
			t.Errorf("%s: alias_of leaked into the facts", f.Name)
		}
	}
	// The inherited member is reached through the generic base.
	if f := ktSym(t, ff, "Screen.open"); !ktRelSuffix(f, facts.RelCalls, "core.Base.start") {
		t.Errorf("open relations = %v, want a call to the base's start", f.Relations)
	}
}

// A declared type is the type written: a list of a type is not the type.
func TestKotlinGenericDeclaredTypeIsTheTypeNotItsArgument(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"app/src/main/kotlin/com/acme/Cache.kt": `package com.acme

class Item {
    fun add(i: Item) {}
    fun store() {}
}

class Cache<T> {
    fun store(x: T) {}
}

class User(private val cache: Cache<Item>, private val items: MutableList<Item>) {
    fun go(i: Item) {
        cache.store(i)
        items.add(i)
    }

    fun made(): Cache<Item> = cache

    fun chained(i: Item) {
        made().store(i)
    }
}
`,
	})
	for _, m := range []string{"User.go", "User.chained"} {
		f := ktSym(t, ff, m)
		if !ktRelSuffix(f, facts.RelCalls, "acme.Cache.store") {
			t.Errorf("%s relations = %v, want a call to Cache.store", m, f.Relations)
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && strings.Contains(r.Target, ".Item.") {
				t.Errorf("%s calls %s, a member of the type argument", m, r.Target)
			}
		}
	}
}

// What a container hands over is what the class is given: Dagger builds the type
// inside a Provider, a Lazy or a multibound collection.
func TestKotlinInjectedContainerNamesWhatItHolds(t *testing.T) {
	ff := extractAST(t, `package pkg

import androidx.datastore.core.DataStore

class Repo @Inject constructor(
    private val a: Provider<Api>,
    private val b: dagger.Lazy<Db>,
    private val c: Set<@JvmSuppressWildcards Plugin>,
    private val d: Map<Class<out Worker>, Provider<Factory>>,
    private val e: Store<User>,
    private val f: Set<*>,
    private val g: DataStore<Settings>,
)
`, false)
	f, _ := findFact(ff, "pkg.Repo")
	var got []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelInjects {
			got = append(got, r.Target)
		}
	}
	if want := []string{"Api", "Db", "Plugin", "Factory", "Store", "Set", "DataStore", "Settings"}; !slices.Equal(got, want) {
		t.Errorf("injects %v, want %v", got, want)
	}
}

// The framework a generic superclass belongs to is read from the superclass.
func TestKotlinGenericAndroidSuperclass(t *testing.T) {
	ff := extractAST(t, "package pkg\n\nclass Orders : ViewModel<Fragment>()\n\nclass Adapter : ListAdapter<Service, Activity>(d)\n", true)
	if f, _ := findFact(ff, "pkg.Orders"); f.PropString("android_component") != "viewmodel" {
		t.Errorf("Orders android_component = %q", f.PropString("android_component"))
	}
	if f, _ := findFact(ff, "pkg.Adapter"); f.PropString("android_component") != "" {
		t.Errorf("Adapter android_component = %q: its type arguments are not supertypes", f.PropString("android_component"))
	}
}
