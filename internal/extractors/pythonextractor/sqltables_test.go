package pythonextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// sqlUse is what one function does with tables: reads, writes, and all it depends on.
type sqlUse struct{ reads, writes, uses []string }

func checkSQLUses(t *testing.T, ff []facts.Fact, want map[string]sqlUse) {
	t.Helper()
	tables := map[string]bool{}
	for _, f := range ff {
		if f.Kind == facts.KindStorage {
			tables[f.Name] = true
		}
	}
	got := map[string]sqlUse{}
	for _, f := range ff {
		if f.Kind != facts.KindSymbol {
			continue
		}
		u := sqlUse{reads: readsTables(f), writes: writesTables(f)}
		for _, r := range f.Relations {
			if r.Kind == facts.RelDependsOn && tables[r.Target] {
				u.uses = append(u.uses, r.Target)
			}
		}
		slices.Sort(u.uses)
		if len(u.reads)+len(u.writes)+len(u.uses) > 0 {
			got[f.Name] = u
		}
	}
	for name, w := range want {
		g := got[name]
		if !slices.Equal(g.reads, w.reads) || !slices.Equal(g.writes, w.writes) || !slices.Equal(g.uses, w.uses) {
			t.Errorf("%s = %+v, want %+v", name, g, w)
		}
		delete(got, name)
	}
	for name, g := range got {
		t.Errorf("%s uses tables it does not name: %+v", name, g)
	}
}

func TestSQLTables_FunctionListsWhatItsQueriesReadAndWrite(t *testing.T) {
	ff := extractRepo(t, map[string]string{"shop/__init__.py": "", "shop/store.py": `"""SELECT id FROM module_doc"""
from sqlalchemy import text

LIST = "SELECT id FROM carts"
QUERIES = {"drop": text("DELETE FROM carts WHERE id = :id")}
TABLE = "returns"
AMBIGUOUS = "a"
AMBIGUOUS = "b"

def plain(cur):
    """SELECT id FROM function_doc"""
    cur.execute("INSERT INTO orders (id) VALUES (%s)")

def split(cur):
    cur.execute("SELECT id "
                "FROM orders o "
                "JOIN lines l ON l.order_id = o.id")

def escaped(cur):
    cur.execute("SELECT id\nFROM orders\nWHERE id = 1")

def summed(cur, extra):
    cur.execute("UPDATE orders " + "SET n = 1 " + extra)

def through_constant(cur):
    cur.execute(LIST + " WHERE id = 1")

def through_registry(cur):
    cur.execute(QUERIES["drop"])

def named_table(cur):
    cur.execute(f"INSERT INTO {TABLE} (id) VALUES (1)")

def schema_only(cur, schema):
    cur.execute(f'SELECT id FROM "{schema}"."stock" WHERE id = 1')

def shadowed(cur, TABLE, LIST):
    cur.execute(f"INSERT INTO {TABLE} (id) VALUES (1)")
    cur.execute(LIST)

def two_values(cur):
    cur.execute(f"DELETE FROM {AMBIGUOUS}")

def part_of_a_name(cur, day):
    cur.execute(f"DELETE FROM events_{day}")
    cur.execute(f"DELETE FROM events_{day}.rows")

def in_parts(cur):
    recent = "WITH recent_ids AS (SELECT id FROM orders)"
    cur.execute("SELECT id FROM recent_ids")

def setup(cur):
    cur.execute("CREATE TABLE IF NOT EXISTS orders (id INT)")

def outer(cur):
    def inner():
        cur.execute("SELECT id FROM orders")
    return inner

def unrelated(LISTING):
    return dict(LIST=1, x=LISTING.LIST)

class Repo:
    table = "stock"
    find = "SELECT id FROM stock"
    changed = "SELECT id FROM never"

    def __init__(self, sql):
        self.changed = sql

    def get(self, cur):
        cur.execute(self.find)

    def put(self, cur):
        cur.execute(f"UPDATE {self.table} SET n = 1")

    def run(self, cur):
        cur.execute(self.changed)
`})
	checkSQLUses(t, ff, map[string]sqlUse{
		"shop/store.plain":            {nil, []string{"orders"}, []string{"orders"}},
		"shop/store.split":            {[]string{"lines", "orders"}, nil, []string{"lines", "orders"}},
		"shop/store.escaped":          {[]string{"orders"}, nil, []string{"orders"}},
		"shop/store.summed":           {nil, []string{"orders"}, []string{"orders"}},
		"shop/store.through_constant": {[]string{"carts"}, nil, []string{"carts"}},
		"shop/store.through_registry": {nil, []string{"carts"}, []string{"carts"}},
		"shop/store.named_table":      {nil, []string{"returns"}, []string{"returns"}},
		"shop/store.schema_only":      {[]string{"stock"}, nil, []string{"stock"}},
		"shop/store.in_parts":         {[]string{"orders"}, nil, []string{"orders"}},
		"shop/store.setup":            {nil, nil, []string{"orders"}},
		"shop/store.outer.inner":      {[]string{"orders"}, nil, []string{"orders"}},
		"shop/store.Repo.get":         {[]string{"stock"}, nil, []string{"stock"}},
		"shop/store.Repo.put":         {nil, []string{"stock"}, []string{"stock"}},
	})
	var kinds []string
	for _, f := range ff {
		if f.Kind == facts.KindStorage {
			kinds = append(kinds, f.Name+" "+f.PropString("operation")+" "+f.PropString("storage_kind"))
		}
	}
	slices.Sort(kinds)
	want := []string{
		"carts DELETE table_reference", "carts SELECT table_reference", "lines SELECT table_reference",
		"never SELECT table_reference", "orders CREATE table", "orders INSERT table_reference",
		"orders SELECT table_reference", "orders UPDATE table_reference", "returns INSERT table_reference",
		"stock SELECT table_reference", "stock UPDATE table_reference",
	}
	if !slices.Equal(kinds, want) {
		t.Errorf("storage facts:\n got %q\nwant %q", kinds, want)
	}
}

// English uses the same words, and an invented table is worse than a missed one.
func TestSQLTables_ProseIsNotAQuery(t *testing.T) {
	ff := extractRepo(t, map[string]string{"app/__init__.py": "", "app/ui.py": `
def messages():
    return [
        "Select a file from disk",
        "select one of the options from the list",
        "Could not SELECT rows FROM storage",
        "Update settings set by the admin",
        "Delete from history",
        "You are an analyst. SELECT the best answer FROM candidates.",
    ]
`})
	checkSQLUses(t, ff, nil)
	for _, f := range ff {
		if f.Kind == facts.KindStorage {
			t.Errorf("invented table %q", f.Name)
		}
	}
}

// A package named like the table is the same node, so only the lists name the table.
func TestSQLTables_PackageOfTheSameName(t *testing.T) {
	ff := extractRepo(t, map[string]string{"orders/__init__.py": "", "orders/db.py": `
def put(cur):
    cur.execute("INSERT INTO orders (id) VALUES (1)")
`})
	checkSQLUses(t, ff, map[string]sqlUse{"orders/db.put": {nil, []string{"orders"}, nil}})
}
