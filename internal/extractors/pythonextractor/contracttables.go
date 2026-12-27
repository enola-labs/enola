package pythonextractor

import (
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"gopkg.in/yaml.v3"
)

// contractTable is one table a node contract declares: a db_tables entry, or the table
// its state_io keeps its rows in.
type contractTable struct {
	name, schema, database, access string
	env                            string // the variable that overrides name, "" when it is fixed
	reads, writes                  bool
	line                           int
}

// readContractTables reads the tables a node contract declares under db_io.db_tables,
// identity_io.db_tables and state_io.table, each table once. Declarations naming one
// table are one table, read if any of them reads it and written if any writes it.
func readContractTables(doc *yaml.Node) []contractTable {
	var out []contractTable
	at := make(map[string]int)
	add := func(t contractTable, name string) {
		t.name, t.env = contractValue(name)
		t.database, _ = contractValue(t.database)
		// The table is named as the code's queries name it, without its schema.
		if dot := strings.LastIndexByte(t.name, '.'); dot >= 0 {
			if t.schema == "" {
				t.schema = t.name[:dot]
			}
			t.name = t.name[dot+1:]
		}
		if !sqlTableName.MatchString(t.name) {
			return
		}
		if i, ok := at[t.name]; ok {
			out[i].merge(t)
			return
		}
		at[t.name] = len(out)
		out = append(out, t)
	}
	for _, section := range []string{"db_io", "identity_io"} {
		list := yamlKey(yamlKey(doc, section), "db_tables")
		if list == nil || list.Kind != yaml.SequenceNode {
			continue
		}
		for _, entry := range list.Content {
			t := contractTable{
				schema: yamlScalar(yamlKey(entry, "schema")), database: yamlScalar(yamlKey(entry, "database_ref")), line: entry.Line,
			}
			access := yamlScalar(yamlKey(entry, "access"))
			if t.reads, t.writes = tableAccess(access); t.reads || t.writes {
				t.access = access
			}
			add(t, yamlScalar(yamlKey(entry, "name")))
		}
	}
	// The framework loads the row before the handler runs and saves what it returns, so
	// the table is read and written and no code names it.
	state := yamlKey(doc, "state_io")
	if table := yamlKey(state, "table"); table != nil {
		add(contractTable{
			schema: yamlScalar(yamlKey(state, "schema")), database: yamlScalar(yamlKey(state, "database")), line: table.Line,
			access: "read_write", reads: true, writes: true,
		}, yamlScalar(table))
	}
	return out
}

// merge adds another declaration of the same table.
func (t *contractTable) merge(o contractTable) {
	reads, writes := t.reads || o.reads, t.writes || o.writes
	switch {
	case o.access == "" || o.access == t.access:
	case t.access == "":
		t.access = o.access
	case reads && writes:
		t.access = "read_write"
	default:
		t.access = "write"
	}
	t.reads, t.writes = reads, writes
	if t.schema == "" {
		t.schema = o.schema
	}
	if t.database == "" {
		t.database = o.database
	}
}

// tableAccess reads an access value: the operations it allows, joined by underscores
// (read, read_insert, read_write_delete). A value with any other word says nothing.
func tableAccess(access string) (reads, writes bool) {
	for op := range strings.SplitSeq(access, "_") {
		switch op {
		case "read":
			reads = true
		case "write", "insert", "update", "delete":
			writes = true
		default:
			return false, false
		}
	}
	return reads, writes
}

// envDefault matches a value a deployment can override: ${env.VAR:default}.
var envDefault = regexp.MustCompile(`^\$\{env\.([A-Za-z_][A-Za-z0-9_]*):([^{}]*)\}$`)

// contractValue is the value a contract states, and the variable that overrides it when
// the value is the default of one. A variable with no default states no value, and is
// returned as written.
func contractValue(value string) (stated, env string) {
	if m := envDefault.FindStringSubmatch(value); m != nil {
		return m[2], m[1]
	}
	return value, ""
}

// fact is the contract's reference to the table: it says which table and how it is
// used, and does not define it.
func (t contractTable) fact(file string, modules map[string]bool) facts.Fact {
	props := map[string]any{
		"storage_kind":   facts.StorageKindTableReference,
		facts.PropSource: facts.SourceNodeContract,
		"language":       "python",
	}
	for key, value := range map[string]string{"schema": t.schema, "database": t.database, "access": t.access, "name_env": t.env} {
		if value != "" {
			props[key] = value
		}
	}
	f := facts.Fact{Kind: facts.KindStorage, Name: t.name, File: file, Line: t.line, Props: props}
	if dir := factpath.Dir(file); modules[dir] {
		f.Relations = []facts.Relation{{Kind: facts.RelDeclares, Target: dir}}
	}
	return f
}

// linkTable records that f uses a table: depends_on, and the direction where it is
// known. A top-level package of the table's name is the same node in the graph, so
// there the relation would name the package, and only the lists are written.
func linkTable(f *facts.Fact, table string, reads, writes bool, modules map[string]bool) {
	facts.AddTableAccess(f, table, reads, writes)
	if !modules[table] && !f.HasRelation(facts.RelDependsOn, table) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelDependsOn, Target: table})
	}
}
