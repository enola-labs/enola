package tsextractor

import (
	"bytes"
	"maps"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltables"
	"github.com/enola-labs/enola/internal/extractors/sqltext"
	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Tables named by SQL in TypeScript and JavaScript strings.
//
//	pool.query('SELECT total FROM orders WHERE id = $1', [id])     // reads orders
//	const INSERT = 'INSERT INTO audit_log (id) VALUES ($1)'        // whoever reads INSERT writes it
//	sql`DELETE FROM ${TABLE} WHERE id = ${id}`                     // writes what TABLE says
//
// A constant of the file is read where its name is; one of another file through the
// `names` edge the reading function has to it (sqltables.LinkConstants).

// otherDialects are the clients whose queries read like SQL and name no table: Salesforce
// objects, and the one container a Cosmos DB query runs against.
var otherDialects = [][]byte{[]byte("jsforce"), []byte("@azure/cosmos")}

// sqlScan reads the tables named by the queries one file holds in its strings.
type sqlScan struct {
	kinds *tsutil.KindTable
	src   []byte
	file  *sqltables.File
	// consts are the values the file binds at module scope ("INSERT"), in an object
	// there ("QUERIES.insert") or in a class ("Orders.insert"), nil for one it assigns
	// again.
	consts    map[string]*sitter.Node
	resolving map[string]bool
	found     func(ref sqltext.Ref, line int, stated bool)
}

// sqlScope is where an expression stands: the class around it, and the names the
// enclosing functions bind, nil outside one. shown says a page displays it.
type sqlScope struct {
	class string
	bound map[string]bool
	shown bool
}

// addSQLTables adds to a file's facts the tables its queries name, and records on each
// function the ones it uses.
func addSQLTables(kinds *tsutil.KindTable, root *sitter.Node, src []byte, relFile, dir string, ff []facts.Fact) []facts.Fact {
	sqltables.NoteRowNames(ff, src)
	if !sqltables.MayHold(src) {
		return ff
	}
	for _, client := range otherDialects {
		if bytes.Contains(src, client) {
			return ff
		}
	}
	file := sqltables.NewFile(ff, src, relFile, dir, "typescript")
	s := &sqlScan{kinds: kinds, src: src, file: file, found: file.Found, consts: map[string]*sitter.Node{}, resolving: map[string]bool{}}
	s.collectConsts(root)
	s.dropAssigned(root, "")
	s.walk(root, sqlScope{})
	for i := range ff {
		f := &ff[i]
		name, own := strings.CutPrefix(f.Name, dir+".")
		if !own || f.Kind != facts.KindSymbol || s.consts[name] == nil {
			continue
		}
		var refs []sqltext.Ref
		s.found = func(ref sqltext.Ref, _ int, _ bool) { refs = append(refs, ref) }
		s.useConst(name, 0)
		sqltables.SetConstant(f, refs)
	}
	return append(ff, file.Stored()...)
}

// linkSQLTables turns the tables recorded on each function into its relations. A symbol
// at the repository's root has no directory before its name, as a table has none.
func linkSQLTables(all []facts.Fact, modules map[string]bool) []facts.Fact {
	taken := maps.Clone(modules)
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			taken[all[i].Name] = true
		}
	}
	sqltables.LinkConstants(all)
	return sqltables.Link(all, taken)
}

func (s *sqlScan) text(n *sitter.Node) string { return nodeText(n, s.src) }

// inClass is the class around the body of n, when n declares one.
func (s *sqlScan) inClass(n *sitter.Node, class string) string {
	switch kindOf(s.kinds, n) {
	case "class_declaration", "abstract_class_declaration", "class":
		if name := n.ChildByFieldName("name"); name != nil {
			return s.text(name)
		}
		return "class" // no name can be this word
	}
	return class
}

// unwrapped is an expression without what only says its type.
func (s *sqlScan) unwrapped(n *sitter.Node) *sitter.Node {
	for n != nil {
		switch kindOf(s.kinds, n) {
		case "as_expression", "satisfies_expression", "parenthesized_expression", "non_null_expression":
			n = n.NamedChild(0)
		default:
			return n
		}
	}
	return nil
}

