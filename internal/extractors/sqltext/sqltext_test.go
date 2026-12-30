package sqltext

import (
	"slices"
	"strings"
	"testing"
)

func refs(text string) string {
	var out []string
	for _, r := range Refs(text) {
		name := r.Table
		if r.Schema != "" {
			name = r.Schema + "." + name
		}
		out = append(out, r.Operation+" "+name)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func TestRefsReadsTheTablesAStatementNames(t *testing.T) {
	cases := []struct{ text, want string }{
		{"SELECT id FROM orders o JOIN users u ON u.id = o.user_id WHERE o.id = 1", "SELECT orders, SELECT users"},
		{"INSERT INTO orders (id) VALUES (1)", "INSERT orders"},
		{"INSERT INTO orders(id) SELECT id FROM drafts", "INSERT orders, SELECT drafts"},
		{"INSERT OR IGNORE INTO seen (id) VALUES (?)", "INSERT seen"},
		{"REPLACE INTO seen (id) VALUES (?)", "INSERT seen"},
		{"UPDATE stock SET n = 1", "UPDATE stock"},
		{"UPDATE ONLY stock AS s SET n = 1", "UPDATE stock"},
		{"UPDATE IGNORE `stock` SET n = 1", "UPDATE stock"},
		{"UPDATE OR REPLACE stock SET n = 1", "UPDATE stock"},
		{"INSERT INTO seen (x) VALUES (1) ON CONFLICT (x) DO UPDATE SET x = 2", "INSERT seen"},
		{"MERGE INTO totals USING staged ON true", "MERGE totals"},
		{"MERGE INTO totals WITH (HOLDLOCK) AS target USING (SELECT 1) AS source ON true", "MERGE totals"},
		{"TRUNCATE TABLE totals", "TRUNCATE totals"},
		{"CREATE TABLE IF NOT EXISTS app.users(id int)", "CREATE app.users"},
		{"ALTER TABLE users ADD COLUMN x int", "ALTER users"},

		// A qualified table is named after itself.
		{"INSERT INTO public.shipments (id) VALUES ($1)", "INSERT public.shipments"},
		{`SELECT 1 FROM "app"."users"`, "SELECT app.users"},
		{"DELETE FROM `shop`.`carts`", "DELETE shop.carts"},
		{"SELECT 1 FROM db.app.users", "SELECT app.users"},
		{"SELECT 1 FROM [dbo].[users]", "SELECT dbo.users"},
		{"SELECT 1 FROM information_schema.tables", ""},

		// A delete is not a read of what it deletes from.
		{"DELETE FROM carts WHERE id IN (SELECT cart_id FROM expired)", "DELETE carts, SELECT expired"},

		// Names that are no table.
		{"SELECT VERSION FROM PRODUCT_COMPONENT_VERSION", ""},
		{"SELECT s.bytes FROM dba_segments s JOIN user_tab_cols c ON true", ""},
		{"INSERT INTO album_audit SELECT id FROM OLD", "INSERT album_audit"},
		{"SELECT name FROM user_views", "SELECT user_views"},
		{"REVOKE SELECT ON orders FROM anon; SELECT id FROM orders", "SELECT orders"},
		{"WITH recent AS (SELECT id FROM orders), top (id) AS MATERIALIZED (SELECT id FROM recent) SELECT id FROM top JOIN Recent ON true", "SELECT orders"},
		{"WITH users AS (SELECT id FROM app.users) SELECT id FROM users", "SELECT app.users"},
		{"SELECT EXTRACT(EPOCH FROM created_at) FROM visits", "SELECT visits"},
		{"SELECT extract(epoch FROM (now() - started_at)) FROM jobs", "SELECT jobs"},
		{"SELECT trim(both ' ' FROM name) FROM people", "SELECT people"},
		{"SELECT n FROM generate_series(1, 10) n", ""},
		{"SELECT id FROM items WHERE a IS DISTINCT FROM b", "SELECT items"},
		{"SELECT id FROM (SELECT id FROM inner_t) x", "SELECT inner_t"},

		// Names only partly there.
		{"SELECT id FROM events_%s", ""},
		{"SELECT id FROM events_{day}", ""},
		{"INSERT INTO public.{table} (id) VALUES (1)", ""},
		{"SELECT id FROM %s", ""},
		{"SELECT id FROM `my-project.sales.orders`", ""},
		{"CREATE TABLE IF NOT EXISTS ", ""},

		// The database's own tables, a keyword, and a name the code replaces.
		{"SELECT relname FROM pg_class JOIN orders ON true", "SELECT orders"},
		{"SELECT name FROM sqlite_master", ""},
		{"SELECT name FROM sys.tables", ""},
		{"SELECT user FROM mysql.user", ""},
		{"SELECT id FROM orders LEFT JOIN LATERAL (SELECT 1) x ON true", "SELECT orders"},
		{"UPDATE __TABLE__ SET n = 1", ""},

		// Prose and markup.
		{"Failed to update Onyx document set", ""},
		{"append=true: merge into one graph", ""},
		{"UPDATE `user` SET n = 1", "UPDATE user"},
		{"MERGE INTO totals AS t USING staged ON true", "MERGE totals"},
		{"the shape below comes from the parent commits", ""},
		{`<select name="x"></select> fixes from someone other than the author`, ""},
		{"SELECT 1 -- copied from users\n FROM orders", "SELECT orders"},
		{"DELETE /*vt+ X=1 */ FROM orders", "DELETE orders"},
		{"SELECT 1 FROM orders WHERE x; join time later", "SELECT orders"},
	}
	for _, c := range cases {
		if got := refs(c.text); got != c.want {
			t.Errorf("%q\n got  %q\n want %q", c.text, got, c.want)
		}
	}
}

func TestRefDirection(t *testing.T) {
	for op, want := range map[string][2]bool{
		"SELECT": {true, false}, "INSERT": {false, true}, "UPDATE": {false, true}, "DELETE": {false, true},
		"MERGE": {false, true}, "TRUNCATE": {false, true}, "CREATE": {false, false}, "ALTER": {false, false},
	} {
		if r := (Ref{Operation: op}); r.Reads() != want[0] || r.Writes() != want[1] {
			t.Errorf("%s reads %v writes %v", op, r.Reads(), r.Writes())
		}
	}
}

func TestIsStatement(t *testing.T) {
	for text, want := range map[string]bool{
		"SELECT 1": true, "\n  -- all\n  select id from t": true, "(SELECT 1)": true, "{} SELECT 1": true,
		"WITH a AS (SELECT 1) SELECT 1": true, "DROP TABLE a; CREATE TABLE a (id INT)": true,
		"Select a file": false, "Please SELECT one": false, "selected rows from x": false, "": false,
	} {
		if got := IsStatement(text); got != want {
			t.Errorf("IsStatement(%q) = %v", text, got)
		}
	}
}

func TestQueryNames(t *testing.T) {
	got := QueryNames("WITH a AS (SELECT 1), B (x) AS MATERIALIZED (\n SELECT 1)\nCREATE TABLE c AS (SELECT 1)\nx AS (y)")
	if len(got) != 2 || !got["a"] || !got["b"] {
		t.Errorf("QueryNames = %v, want a and b", got)
	}
}
