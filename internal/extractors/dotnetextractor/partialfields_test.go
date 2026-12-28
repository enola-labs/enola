package dotnetextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A field another file's half declares has its type in this one.
func TestMembersOfAnotherHalfHaveTheirTypes(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"App/Types.cs": `namespace App;
public class Item { public int Id; public void Touch() { } }
public class Store { public int Peek() => 1; public Store Next() => this; public static Store Open() => null; }
public class Engine { public static Store Make() => null; }
public class Db : DbContext { public DbSet<Item> Items { get; set; } }
public class T { public static T Max; public static T Make() => null; public int Peek() => 1; }
public class Root { protected Store _root; }
`,
		"App/Repo.cs": `namespace App;
public partial class Repo : Root
{
    private readonly DbSet<Item> _items;
    private readonly Store _store;
    private readonly IDbContextFactory<Db> _factory;
    private readonly List<Item> _list;
    private Store Current { get; }
}
`,
		"App/Repo.Other.cs": `namespace App;
public partial class Repo
{
    private readonly int[] _ids;
    public object Library() => _items.First();
    public object Var() { var s = _store; return s.Peek(); }
    public object Chain() => _store.Next().Peek();
    public object This() { var s = this._store; return s.Peek(); }
    public object Property() { var s = Current.Next(); return s.Peek(); }
    public object Static() { var s = Engine.Make(); return s.Peek(); }
    public object Factory() { using var db = _factory.CreateDbContext(); return db.Items.ToList(); }
    public void Elements() { foreach (var i in _list) { i.Touch(); } }
    public object Inherited() { var s = _root; return s.Peek(); }
    public object Hidden(int[] _store) { var s = _store; return s.Peek(); }
    public object Parameter<T>() { var s = T.Max; return s.Peek(); }
    public object ParameterCall<T>() { var s = T.Make(); return s.Peek(); }
    public object Nowhere() { var s = _missing; return s.Peek(); }
}
`,
		"App/Whole.cs": `namespace App;
public class Whole
{
    public object Unknown() { var s = _store; return s.Peek(); }
}
`,
	})
	for _, name := range []string{"Library", "Factory"} {
		if f := csSym(t, ff, "Repo."+name); !f.PropBool("io_direct") {
			t.Errorf("%s: not io_direct (io_calls %v)", name, f.PropAny("io_calls"))
		}
	}
	for name, want := range map[string]string{
		"Repo.Var": "App.Store.Peek", "Repo.Chain": "App.Store.Peek", "Repo.This": "App.Store.Peek",
		"Repo.Property": "App.Store.Peek", "Repo.Static": "App.Store.Peek",
		"Repo.Elements": "App.Item.Touch", "Repo.Inherited": "App.Store.Peek",
	} {
		if f := csSym(t, ff, name); !f.HasRelation(facts.RelCalls, want) {
			t.Errorf("%s: no call to %s: %v", name, want, f.Relations)
		}
	}
	for _, name := range []string{"Repo.Hidden", "Repo.Parameter", "Repo.ParameterCall", "Repo.Nowhere", "Whole.Unknown"} {
		if f := csSym(t, ff, name); f.HasRelation(facts.RelCalls, "App.Store.Peek") || f.HasRelation(facts.RelCalls, "App.T.Peek") {
			t.Errorf("%s: %v", name, f.Relations)
		}
	}
	for _, f := range ff {
		if f.PropAny(propElementTypes) != nil {
			t.Errorf("%s: %s left the extractor", f.Name, propElementTypes)
		}
	}
}
