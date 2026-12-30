package javaextractor

import (
	"bytes"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltables"
	"github.com/enola-labs/enola/internal/extractors/sqltext"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Tables named by SQL in Java strings.
//
//	jdbc.queryForObject("SELECT total FROM orders WHERE id = ?", …)      // reads orders
//	private static final String INSERT = "INSERT INTO audit_log …";     // whoever reads INSERT writes it
//	@Query(value = "SELECT * FROM shipments", nativeQuery = true)        // the method reads shipments
//	@Query("SELECT s FROM Shipment s")                                   // JPQL: an entity, no table
//
// A constant of the file is read where its name is; one of another file through the
// `names` edge the reading method has to it (linkSQLConstants).

// propSQLConstant holds the tables a constant's queries name, for linkSQLConstants.
const propSQLConstant = "sql_constant_tables"

// jpqlCalls and jpqlAnnotations take a query that names entities; sqlCalls and
// sqlAnnotations one that names tables.
var (
	jpqlCalls       = map[string]bool{"createQuery": true, "createSelectionQuery": true, "createMutationQuery": true}
	sqlCalls        = map[string]bool{"createNativeQuery": true, "createSQLQuery": true, "createNativeMutationQuery": true}
	jpqlAnnotations = map[string]bool{"NamedQuery": true}
	sqlAnnotations  = map[string]bool{"NativeQuery": true, "NamedNativeQuery": true}
)

// mapperImports are the imports of a file whose strings may hold JPQL.
var mapperImports = [][]byte{
	[]byte("import jakarta.persistence."), []byte("import javax.persistence."),
	[]byte("import org.hibernate."), []byte("import org.springframework.data.jpa."),
}

// sqlScan reads the tables named by the queries one file holds in its strings.
type sqlScan struct {
	src  []byte
	file *sqltables.File
	// consts are the file's fields by type and name ("Orders.INSERT"), nil for one the
	// file assigns again.
	consts    map[string]*sitter.Node
	resolving map[string]bool
	// mapper says the file uses an object mapper. imports are its imported types.
	mapper  bool
	imports map[string]string
	found   func(ref sqltext.Ref, line int, stated bool)
}

// sqlScope is where an expression stands.
type sqlScope struct {
	types []string
	// bound are the parameters and locals of the enclosing members, nil outside one.
	bound map[string]bool
	// native says the text is known to be SQL.
	native bool
}

// addSQLTables adds to the file's facts the tables its queries name, and records on each
// method the ones it uses.
func (w *astWalker) addSQLTables(root *sitter.Node) {
	if !sqltables.MayHold(w.src) {
		return
	}
	file := sqltables.NewFile(w.out, w.src, w.relFile, w.dir, "java")
	s := &sqlScan{
		src: w.src, file: file, found: file.Found, imports: w.importMap,
		consts: map[string]*sitter.Node{}, resolving: map[string]bool{},
		mapper: slices.ContainsFunc(mapperImports, func(p []byte) bool { return bytes.Contains(w.src, p) }),
	}
	s.collectConsts(root, nil)
	s.dropAssigned(root, nil)
	s.walk(root, sqlScope{})
	for i := range w.out {
		f := &w.out[i]
		if k := f.PropString("symbol_kind"); f.Kind != facts.KindSymbol || k != facts.SymbolConstant && k != facts.SymbolVariable {
			continue
		}
		name := strings.TrimPrefix(f.Name, w.dir+".")
		if s.consts[name] == nil {
			continue
		}
		var refs []sqltext.Ref
		s.found = func(ref sqltext.Ref, _ int, _ bool) { refs = append(refs, ref) }
		s.useConst(name, 0)
		if len(refs) > 0 {
			f.SetProp(propSQLConstant, refs)
		}
	}
	w.out = append(w.out, file.Stored()...)
}

// linkSQLConstants gives each method the tables of the constants it names, in whichever
// file they are declared.
func linkSQLConstants(all []facts.Fact) {
	tables := map[string][]sqltext.Ref{}
	for i := range all {
		if refs, ok := all[i].PropAny(propSQLConstant).([]sqltext.Ref); ok {
			all[i].DelProp(propSQLConstant)
			tables[all[i].Name] = append(tables[all[i].Name], refs...)
		}
	}
	if len(tables) == 0 {
		return
	}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolMethod {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelNames {
				for _, ref := range tables[r.Target] {
					sqltables.Use(f, ref)
				}
			}
		}
	}
}

// sqlTypes are the declarations that open a type.
var sqlTypes = map[string]bool{
	"class_declaration": true, "interface_declaration": true, "enum_declaration": true,
	"record_declaration": true, "annotation_type_declaration": true,
}

