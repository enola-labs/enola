package pythonextractor

import (
	"bytes"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltext"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// propSQLTables holds the tables a function's queries name until every package is
// known, when linkSQLTables turns them into relations.
const propSQLTables = "sql_tables_pending"

// lowerSQL matches the opening of a statement written in lower case, whose words Python
// uses itself.
var lowerSQL = regexp.MustCompile(`\bselect\s|\b(?:insert|replace|merge)\s[\w\s]*\binto\s|\bupdate\s+\S+\s+(?:\w+\s+){0,2}set\s|\bdelete\s+from\s|\b(?:create|alter|truncate)\s+table\s`)

// maySQL is a cheap look at a whole file, so a file without a query is not walked again.
func maySQL(src []byte) bool {
	has := func(word string) bool { return bytes.Contains(src, []byte(word)) }
	return has("SELECT") || has("INTO ") || has("UPDATE ") || has("DELETE ") || has("TABLE ") || lowerSQL.Match(src)
}

// sqlUnknown stands in an assembled query for a part the file does not spell out. No
// table name matches it, so a name holding one is left out.
const sqlUnknown = "{}"

// unknownQualifier matches a schema known only at run time: f"{schema}.orders" still
// names the table.
var unknownQualifier = regexp.MustCompile("(^|[^\\w}])[\"`]?\\{\\w*\\}[\"`]?\\.([\"`]?\\w)")

// sqlScan reads the tables named by the queries one file holds in its strings.
//
// It is a pass of its own over the parsed file, not a part of the walk that finds calls:
// that walk reaches some bodies twice and binds them to different owners.
type sqlScan struct {
	src []byte
	// consts are the module's and its classes' values by name ("LIST", "Repo.find"),
	// nil for a name given more than one.
	consts map[string]*sitter.Node
	// resolving guards against a constant defined through itself.
	resolving map[string]bool
	// queries are the names the file gives to queries, in lower case: a WITH clause and
	// the statement that reads it may be separate strings. nil until a table is read.
	queries map[string]bool
	found   func(ref sqltext.Ref, line int, stated bool)
}

// sqlScope is where an expression stands.
type sqlScope struct {
	class string
	// bound are the names the enclosing functions bind themselves, nil outside one.
	bound map[string]bool
}

// addSQLTables adds to a file's facts the tables its queries name, and records on each
// function the ones it uses.
func addSQLTables(root *sitter.Node, src []byte, relFile, dir string, ff []facts.Fact) []facts.Fact {
	if !maySQL(src) {
		return ff
	}
	symbols := len(ff)
	// The innermost function around a line.
	owner := func(line int) *facts.Fact {
		var best *facts.Fact
		for i := range ff[:symbols] {
			f := &ff[i]
			if f.Kind != facts.KindSymbol || line < f.Line || line > f.EndLine {
				continue
			}
			if k := f.PropString("symbol_kind"); k != facts.SymbolFunc && k != facts.SymbolMethod {
				continue
			}
			if best == nil || f.EndLine-f.Line <= best.EndLine-best.Line {
				best = f
			}
		}
		return best
	}
	seen := map[sqltext.Ref]bool{}
	s := &sqlScan{src: src, consts: map[string]*sitter.Node{}, resolving: map[string]bool{}}
	s.found = func(ref sqltext.Ref, line int, stated bool) {
		if f := owner(line); f != nil {
			f.AddPropStrings(propSQLTables, ref.Table)
			facts.AddTableAccess(f, ref.Table, ref.Reads(), ref.Writes())
		}
		if !stated || seen[ref] {
			return
		}
		seen[ref] = true
		kind := facts.StorageKindTableReference
		if ref.Defines() {
			kind = "table"
		}
		props := map[string]any{"storage_kind": kind, "operation": ref.Operation, "language": "python"}
		if ref.Schema != "" {
			props["schema"] = ref.Schema
		}
		ff = append(ff, facts.Fact{
			Kind: facts.KindStorage, Name: ref.Table, File: relFile, Line: line, Props: props,
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: dir}},
		})
	}
	s.collectConsts(root, "")
	s.walk(root, sqlScope{})
	return ff
}

// linkSQLTables turns the tables recorded on each function into its relations.
func linkSQLTables(ff []facts.Fact, modules map[string]bool) {
	for i := range ff {
		tables := ff[i].PropStrings(propSQLTables)
		if len(tables) == 0 {
			continue
		}
		ff[i].DelProp(propSQLTables)
		for _, table := range tables {
			linkTable(&ff[i], table, false, false, modules)
		}
	}
}

