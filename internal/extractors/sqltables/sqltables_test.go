package sqltables

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A WITH clause names a query in one file, and a string of another reads it.
func TestQueryNamesOfADirectory(t *testing.T) {
	files := []struct{ path, sql string }{
		{"dao/builder.x", `"from (with entities as (%s) select * from entities)"; "WITH recent AS (SELECT id FROM visits) SELECT id FROM recent"`},
		{"dao/join.x", `SELECT id FROM entities JOIN orders ON true`},
		{"dao/recent.x", `SELECT id FROM recent`},
		{"dao/write.x", `INSERT INTO recent (id) VALUES (1)`},
		{"other/join.x", `SELECT id FROM picked`},
	}
	var all []facts.Fact
	for _, file := range files {
		dir, _, _ := strings.Cut(file.path, "/")
		ff := []facts.Fact{{Kind: facts.KindSymbol, Name: file.path, File: file.path, Line: 1, EndLine: 1,
			Props: map[string]any{"symbol_kind": facts.SymbolFunc}}}
		f := NewFile(ff, []byte(file.sql), file.path, dir, "x")
		for _, ref := range f.Refs(file.sql) {
			f.Found(ref, 1, true)
		}
		all = append(append(all, ff...), f.Stored()...)
	}
	all = Link(all, nil)
	reads := map[string]string{}
	var stored []string
	for i := range all {
		if all[i].Kind == facts.KindStorage {
			stored = append(stored, all[i].Name)
		} else {
			reads[all[i].Name] = strings.Join(all[i].PropStrings(facts.PropReadsTables), " ")
			if all[i].HasRelation(facts.RelDependsOn, "entities") || all[i].PropAny(propQueryNames) != nil {
				t.Errorf("%s: %v %v", all[i].Name, all[i].Relations, all[i].Props)
			}
		}
	}
	// recent is written, so a table has the name too.
	if reads["dao/join.x"] != "orders" || reads["dao/recent.x"] != "recent" || reads["other/join.x"] != "picked" {
		t.Errorf("reads %v", reads)
	}
	if slices.Contains(stored, "entities") || !slices.Contains(stored, "recent") || !slices.Contains(stored, "orders") {
		t.Errorf("stored %v", stored)
	}
}

func TestMayHoldASQLStatement(t *testing.T) {
	for src, want := range map[string]bool{
		`q("SELECT 1")`: true, `q("select id from orders")`: true, `q("insert into orders values (1)")`: true,
		`q("update orders set n = 1")`: true, `q("update orders as o set n = 1")`: true, "q(`delete\nfrom orders`)": true,
		`q("create table orders (id int)")`: true, `select`: false, `preselect all`: false,
		`update(orders); updated = set`: false, `delete orders`: false, `create a table`: false,
	} {
		if got := MayHold([]byte(src)); got != want {
			t.Errorf("MayHold(%q) = %v", src, got)
		}
	}
}
