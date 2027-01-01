package javaextractor

import (
	"maps"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/extractors/kafkatopics"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Kafka topics named in Java.
//
//	@KafkaListener(topics = {"orders", Topics.REFUNDS})   // the method subscribes
//	kafkaTemplate.send("orders", key, order);             // publishes
//	new ProducerRecord<>(Topics.ORDERS, order)            // publishes
//	consumer.subscribe(List.of("orders"));                // subscribes
//	builder.stream("orders").to("audit");                 // Kafka Streams: both

// kafkaScan finds the client calls of one file. The strings are read as the table scan
// reads its queries.
type kafkaScan struct {
	*sqlScan
	jvm *kafkatopics.JVM
	// types are the declared types of the file's fields, parameters and locals by name,
	// parted by "|" for a name declared with more than one.
	types map[string]string
	// locals are the values of the locals around the walk that are given one once.
	locals map[string]*sitter.Node
	// values are the texts of the @Value annotations of the names in reach.
	values map[string]string
	calls  []kafkatopics.Call
}

// addKafkaTopics adds to the file's facts the topics its client calls name, and records
// the constants another file may name one by.
func (w *astWalker) addKafkaTopics(root *sitter.Node) {
	client := kafkatopics.UsesJVMClient(w.src)
	if !client && !kafkatopics.MayHoldTopics(w.src) {
		return
	}
	s := &kafkaScan{
		sqlScan: &sqlScan{src: w.src, consts: map[string]*sitter.Node{}, resolving: map[string]bool{}},
		jvm:     kafkatopics.NewJVM(w.src), types: map[string]string{},
	}
	s.collectConsts(root, nil)
	s.dropAssigned(root, nil)
	consts := map[string]string{}
	for name, value := range s.consts {
		if value != nil {
			text, env := s.topic(value, constScope(name))
			consts[s.jvm.Full(name)] = kafkatopics.Constant(text, env)
		}
	}
	kafkatopics.SetConstants(w.out, consts)
	if jvmsrc.IsTestSource(w.relFile) || facts.IsTestPath(w.relFile) {
		return
	}
	kafkatopics.SetAssigned(w.out, s.assignedElsewhere(root, nil))
	if !client {
		return
	}
	s.collectTypes(root)
	s.collectValues(root)
	s.walk(root, sqlScope{})
	w.out = append(w.out, kafkatopics.Facts(w.out, s.calls, w.relFile, w.dir, "java")...)
}

// assignedElsewhere lists the full names the file's assignments to a field of another
// class may mean.
func (s *kafkaScan) assignedElsewhere(n *sitter.Node, out []string) []string {
	if kindOf(n) == "assignment_expression" {
		left := n.ChildByFieldName("left")
		if k := kindOf(left); k == "field_access" || k == "identifier" {
			name := nodeText(left, s.src)
			if _, imported := s.jvm.Imported(name); (k == "field_access" || imported) && !strings.HasPrefix(name, "this.") {
				out = append(out, s.jvm.Refs(name)...)
			}
		}
	}
	for i := range n.NamedChildCount() {
		out = s.assignedElsewhere(n.NamedChild(i), out)
	}
	return out
}

func (s *kafkaScan) collectTypes(n *sitter.Node) {
	switch kindOf(n) {
	case "field_declaration", "local_variable_declaration":
		for i := range n.NamedChildCount() {
			if d := n.NamedChild(i); kindOf(d) == "variable_declarator" {
				s.declare(d.ChildByFieldName("name"), n.ChildByFieldName("type"))
			}
		}
	case "formal_parameter", "resource":
		s.declare(n.ChildByFieldName("name"), n.ChildByFieldName("type"))
	}
	for i := range n.NamedChildCount() {
		s.collectTypes(n.NamedChild(i))
	}
}

func (s *kafkaScan) declare(name, typ *sitter.Node) {
	if name == nil || typ == nil {
		return
	}
	text, _, _ := strings.Cut(nodeText(typ, s.src), "<")
	text = lastTypeComponent(strings.TrimSpace(text))
	if text == "var" {
		if value := name.Parent().ChildByFieldName("value"); value != nil && kindOf(value) == "object_creation_expression" {
			s.declare(name, value.ChildByFieldName("type"))
		} else if value != nil && s.onStream(value) {
			kafkatopics.AddType(s.types, nodeText(name, s.src), kafkatopics.StreamBuilt)
		}
		return
	}
	key := nodeText(name, s.src)
	kafkatopics.AddType(s.types, key, text)
}

func (s *kafkaScan) walk(n *sitter.Node, at sqlScope) {
	line := int(n.StartPosition().Row) + 1
	switch kind := kindOf(n); kind {
	case "import_declaration", "package_declaration", "line_comment", "block_comment":
		return
	case "method_declaration", "constructor_declaration", "lambda_expression", "static_initializer":
		if kind == "method_declaration" {
			s.listener(n, n, at)
		}
		bound := map[string]bool{}
		for name := range at.bound {
			bound[name] = true
		}
		s.noteBound(n, bound)
		at.bound = bound
		outer := s.locals
		s.locals = maps.Clone(outer)
		if s.locals == nil {
			s.locals = map[string]*sitter.Node{}
		}
		s.noteLocals(n, map[string]bool{})
		fields := s.values
		s.values = maps.Clone(fields)
		maps.DeleteFunc(s.values, func(name, _ string) bool { return bound[name] })
		maps.Copy(s.values, s.parameterValues(n))
		defer func() { s.locals, s.values = outer, fields }()
	case "class_declaration":
		s.classListener(n, at)
		at = sqlScope{types: s.inType(n, at.types)}
	case "method_invocation":
		s.invocation(n, at, line)
	case "object_creation_expression":
		if typ := n.ChildByFieldName("type"); typ != nil {
			name, _, _ := strings.Cut(nodeText(typ, s.src), "<")
			if name = lastTypeComponent(name); name == "ProducerRecord" && s.jvm.Imports(name) {
				if args := javaArguments(n); len(args) > 1 {
					s.named(args[0], at, true, name, line)
				}
			}
		}
	default:
		if sqlTypes[kind] {
			at = sqlScope{types: s.inType(n, at.types)}
		}
	}
	for i := range n.NamedChildCount() {
		s.walk(n.NamedChild(i), at)
	}
}

// noteLocals records the value of each local a method gives one once. A parameter, a
// second declaration of the name or an assignment leaves it without.
func (s *kafkaScan) noteLocals(n *sitter.Node, seen map[string]bool) {
	set := func(name, value *sitter.Node) {
		if name == nil {
			return
		}
		key := nodeText(name, s.src)
		if seen[key] {
			value = nil
		}
		seen[key], s.locals[key] = true, value
	}
	switch kindOf(n) {
	case "variable_declarator":
		set(n.ChildByFieldName("name"), n.ChildByFieldName("value"))
	case "formal_parameter", "enhanced_for_statement", "resource", "catch_formal_parameter":
		set(n.ChildByFieldName("name"), nil)
	case "lambda_expression":
		if params := n.ChildByFieldName("parameters"); params != nil {
			if kindOf(params) == "identifier" {
				set(params, nil)
			} else if kindOf(params) == "inferred_parameters" {
				for i := range params.NamedChildCount() {
					set(params.NamedChild(i), nil)
				}
			}
		}
	case "assignment_expression":
		if left := n.ChildByFieldName("left"); left != nil && kindOf(left) == "identifier" {
			set(left, nil)
			seen[nodeText(left, s.src)] = true
			s.locals[nodeText(left, s.src)] = nil
		}
	}
	for i := range n.NamedChildCount() {
		s.noteLocals(n.NamedChild(i), seen)
	}
}

func (s *kafkaScan) invocation(n *sitter.Node, at sqlScope, line int) {
	name, object, args := n.ChildByFieldName("name"), n.ChildByFieldName("object"), javaArguments(n)
	if name == nil || object == nil || len(args) == 0 {
		return
	}
	typ := s.types[strings.TrimPrefix(nodeText(object, s.src), "this.")]
	switch method := nodeText(name, s.src); {
	case method == "send" && len(args) > 1 && s.jvm.Sends(typ):
		s.named(args[0], at, true, method, line)
	case method == "subscribe" && s.jvm.Receives(typ):
		s.named(args[0], at, false, method, line)
	case s.jvm.StreamSource(s.typeOf(object), method):
		s.named(args[0], at, false, method, int(name.StartPosition().Row)+1)
	case kafkatopics.StreamSink(method) && s.onStream(object):
		s.named(args[0], at, true, method, int(name.StartPosition().Row)+1)
	}
}

// typeOf is the type of a receiver that is a name or is made on the spot.
func (s *kafkaScan) typeOf(n *sitter.Node) string {
	switch kindOf(n) {
	case "identifier", "field_access":
		return s.types[strings.TrimPrefix(nodeText(n, s.src), "this.")]
	case "object_creation_expression":
		if typ := n.ChildByFieldName("type"); typ != nil {
			name, _, _ := strings.Cut(nodeText(typ, s.src), "<")
			return lastTypeComponent(name)
		}
	}
	return ""
}

// onStream says whether a chain of calls begins at the Kafka Streams DSL.
func (s *kafkaScan) onStream(n *sitter.Node) bool {
	for n != nil {
		switch kindOf(n) {
		case "method_invocation":
			n = n.ChildByFieldName("object")
		case "array_access", "parenthesized_expression":
			n = n.NamedChild(0)
		default:
			return s.jvm.Streams(s.typeOf(n))
		}
	}
	return false
}

// valueText is the text of a declaration's @Value.
func (s *kafkaScan) valueText(decl *sitter.Node) string {
	modifiers := findChildByKind(decl, "modifiers")
	if modifiers == nil {
		return ""
	}
	for i := range modifiers.NamedChildCount() {
		a := modifiers.NamedChild(i)
		if kindOf(a) != "annotation" || annotationSimpleName(a, s.src) != "Value" {
			continue
		}
		args := findChildByKind(a, "annotation_argument_list")
		if args == nil || args.NamedChildCount() != 1 {
			return ""
		}
		value := args.NamedChild(0)
		if kindOf(value) == "element_value_pair" {
			value = value.ChildByFieldName("value")
		}
		if text := s.text(value, sqlScope{}); kafkatopics.HasPlaceholder(text) {
			return text
		}
	}
	return ""
}

// parameterValues are the texts of the @Value annotations of a method's parameters.
func (s *kafkaScan) parameterValues(method *sitter.Node) map[string]string {
	out := map[string]string{}
	params := method.ChildByFieldName("parameters")
	if params == nil || !s.jvm.SpringValue() {
		return out
	}
	for i := range params.NamedChildCount() {
		p := params.NamedChild(i)
		if name := p.ChildByFieldName("name"); name != nil {
			if text := s.valueText(p); text != "" {
				out[nodeText(name, s.src)] = text
			}
		}
	}
	return out
}

// collectValues finds the fields that a @Value gives a property, itself or through a
// constructor's parameter. A field of a name the file declares twice, or given anything
// else too, is left out.
func (s *kafkaScan) collectValues(root *sitter.Node) {
	s.values = map[string]string{}
	if !s.jvm.SpringValue() {
		return
	}
	declared, given := map[string]int{}, map[string]int{}
	var find func(n *sitter.Node, params map[string]string)
	find = func(n *sitter.Node, params map[string]string) {
		switch kindOf(n) {
		case "field_declaration":
			text := s.valueText(n)
			for i := range n.NamedChildCount() {
				if d := n.NamedChild(i); kindOf(d) == "variable_declarator" {
					name := nodeText(d.ChildByFieldName("name"), s.src)
					declared[name]++
					if text != "" {
						given[name]++
						s.values[name] = text
					} else if d.ChildByFieldName("value") != nil {
						given[name]++
					}
				}
			}
		case "constructor_declaration", "method_declaration":
			params = s.parameterValues(n)
		case "assignment_expression":
			left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
			if left == nil || right == nil {
				break
			}
			name := strings.TrimPrefix(nodeText(left, s.src), "this.")
			given[name]++
			if text := params[nodeText(right, s.src)]; text != "" {
				s.values[name] = text
			}
		}
		for i := range n.NamedChildCount() {
			find(n.NamedChild(i), params)
		}
	}
	find(root, nil)
	for name := range s.values {
		if declared[name] != 1 || given[name] != 1 {
			delete(s.values, name)
		}
	}
}

// listener reads the topics of decl's @KafkaListener. Messages arrive at method.
func (s *kafkaScan) listener(decl, method *sitter.Node, at sqlScope) {
	name := method.ChildByFieldName("name")
	if name == nil {
		return
	}
	line := int(name.StartPosition().Row) + 1
	for _, a := range s.annotations(decl, "KafkaListener") {
		s.annotationTopics(a, at, line)
	}
}

// classListener gives the topics of a class-level @KafkaListener to the class's
// @KafkaHandler methods.
func (s *kafkaScan) classListener(class *sitter.Node, at sqlScope) {
	body := class.ChildByFieldName("body")
	if body == nil || len(s.annotations(class, "KafkaListener")) == 0 {
		return
	}
	at = sqlScope{types: s.inType(class, at.types)}
	for i := range body.NamedChildCount() {
		if m := body.NamedChild(i); kindOf(m) == "method_declaration" && len(s.annotations(m, "KafkaHandler")) > 0 {
			s.listener(class, m, at)
		}
	}
}

// annotations finds the annotations of a name on a declaration, also inside a container
// such as @KafkaListeners.
func (s *kafkaScan) annotations(decl *sitter.Node, want string) []*sitter.Node {
	modifiers := findChildByKind(decl, "modifiers")
	if modifiers == nil || !s.jvm.Imports(want) {
		return nil
	}
	var out []*sitter.Node
	var find func(n *sitter.Node)
	find = func(n *sitter.Node) {
		if k := kindOf(n); (k == "annotation" || k == "marker_annotation") && annotationSimpleName(n, s.src) == want {
			out = append(out, n)
			return
		}
		for i := range n.NamedChildCount() {
			find(n.NamedChild(i))
		}
	}
	find(modifiers)
	return out
}

func (s *kafkaScan) annotationTopics(n *sitter.Node, at sqlScope, line int) {
	args := findChildByKind(n, "annotation_argument_list")
	if args == nil {
		return
	}
	for i := range args.NamedChildCount() {
		pair := args.NamedChild(i)
		if kindOf(pair) != "element_value_pair" {
			continue
		}
		key, value := pair.ChildByFieldName("key"), pair.ChildByFieldName("value")
		if key == nil || value == nil {
			continue
		}
		switch nodeText(key, s.src) {
		case "topics", "topic":
			s.named(value, at, false, "KafkaListener", line)
		case "topicPartitions":
			s.partitions(value, at, line)
		}
	}
}

// partitions reads the topic of each @TopicPartition under n.
func (s *kafkaScan) partitions(n *sitter.Node, at sqlScope, line int) {
	if kindOf(n) == "annotation" {
		s.annotationTopics(n, at, line)
		return
	}
	for i := range n.NamedChildCount() {
		s.partitions(n.NamedChild(i), at, line)
	}
}

// named records the topics an expression names.
func (s *kafkaScan) named(n *sitter.Node, at sqlScope, publish bool, method string, line int) {
	call := kafkatopics.Call{Publish: publish, Name: method, Line: line, Spring: method == "KafkaListener"}
	switch kindOf(n) {
	case "element_value_array_initializer", "array_initializer", "array_creation_expression":
		for i := range n.NamedChildCount() {
			s.named(n.NamedChild(i), at, publish, method, line)
		}
		return
	case "method_invocation":
		if name := n.ChildByFieldName("name"); name != nil && kafkatopics.CollectionCalls[nodeText(name, s.src)] {
			for _, arg := range javaArguments(n) {
				s.named(arg, at, publish, method, line)
			}
			return
		}
	case "identifier", "field_access":
		name := nodeText(n, s.src)
		if text := s.values[strings.TrimPrefix(name, "this.")]; text != "" {
			call.Topic, call.Spring = text, true
			s.calls = append(s.calls, call)
			return
		}
		if value := s.locals[name]; value != nil && at.bound[name] && !s.resolving[name] {
			s.resolving[name] = true
			s.named(value, at, publish, method, line)
			delete(s.resolving, name)
			return
		}
		if full, ok := s.constName(n, at); ok {
			if value := s.consts[full]; value != nil && !kafkatopics.ReadsEnv(nodeText(value, s.src)) &&
				(kindOf(value) == "method_invocation" || kindOf(value) == "array_initializer") {
				s.named(value, constScope(full), publish, method, line)
				return
			}
			break
		}
		first, _, qualified := strings.Cut(name, ".")
		if at.bound[first] || s.types[first] != "" || first == "this" {
			return
		}
		if _, static := s.jvm.Imported(first); !qualified && !static {
			return
		}
		call.Refs = s.jvm.Refs(name)
		s.calls = append(s.calls, call)
		return
	}
	call.Topic, call.EnvDefault = s.topic(n, at)
	s.calls = append(s.calls, call)
}

// topic evaluates a string expression, or the default of an environment variable:
// `System.getenv().getOrDefault("TOPIC", "orders")`, itself or through a constant.
func (s *kafkaScan) topic(n *sitter.Node, at sqlScope) (name string, envDefault bool) {
	if n != nil && kindOf(n) != "method_invocation" {
		if full, ok := s.constName(n, at); ok && s.consts[full] != nil && kindOf(s.consts[full]) == "method_invocation" {
			n, at = s.consts[full], constScope(full)
		}
	}
	if n != nil && kindOf(n) == "method_invocation" && kafkatopics.ReadsEnv(nodeText(n, s.src)) {
		if args := javaArguments(n); len(args) == 2 {
			return s.text(args[1], at), true
		}
		return "", false
	}
	return s.text(n, at), false
}

func javaArguments(call *sitter.Node) []*sitter.Node {
	args := call.ChildByFieldName("arguments")
	if args == nil {
		return nil
	}
	var out []*sitter.Node
	for i := range args.NamedChildCount() {
		if a := args.NamedChild(i); kindOf(a) != "line_comment" && kindOf(a) != "block_comment" {
			out = append(out, a)
		}
	}
	return out
}
