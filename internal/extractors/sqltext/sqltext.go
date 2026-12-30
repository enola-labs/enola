// Package sqltext reads the tables a SQL statement written in a string names, for the
// extractors that find such strings in code.
//
// It is patterns, not a grammar: a string in code is any dialect, often assembled from
// parts the extractor cannot see. Whatever is not clearly a table is left out. A missing
// table is a gap somebody can find and close, while an invented one is a node other
// facts then depend on.
package sqltext

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// Ref is a table one statement names.
type Ref struct {
	Table string
	// Schema is what the statement qualified the table with, "" for a bare name.
	Schema string
	// Operation is the statement's verb: CREATE, ALTER, INSERT, UPDATE, DELETE, MERGE,
	// TRUNCATE or SELECT.
	Operation string
}

// Defines reports a statement that says what the table is rather than using its rows.
func (r Ref) Defines() bool { return r.Operation == "CREATE" || r.Operation == "ALTER" }

// Reads and Writes report which way the rows go. Defining a table is neither.
func (r Ref) Reads() bool  { return r.Operation == "SELECT" }
func (r Ref) Writes() bool { return !r.Reads() && !r.Defines() }

// tableName matches a table with up to two qualifiers, each part bare or quoted. Group
// 1 is the qualifiers with their dots, group 2 the table.
const tableName = "((?:[\"`\\[']?\\w+[\"`\\]']?\\s*\\.\\s*){0,2})[\"`\\[']?(\\w+)[\"`\\]']?"

