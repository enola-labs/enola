// Package sqltables turns the tables that SQL in a source file names into facts, by the
// same rules for every language that keeps its queries in strings: a storage fact per
// table and operation in the file, and on each function the tables it uses.
//
// The extractor finds the strings and says which of them it assembled from what; package
// sqltext reads the tables out of the text.
package sqltables

import (
	"bytes"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltext"
	"github.com/enola-labs/enola/internal/facts"
)

// propPending holds the tables a function's queries name until every module is known,
// when Link turns them into relations.
const propPending = "sql_tables_pending"

// Unknown stands in an assembled query for a part the file does not spell out. No table
// name matches it, so a name holding one is left out.
const Unknown = "{}"

// unknownQualifier matches a schema known only at run time: "{}.orders" still names the
// table.
var unknownQualifier = regexp.MustCompile("(^|[^\\w}])[\"`]?\\{\\w*\\}[\"`]?\\.([\"`]?\\w)")

// lowerSQL matches the opening of a statement written in lower case, whose words code
// uses itself.
var lowerSQL = regexp.MustCompile(`\bselect\s|\b(?:insert|replace|merge)\s[\w\s]*\binto\s|\bupdate\s+\S+\s+(?:\w+\s+){0,2}set\s|\bdelete\s+from\s|\b(?:create|alter|truncate)\s+table\s`)

// MayHold is a cheap look at a whole file, so a file without a query is not walked again.
func MayHold(src []byte) bool {
	has := func(word string) bool { return bytes.Contains(src, []byte(word)) }
	return has("SELECT") || has("INTO ") || has("UPDATE ") || has("DELETE ") || has("TABLE ") || lowerSQL.Match(src)
}

// File gathers the tables one file's queries name.
type File struct {
	src                 []byte
	path, dir, language string
	// symbols are the file's facts, whose functions are given the tables they use.
	symbols []facts.Fact
	// queries are the names the file gives to queries, in lower case: a WITH clause and
	// the statement that reads it may be separate strings. nil until a table is read.
	queries map[string]bool
	seen    map[sqltext.Ref]bool
	stored  []facts.Fact
}

// NewFile starts reading a file whose symbols have been extracted.
func NewFile(symbols []facts.Fact, src []byte, path, dir, language string) *File {
	return &File{src: src, path: path, dir: dir, language: language, symbols: symbols, seen: map[sqltext.Ref]bool{}}
}

// Refs reads the tables an assembled text names, when the text is a statement.
func (f *File) Refs(text string) []sqltext.Ref {
	text = unknownQualifier.ReplaceAllString(text, "${1}${2}")
	if !sqltext.IsStatement(text) {
		return nil
	}
	return slices.DeleteFunc(sqltext.Refs(text), func(r sqltext.Ref) bool {
		if !r.Reads() || r.Schema != "" {
			return false
		}
		if f.queries == nil {
			f.queries = sqltext.QueryNames(string(f.src))
		}
		return f.queries[strings.ToLower(r.Table)]
	})
}

// Found records a table used at line by the innermost function there. stated says the
// query is written at that line, and not in a constant the line refers to.
func (f *File) Found(ref sqltext.Ref, line int, stated bool) {
	if fn := f.function(line); fn != nil {
		Use(fn, ref)
	}
	if !stated || f.seen[ref] {
		return
	}
	f.seen[ref] = true
	kind := facts.StorageKindTableReference
	if ref.Defines() {
		kind = "table"
	}
	props := map[string]any{"storage_kind": kind, "operation": ref.Operation, "language": f.language}
	if ref.Schema != "" {
		props["schema"] = ref.Schema
	}
	f.stored = append(f.stored, facts.Fact{
		Kind: facts.KindStorage, Name: ref.Table, File: f.path, Line: line, Props: props,
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: f.dir}},
	})
}

// Stored returns the storage facts of the tables found.
func (f *File) Stored() []facts.Fact { return f.stored }

// function returns the innermost function around a line, or nil.
func (f *File) function(line int) *facts.Fact {
	var best *facts.Fact
	for i := range f.symbols {
		s := &f.symbols[i]
		if s.Kind != facts.KindSymbol || line < s.Line || line > s.EndLine {
			continue
		}
		if k := s.PropString("symbol_kind"); k != facts.SymbolFunc && k != facts.SymbolMethod {
			continue
		}
		if best == nil || s.EndLine-s.Line <= best.EndLine-best.Line {
			best = s
		}
	}
	return best
}

// Use records on a function that its queries name a table. Link completes it.
func Use(fn *facts.Fact, ref sqltext.Ref) {
	fn.AddPropStrings(propPending, ref.Table)
	facts.AddTableAccess(fn, ref.Table, ref.Reads(), ref.Writes())
}

// Link turns the tables recorded on each function into its relations. taken are the names
// other nodes have, which a relation to a table of that name would reach instead.
func Link(ff []facts.Fact, taken map[string]bool) {
	for i := range ff {
		tables := ff[i].PropStrings(propPending)
		if len(tables) == 0 {
			continue
		}
		ff[i].DelProp(propPending)
		for _, table := range tables {
			LinkTable(&ff[i], table, false, false, taken)
		}
	}
}

// LinkTable records that f uses a table: depends_on, and the direction where it is known.
// A node of the table's name, a top-level package say, is the same node in the graph, so
// there the relation would name the package, and only the lists are written.
func LinkTable(f *facts.Fact, table string, reads, writes bool, taken map[string]bool) {
	facts.AddTableAccess(f, table, reads, writes)
	if !taken[table] && !f.HasRelation(facts.RelDependsOn, table) {
		f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelDependsOn, Target: table})
	}
}
