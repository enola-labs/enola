package facts

import "slices"

// Which tables a fact reads and which it writes, each a sorted list of table names.
//
// The relation from code to a table is depends_on whichever way the rows go, so impact
// and traversal find everything that touches the table. The lists say the direction:
// query_facts(prop=writes_tables, prop_value=orders) is what writes orders. A table
// whose access the source does not state has the relation and is in neither list.
const (
	PropReadsTables  = "reads_tables"
	PropWritesTables = "writes_tables"
)

// StorageKindTableReference is the storage_kind of a table some code or declaration
// names, as opposed to one the repository defines.
const StorageKindTableReference = "table_reference"

// AddTableAccess records in the lists that f reads or writes table.
func AddTableAccess(f *Fact, table string, reads, writes bool) {
	if reads {
		addToListProp(f, PropReadsTables, table)
	}
	if writes {
		addToListProp(f, PropWritesTables, table)
	}
}

func addToListProp(f *Fact, key, value string) {
	list, _ := f.PropAny(key).([]string)
	i, found := slices.BinarySearch(list, value)
	if found {
		return
	}
	f.SetProp(key, slices.Insert(slices.Clone(list), i, value))
}
