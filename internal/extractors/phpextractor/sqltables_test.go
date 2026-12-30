package phpextractor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestPHPSQLTables(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"src/Orders.php": `<?php
namespace App;

class Orders {
    private const TABLE = 'audit_log';
    private const INSERT = "INSERT INTO " . self::TABLE . " (id) VALUES (?)";
    private $find = 'SELECT id FROM invoices WHERE id = ?';
    private $changing = 'SELECT id FROM first_table';
    public function __construct(private \PDO $db) {}
    public function load(int $id) { return $this->db->prepare("SELECT total FROM orders WHERE id = ?"); }
    public function audit(int $id) { return $this->db->prepare(self::INSERT); }
    public function property() { return $this->db->prepare($this->find); }
    public function change() { $this->changing = 'x'; }
    public function changed() { return $this->db->prepare($this->changing); }
    public function heredoc() {
        $sql = <<<SQL
            SELECT o.id FROM ` + "`orders`" + ` o
            JOIN customers c ON c.id = o.customer_id AND c.kind = {$this->kind()}
        SQL;
        return $this->db->query($sql);
    }
    public function nowdoc() { return $this->db->exec(<<<'SQL'
DELETE FROM app.sessions
SQL); }
    public function dynamic($table) { $this->db->exec("DELETE FROM {$table}"); $this->db->exec('DELETE FROM ' . $table . '_log'); }
    public function sprintf($t) { return sprintf('SELECT * FROM %s WHERE id = %d', $t, 1); }
    public function dql($em) {
        $em->createQuery('SELECT u FROM App\Entity\User u WHERE u.id = 1');
        $em->createQuery('SELECT u.id FROM App\Entity\User u');
        return $em->createQuery('SELECT p FROM Product p');
    }
    public function prose() { return ['delete them, because', 'Select a file from the list', 'select one from the menu']; }
}
`,
		"src/wp.php": `<?php
function wp_posts() { global $wpdb; return $wpdb->get_col("SELECT ID FROM $wpdb->posts WHERE 1=1"); }
function wp_sessions() { global $wpdb; $wpdb->query("DELETE FROM {$wpdb->prefix}sessions"); }
function wp_joined() { global $wpdb; return $wpdb->get_col('SELECT t.* FROM ' . $wpdb->terms . " AS t INNER JOIN {$wpdb->term_taxonomy} AS tt ON 1"); }
function wp_dynamic($type) { global $wpdb; return $wpdb->get_col("SELECT * FROM {$wpdb->$type} WHERE 1"); }
function links() { global $wpdb; return $wpdb->get_col("SELECT * FROM $wpdb->links"); }
`,
	}
	var names []string
	for name, src := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	ff, err := New().Extract(context.Background(), dir, names)
	if err != nil {
		t.Fatal(err)
	}
	symbols := map[string]*facts.Fact{}
	tables := map[string]bool{}
	for i := range ff {
		switch f := &ff[i]; f.Kind {
		case facts.KindSymbol:
			symbols[strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "."), "App.")] = f
		case facts.KindStorage:
			tables[f.Name+" "+f.PropString("operation")] = true
		}
	}
	for name, want := range map[string]struct{ reads, writes string }{
		"Orders::load": {"orders", ""}, "Orders::audit": {"", "audit_log"}, "Orders::property": {"invoices", ""},
		"Orders::changed": {}, "Orders::heredoc": {"customers orders", ""}, "Orders::nowdoc": {"", "sessions"},
		"Orders::dynamic": {}, "Orders::sprintf": {}, "Orders::dql": {}, "Orders::prose": {},
		"wp_posts": {"posts", ""}, "wp_sessions": {"", "sessions"}, "wp_joined": {"term_taxonomy terms", ""}, "wp_dynamic": {},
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
	// The table has the name of a function: the relation would reach that instead.
	if f := symbols["links"]; f.HasRelation(facts.RelDependsOn, "links") || len(f.PropStrings(facts.PropReadsTables)) != 1 {
		t.Errorf("links reads %v with relations %v", f.PropStrings(facts.PropReadsTables), f.Relations)
	}
	for _, want := range []string{"orders SELECT", "customers SELECT", "audit_log INSERT", "invoices SELECT", "sessions DELETE",
		"first_table SELECT", "posts SELECT", "terms SELECT", "term_taxonomy SELECT", "links SELECT"} {
		if !tables[want] {
			t.Errorf("no storage fact %s", want)
		}
		delete(tables, want)
	}
	if len(tables) > 0 {
		t.Errorf("storage facts of no table: %v", tables)
	}
}
