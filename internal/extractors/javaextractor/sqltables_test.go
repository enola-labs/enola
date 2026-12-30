package javaextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestJavaSQLTables(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/app/Orders.java": `package app;
import org.springframework.jdbc.core.JdbcTemplate;
public class Orders {
  private static final String TABLE = "audit_log";
  static final String INSERT = "INSERT INTO " + TABLE + " (id) VALUES (?)";
  private String changing = "SELECT id FROM first_table";
  private final JdbcTemplate jdbc;
  Orders(JdbcTemplate jdbc) { this.jdbc = jdbc; }
  Integer load(long id) { return jdbc.queryForObject("SELECT total FROM orders WHERE id = ?", Integer.class, id); }
  void audit(long id) { jdbc.update(INSERT, id); }
  void joined() {
    jdbc.query("SELECT o.id FROM orders o " +
        "JOIN customers c ON c.id = o.customer_id " + tail(), null);
  }
  void block() {
    jdbc.update("""
        DELETE FROM app.sessions
        WHERE expired
        """);
  }
  void shadowed(String INSERT) { jdbc.update(INSERT); }
  void dynamic(String table) { jdbc.update("DELETE FROM " + table); jdbc.update(String.format("DELETE FROM %s", table)); }
  void change() { changing = "x"; }
  void changed() { jdbc.query(changing); }
  void prose() { log("Select a file from the list"); log("select one from the menu, then delete it"); }
  String tail() { return ""; }
}
`,
		"src/app/Other.java": `package app;
class Other {
  void across(org.springframework.jdbc.core.JdbcTemplate jdbc) { jdbc.update(Orders.INSERT); }
}
`,
		"src/app/OrderRepo.java": `package app;
import org.springframework.data.jpa.repository.Modifying;
import org.springframework.data.jpa.repository.Query;
interface OrderRepo {
  String CANDIDATES = " FROM vehicles v WHERE v.free";
  @Query(value = "SELECT * FROM shipments", nativeQuery = true) Object nativeShipments();
  @Query("SELECT s FROM Shipment s") Object jpqlShipments();
  @Query("SELECT s.id FROM shipment s") Object jpqlLowerCase();
  @Modifying @Query("UPDATE Shipment s SET s.done = true") int jpqlUpdate();
  @Query(value = "SELECT v.id" + CANDIDATES, countQuery = "SELECT count(*)" + CANDIDATES, nativeQuery = true) Object candidates();
}
`,
		"src/app/Dao.java": `package app;
import jakarta.persistence.EntityManager;
class Dao {
  static final String ENTITIES = "SELECT i.id FROM Invoice i";
  EntityManager em;
  Object jpql() { return em.createQuery("select i from invoice i where i.open"); }
  Object constant() { return em.createQuery(ENTITIES); }
  Object sql() { return em.createNativeQuery("SELECT id FROM Invoices"); }
}
`,
		"src/app/JdbcRepo.java": `package app;
import org.springframework.data.jdbc.repository.query.Query;
interface JdbcRepo { @Query("SELECT * FROM parcels") Object parcels(); }
`,
	})
	bySymbol := map[string]*facts.Fact{}
	tables := map[string]string{}
	for i := range ff {
		f := &ff[i]
		switch f.Kind {
		case facts.KindSymbol:
			bySymbol[strings.TrimPrefix(f.Name, "src/app.")] = f
			if f.PropAny("sql_constant_tables") != nil {
				t.Errorf("%s keeps the walker's note", f.Name)
			}
		case facts.KindStorage:
			tables[f.Name+" "+f.PropString("operation")] = f.PropString("schema")
		}
	}
	for name, want := range map[string]struct{ reads, writes string }{
		"Orders.load": {"orders", ""}, "Orders.audit": {"", "audit_log"}, "Orders.joined": {"customers orders", ""},
		"Orders.block": {"", "sessions"}, "Other.across": {"", "audit_log"},
		"Orders.shadowed": {}, "Orders.dynamic": {}, "Orders.changed": {}, "Orders.prose": {},
		"OrderRepo.nativeShipments": {"shipments", ""}, "OrderRepo.candidates": {"vehicles", ""},
		"OrderRepo.jpqlShipments": {}, "OrderRepo.jpqlLowerCase": {}, "OrderRepo.jpqlUpdate": {},
		"Dao.jpql": {}, "Dao.constant": {}, "Dao.sql": {"Invoices", ""}, "JdbcRepo.parcels": {"parcels", ""},
	} {
		f := bySymbol[name]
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
	for _, want := range []string{"orders SELECT", "customers SELECT", "audit_log INSERT", "sessions DELETE", "shipments SELECT",
		"vehicles SELECT", "Invoices SELECT", "parcels SELECT", "first_table SELECT"} {
		if _, ok := tables[want]; !ok {
			t.Errorf("no storage fact %s", want)
		}
		delete(tables, want)
	}
	if len(tables) > 0 {
		t.Errorf("storage facts of no table: %v", tables)
	}
}