// collectConsts notes the values bound at module scope and in the classes there.
func (s *sqlScan) collectConsts(root *sitter.Node) {
	for i := range root.NamedChildCount() {
		stmt := root.NamedChild(i)
		if kindOf(s.kinds, stmt) == "export_statement" {
			if d := stmt.ChildByFieldName("declaration"); d != nil {
				stmt = d
			}
		}
		switch kindOf(s.kinds, stmt) {
		case "lexical_declaration", "variable_declaration":
			for j := range stmt.NamedChildCount() {
				d := stmt.NamedChild(j)
				name, value := d.ChildByFieldName("name"), s.unwrapped(d.ChildByFieldName("value"))
				if name == nil || value == nil || kindOf(s.kinds, name) != "identifier" {
					continue
				}
				if kindOf(s.kinds, value) == "object" {
					s.collectMembers(value, s.text(name))
				} else {
					s.consts[s.text(name)] = value
				}
			}
		case "class_declaration", "abstract_class_declaration":
			body := stmt.ChildByFieldName("body")
			if body == nil {
				continue
			}
			class := s.inClass(stmt, "")
			for j := range body.NamedChildCount() {
				m := body.NamedChild(j)
				name, value := m.ChildByFieldName("name"), s.unwrapped(m.ChildByFieldName("value"))
				if kindOf(s.kinds, m) == "public_field_definition" && name != nil && value != nil {
					s.consts[class+"."+s.text(name)] = value
				}
			}
		}
	}
}

// collectMembers notes the values an object holds by name.
func (s *sqlScan) collectMembers(object *sitter.Node, name string) {
	for i := range object.NamedChildCount() {
		pair := object.NamedChild(i)
		key, value := pair.ChildByFieldName("key"), s.unwrapped(pair.ChildByFieldName("value"))
		if kindOf(s.kinds, pair) == "pair" && key != nil && value != nil {
			s.consts[name+"."+strings.Trim(s.text(key), `"'`)] = value
		}
	}
}

// dropAssigned forgets what the file assigns: it then holds something other than what
// its declaration says.
func (s *sqlScan) dropAssigned(n *sitter.Node, class string) {
	class = s.inClass(n, class)
	switch kindOf(s.kinds, n) {
	case "assignment_expression", "augmented_assignment_expression":
		if left := n.ChildByFieldName("left"); left != nil {
			if name, ok := s.constName(left, sqlScope{class: class}); ok {
				s.consts[name] = nil
			}
		}
	}
	for i := range n.NamedChildCount() {
		s.dropAssigned(n.NamedChild(i), class)
	}
}

// constName returns the value of this file an expression refers to: INSERT,
// QUERIES.insert, Orders.insert, this.insert.
func (s *sqlScan) constName(n *sitter.Node, at sqlScope) (string, bool) {
	name := ""
	switch kindOf(s.kinds, n) {
	case "identifier", "shorthand_property_identifier":
		name = s.text(n)
		if at.bound[name] {
			return "", false
		}
	case "member_expression":
		object, property := n.ChildByFieldName("object"), n.ChildByFieldName("property")
		if object == nil || property == nil {
			return "", false
		}
		switch kindOf(s.kinds, object) {
		case "this":
			name = at.class + "." + s.text(property)
		case "identifier":
			if at.bound[s.text(object)] {
				return "", false
			}
			name = s.text(object) + "." + s.text(property)
		}
	}
	_, ok := s.consts[name]
	return name, ok
}

// constScope is where the value of a constant was written.
func constScope(name string) sqlScope {
	class, _, ok := strings.Cut(name, ".")
	if !ok {
		return sqlScope{}
	}
	return sqlScope{class: class}
}

// assemble reads a string expression, with sqltables.Unknown for what it cannot read.
func (s *sqlScan) assemble(n *sitter.Node, at sqlScope) string {
	n = s.unwrapped(n)
	if n == nil {
		return sqltables.Unknown
	}
	switch kindOf(s.kinds, n) {
	case "string", "template_string":
		var b strings.Builder
		for i := range n.NamedChildCount() {
			switch c := n.NamedChild(i); kindOf(s.kinds, c) {
			case "string_fragment":
				b.WriteString(s.text(c))
			case "escape_sequence":
				b.WriteString(tsEscapes.Replace(s.text(c)))
			case "template_substitution":
				b.WriteString(s.assemble(c.NamedChild(0), at))
			}
		}
		return b.String()
	case "binary_expression":
		if s.isSum(n) {
			return s.assemble(n.ChildByFieldName("left"), at) + s.assemble(n.ChildByFieldName("right"), at)
		}
	case "call_expression":
		if parts, sep, ok := s.joined(n); ok {
			var texts []string
			for i := range parts.NamedChildCount() {
				texts = append(texts, s.assemble(parts.NamedChild(i), at))
			}
			return strings.Join(texts, sep)
		}
	}
	name, ok := s.constName(n, at)
	if !ok || s.resolving[name] {
		return sqltables.Unknown
	}
	s.resolving[name] = true
	defer delete(s.resolving, name)
	return s.assemble(s.consts[name], constScope(name))
}

