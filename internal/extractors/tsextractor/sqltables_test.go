package tsextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestTSSQLTables(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/shared.ts": "export const AUDIT = 'INSERT INTO audit_log (id) VALUES ($1)'\n",
		"src/orders.ts": `
import { AUDIT } from './shared'
const LOAD = 'SELECT total FROM orders WHERE id = $1'
const TABLE = 'invoices'
const QUERIES = { gone: 'DELETE FROM carts', 'late': "SELECT id FROM late_fees" } as const
let changing = 'SELECT 1 FROM first_table'
changing = other()
export function load(id) { return pool.query(LOAD, [id]) }
export function audit(id) { return pool.query(AUDIT, [id]) }
export function named() { return pool.query(` + "`SELECT 1 FROM ${TABLE} WHERE id = ${id}`" + `) }
export const gone = () => pool.query(QUERIES.gone)
export function joined() { return pool.query(['SELECT o.id', 'FROM orders o', 'JOIN customers c ON true'].join('\n')) }
export function summed() { return pool.query('UPDATE stock ' + 'SET n = 1') }
export function tagged() { return sql` + "`DELETE FROM shipments WHERE id = ${id}`" + ` }
export function dynamic(table) { return pool.query(` + "`SELECT 1 FROM ${table}`" + `) }
export function shadowed(LOAD) { return pool.query(LOAD) }
export function changed() { return pool.query(changing) }
export function prose() { return 'Select a file from the list' }
export function revoked() { return pool.query('SELECT 1; REVOKE SELECT ON ALL TABLES IN SCHEMA app FROM anon') }
export class Repo {
  private static readonly ALL = 'SELECT * FROM products'
  private one = 'SELECT * FROM product'
  all() { return pool.query(Repo.ALL) }
  single() { return pool.query(this.one) }
}
`,
		"src/rebuild.ts": `
export class Rebuild {
  async up(q) {
    await q.query('CREATE TABLE "temporary_task" ("id" varchar)')
    await q.query('INSERT INTO "temporary_task"("id") SELECT "id" FROM "task"')
    await q.query('DROP TABLE "task"')
    await q.query('ALTER TABLE "temporary_task" RENAME TO "task"')
  }
}
`,
		"src/soql.ts":        "import jsforce from '@jsforce/jsforce-node'\nexport function contacts() { return conn.query('SELECT Id FROM Contact') }\n",
		"src/orders.test.ts": "export function fixture() { return pool.query('DELETE FROM test_only') }\n",
		"src/trigger.ts": `
export function trigger() { return pool.query("CREATE TRIGGER t AFTER INSERT ON album REFERENCING NEW TABLE AS inserted_rows") }
export function fired() { return pool.query('INSERT INTO album_audit SELECT id FROM inserted_rows') }
`,
		"src/page.tsx": `
export function Page() {
  return <div onClick={() => pool.query('DELETE FROM clicks')}><Code sql="SELECT * FROM shown" />{'SELECT * FROM shown_too'}</div>
}
`,
	}, false)
	symbols := map[string]*facts.Fact{}
	tables := map[string]bool{}
	for i := range ff {
		switch f := &ff[i]; f.Kind {
		case facts.KindSymbol:
			symbols[strings.TrimPrefix(f.Name, "src.")] = f
			for key := range f.Props {
				if strings.HasPrefix(key, "sql_") {
					t.Errorf("%s keeps the walker's note %s", f.Name, key)
				}
			}
		case facts.KindStorage:
			tables[f.Name+" "+f.PropString("operation")] = true
		}
	}
	for name, want := range map[string]struct{ reads, writes string }{
		"load": {"orders", ""}, "audit": {"", "audit_log"}, "named": {"invoices", ""}, "gone": {"", "carts"},
		"joined": {"customers orders", ""}, "summed": {"", "stock"}, "tagged": {"", "shipments"},
		"dynamic": {}, "shadowed": {}, "changed": {}, "prose": {}, "revoked": {}, "contacts": {}, "fired": {"", "album_audit"},
		"Repo.all": {"products", ""}, "Repo.single": {"product", ""}, "Rebuild.up": {"task", ""}, "Page": {"", "clicks"},
	} {
		f := symbols[name]
		if f == nil {
			t.Errorf("no symbol %s", name)
			continue
		}
		reads := strings.Join(f.PropStrings(facts.PropReadsTables), " ")
		writes := strings.Join(f.PropStrings(facts.PropWritesTables), " ")
		if reads != want.reads || writes != want.writes {
			t.Errorf("%s reads %q, writes %q; want %q, %q", name, reads, writes, want.reads, want.writes)
		}
		for _, table := range strings.Fields(want.reads + " " + want.writes) {
			if !f.HasRelation(facts.RelDependsOn, table) {
				t.Errorf("%s does not depend on %s", name, table)
			}
		}
	}
	for _, want := range []string{"orders SELECT", "audit_log INSERT", "late_fees SELECT", "task SELECT"} {
		if !tables[want] {
			t.Errorf("no storage fact %s in %v", want, tables)
		}
	}
	for name := range tables {
		if table, _, _ := strings.Cut(name, " "); strings.HasPrefix(table, "temporary_") || strings.HasPrefix(table, "shown") ||
			table == "anon" || table == "Contact" || table == "test_only" {
			t.Errorf("%s is no table", name)
		}
	}
}
