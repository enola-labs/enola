package dotnetextractor

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/kafkatopics"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Kafka topics named in C#, through Confluent.Kafka.
//
//	await producer.ProduceAsync("orders", message);       // publishes
//	producer.Produce(Topics.Orders, message);             // publishes
//	consumer.Subscribe(new[] { "orders", "refunds" });    // subscribes

// kafkaScan finds the client calls of one file.
type kafkaScan struct {
	src []byte
	// consts are the initial values of the file's constants, readonly fields and
	// get-only properties, by the namespace and types around them and their own name.
	consts    map[string]*sitter.Node
	resolving map[string]bool
	// types are the declared types of the file's fields, parameters and locals by name,
	// "" for a name declared with more than one, or with var.
	types map[string]string
	// opened are the namespaces and types the file's using directives open; aliases are
	// what it names itself.
	opened  []string
	aliases map[string]string
	calls   []kafkatopics.Call
	// env is set when text took the default of an environment variable.
	env bool
}

// kafkaScope is what a name may mean at a place in the file.
type kafkaScope struct {
	around []string                // the namespace's parts and the types around, outermost first
	locals map[string]*sitter.Node // a parameter, or a local assigned again, is nil
}

var csharpUsing = regexp.MustCompile(`(?m)^\s*(?:global\s+)?using\s+(?:static\s+)?(?:(\w+)\s*=\s*)?([\w.]+)\s*;`)

// addKafkaTopics adds to the file's facts the topics its client calls name, and records
// the constants another file may name one by.
func (w *astWalker) addKafkaTopics(root *sitter.Node) {
	client := bytes.Contains(w.src, []byte("Confluent.Kafka"))
	if !client && !kafkatopics.MayHoldTopics(w.src) {
		return
	}
	s := &kafkaScan{
		src: w.src, consts: map[string]*sitter.Node{}, resolving: map[string]bool{},
		types: map[string]string{}, aliases: map[string]string{},
	}
	for _, m := range csharpUsing.FindAllSubmatch(w.src, -1) {
		if name := string(m[2]); len(m[1]) > 0 {
			s.aliases[string(m[1])] = name
		} else {
			s.opened = append(s.opened, name)
		}
	}
	s.collect(root, nil)
	consts := map[string]string{}
	for name, value := range s.consts {
		s.env = false
		if text, ok := s.text(value, csharpScope(name)); ok {
			consts[name] = kafkatopics.Constant(text, s.env)
		}
	}
	kafkatopics.SetConstants(w.out, consts)
	if !client || facts.IsTestPath(w.relFile) {
		return
	}
	s.walk(root, kafkaScope{locals: map[string]*sitter.Node{}})
	w.out = append(w.out, kafkatopics.Facts(w.out, s.calls, w.relFile, w.dir, "csharp")...)
}

func csharpScope(name string) kafkaScope {
	parts := strings.Split(name, ".")
	return kafkaScope{around: parts[:len(parts)-1]}
}

// enter adds the name of a namespace or type declaration to the scope around it.
func (s *kafkaScan) enter(n *sitter.Node, around []string) []string {
	kind := kindOf(n)
	switch kind {
	case "namespace_declaration", "class_declaration", "struct_declaration", "record_declaration", "interface_declaration":
		if name := n.ChildByFieldName("name"); name != nil {
			return append(slices.Clip(around), strings.Split(nodeText(name, s.src), ".")...)
		}
	}
	return around
}

// children visits a node's children, each under the file-scoped namespace before it.
func (s *kafkaScan) children(n *sitter.Node, around []string, visit func(c *sitter.Node, around []string)) {
	for i := range n.NamedChildCount() {
		c := n.NamedChild(i)
		if kindOf(c) == "file_scoped_namespace_declaration" {
			if name := c.ChildByFieldName("name"); name != nil {
				around = append(slices.Clip(around), strings.Split(nodeText(name, s.src), ".")...)
			}
		}
		visit(c, around)
	}
}

// fixed says whether a field cannot change once its type is set up.
func (s *kafkaScan) fixed(n *sitter.Node) bool {
	for i := range n.NamedChildCount() {
		if c := n.NamedChild(i); kindOf(c) == "modifier" {
			if text := nodeText(c, s.src); text == "const" || text == "readonly" {
				return true
			}
		}
	}
	return false
}