// collectConsts records the names a module or class body assigns once.
func (s *sqlScan) collectConsts(body *sitter.Node, class string) {
	for i := range body.NamedChildCount() {
		stmt := body.NamedChild(i)
		if kindOf(stmt) == "decorated_definition" {
			stmt = stmt.ChildByFieldName("definition")
		}
		if stmt == nil {
			continue
		}
		switch kindOf(stmt) {
		case "class_definition":
			if inner := stmt.ChildByFieldName("body"); inner != nil {
				s.collectConsts(inner, sqlMember(class, pyFuncName(stmt, s.src)))
			}
		case "expression_statement":
			assign := firstChildOfKind(stmt, "assignment")
			if assign == nil {
				continue
			}
			left, right := assign.ChildByFieldName("left"), assign.ChildByFieldName("right")
			if left == nil || right == nil || kindOf(left) != "identifier" {
				continue
			}
			name := sqlMember(class, pyText(left, s.src))
			if _, again := s.consts[name]; again {
				right = nil
			}
			s.consts[name] = right
		}
	}
	if class != "" {
		s.dropReassigned(body, class)
	}
}

// dropReassigned forgets the class attributes a method assigns: what `self.query` holds
// is then not what the class body says.
func (s *sqlScan) dropReassigned(n *sitter.Node, class string) {
	for i := range n.NamedChildCount() {
		c := n.NamedChild(i)
		switch kindOf(c) {
		case "class_definition":
			continue
		case "assignment", "augmented_assignment":
			if left := c.ChildByFieldName("left"); left != nil && kindOf(left) == "attribute" {
				if name, ok := s.constName(left, sqlScope{class: class}); ok {
					s.consts[name] = nil
				}
			}
		}
		s.dropReassigned(c, class)
	}
}

func sqlMember(class, name string) string {
	if class == "" {
		return name
	}
	return class + "." + name
}

// constName returns the constant a name or an attribute of self, cls or a class of this
// file refers to.
func (s *sqlScan) constName(n *sitter.Node, at sqlScope) (string, bool) {
	name := pyText(n, s.src)
	switch kindOf(n) {
	case "identifier":
		if at.bound[name] {
			return "", false
		}
		if at.bound == nil && at.class != "" {
			if _, ok := s.consts[at.class+"."+name]; ok {
				return at.class + "." + name, true
			}
		}
	case "attribute":
		object, member, ok := strings.Cut(name, ".")
		if !ok {
			return "", false
		}
		if object == "self" || object == "cls" {
			if at.class == "" {
				return "", false
			}
			name = at.class + "." + member
		} else if at.bound[object] {
			return "", false
		}
	default:
		return "", false
	}
	_, ok := s.consts[name]
	return name, ok
}

// constScope is where the value of a constant was written.
func constScope(name string) sqlScope {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return sqlScope{class: name[:i]}
	}
	return sqlScope{}
}

// text assembles a string expression, with sqlUnknown for what it cannot read.
func (s *sqlScan) text(n *sitter.Node, at sqlScope) string {
	if n == nil {
		return sqlUnknown
	}
	switch kindOf(n) {
	case "string":
		var b strings.Builder
		prefix := ""
		if start := firstChildOfKind(n, "string_start"); start != nil {
			prefix = strings.ToLower(pyText(start, s.src))
		}
		for i := range n.NamedChildCount() {
			switch c := n.NamedChild(i); kindOf(c) {
			case "string_content":
				part := pyText(c, s.src)
				if !strings.Contains(prefix, "r") {
					part = sqlEscapes.Replace(part)
				}
				b.WriteString(part)
			case "interpolation":
				b.WriteString(s.text(c.ChildByFieldName("expression"), at))
			}
		}
		return b.String()
	case "concatenated_string":
		var b strings.Builder
		for i := range n.NamedChildCount() {
			if c := n.NamedChild(i); kindOf(c) == "string" {
				b.WriteString(s.text(c, at))
			}
		}
		return b.String()
	case "binary_operator":
		if !s.isSum(n) {
			return sqlUnknown
		}
		return s.text(n.ChildByFieldName("left"), at) + s.text(n.ChildByFieldName("right"), at)
	case "parenthesized_expression":
		if n.NamedChildCount() == 1 {
			return s.text(n.NamedChild(0), at)
		}
	case "identifier", "attribute":
		name, ok := s.constName(n, at)
		if !ok || s.resolving[name] {
			return sqlUnknown
		}
		s.resolving[name] = true
		defer delete(s.resolving, name)
		return s.text(s.consts[name], constScope(name))
	}
	return sqlUnknown
}

