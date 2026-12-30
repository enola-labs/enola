package phpextractor

import (
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltables"
	"github.com/enola-labs/enola/internal/extractors/sqltext"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Tables named by SQL in PHP strings.
//
//	$db->prepare("SELECT total FROM orders WHERE id = ?")       // reads orders
//	private const INSERT = "INSERT INTO audit_log …";           // whoever reads self::INSERT writes it
//	$em->createQuery('SELECT u FROM App\Entity\User u')         // DQL: an entity, no table
//	"SELECT ID FROM $wpdb->posts"                               // reads posts
//	"SELECT * FROM {$wpdb->prefix}sessions"                     // reads sessions
//
// WordPress writes the installation's prefix before each table name, and `$wpdb->posts`
// is its table posts under that prefix. The name without it is what the code states.

// sqlScan reads the tables named by the queries one file holds in its strings.
type sqlScan struct {
	src  []byte
	file *sqltables.File
	// consts are the file's constants ("LIMIT", "Orders::INSERT") and property defaults
	// ("Orders::$insert"), nil for one the file assigns again.
	consts    map[string]*sitter.Node
	resolving map[string]bool
	found     func(ref sqltext.Ref, line int, stated bool)
}

// sqlScope is where an expression stands: the class, by its short name, and whether a
// function's body.
type sqlScope struct {
	class  string
	inside bool
}

// addSQLTables adds to the file's facts the tables its queries name, and records on each
// function the ones it uses.
func (w *phpWalker) addSQLTables(root *sitter.Node) {
	if !sqltables.MayHold(w.src) {
		return
	}
	file := sqltables.NewFile(w.out, w.src, w.relFile, w.dir, "php")
	s := &sqlScan{src: w.src, file: file, found: file.Found, consts: map[string]*sitter.Node{}, resolving: map[string]bool{}}
	s.collectConsts(root, "")
	s.dropAssigned(root, "")
	s.walk(root, sqlScope{})
	w.out = append(w.out, file.Stored()...)
}

// linkSQLTables turns the tables recorded on each function into its relations. A
// function or class of no namespace has a bare name, as a table has.
func linkSQLTables(all []facts.Fact, modules map[string]bool) []facts.Fact {
	taken := make(map[string]bool, len(modules))
	for m := range modules {
		taken[m] = true
	}
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			taken[all[i].Name] = true
		}
	}
	return sqltables.Link(all, taken)
}

// inClass is the class around the body of n, when n declares one.
func (s *sqlScan) inClass(n *sitter.Node, class string) string {
	switch kindOf(n) {
	case "class_declaration", "interface_declaration", "trait_declaration", "enum_declaration":
		return phpText(n.ChildByFieldName("name"), s.src)
	case "anonymous_class":
		return "class@anonymous"
	}
	return class
}

func (s *sqlScan) collectConsts(n *sitter.Node, class string) {
	class = s.inClass(n, class)
	switch kindOf(n) {
	case "const_element":
		if n.NamedChildCount() == 2 {
			name := phpText(n.NamedChild(0), s.src)
			if class != "" {
				name = class + "::" + name
			}
			s.consts[name] = n.NamedChild(1)
		}
		return
	case "property_element":
		if value := n.ChildByFieldName("default_value"); value != nil {
			s.consts[class+"::"+phpText(n.ChildByFieldName("name"), s.src)] = value
		}
		return
	case "function_call_expression":
		if strings.EqualFold(phpText(n.ChildByFieldName("function"), s.src), "define") {
			args := n.ChildByFieldName("arguments")
			name, value := positionalArg(args, 0), positionalArg(args, 1)
			if name != nil && value != nil && stringLiteral(name, s.src) != "" {
				s.consts[stringLiteral(name, s.src)] = value
			}
		}
	}
	for i := range n.NamedChildCount() {
		s.collectConsts(n.NamedChild(i), class)
	}
}

// dropAssigned forgets the properties the file assigns: what they hold is then not what
// their declaration says.
func (s *sqlScan) dropAssigned(n *sitter.Node, class string) {
	class = s.inClass(n, class)
	switch kindOf(n) {
	case "assignment_expression", "augmented_assignment_expression":
		if name, ok := s.constName(n.ChildByFieldName("left"), class); ok {
			s.consts[name] = nil
		}
	}
	for i := range n.NamedChildCount() {
		s.dropAssigned(n.NamedChild(i), class)
	}
}

// constName returns the constant or property of this file an expression refers to:
// LIMIT, self::INSERT, Orders::INSERT, $this->insert, self::$insert.
func (s *sqlScan) constName(n *sitter.Node, class string) (string, bool) {
	if n == nil {
		return "", false
	}
	name := ""
	switch kindOf(n) {
	case "name":
		name = phpText(n, s.src)
	case "class_constant_access_expression", "scoped_property_access_expression":
		scope, member, ok := strings.Cut(phpText(n, s.src), "::")
		if !ok {
			return "", false
		}
		switch strings.ToLower(scope) {
		case "self", "static", "$this":
			scope = class
		default:
			scope = lastNsSegment(scope)
		}
		name = scope + "::" + member
	case "member_access_expression":
		if phpText(n.ChildByFieldName("object"), s.src) != "$this" {
			return "", false
		}
		name = class + "::$" + phpText(n.ChildByFieldName("name"), s.src)
	default:
		return "", false
	}
	_, ok := s.consts[name]
	return name, ok
}