func (s *kafkaScan) collect(n *sitter.Node, around []string) {
	around = s.enter(n, around)
	note := func(name *sitter.Node, value *sitter.Node) {
		if name != nil && value != nil {
			s.consts[strings.Join(append(slices.Clip(around), nodeText(name, s.src)), ".")] = value
		}
	}
	switch kindOf(n) {
	case "field_declaration", "local_declaration_statement":
		decl := findChildByKind(n, "variable_declaration")
		if decl == nil {
			break
		}
		for i := range decl.NamedChildCount() {
			if d := decl.NamedChild(i); kindOf(d) == "variable_declarator" {
				s.declare(d.ChildByFieldName("name"), decl.ChildByFieldName("type"))
				if kindOf(n) == "field_declaration" && s.fixed(n) {
					note(d.ChildByFieldName("name"), declaratorValue(d))
				}
			}
		}
	case "parameter":
		s.declare(n.ChildByFieldName("name"), n.ChildByFieldName("type"))
	case "property_declaration":
		s.declare(n.ChildByFieldName("name"), n.ChildByFieldName("type"))
		last := n.NamedChild(n.NamedChildCount() - 1)
		if kindOf(last) == "arrow_expression_clause" {
			note(n.ChildByFieldName("name"), firstNamedChild(last))
		} else if accessors := findChildByKind(n, "accessor_list"); accessors != nil && kindOf(last) != "accessor_list" &&
			!strings.Contains(nodeText(accessors, s.src), "set") && !strings.Contains(nodeText(accessors, s.src), "init") {
			note(n.ChildByFieldName("name"), last)
		}
	}
	s.children(n, around, s.collect)
}

// declaratorValue is the initial value of a variable_declarator, which the grammar gives
// no field.
func declaratorValue(d *sitter.Node) *sitter.Node {
	if d.NamedChildCount() < 2 {
		return nil
	}
	return d.NamedChild(d.NamedChildCount() - 1)
}

func (s *kafkaScan) declare(name, typ *sitter.Node) {
	if name == nil || typ == nil {
		return
	}
	text, _, _ := strings.Cut(nodeText(typ, s.src), "<")
	text = text[strings.LastIndexByte(text, '.')+1:]
	key := nodeText(name, s.src)
	if old, again := s.types[key]; text == "var" || again && old != text {
		text = ""
	}
	s.types[key] = text
}

func (s *kafkaScan) walk(n *sitter.Node, at kafkaScope) {
	kind := kindOf(n)
	if around := s.enter(n, at.around); len(around) > len(at.around) {
		at.around = around
	}
	if memberBodies[kind] || kind == "compilation_unit" || kind == "anonymous_method_expression" {
		at.locals = maps.Clone(at.locals)
		s.noteLocals(n, at.locals, true)
	}
	if kind == "invocation_expression" {
		s.call(n, at)
	}
	s.children(n, at.around, func(c *sitter.Node, around []string) {
		s.walk(c, kafkaScope{around: around, locals: at.locals})
	})
}

// noteLocals adds the names a member declares itself, not those of the functions inside
// it. A second declaration or an assignment leaves the name without a value.
func (s *kafkaScan) noteLocals(n *sitter.Node, locals map[string]*sitter.Node, top bool) {
	own := map[string]bool{}
	var assigned []string
	var visit func(n *sitter.Node, top bool)
	visit = func(n *sitter.Node, top bool) {
		kind := kindOf(n)
		switch {
		case kind == "variable_declarator":
			if name := n.ChildByFieldName("name"); name != nil {
				key := nodeText(name, s.src)
				locals[key] = declaratorValue(n)
				if own[key] {
					locals[key] = nil
				}
				own[key] = true
			}
		case kind == "parameter" || kind == "foreach_statement" || kind == "declaration_expression":
			name := n.ChildByFieldName("name")
			if name == nil {
				name = n.ChildByFieldName("left")
			}
			if name != nil {
				own[nodeText(name, s.src)], locals[nodeText(name, s.src)] = true, nil
			}
		case kind == "implicit_parameter":
			own[nodeText(n, s.src)], locals[nodeText(n, s.src)] = true, nil
		case kind == "assignment_expression":
			if left := n.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
				assigned = append(assigned, nodeText(left, s.src))
			}
		case !top && (kind == "class_declaration" || kind == "struct_declaration" || kind == "record_declaration" || kind == "interface_declaration"):
			return
		case !top && memberBodies[kind]:
			// Its own names are its own; what it assigns may be this member's.
			inner := map[string]*sitter.Node{}
			s.noteLocals(n, inner, true)
			var find func(n *sitter.Node)
			find = func(n *sitter.Node) {
				if kindOf(n) == "assignment_expression" {
					if left := n.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
						if _, theirs := inner[nodeText(left, s.src)]; !theirs {
							assigned = append(assigned, nodeText(left, s.src))
						}
					}
				}
				for i := range n.NamedChildCount() {
					find(n.NamedChild(i))
				}
			}
			find(n)
			return
		}
		for i := range n.NamedChildCount() {
			visit(n.NamedChild(i), false)
		}
	}
	visit(n, top)
	for _, name := range assigned {
		if _, ok := locals[name]; ok {
			locals[name] = nil
		}
	}
}

