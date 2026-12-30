// Package sqltables turns the tables that SQL in a source file names into facts, by the
// same rules for every language that keeps its queries in strings: a storage fact per
// table and operation in the file, and on each function the tables it uses.
//
// The extractor finds the strings and says which of them it assembled from what; package
// sqltext reads the tables out of the text.
package sqltables

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltext"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// propPending holds the tables a function's queries name until every module is known,
// when Link turns them into relations.
const propPending = "sql_tables_pending"

// propQueryNames holds, on a file's first fact, the names its WITH clauses give to
// queries (map[string]bool) until Link has every file of the directory.
const propQueryNames = "sql_query_names"

// propRowNames holds, on a file's first fact, the names its code gives to the rows a trigger
// changed (map[string]bool) until Link has every file.
const propRowNames = "sql_row_names"

// rowName matches the option that names those rows, SQL's REFERENCING NEW TABLE AS, where a
// library takes it in code: `referencingNewTableAs: 'inserted_rows'`.
var rowName = regexp.MustCompile(`(?i)\breferencing_?(?:old|new)_?table(?:_?(?:as|name))?["']?\s*[:=]\s*["'](\w+)["']`)

// NoteRowNames records the names a file's code gives to the rows a trigger changed. The
// trigger's function reads one like a table, often in another directory.
func NoteRowNames(symbols []facts.Fact, src []byte) {
	if len(symbols) == 0 || !bytes.Contains(src, []byte("eferencing")) {
		return
	}
	names := map[string]bool{}
	for _, m := range rowName.FindAllSubmatch(src, -1) {
		names[strings.ToLower(string(m[1]))] = true
	}
	if len(names) > 0 {
		symbols[0].SetProp(propRowNames, names)
	}
}

// Unknown stands in an assembled query for a part the file does not spell out. No table
// name matches it, so a name holding one is left out.
const Unknown = "{}"

// unknownQualifier matches a schema known only at run time: "{}.orders" still names the
// table.
var unknownQualifier = regexp.MustCompile("(^|[^\\w}])[\"`]?\\{\\w*\\}[\"`]?\\.([\"`]?\\w)")

// lowerVerbs open a statement written in lower case, and lowerSQL matches one at its verb.
// Code uses these words itself, so each is only a statement with what follows it.
var (
	lowerVerbs = [][]byte{
		[]byte("select"), []byte("insert"), []byte("replace"), []byte("merge"), []byte("update"),
		[]byte("delete"), []byte("create"), []byte("alter"), []byte("truncate"),
	}
	lowerSQL = regexp.MustCompile(`^(?:select\s|(?:insert|replace|merge)\s[\w\s]*\binto\s|update\s+\S+\s+(?:\w+\s+){0,2}set\s|delete\s+from\s|(?:create|alter|truncate)\s+table\s)`)
)

// MayHold is a cheap look at a whole file, so a file without a query is not walked again.
func MayHold(src []byte) bool {
	has := func(word string) bool { return bytes.Contains(src, []byte(word)) }
	return has("SELECT") || has("INTO ") || has("UPDATE ") || has("DELETE ") || has("TABLE ") || holdsLowerSQL(src)
}

// holdsLowerSQL looks at each verb in the file, which is much faster than searching the
// file for the pattern.
func holdsLowerSQL(src []byte) bool {
	for _, verb := range lowerVerbs {
		for off := 0; ; {
			i := bytes.Index(src[off:], verb)
			if i < 0 {
				break
			}
			at := off + i
			off = at + len(verb)
			if off < len(src) && isSpace(src[off]) && (at == 0 || !isWord(src[at-1])) && lowerSQL.Match(src[at:]) {
				return true
			}
		}
	}
	return false
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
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
	// copies are the tables the file makes only to rebuild another.
	copies map[string]bool
	seen   map[sqltext.Ref]bool
	stored []facts.Fact
}

// NewFile starts reading a file whose symbols have been extracted.
func NewFile(symbols []facts.Fact, src []byte, path, dir, language string) *File {
	f := &File{src: src, path: path, dir: dir, language: language, symbols: symbols, seen: map[sqltext.Ref]bool{}}
	if bytes.Contains(src, []byte("RENAME TO")) || bytes.Contains(src, []byte("rename to")) {
		f.copies = sqltext.CopyNames(string(src))
	}
	if len(symbols) > 0 && sqltext.NamesQueryWith(src) {
		symbols[0].SetProp(propQueryNames, sqltext.QueryNames(string(src)))
	}
	return f
}