// constClass is the class a constant's value was written in.
func constClass(name string) string {
	class, _, ok := strings.Cut(name, "::")
	if !ok {
		return ""
	}
	return class
}

// text assembles a string expression, with sqltables.Unknown for what it cannot read.
func (s *sqlScan) text(n *sitter.Node, class string) string {
	if n == nil {
		return sqltables.Unknown
	}
	switch kindOf(n) {
	case "string", "encapsed_string", "heredoc_body", "nowdoc_body":
		var b strings.Builder
		for i := range n.NamedChildCount() {
			switch c := n.NamedChild(i); kindOf(c) {
			case "string_content", "nowdoc_string", "escape_sequence":
				b.WriteString(phpEscapes.Replace(phpText(c, s.src)))
			default:
				b.WriteString(s.text(c, class))
			}
		}
		return b.String()
	case "heredoc", "nowdoc":
		return s.text(n.ChildByFieldName("value"), class)
	case "binary_expression":
		if s.isJoin(n) {
			return s.text(n.ChildByFieldName("left"), class) + s.text(n.ChildByFieldName("right"), class)
		}
	case "parenthesized_expression":
		if n.NamedChildCount() == 1 {
			return s.text(n.NamedChild(0), class)
		}
	case "member_access_expression", "member_call_expression":
		if table, ok := s.wpdbTable(n); ok {
			return table
		}
	}
	name, ok := s.constName(n, class)
	if !ok || s.resolving[name] {
		return sqltables.Unknown
	}
	s.resolving[name] = true
	defer delete(s.resolving, name)
	return s.text(s.consts[name], constClass(name))
}

// phpEscapes undoes the escapes that stand between the words of a query.
var phpEscapes = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t", `\r`, "\r", `\"`, `"`, `\'`, "'", `\$`, "$")

func (s *sqlScan) isJoin(n *sitter.Node) bool {
	op := n.ChildByFieldName("operator")
	return op != nil && phpText(op, s.src) == "."
}

// wpdbTable reads a member of WordPress's database object that stands in a query: a
// table by its own name, and "" for the prefix before one.
func (s *sqlScan) wpdbTable(n *sitter.Node) (string, bool) {
	if o := phpText(n.ChildByFieldName("object"), s.src); o != "$wpdb" && !strings.HasSuffix(o, "->wpdb") {
		return "", false
	}
	member := n.ChildByFieldName("name")
	if member == nil || kindOf(member) != "name" {
		return "", false
	}
	name := phpText(member, s.src)
	switch {
	case name == "prefix", name == "base_prefix", name == "get_blog_prefix":
		return "", true
	case kindOf(n) == "member_call_expression":
		return "", false
	}
	return name, true
}

// namespaced matches a class name with its namespace, which DQL has where SQL has a
// table.
var namespaced = regexp.MustCompile(`\\?\w+(?:\\\w+)+`)

func (s *sqlScan) refs(text string) []sqltext.Ref {
	if sqltables.NamesEntities(text) {
		return nil
	}
	return s.file.Refs(namespaced.ReplaceAllString(text, sqltables.Unknown))
}

// walk finds the queries under n and reports the tables they name.
func (s *sqlScan) walk(n *sitter.Node, at sqlScope) {
	at.class = s.inClass(n, at.class)
	switch kind := kindOf(n); kind {
	case "comment", "text", "namespace_use_declaration":
		return
	case "string", "encapsed_string", "heredoc", "nowdoc", "binary_expression":
		if kind == "binary_expression" && !s.isJoin(n) {
			break
		}
		for _, ref := range s.refs(s.text(n, at.class)) {
			s.found(ref, line(n), true)
		}
		s.walkParts(n, at)
		return
	case "name", "class_constant_access_expression", "scoped_property_access_expression", "member_access_expression":
		if name, ok := s.constName(n, at.class); ok {
			if at.inside {
				s.useConst(name, line(n))
			}
			return
		}
	case "function_definition", "method_declaration", "anonymous_function", "arrow_function":
		at.inside = true
	}
	for i := range n.NamedChildCount() {
		s.walk(n.NamedChild(i), at)
	}
}

// walkParts looks inside an assembled text for the expressions that are not text.
func (s *sqlScan) walkParts(n *sitter.Node, at sqlScope) {
	switch kindOf(n) {
	case "string", "nowdoc", "string_content", "escape_sequence", "heredoc_start", "heredoc_end":
	case "encapsed_string", "heredoc", "heredoc_body", "parenthesized_expression":
		for i := range n.NamedChildCount() {
			s.walkParts(n.NamedChild(i), at)
		}
	case "binary_expression":
		if !s.isJoin(n) {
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

// useConst reports, at the line that refers to it, every table a constant's value names.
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
	s.walk(value, sqlScope{class: constClass(name)})
}