// inType is the types around the body of n, when n declares one.
func (s *sqlScan) inType(n *sitter.Node, types []string) []string {
	if name := n.ChildByFieldName("name"); name != nil && sqlTypes[kindOf(n)] {
		return append(types[:len(types):len(types)], nodeText(name, s.src))
	}
	return types
}

func (s *sqlScan) collectConsts(n *sitter.Node, types []string) {
	types = s.inType(n, types)
	for i := range n.NamedChildCount() {
		c := n.NamedChild(i)
		switch kindOf(c) {
		case "field_declaration", "constant_declaration":
			for j := range c.NamedChildCount() {
				d := c.NamedChild(j)
				if kindOf(d) != "variable_declarator" {
					continue
				}
				if name, value := d.ChildByFieldName("name"), d.ChildByFieldName("value"); name != nil && value != nil {
					s.consts[strings.Join(types, ".")+"."+nodeText(name, s.src)] = value
				}
			}
		case "class_body", "interface_body", "enum_body", "enum_body_declarations", "annotation_type_body":
			s.collectConsts(c, types)
		default:
			if sqlTypes[kindOf(c)] {
				s.collectConsts(c, types)
			}
		}
	}
}

// dropAssigned forgets the fields the file assigns: what they hold is then not what
// their declaration says.
func (s *sqlScan) dropAssigned(n *sitter.Node, types []string) {
	types = s.inType(n, types)
	if kindOf(n) == "assignment_expression" {
		if left := n.ChildByFieldName("left"); left != nil {
			if name, ok := s.constName(left, sqlScope{types: types}); ok {
				s.consts[name] = nil
			}
		}
	}
	for i := range n.NamedChildCount() {
		s.dropAssigned(n.NamedChild(i), types)
	}
}

// constName returns the field of this file a name, `this.NAME` or `Type.NAME` refers to.
func (s *sqlScan) constName(n *sitter.Node, at sqlScope) (string, bool) {
	name := nodeText(n, s.src)
	switch kindOf(n) {
	case "identifier":
		if at.bound[name] {
			return "", false
		}
	case "field_access":
		if first, _, _ := strings.Cut(name, "."); at.bound[first] {
			return "", false
		}
		name = strings.TrimPrefix(name, "this.")
	default:
		return "", false
	}
	for i := len(at.types); i >= 0; i-- {
		full := strings.Join(append(at.types[:i:i], name), ".")
		if _, ok := s.consts[full]; ok {
			return full, true
		}
	}
	return "", false
}

// constScope is where the value of a constant was written.
func constScope(name string) sqlScope {
	parts := strings.Split(name, ".")
	return sqlScope{types: parts[:len(parts)-1]}
}

// text assembles a string expression, with sqltables.Unknown for what it cannot read.
func (s *sqlScan) text(n *sitter.Node, at sqlScope) string {
	if n == nil {
		return sqltables.Unknown
	}
	switch kindOf(n) {
	case "string_literal":
		return javaStringText(nodeText(n, s.src))
	case "binary_expression":
		if s.isSum(n) {
			return s.text(n.ChildByFieldName("left"), at) + s.text(n.ChildByFieldName("right"), at)
		}
	case "parenthesized_expression":
		if n.NamedChildCount() == 1 {
			return s.text(n.NamedChild(0), at)
		}
	case "identifier", "field_access":
		name, ok := s.constName(n, at)
		if !ok || s.resolving[name] {
			return sqltables.Unknown
		}
		s.resolving[name] = true
		defer delete(s.resolving, name)
		return s.text(s.consts[name], constScope(name))
	}
	return sqltables.Unknown
}