// receives says whether a receiver may be a client of a kind: its declared type says so,
// or is not written in this file.
func (s *kafkaScan) receives(n *sitter.Node, client string) bool {
	name := strings.TrimPrefix(nodeText(n, s.src), "this.")
	typ := s.types[strings.TrimRight(name, "!?")]
	return typ == "" || strings.Contains(typ, client)
}

func (s *kafkaScan) call(n *sitter.Node, at kafkaScope) {
	fn := n.ChildByFieldName("function")
	if fn == nil {
		return
	}
	var on, name *sitter.Node
	switch kindOf(fn) {
	case "member_access_expression":
		on, name = fn.ChildByFieldName("expression"), fn.ChildByFieldName("name")
	case "conditional_access_expression":
		on = firstNamedChild(fn)
		if binding := findChildByKind(fn, "member_binding_expression"); binding != nil {
			name = binding.ChildByFieldName("name")
		}
	}
	if on == nil || name == nil {
		return
	}
	line := int(name.StartPosition().Row) + 1
	args, topic := csharpArguments(n, s.src)
	switch method := nodeText(name, s.src); method {
	case "Produce", "ProduceAsync":
		if args > 1 && s.receives(on, "Producer") {
			s.named(topic, at, true, method, line)
		}
	case "Subscribe":
		if args == 1 && s.receives(on, "Consumer") {
			s.named(topic, at, false, method, line)
		}
	}
}

// csharpArguments counts a call's arguments and finds the topic's: the one of that name,
// or the first.
func csharpArguments(call *sitter.Node, src []byte) (count int, topic *sitter.Node) {
	args := call.ChildByFieldName("arguments")
	if args == nil {
		return 0, nil
	}
	for i := range args.NamedChildCount() {
		a := args.NamedChild(i)
		if kindOf(a) != "argument" || a.NamedChildCount() == 0 {
			continue
		}
		name := ""
		if n := a.ChildByFieldName("name"); n != nil {
			name = nodeText(n, src)
		}
		if count == 0 && name == "" || name == "topic" || name == "topics" {
			topic = a.NamedChild(a.NamedChildCount() - 1)
		}
		count++
	}
	return count, topic
}

// named records the topics an expression names.
func (s *kafkaScan) named(n *sitter.Node, at kafkaScope, publish bool, method string, line int) {
	if n == nil {
		return
	}
	// Several topics given a name in this file.
	if id, value, in := s.valueOf(strings.TrimPrefix(nodeText(n, s.src), "this."), at); value != nil && !s.resolving[id] {
		switch kindOf(value) {
		case "implicit_array_creation_expression", "array_creation_expression", "collection_expression",
			"initializer_expression", "object_creation_expression", "implicit_object_creation_expression":
			s.resolving[id] = true
			s.named(value, in, publish, method, line)
			delete(s.resolving, id)
			return
		}
	}
	switch kindOf(n) {
	case "implicit_array_creation_expression", "array_creation_expression", "collection_expression",
		"initializer_expression", "collection_element", "expression_element":
		for i := range n.NamedChildCount() {
			if c := n.NamedChild(i); kindOf(c) != "array_type" {
				s.named(c, at, publish, method, line)
			}
		}
		return
	case "object_creation_expression", "implicit_object_creation_expression":
		if items := findChildByKind(n, "initializer_expression"); items != nil {
			s.named(items, at, publish, method, line)
		} else if typ := n.ChildByFieldName("type"); typ != nil && nodeText(typ, s.src) == "TopicPartition" {
			_, topic := csharpArguments(n, s.src)
			s.named(topic, at, publish, method, line)
		}
		return
	}
	call := kafkatopics.Call{Publish: publish, Name: method, Line: line}
	s.env = false
	if text, ok := s.text(n, at); ok {
		call.Topic, call.EnvDefault = text, s.env
	} else {
		call.Refs = s.foreign(n, at)
	}
	s.calls = append(s.calls, call)
}

