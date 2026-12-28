package dotnetextractor

import "testing"

// A query runs where a chain ends, and what a query's lambda asks of another query is
// part of the same round trip.
func TestQueryRunsAtTheEndOfItsChain(t *testing.T) {
	ff := extractRepo(t, map[string]string{"App/Repo.cs": `namespace App;

using System.Collections.Generic;
using System.Linq;
using Microsoft.EntityFrameworkCore;

public class Item { public int Id; }
public class Link { public int Id; }
public class Db : DbContext { public DbSet<Item> Items { get; set; } }

public static class QueryExtensions
{
    public static IQueryable<T> WhereAny<T>(this IQueryable<T> q, int[] ids, Expression<Func<T, int>> key) => q;
    public static List<T> Pull<T>(this IQueryable<T> q) => null;
}

public class Repo
{
    private readonly DbSet<Item> _items;
    private readonly DbSet<Link> _links;
    private readonly List<Item> _list;
    private readonly Db _db;
    private readonly IDbContextFactory<Db> _factory;

    public object Direct() => _items.First();
    public object Chain() => _items.AsNoTracking().Where(i => i.Id > 0).First();
    public object ViaLocal() { var q = _items.Where(i => i.Id > 0); return q.First(); }
    public object ViaContext() => _db.Items.OrderBy(i => i.Id).Skip(1).Count();
    public IQueryable<Item> Query() => _items.Where(i => i.Id > 0);
    public object ViaOwnMethod() => Query().Where(i => i.Id > 1).ToArray();
    public object Long() => _items.AsNoTracking().Where(i => i.Id > 0).Where(i => i.Id > 1).Where(i => i.Id > 2).Select(i => i).Distinct().OrderBy(i => i.Id).ThenBy(i => i.Id).Skip(1).Take(9).ToArray();
    public object ViaExpression() => (from i in _items where i.Id > 0 select i).ToList();

    public IQueryable<Item> Compose() => _items.Where(i => !_links.Any(l => l.Id == i.Id));
    public object ComposeSecondLambda() => _items.SelectMany(i => i.Links, (i, l) => _links.Count());
    public object ComposeInner() => _items.Where(i => _links.Where(l => l.Id > 0).Any());
    public object ComposeExpression() => from i in _items where _links.Any(l => l.Id == i.Id) select i;

    public object ViaFactory() { using var db = _factory.CreateDbContext(); return db.Items.Where(i => i.Id > 0).ToList(); }
    public async Task<object> ViaFactoryAsync() { var db = await _factory.CreateDbContextAsync(); return db.Items.Count(); }

    public object ViaExtension() => _items.WhereAny(null, i => i.Id).Where(i => i.Id > 0).ToDictionary(i => i.Id);
    public object ComposeExtension() => _items.WhereAny(null, i => _links.Count());
    public object AfterPull() => _items.Pull().First();

    public Expression<Func<Item, bool>> Filter() => i => _links.Any(l => l.Id == i.Id);
    public Expression<Func<Item, bool>> FilterProperty => i => _links.Any(l => l.Id == i.Id);
    public Expression<Func<Item, bool>> FilterReturned() { var q = _links.Where(l => l.Id > 0); return i => q.Any(); }
    public Expression<Func<Item, bool>> FilterThatAsks() { var n = _links.Count(); return i => i.Id > n; }
    public object FilterLocal() { Expression<Func<Item, bool>> f = i => _links.Any(); f = i => _links.Any(); return f; }
    public object Delegate() { Func<Item, bool> f = i => _links.Any(); return f; }

    public object PerElement() => _list.Where(i => _links.Any(l => l.Id == i.Id));
    public object PerElementExpression() => from i in _list where _links.Any(l => l.Id == i.Id) select i;
    public object ClientSide() => _items.AsEnumerable().Where(i => _links.Any(l => l.Id == i.Id));
    public object Argument() => _items.Concat(_links.ToList());
    public object Selector() => _items.ToDictionary(i => i.Id, i => _links.Count());
    public object Joined() => from i in _items join l in _links.ToList() on i.Id equals l.Id select i;
    public object InMemory() => _list.Where(i => i.Id > 0).First();

    public object InLoop(List<int> ids)
    {
        foreach (var id in ids)
        {
            Use(_items.Where(i => _links.Max(l => l.Id) == id));
        }
        return null;
    }
}
`})
	for name, want := range map[string]bool{
		"Direct": true, "Chain": true, "ViaLocal": true, "ViaContext": true, "Query": false,
		"ViaOwnMethod": true, "Long": true, "ViaExpression": true, "ViaFactory": true, "ViaFactoryAsync": true,
		"ViaExtension": true, "ComposeExtension": false, "AfterPull": false,
		"Filter": false, "FilterProperty": false, "FilterReturned": false, "FilterThatAsks": true,
		"FilterLocal": false, "Delegate": true,
		"Compose": false, "ComposeSecondLambda": false, "ComposeInner": false, "ComposeExpression": false,
		"PerElement": true, "PerElementExpression": true, "ClientSide": true, "Argument": true,
		"Selector": true, "Joined": true, "InMemory": false, "InLoop": false,
	} {
		f := csSym(t, ff, "Repo."+name)
		if got := f.PropBool("io_direct"); got != want {
			t.Errorf("%s: io_direct = %v, want %v (io_calls %v)", name, got, want, f.PropAny("io_calls"))
		}
	}
	if got := csStrings(csSym(t, ff, "Repo.Chain").PropAny("io_calls")); len(got) != 1 || got[0] != "_items.AsNoTracking().Where(...).First" {
		t.Errorf("Chain io_calls = %v", got)
	}
	// A nested query in a loop is not a query of its own there either.
	f := csSym(t, ff, "Repo.InLoop")
	if got := csStrings(f.PropAny("pure_calls")); len(got) != 1 || got[0] != "_links.Max" {
		t.Errorf("InLoop pure_calls = %v, want [_links.Max]", got)
	}
}