var (
	reWrites = []struct {
		operation string
		re        *regexp.Regexp
	}{
		{"CREATE", regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?` + tableName)},
		{"ALTER", regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?` + tableName)},
		{"INSERT", regexp.MustCompile(`(?i)\b(?:INSERT\s+(?:OR\s+\w+\s+|IGNORE\s+)?|REPLACE\s+)INTO\s+` + tableName)},
		{"UPDATE", regexp.MustCompile(`(?i)\bUPDATE\s+(?:(?:ONLY|IGNORE|LOW_PRIORITY|OR\s+\w+)\s+)*` + tableName + `(?:\s+SET\b|\s+(?:AS\s+)?\w+\s+SET\s[^;]*?=)`)},
		{"DELETE", regexp.MustCompile(`(?i)\bDELETE\s+FROM\s+(?:ONLY\s+)?` + tableName)},
		{"MERGE", regexp.MustCompile(`(?i)\bMERGE\s+INTO\s+` + tableName + `(?:\s+WITH\s*\([^()]*\))?(?:\s+(?:AS\s+)?\w+)?\s+USING\b`)},
		{"TRUNCATE", regexp.MustCompile(`(?i)\bTRUNCATE\s+TABLE\s+(?:ONLY\s+)?` + tableName)},
	}
	reFrom = regexp.MustCompile(`(?i)\bFROM\s+(?:ONLY\s+)?` + tableName)
	reJoin = regexp.MustCompile(`(?i)\bJOIN\s+(?:ONLY\s+)?` + tableName)

	reSelect = regexp.MustCompile(`(?i)\bSELECT\b`)
	// reClauseEnd marks where a FROM clause stops and the rest of the statement begins.
	reClauseEnd = regexp.MustCompile(`(?i)\b(WHERE|GROUP\s+BY|ORDER\s+BY|HAVING|LIMIT|OFFSET|UNION|RETURNING)\b|;`)
	// reComment matches a `--` line comment or a `/* */` block comment.
	reComment = regexp.MustCompile(`--[^\n]*|/\*(?s:.*?)\*/`)
	// reCTE matches the name a WITH clause gives a query: `WITH a AS (`, `, b (x) AS (`.
	reCTE  = regexp.MustCompile(`(?i)(?:\bWITH\s+(?:RECURSIVE\s+)?|,\s*)"?(\w+)"?\s*(?:\([^()]*\)\s*)?AS\s+(?:(?:NOT\s+)?MATERIALIZED\s+)?\(`)
	reWith = regexp.MustCompile(`(?i)\bWITH\b`)
	// reQueryName matches a named query wherever its WITH may be: a program can keep
	// the parts of one statement in several strings.
	reQueryName = regexp.MustCompile(`(?i)(?:\b(TABLE|VIEW)\s+(?:IF\s+NOT\s+EXISTS\s+)?)?\b(\w+)"?\s*(?:\([^()]*\)\s*)?\bAS\s+(?:(?:NOT\s+)?MATERIALIZED\s+)?\(\s*(?:SELECT|WITH|INSERT|UPDATE|DELETE|VALUES|\{|%s)`)
	// reWithName matches a WITH clause that names a query, at the word itself.
	reWithName = regexp.MustCompile(`^(?i:WITH)\s+(?i:RECURSIVE\s+)?\\?"?\w+\\?"?\s*(?:\([^()]*\)\s*)?(?i:AS)\s+(?i:(?:NOT\s+)?MATERIALIZED\s+)?\(`)
	// reRename matches a table given another name, in a source file's strings.
	reRename = regexp.MustCompile("(?i)\\bALTER\\s+TABLE\\s+[\\\\\"`\\[]*(\\w+)[\\\\\"`\\]]*\\s+RENAME\\s+TO\\s+[\\\\\"`\\[]*(\\w+)")
	// reCreate matches a table a source file's strings create.
	reCreate = regexp.MustCompile("(?i)\\bCREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?[\\\\\"`\\[]*(\\w+)")
	// reTransition matches the name a trigger gives the rows a statement changed.
	reTransition = regexp.MustCompile("(?i)\\b(?:OLD|NEW)\\s+TABLE\\s+(?:AS\\s+)?[\\\\\"]*(\\w+)")
	// reRevoke matches a REVOKE whose FROM, next in the text, names a role.
	reRevoke = regexp.MustCompile(`(?i)\bREVOKE\b[^;]*$`)
	// reNotAClause matches what stands before a FROM that opens no FROM clause.
	reNotAClause = regexp.MustCompile(`(?i)\b(?:DELETE|DISTINCT)\s+$`)
	// reFromFunction matches a function whose arguments are separated by FROM.
	reFromFunction = regexp.MustCompile(`(?i)\b(?:EXTRACT|SUBSTRING|TRIM|OVERLAY|POSITION)\s*$`)
)

// reStatement matches the verb a statement opens with, after what may stand before it: a
// parenthesis, or a part the code fills in.
var reStatement = regexp.MustCompile(`(?i)^(?:[\s(;]|\{\w*\}|%s)*(SELECT|WITH|INSERT|REPLACE|UPDATE|DELETE|MERGE|TRUNCATE|CREATE|ALTER|DROP|EXPLAIN|BEGIN|SET|DECLARE)\b`)

// IsStatement reports that text is a SQL statement from its first word on. Code writes
// the verb in one case, all upper or all lower; "Select a file from the list" is a
// sentence. For a language whose strings are full of prose this is the gate to put
// before Refs.
func IsStatement(text string) bool {
	if len(text) > maxLiteral {
		return false
	}
	m := reStatement.FindStringSubmatch(stripComments(text))
	return m != nil && (m[1] == strings.ToUpper(m[1]) || m[1] == strings.ToLower(m[1]))
}

// maxLiteral is the largest string searched for SQL.
//
// Above some size a literal stops being a query and starts being a document, and a
// document contains every word eventually. Grafana embeds a ~100 KB JSON schema as one
// Go string; somewhere in it are the word SELECT and the phrases "from as" and "from
// by", so an unbounded search reports tables called `as` and `by`. No keyword gate helps,
// because at that length every keyword is present.
//
// 16 KB is measured, not guessed. Across Grafana's 6,184 Go files there are 403 literals
// containing both SELECT and a FROM clause: median 65 bytes, p99 2.9 KB, largest 6.4 KB,
// and none above 8 KB. The cap sits at 2.5x the largest real query observed, which is wide
// enough that a genuine statement hitting it would be remarkable and narrow enough to
// exclude the documents.
const maxLiteral = 16 * 1024