// foreign are the full names a constant the file does not declare may have.
func (s *kafkaScan) foreign(n *sitter.Node, at kafkaScope) []string {
	if k := kindOf(n); k != "member_access_expression" && k != "identifier" {
		return nil
	}
	name := nodeText(n, s.src)
	first, rest, qualified := strings.Cut(name, ".")
	if _, local := at.locals[first]; local || strings.ContainsAny(name, "(?!") {
		return nil
	}
	if full, ok := s.aliases[first]; ok && qualified {
		return []string{full + "." + rest}
	}
	var out []string
	for depth := len(at.around); depth >= 0; depth-- {
		out = append(out, strings.Join(append(slices.Clip(at.around[:depth]), name), "."))
	}
	for _, ns := range s.opened {
		out = append(out, ns+"."+name)
	}
	return out
}

// text evaluates a string expression from literals, `+`, interpolations and the file's
// constants.
func (s *kafkaScan) text(n *sitter.Node, at kafkaScope) (string, bool) {
	if n == nil {
		return "", false
	}
	switch kindOf(n) {
	case "string_literal", "verbatim_string_literal", "raw_string_literal":
		return stringLiteralText(n, s.src)
	case "parenthesized_expression":
		return s.text(firstNamedChild(n), at)
	case "interpolated_string_expression":
		var b strings.Builder
		for i := range n.NamedChildCount() {
			switch c := n.NamedChild(i); kindOf(c) {
			case "interpolation_start", "interpolation_quote":
			case "string_content":
				b.WriteString(nodeText(c, s.src))
			case "interpolation":
				if c.NamedChildCount() != 3 { // the braces and the expression alone
					return "", false
				}
				text, ok := s.text(c.NamedChild(1), at)
				if !ok {
					return "", false
				}
				b.WriteString(text)
			default:
				return "", false
			}
		}
		return b.String(), true
	case "binary_expression":
		l, r := n.ChildByFieldName("left"), n.ChildByFieldName("right")
		if l == nil || r == nil {
			return "", false
		}
		switch operatorText(n, s.src) {
		case "??":
			if !kafkatopics.ReadsEnv(nodeText(l, s.src)) {
				return "", false
			}
			text, ok := s.text(r, at)
			s.env = s.env || ok
			return text, ok
		case "+":
			left, ok := s.text(l, at)
			if !ok {
				return "", false
			}
			right, ok := s.text(r, at)
			return left + right, ok
		}
	case "identifier", "member_access_expression":
		return s.constant(strings.TrimPrefix(nodeText(n, s.src), "this."), at)
	}
	return "", false
}

func (s *kafkaScan) constant(name string, at kafkaScope) (string, bool) {
	id, value, in := s.valueOf(name, at)
	if value == nil || s.resolving[id] {
		return "", false
	}
	s.resolving[id] = true
	defer delete(s.resolving, id)
	return s.text(value, in)
}

// valueOf is the one value the file gives a name, with the scope it stands in and an
// identity of the name.
func (s *kafkaScan) valueOf(name string, at kafkaScope) (id string, value *sitter.Node, in kafkaScope) {
	if value, local := at.locals[name]; local {
		return name, value, at
	}
	for depth := len(at.around); depth >= 0; depth-- {
		full := strings.Join(append(slices.Clip(at.around[:depth]), name), ".")
		if value, ok := s.consts[full]; ok {
			return "." + full, value, csharpScope(full)
		}
	}
	return "", nil, at
}
