package pythonextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func readsTables(f facts.Fact) []string {
	list, _ := f.PropAny(facts.PropReadsTables).([]string)
	return list
}

func writesTables(f facts.Fact) []string {
	list, _ := f.PropAny(facts.PropWritesTables).([]string)
	return list
}

// tableUses lists "<source> r=<tables> w=<tables> -> <depends_on targets>" for every
// fact that uses a table, sorted.
func tableUses(ff []facts.Fact) []string {
	tables := map[string]bool{}
	for _, f := range ff {
		if f.Kind == facts.KindStorage {
			tables[f.Name] = true
		}
	}
	var out []string
	for _, f := range ff {
		var deps []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelDependsOn && tables[r.Target] {
				deps = append(deps, r.Target)
			}
		}
		if len(deps)+len(readsTables(f))+len(writesTables(f)) == 0 {
			continue
		}
		slices.Sort(deps)
		out = append(out, f.Name+" r="+strings.Join(readsTables(f), ",")+" w="+strings.Join(writesTables(f), ",")+" -> "+strings.Join(deps, ","))
	}
	slices.Sort(out)
	return out
}

func TestContractTablesLinkTheContractAndItsOnlyHandler(t *testing.T) {
	const (
		head   = "name: n\nnode_type: effect\n"
		one    = "handler_routing:\n  handlers:\n    - {operation: a, handler: {name: HandlerA, module: shop.h}}\n"
		two    = one + "    - {operation: b, handler: {name: HandlerB, module: shop.h}}\n"
		gone   = "handler_routing:\n  handlers:\n    - {operation: a, handler: {name: HandlerGone, module: shop.h}}\n"
		tables = "db_io:\n  db_tables:\n    - {name: orders, schema: public, database_ref: app, access: write}\n    - {name: users, schema: public, access: read}\n    - {name: stock, access: read_write}\n"
		state  = "state_io: {database: app, table: carts, key: id}\n"
	)
	const contract = "c.yaml r=stock,users w=orders,stock -> orders,stock,users"
	const handler = "src/shop/h.HandlerA r=stock,users w=orders,stock -> orders,stock,users"
	cases := []struct {
		name, yaml string
		want       []string
	}{
		{"one handler", head + one + tables, []string{contract, handler}},
		{"two handlers: the contract alone", head + two + tables, []string{contract}},
		{"a handler that does not exist", head + gone + tables, []string{contract}},
		{"no handler", head + tables, []string{contract}},
		{"the root handler, with no routing entries", head + "handler: {name: HandlerA, module: shop.h}\n" + tables, []string{contract, handler}},
		{"no access stated: used, in no list", head + "db_io:\n  db_tables:\n    - {name: orders}\n", []string{"c.yaml r= w= -> orders"}},
		{"one table twice", head + "db_io:\n  db_tables:\n    - {name: orders, access: read}\n    - {name: orders, access: write}\n", []string{"c.yaml r=orders w=orders -> orders"}},
		{"a qualified name", head + "db_io:\n  db_tables:\n    - {name: public.orders, access: read}\n", []string{"c.yaml r=orders w= -> orders"}},
		{"a computed name", head + "db_io:\n  db_tables:\n    - {name: \"{prefix}_orders\", access: read}\n", nil},
		{"tables anywhere else are no declaration", head + "inputs:\n  db_tables:\n    - {name: orders, access: read}\n", nil},
		{"not a node contract", one + tables, nil},
		{"an insert is a write", head + "db_io:\n  db_tables:\n    - {name: orders, access: read_insert}\n    - {name: users, access: read_write_delete}\n", []string{"c.yaml r=orders,users w=orders,users -> orders,users"}},
		{"an access with an unknown word: used, in no list", head + "db_io:\n  db_tables:\n    - {name: orders, access: read_lock}\n", []string{"c.yaml r= w= -> orders"}},
		{"identity tables", head + one + "identity_io:\n  db_tables:\n    - {name: orders, access: read_update}\n    - {name: users, access: read}\n", []string{"c.yaml r=orders,users w=orders -> orders,users", "src/shop/h.HandlerA r=orders,users w=orders -> orders,users"}},
		{"saved state, one handler", head + one + state, []string{"c.yaml r=carts w=carts -> carts", "src/shop/h.HandlerA r=carts w=carts -> carts"}},
		{"saved state, two handlers: the contract alone", head + two + state, []string{"c.yaml r=carts w=carts -> carts"}},
		{"one table in two sections", head + "db_io:\n  db_tables:\n    - {name: carts, access: read}\n" + state, []string{"c.yaml r=carts w=carts -> carts"}},
		{"a state table with an overridable name", head + "state_io: {table: \"${env.CART_TABLE:carts}\"}\n", []string{"c.yaml r=carts w=carts -> carts"}},
		{"a state table only the deployment names", head + "state_io: {table: \"${env.CART_TABLE}\"}\n", nil},
		{"a state section with no table", head + "state_io: {database: app}\n", nil},
		{"a state table anywhere else", head + "inputs:\n  state_io: {table: carts}\n", nil},
		{"a table in a description", head + "description: Rows live in carts.\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ff := contractTopicFacts(t, map[string]string{
				"pyproject.toml": "[project]\nname = \"shop\"\n", "src/shop/__init__.py": "", "src/shop/h.py": topicHandlers, "c.yaml": c.yaml,
			})
			if got := tableUses(ff); !slices.Equal(got, c.want) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestContractTableFactStatesTheDeclaration(t *testing.T) {
	ff := contractTopicFacts(t, map[string]string{
		"pyproject.toml": "[project]\nname = \"shop\"\n", "src/shop/__init__.py": "",
		"src/shop/contract.yaml": "name: n\nnode_type: effect\ndb_io:\n  db_tables:\n    - name: orders\n      schema: public\n      database_ref: app\n      access: write\n",
	})
	for _, f := range ff {
		if f.Kind != facts.KindStorage {
			continue
		}
		for key, want := range map[string]string{"storage_kind": "table_reference", "source": "node-contract", "schema": "public", "database": "app", "access": "write"} {
			if got := f.PropString(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		if f.Name != "orders" || f.Line != 5 || !f.HasRelation(facts.RelDeclares, "src/shop") {
			t.Errorf("fact %s line %d relations %v", f.Name, f.Line, f.Relations)
		}
		return
	}
	t.Fatal("no table fact")
}

// Sections naming one table make one fact, with the access they allow together and the
// variable that can rename it.
func TestContractTableDeclaredTwiceIsOneFact(t *testing.T) {
	ff := contractTopicFacts(t, map[string]string{
		"pyproject.toml": "[project]\nname = \"shop\"\n", "src/shop/__init__.py": "",
		"c.yaml": "name: n\nnode_type: effect\nidentity_io:\n  db_tables:\n    - {name: orders, schema: public, access: read_insert}\n" +
			"state_io:\n  database: ${env.STATE_DB:app}\n  table: orders\n",
		"d.yaml": "name: m\nnode_type: effect\nstate_io:\n  table: ${env.CART_TABLE:carts}\n",
	})
	var got []string
	for _, f := range ff {
		if f.Kind == facts.KindStorage {
			got = append(got, strings.Join([]string{f.File, f.Name, f.PropString("schema"), f.PropString("database"), f.PropString("access"), f.PropString("name_env")}, "|"))
		}
	}
	slices.Sort(got)
	if want := []string{"c.yaml|orders|public|app|read_write|", "d.yaml|carts|||read_write|CART_TABLE"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A top-level package named like a table is the same node in the graph: the relation
// would land on the package.
func TestContractTableNamedLikeAPackageHasNoRelation(t *testing.T) {
	ff := contractTopicFacts(t, map[string]string{
		"pyproject.toml": "[project]\nname = \"shop\"\n", "orders/__init__.py": "", "orders/m.py": "def f(): pass\n",
		"c.yaml": "name: n\nnode_type: effect\ndb_io:\n  db_tables:\n    - {name: orders, access: write}\n",
	})
	if got, want := tableUses(ff), []string{"c.yaml r= w=orders -> "}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
