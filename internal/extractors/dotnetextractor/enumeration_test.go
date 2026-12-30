package dotnetextractor

import (
	"slices"
	"testing"
)

// A foreach over a query sends it; a foreach over anything else is no call.
func TestForeachRunsTheQueryItEnumerates(t *testing.T) {
	ff := extractRepo(t, map[string]string{"App/Repo.cs": `namespace App;

using System.Collections.Generic;
using System.Linq;
using Microsoft.EntityFrameworkCore;

public class Item { public int Id; public List<int> Tags; }
public class Db : DbContext { public DbSet<Item> Items { get; set; } }

public class Repo
{
    private readonly DbSet<Item> _items;
    private readonly List<Item> _list;
    private readonly Db _db;

    public void Direct() { foreach (var i in _items) { Use(i); } }
    public void Chain() { foreach (var i in _db.Items.Where(i => i.Id > 0)) { Use(i); } }
    public void ViaLocal() { var q = _items.OrderBy(i => i.Id); foreach (Item i in q) { Use(i); } }
    public void Expression() { foreach (var i in from i in _items where i.Id > 0 select i) { Use(i); } }
    public async Task Awaited() { await foreach (var i in _items.AsAsyncEnumerable().WithCancellation(ct)) { Use(i); } }
    public IQueryable<Item> Query() => _items.Where(i => i.Id > 0);
    public void ViaOwnMethod() { foreach (var i in Query()) { Use(i); } }

    public void Materialised() { foreach (var i in _items.ToList()) { Use(i); } }
    public void OverList() { foreach (var i in _list) { Use(i); } }
    public void OverFiltered() { foreach (var i in _list.Where(i => i.Id > 0)) { Use(i); } }
    public void OverUnknown(object x) { foreach (var i in x.Things) { Use(i); } }

    public void PerElement()
    {
        foreach (var i in _list)
        {
            foreach (var j in _items.Where(j => j.Id == i.Id)) { Use(j); }
            foreach (var tag in i.Tags) { Keep(tag); }
        }
    }
    public void NestedLists(List<List<Item>> all)
    {
        foreach (var part in all) { foreach (var i in part) { count++; } }
    }
}
`})
	for name, want := range map[string]bool{
		"Direct": true, "Chain": true, "ViaLocal": true, "Expression": true, "Awaited": true,
		"ViaOwnMethod": true, "Materialised": true, "Query": false,
		"OverList": false, "OverFiltered": false, "OverUnknown": false, "PerElement": true, "NestedLists": false,
	} {
		f := csSym(t, ff, "Repo."+name)
		if got := f.PropBool("io_direct"); got != want {
			t.Errorf("%s: io_direct = %v, want %v (io_calls %v)", name, got, want, f.PropAny("io_calls"))
		}
	}
	const query = "_items.Where(...).GetEnumerator"
	f := csSym(t, ff, "Repo.PerElement")
	calls := csStrings(f.PropAny("calls_in_scaling_loop"))
	if !slices.Contains(calls, query) || slices.Contains(calls, "i.Tags.GetEnumerator") {
		t.Errorf("PerElement calls_in_scaling_loop = %v, want %s and no enumeration of a list", calls, query)
	}
	if depths, _ := f.PropAny("calls_in_scaling_loop_depth").([]int); len(depths) != len(calls) {
		t.Errorf("PerElement has %d depths for %d calls", len(depths), len(calls))
	}
	if got := csStrings(csSym(t, ff, "Repo.Materialised").PropAny("io_calls")); len(got) != 1 {
		t.Errorf("Materialised io_calls = %v, want the ToList alone", got)
	}
	if f := csSym(t, ff, "Repo.NestedLists"); f.PropAny("calls_in_loop") != nil {
		t.Errorf("NestedLists calls_in_loop = %v, want none", f.PropAny("calls_in_loop"))
	}
}