// javaEscapes undoes the escapes that stand between the words of a query.
var javaEscapes = strings.NewReplacer("\\\n", "", `\\`, `\`, `\n`, "\n", `\t`, "\t", `\r`, "\r", `\"`, `"`, `\'`, "'", `\s`, " ")

func javaStringText(literal string) string {
	if t, ok := strings.CutPrefix(literal, `"""`); ok {
		literal = strings.TrimSuffix(t, `"""`)
	} else {
		literal = strings.Trim(literal, `"`)
	}
	return javaEscapes.Replace(literal)
}

func (s *sqlScan) isSum(n *sitter.Node) bool {
	op := n.ChildByFieldName("operator")
	return op != nil && nodeText(op, s.src) == "+"
}

// refs reads the tables text names, leaving out an object mapper's entities.
func (s *sqlScan) refs(text string, native bool) []sqltext.Ref {
	if !native && sqltables.NamesEntities(text) {
		return nil
	}
	refs := s.file.Refs(text)
	if !native && s.mapper {
		refs = slices.DeleteFunc(refs, func(r sqltext.Ref) bool { return sqltables.EntityNamed(r.Table) })
	}
	return refs
}

// walk finds the queries under n and reports the tables they name.
func (s *sqlScan) walk(n *sitter.Node, at sqlScope) {
	switch kind := kindOf(n); kind {
	case "line_comment", "block_comment", "import_declaration", "package_declaration":
		return
	case "string_literal", "binary_expression":
		if kind == "binary_expression" && !s.isSum(n) {
			break
		}
		for _, ref := range s.refs(s.text(n, at), at.native) {
			s.found(ref, int(n.StartPosition().Row)+1, true)
		}
		s.walkParts(n, at)
		return
	case "identifier", "field_access":
		if name, ok := s.constName(n, at); ok {
			if at.bound != nil {
				s.useConst(name, int(n.StartPosition().Row)+1)
			}
			return
		}
	case "annotation":
		native, reads := s.annotationTakes(n)
		if !reads {
			return
		}
		at.native = native
		if at.bound == nil {
			at.bound = map[string]bool{} // a constant named here is the declaration's to use
		}
	case "method_invocation":
		if name := n.ChildByFieldName("name"); name != nil {
			at.native = sqlCalls[nodeText(name, s.src)]
			if s.mapper && jpqlCalls[nodeText(name, s.src)] {
				if object := n.ChildByFieldName("object"); object != nil {
					s.walk(object, at)
				}
				return
			}
		}
	case "method_declaration", "constructor_declaration", "lambda_expression", "static_initializer", "block":
		if kind == "block" && at.bound != nil {
			break
		}
		bound := map[string]bool{}
		for name := range at.bound {
			bound[name] = true
		}
		s.noteBound(n, bound)
		at.bound = bound
	default:
		if sqlTypes[kind] {
			at = sqlScope{types: s.inType(n, at.types)}
		}
	}
	for i := range n.NamedChildCount() {
		s.walk(n.NamedChild(i), at)
	}
}

// noteBound adds the parameters and locals declared under n, up to a type of its own.
func (s *sqlScan) noteBound(n *sitter.Node, bound map[string]bool) {
	switch kind := kindOf(n); kind {
	case "class_body":
		return
	case "formal_parameter", "variable_declarator", "enhanced_for_statement", "catch_formal_parameter",
		"resource", "instanceof_expression":
		if name := n.ChildByFieldName("name"); name != nil {
			bound[nodeText(name, s.src)] = true
		}
	case "lambda_expression":
		if p := n.ChildByFieldName("parameters"); p != nil && kindOf(p) == "identifier" {
			bound[nodeText(p, s.src)] = true
		}
	case "inferred_parameters", "type_pattern", "record_pattern_component":
		for i := range n.NamedChildCount() {
			if c := n.NamedChild(i); kindOf(c) == "identifier" {
				bound[nodeText(c, s.src)] = true
			}
		}
	}
	for i := range n.NamedChildCount() {
		s.noteBound(n.NamedChild(i), bound)
	}
}

// walkParts looks inside an assembled text for the expressions that are not text.
func (s *sqlScan) walkParts(n *sitter.Node, at sqlScope) {
	switch kindOf(n) {
	case "string_literal":
	case "parenthesized_expression":
		for i := range n.NamedChildCount() {
			s.walkParts(n.NamedChild(i), at)
		}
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
	s.walk(value, constScope(name))
}

// annotationTakes reports whether an annotation's strings are read, and whether they are
// known to be SQL. `@Query` is Spring Data JPA's, JPQL unless it says nativeQuery, and
// SQL when it is a JDBC mapper's; what another library calls Query is left out.
func (s *sqlScan) annotationTakes(n *sitter.Node) (native, reads bool) {
	name := annotationSimpleName(n, s.src)
	switch {
	case jpqlAnnotations[name]:
		return false, false
	case sqlAnnotations[name]:
		return true, true
	case name != "Query":
		return false, true
	}
	from := s.imports[name]
	if strings.Contains(from, ".jdbc.") || strings.Contains(from, ".r2dbc.") || strings.HasPrefix(from, "androidx.room.") {
		return true, true
	}
	ann := javaAnnotation{named: map[string]string{}}
	if args := findChildByKind(n, "annotation_argument_list"); args != nil {
		parseAnnotationArgs(args, s.src, &ann)
	}
	native = ann.named["nativeQuery"] == "true"
	return native, native
}