// sqlEscapes undoes the escapes that stand between the words of a query.
var sqlEscapes = strings.NewReplacer("\\\n", "", `\\`, `\`, `\n`, "\n", `\t`, "\t", `\r`, "\r", `\"`, `"`, `\'`, "'")

func (s *sqlScan) isSum(n *sitter.Node) bool {
	op := n.ChildByFieldName("operator")
	return op != nil && pyText(op, s.src) == "+"
}

// refs reads the tables an assembled text names, when the text is a statement.
func (s *sqlScan) refs(text string) []sqltext.Ref {
	text = unknownQualifier.ReplaceAllString(text, "${1}${2}")
	if !sqltext.IsStatement(text) {
		return nil
	}
	return slices.DeleteFunc(sqltext.Refs(text), func(r sqltext.Ref) bool {
		if !r.Reads() || r.Schema != "" {
			return false
		}
		if s.queries == nil {
			s.queries = sqltext.QueryNames(string(s.src))
		}
		return s.queries[strings.ToLower(r.Table)]
	})
}

// walk finds the queries under n and reports the tables they name.
func (s *sqlScan) walk(n *sitter.Node, at sqlScope) {
	switch kindOf(n) {
	case "string", "concatenated_string", "binary_operator":
		if kindOf(n) == "binary_operator" && !s.isSum(n) {
			break
		}
		for _, ref := range s.refs(s.text(n, at)) {
			s.found(ref, int(n.StartPosition().Row)+1, true)
		}
		s.walkParts(n, at)
		return
	case "identifier", "attribute":
		if name, ok := s.constName(n, at); ok {
			if at.bound != nil {
				s.useConst(name, int(n.StartPosition().Row)+1)
			}
			return
		}
		if object := n.ChildByFieldName("object"); object != nil {
			s.walk(object, at)
		}
		return
	case "keyword_argument":
		if v := n.ChildByFieldName("value"); v != nil {
			s.walk(v, at)
		}
		return
	case "expression_statement":
		if n.NamedChildCount() == 1 && stmtIsDocstring(n) {
			return
		}
	case "comment", "import_statement", "import_from_statement", "type":
		return
	case "class_definition":
		if body := n.ChildByFieldName("body"); body != nil {
			s.walk(body, sqlScope{class: sqlMember(at.class, pyFuncName(n, s.src))})
		}
		return
	case "function_definition":
		body := n.ChildByFieldName("body")
		if body == nil {
			return
		}
		params := n.ChildByFieldName("parameters")
		bound := collectLocalBoundNames(params, body, s.src)
		if bound == nil {
			bound = map[string]bool{}
		}
		for name := range at.bound {
			bound[name] = true
		}
		inner := sqlScope{class: at.class, bound: bound}
		if params != nil {
			s.walk(params, inner)
		}
		s.walk(body, inner)
		return
	}
	for i := range n.NamedChildCount() {
		s.walk(n.NamedChild(i), at)
	}
}

// walkParts looks inside an assembled text for the expressions that are not text.
func (s *sqlScan) walkParts(n *sitter.Node, at sqlScope) {
	switch kindOf(n) {
	case "string":
		for i := range n.NamedChildCount() {
			if c := n.NamedChild(i); kindOf(c) == "interpolation" {
				if expr := c.ChildByFieldName("expression"); expr != nil {
					s.walkParts(expr, at)
				}
			}
		}
	case "concatenated_string", "parenthesized_expression":
		for i := range n.NamedChildCount() {
			s.walkParts(n.NamedChild(i), at)
		}
	case "binary_operator":
		if !s.isSum(n) {
			s.walk(n, at)
			return
		}
		for _, side := range []string{"left", "right"} {
			if c := n.ChildByFieldName(side); c != nil {
				s.walkParts(c, at)
			}
		}
	default:
		s.walk(n, at)
	}
}

// useConst reports, at the line that refers to it, every table a constant's value names:
// a query, or a table of queries.
func (s *sqlScan) useConst(name string, line int) {
	value := s.consts[name]
	if value == nil || s.resolving[name] {
		return
	}
	s.resolving[name] = true
	defer delete(s.resolving, name)
	found := s.found
	defer func() { s.found = found }()
	s.found = func(ref sqltext.Ref, _ int, _ bool) { found(ref, line, false) }
	s.walk(value, constScope(name))
}