// Refs reads the tables an assembled text names, when the text is a statement.
func (f *File) Refs(text string) []sqltext.Ref {
	text = unknownQualifier.ReplaceAllString(text, "${1}${2}")
	if !sqltext.IsStatement(text) {
		return nil
	}
	return slices.DeleteFunc(sqltext.Refs(text), func(r sqltext.Ref) bool {
		if f.copies[strings.ToLower(r.Table)] {
			return true
		}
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
		if line < s.Line || line > s.EndLine || !isFunction(s) {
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

// propConstant holds the tables a constant's queries name, for LinkConstants.
const propConstant = "sql_constant_tables"

// SetConstant records on a constant the tables its value names.
func SetConstant(constant *facts.Fact, refs []sqltext.Ref) {
	if len(refs) > 0 {
		constant.SetProp(propConstant, refs)
	}
}

// LinkConstants gives each function the tables of the constants it names, in whichever
// file they are declared. It runs before Link.
func LinkConstants(ff []facts.Fact) {
	tables := map[string][]sqltext.Ref{}
	for i := range ff {
		if refs, ok := ff[i].PropAny(propConstant).([]sqltext.Ref); ok {
			ff[i].DelProp(propConstant)
			tables[ff[i].Name] = append(tables[ff[i].Name], refs...)
		}
	}
	if len(tables) == 0 {
		return
	}
	for i := range ff {
		f := &ff[i]
		if !isFunction(f) {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelNames {
				for _, ref := range tables[r.Target] {
					Use(f, ref)
				}
			}
		}
	}
}

func isFunction(f *facts.Fact) bool {
	if f.Kind != facts.KindSymbol {
		return false
	}
	k := f.PropString("symbol_kind")
	return k == facts.SymbolFunc || k == facts.SymbolMethod
}

// Link turns the tables recorded on each function into its relations, and returns the
// facts. taken are the names other nodes have, which a relation to a table of that name
// would reach instead.
func Link(ff []facts.Fact, taken map[string]bool) []facts.Fact {
	ff = dropQueryNames(ff)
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
	return ff
}

// dropQueryNames leaves out what reads like a table and is a query: a WITH clause in one
// file of the directory names it, and a string in another reads it. A name anything
// writes, creates, maps to a class or reads in another directory is a table all the same.
//
// The rows a trigger changed are left out too, in whichever directory they are read
// (see NoteRowNames), unless something writes, creates or maps a table of that name.
func dropQueryNames(ff []facts.Fact) []facts.Fact {
	named := map[string]map[string]bool{} // by directory
	rows := map[string]bool{}
	for i := range ff {
		if names, ok := ff[i].PropAny(propRowNames).(map[string]bool); ok {
			ff[i].DelProp(propRowNames)
			maps.Copy(rows, names)
		}
		names, ok := ff[i].PropAny(propQueryNames).(map[string]bool)
		if !ok {
			continue
		}
		ff[i].DelProp(propQueryNames)
		dir := factpath.Dir(ff[i].File)
		if named[dir] == nil {
			named[dir] = map[string]bool{}
		}
		maps.Copy(named[dir], names)
	}
	if len(named) == 0 && len(rows) == 0 {
		return ff
	}
	isQuery := func(f *facts.Fact, table string) bool {
		name := strings.ToLower(table)
		return rows[name] || named[factpath.Dir(f.File)][name]
	}
	tables := map[string]bool{}
	for i := range ff {
		f := &ff[i]
		if f.Kind != facts.KindStorage {
			continue
		}
		if f.PropString("operation") != "SELECT" || f.PropString("schema") != "" || !isQuery(f, f.Name) {
			tables[strings.ToLower(f.Name)] = true
		}
		tables[strings.ToLower(f.PropString("table"))] = true
	}
	query := func(f *facts.Fact, table string) bool {
		return isQuery(f, table) && !tables[strings.ToLower(table)]
	}
	return slices.DeleteFunc(ff, func(f facts.Fact) bool {
		if f.Kind == facts.KindStorage {
			return query(&f, f.Name)
		}
		for _, key := range []string{propPending, facts.PropReadsTables} {
			list, ok := f.PropAny(key).([]string)
			if !ok || !slices.ContainsFunc(list, func(t string) bool { return query(&f, t) }) {
				continue
			}
			if list = slices.DeleteFunc(slices.Clone(list), func(t string) bool { return query(&f, t) }); len(list) > 0 {
				f.SetProp(key, list)
			} else {
				f.DelProp(key)
			}
		}
		return false
	})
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