// tsEscapes undoes the escapes that stand between the words of a query.
var tsEscapes = strings.NewReplacer("\\\r\n", "", "\\\n", "", `\\`, `\`, `\n`, "\n", `\t`, "\t", `\r`, "\r", `\"`, `"`, `\'`, "'", "\\`", "`", `\$`, "$")

func (s *sqlScan) isSum(n *sitter.Node) bool {
	op := n.ChildByFieldName("operator")
	return op != nil && s.text(op) == "+"
}

// joined reads `['SELECT total', 'FROM orders'].join(' ')`.
func (s *sqlScan) joined(call *sitter.Node) (parts *sitter.Node, sep string, ok bool) {
	recv, method := tsMemberCallNode(s.kinds, call, s.src)
	if method != "join" || recv == nil || kindOf(s.kinds, recv) != "array" {
		return nil, "", false
	}
	args := call.ChildByFieldName("arguments")
	if args == nil || args.NamedChildCount() != 1 || kindOf(s.kinds, args.NamedChild(0)) != "string" {
		return nil, "", false
	}
	return recv, s.assemble(args.NamedChild(0), sqlScope{}), true
}

func tsMemberCallNode(kinds *tsutil.KindTable, call *sitter.Node, src []byte) (*sitter.Node, string) {
	fn := call.ChildByFieldName("function")
	if fn == nil || kindOf(kinds, fn) != "member_expression" {
		return nil, ""
	}
	return fn.ChildByFieldName("object"), nodeText(fn.ChildByFieldName("property"), src)
}

// walk finds the queries under n and reports the tables they name.
func (s *sqlScan) walk(n *sitter.Node, at sqlScope) {
	at.class = s.inClass(n, at.class)
	switch kind := kindOf(s.kinds, n); {
	case kind == "comment", kind == "import_statement":
		return
	case s.holdsText(n, kind):
		text := s.assemble(n, at)
		if !at.shown && !sqltables.NamesEntities(text) {
			for _, ref := range s.file.Refs(text) {
				s.found(ref, int(n.StartPosition().Row)+1, true)
			}
		}
		s.walkParts(n, at)
		return
	case kind == "identifier", kind == "shorthand_property_identifier", kind == "member_expression":
		if name, ok := s.constName(n, at); ok {
			if at.bound != nil && !at.shown {
				s.useConst(name, int(n.StartPosition().Row)+1)
			}
			return
		}
	case tsIsFunctionLike(kind):
		bound := boundNames(s.kinds, n, s.src)
		maps.Copy(bound, at.bound)
		at.bound, at.shown = bound, false
	case strings.HasPrefix(kind, "jsx_"):
		// `<CodeBlock code={`select …`} />`: a page that shows a query runs none.
		at.shown = true
	}
	for i := range n.NamedChildCount() {
		s.walk(n.NamedChild(i), at)
	}
}

// holdsText reports an expression whose value is a text the file spells out.
func (s *sqlScan) holdsText(n *sitter.Node, kind string) bool {
	switch kind {
	case "string", "template_string":
		return true
	case "binary_expression":
		return s.isSum(n)
	case "call_expression":
		_, _, ok := s.joined(n)
		return ok
	}
	return false
}

// walkParts looks inside an assembled text for the expressions that are not text.
func (s *sqlScan) walkParts(n *sitter.Node, at sqlScope) {
	switch kind := kindOf(s.kinds, n); kind {
	case "string":
	case "template_string", "template_substitution", "parenthesized_expression", "array":
		for i := range n.NamedChildCount() {
			s.walkParts(n.NamedChild(i), at)
		}
	case "string_fragment", "escape_sequence":
	case "binary_expression":
		if !s.isSum(n) {
			s.walk(n, at)
			return
		}
		for _, side := range []string{"left", "right"} {
			if c := n.ChildByFieldName(side); c != nil {
				s.walkParts(c, at)
			}
		}
	case "call_expression":
		if parts, _, ok := s.joined(n); ok {
			s.walkParts(parts, at)
			return
		}
		s.walk(n, at)
	default:
		s.walk(n, at)
	}
}

// useConst reports, at the line that refers to it, every table a constant's value names.
func (s *sqlScan) useConst(name string, line int) {
	value := s.consts[name]
	if value == nil || s.resolving[name] {
		return
	}
	switch kind := kindOf(s.kinds, value); {
	case tsIsFunctionLike(kind), kind == "class":
		return // it has its own body, and whoever calls it reaches that
	}
	s.resolving[name] = true
	defer delete(s.resolving, name)
	found := s.found
	defer func() { s.found = found }()
	s.found = func(ref sqltext.Ref, _ int, _ bool) { found(ref, line, false) }
	s.walk(value, constScope(name))
}
