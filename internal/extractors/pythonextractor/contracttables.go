package pythonextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"gopkg.in/yaml.v3"
)

// contractTable is one db_io.db_tables entry of a node contract.
type contractTable struct {
	name, schema, database, access string
	line                           int
}

// readContractTables reads db_io.db_tables, each table once. Two entries naming one
// table with different access are one table read and written.
func readContractTables(doc *yaml.Node) []contractTable {
	list := yamlKey(yamlKey(doc, "db_io"), "db_tables")
	if list == nil || list.Kind != yaml.SequenceNode {
		return nil
	}
	var out []contractTable
	at := make(map[string]int, len(list.Content))
	for _, entry := range list.Content {
		t := contractTable{
			name: yamlScalar(yamlKey(entry, "name")), schema: yamlScalar(yamlKey(entry, "schema")),
			database: yamlScalar(yamlKey(entry, "database_ref")), line: entry.Line,
		}
		// The table is named as the code's queries name it, without its schema.
		if dot := strings.LastIndexByte(t.name, '.'); dot >= 0 {
			if t.schema == "" {
				t.schema = t.name[:dot]
			}
			t.name = t.name[dot+1:]
		}
		if !sqlTableName.MatchString(t.name) {
			continue
		}
		switch access := yamlScalar(yamlKey(entry, "access")); access {
		case "read", "write", "read_write":
			t.access = access
		}
		if i, ok := at[t.name]; ok {
			if t.access != "" && t.access != out[i].access {
				if out[i].access == "" {
					out[i].access = t.access
				} else {
					out[i].access = "read_write"
				}
			}
			continue
		}
		at[t.name] = len(out)
		out = append(out, t)
	}
	return out
}

func (t contractTable) reads() bool  { return t.access == "read" || t.access == "read_write" }
func (t contractTable) writes() bool { return t.access == "write" || t.access == "read_write" }

// fact is the contract's reference to the table: it says which table and how it is
// used, and does not define it.
func (t contractTable) fact(file string, modules map[string]bool) facts.Fact {
	props := map[string]any{
		"storage_kind":   facts.StorageKindTableReference,
		facts.PropSource: facts.SourceNodeContract,
		"language":       "python",
	}
	for key, value := range map[string]string{"schema": t.schema, "database": t.database, "access": t.access} {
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