// Refs returns the tables text names, one per table, schema and operation, in the order
// of the operations above and then of the text.
func Refs(text string) []Ref {
	if len(text) > maxLiteral {
		return nil
	}
	text = stripComments(text)
	var out []Ref
	add := func(operation string, m []int, call bool) {
		r, ok := table(text, m, call)
		if !ok {
			return
		}
		r.Operation = operation
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	for _, w := range reWrites {
		for _, m := range w.re.FindAllStringSubmatchIndex(text, -1) {
			add(w.operation, m, true)
		}
	}
	if !selectGate(text) {
		return out
	}
	ctes := cteNames(text)
	read := func(m []int) {
		if m[2] == m[3] && ctes[strings.ToLower(text[m[4]:m[5]])] {
			return
		}
		add("SELECT", m, false)
	}
	for _, m := range reFrom.FindAllStringSubmatchIndex(text, -1) {
		if reNotAClause.MatchString(text[:m[0]]) || reRevoke.MatchString(text[:m[0]]) || inFromFunction(text[:m[0]]) {
			continue
		}
		read(m)
		// The FROM clause runs from the table just matched to whatever ends it. JOINs
		// inside that span belong to this query. Reading the clause rather than the whole
		// literal is what makes JOIN safe to read at all: "join time" in the prose around
		// a query cannot attach to it.
		end := len(text)
		if e := reClauseEnd.FindStringIndex(text[m[5]:]); e != nil {
			end = m[5] + e[0]
		}
		for _, j := range reJoin.FindAllStringSubmatchIndex(text[:end], -1) {
			if j[0] >= m[5] {
				read(j)
			}
		}
	}
	return out
}

// table reads a tableName match, and reports false when it is not a table's whole name.
// call says a "(" may follow it, as the column list of an INSERT or a CREATE does; after
// FROM it makes the name a function's.
func table(text string, m []int, call bool) (Ref, bool) {
	name := text[m[4]:m[5]]
	if isNoise(name) || (name[0] >= '0' && name[0] <= '9') {
		return Ref{}, false
	}
	// A name that runs on into a placeholder or a character no name holds is part of
	// one: `events_%s`, `events_{day}`, `public.{table}`, `my-project.sales`.
	end := m[5]
	if end < len(text) && strings.IndexByte("\"`]'", text[end]) >= 0 {
		end++
	}
	if end < len(text) {
		switch text[end] {
		case '.', '%', '{', '$', '?', '-', ':', '*', '#', '@', '<', '/':
			return Ref{}, false
		case '(':
			if !call {
				return Ref{}, false
			}
		}
	}
	schema := ""
	if q := strings.TrimRight(text[m[2]:m[3]], " \t\r\n."); q != "" {
		schema = strings.Trim(strings.TrimSpace(q[strings.LastIndexByte(q, '.')+1:]), "\"`[]'")
		switch strings.ToLower(schema) {
		case "information_schema", "pg_catalog", "sys", "mysql", "performance_schema":
			return Ref{}, false
		}
	}
	return Ref{Table: name, Schema: schema}, true
}

// QueryNames returns, in lower case, the names a source file's strings give to queries, for
// a caller whose statements are assembled from several of them.
func QueryNames(source string) map[string]bool {
	out := map[string]bool{}
	for _, m := range reQueryName.FindAllStringSubmatch(source, -1) {
		if m[1] == "" {
			out[strings.ToLower(m[2])] = true
		}
	}
	for _, m := range reTransition.FindAllStringSubmatch(source, -1) {
		out[strings.ToLower(m[1])] = true
	}
	return out
}

// NamesQueryWith reports that a source file's strings hold a WITH clause that names a
// query, whose readers may be in another file.
func NamesQueryWith(source []byte) bool {
	for _, word := range []string{"WITH", "with"} {
		for off := 0; ; {
			i := bytes.Index(source[off:], []byte(word))
			if i < 0 {
				break
			}
			off += i
			if reWithName.Match(source[off:min(off+maxWithName, len(source))]) {
				return true
			}
			off += len(word)
		}
	}
	return false
}

// maxWithName is how far a WITH is read for the name and columns of its first query.
const maxWithName = 300

// CopyNames returns, in lower case, the tables a source file's strings make only to
// rebuild another. SQLite changes a table by copying it:
//
//	CREATE TABLE "temporary_task" (…); INSERT INTO "temporary_task" SELECT … FROM "task";
//	DROP TABLE "task"; ALTER TABLE "temporary_task" RENAME TO "task"
//
// Undoing the change renames the other way. The copy has the table's name and more.
func CopyNames(source string) map[string]bool {
	renames := reRename.FindAllStringSubmatch(source, -1)
	if len(renames) == 0 {
		return nil
	}
	created := map[string]bool{}
	for _, m := range reCreate.FindAllStringSubmatch(source, -1) {
		created[strings.ToLower(m[1])] = true
	}
	out := map[string]bool{}
	for _, m := range renames {
		short, long := strings.ToLower(m[1]), strings.ToLower(m[2])
		if len(short) > len(long) {
			short, long = long, short
		}
		if short != long && strings.Contains(long, short) && (created[short] || created[long]) {
			out[long] = true
		}
	}
	return out
}

// cteNames returns, in lower case, the names a WITH clause gives its queries. Reading one
// reads what the query behind it reads, and that is found on its own.
func cteNames(text string) map[string]bool {
	if !reWith.MatchString(text) {
		return nil
	}
	out := map[string]bool{}
	for _, m := range reCTE.FindAllStringSubmatch(text, -1) {
		out[strings.ToLower(m[1])] = true
	}
	return out
}

// inFromFunction reports that before ends inside the arguments of a function that takes
// a FROM of its own: EXTRACT(EPOCH FROM created_at).
func inFromFunction(before string) bool {
	depth := 0
	for i := len(before) - 1; i >= 0; i-- {
		switch before[i] {
		case ')':
			depth++
		case '(':
			if depth == 0 {
				return reFromFunction.MatchString(before[:i])
			}
			depth--
		}
	}
	return false
}

// stripComments removes `-- …` line comments and `/* … */` block comments, leaving a
// space so the words either side stay apart.
//
// A comment inside a query is prose that happens to be surrounded by SQL, so it defeats
// every gate: the literal really is SQL, it really does contain SELECT, and the words in
// the comment are still English. Real example, from a Grafana migration:
//
//	-- For SQLite we need to recreate the table with primary key. CREATE TABLE was
//	-- generated by ".schema file" command after running migration.
//
// which produced a table called `was`. Stripping them is not a heuristic: a SQL comment
// is defined not to be part of the statement.
//
// A block comment is also where a query carries a hint for the database or its proxy,
// between the keywords a pattern reads: `DELETE /*vt+ MULTI_SHARD_AUTOCOMMIT=1 */ FROM
// orders` is a DELETE FROM orders that no pattern matched while the hint sat between
// DELETE and FROM.
func stripComments(s string) string { return reComment.ReplaceAllString(s, " ") }

// selectGate decides whether a string literal contains enough SQL for a bare FROM in it to
// mean a table.
//
// Every other pattern here names two keywords — CREATE TABLE, INSERT INTO, DELETE FROM,
// UPDATE … SET — so a literal has to be trying quite hard to match one by accident.
// The FROM pattern matched a bare `FROM <word>` anywhere in ANY string, and English uses that
// phrase constantly. Real examples, all from this repository's own help text and error
// messages, each of which became a `storage` fact for a table:
//
//	"the shape below comes from the parent commits"   -> table `the`
//	"never what came from what"                       -> table `what`
//	"telling an isolated service apart from one"      -> table `one`
//	"the revision it descends from in the graph"      -> table `in`
//
// That is worse than an imprecise finding, and differently. A finding is an opinion a
// reader weighs; a FACT is the layer everything else is computed from, and enola's central
// claim is that its facts are derived rather than guessed. A regex reading prose as SQL is
// guessing — it just happens to be a regex doing it rather than a model.
//
// The gate is the SELECT keyword itself, not a list of clause words. `WHERE`, `ORDER`,
// `GROUP` and `LIMIT` are also ordinary English, so admitting a bare FROM on their account
// would trade one class of false fact for a narrower one. The cost is a query FRAGMENT that
// carries no SELECT — a builder emitting " FROM users WHERE id = $1" — which is now missed.
// That is the right way to be wrong here: a missing fact is a gap somebody can find and
// close, while an invented one silently contradicts the graph's whole premise.
//
// SELECT right after `<` or `</` is an HTML tag name, not the keyword. An `html/template`
// page held in a Go constant has a `<select>` whenever it has a dropdown, and counting the
// tag let the page's prose ("fixes from someone other than the author") through as FROM
// clauses. SQL never puts `<` directly before SELECT: a comparison is followed by an
// operand, and a subquery opens with `(`.
func selectGate(literal string) bool {
	for _, loc := range reSelect.FindAllStringIndex(literal, -1) {
		before := literal[:loc[0]]
		before = strings.TrimSuffix(before, "/")
		if !strings.HasSuffix(before, "<") {
			return true
		}
	}
	return false
}

// isNoise returns true for common SQL keywords that are not table names.
func isNoise(name string) bool {
	lower := strings.ToLower(name)
	// The database's own catalog says nothing about what the program stores, and
	// `__TABLE__` is a name the code replaces.
	if strings.HasPrefix(lower, "pg_") || strings.HasPrefix(lower, "dba_") || (strings.HasPrefix(lower, "__") && strings.HasSuffix(lower, "__")) {
		return true
	}
	switch lower {
	case "select", "from", "where", "set", "into", "values", "table",
		"index", "view", "trigger", "procedure", "function",
		"dual", "information_schema", "pg_catalog",
		// Oracle's dictionary, whose names no schema marks. Its views with a name an
		// application could use for a table (user_views, all_users) are left out here.
		"product_component_version", "all_tables", "all_tab_columns", "all_tab_cols",
		"all_constraints", "all_cons_columns", "all_ind_columns", "all_indexes",
		"user_tables", "user_tab_columns", "user_tab_cols", "user_constraints",
		"user_cons_columns", "user_ind_columns", "user_tab_identity_cols",
		"nls_database_parameters", "nls_session_parameters",
		// PostGIS describes the columns of every other table in these.
		"geometry_columns", "geography_columns", "unnest",
		// More SQL keywords that reached the capture as though they were tables, each
		// seen in real code: `as` and `by` from clause boundaries, `length` from a call
		// in a column list.
		"as", "by", "length", "lateral",
		"sqlite_master", "sqlite_schema", "sqlite_sequence",
		// What English puts after "from" and "into". None names a table.
		"the", "a", "an", "this", "that", "these", "those", "your", "my", "our", "its",
		"their", "each", "every",
		// Go's regexp is RE2 and has no atomic groups, so `CREATE TABLE (?:IF NOT
		// EXISTS )?(\w+)` backtracks out of the optional clause when the literal ENDS
		// right after it — which is what `sql = "CREATE TABLE IF NOT EXISTS "` does in
		// Grafana's xorm, where the table name is appended separately. The engine then
		// captures the keyword itself. These three make that capture recognisable as
		// the keyword it is rather than a table called `IF`.
		"if", "not", "exists",
		// The row a trigger runs for.
		"old", "new":
		return true
	}
	return false
}
