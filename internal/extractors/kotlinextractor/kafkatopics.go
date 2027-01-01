package kotlinextractor

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/extractors/kafkatopics"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Kafka topics named in Kotlin.
//
//	@KafkaListener(topics = ["orders", Topics.REFUNDS])   // the method subscribes
//	kafkaTemplate.send("orders", key, order)              // publishes
//	ProducerRecord(Topics.ORDERS, order)                  // publishes
//	consumer.subscribe(listOf("orders"))                  // subscribes
//	builder.stream<K, V>("orders").to("audit")            // Kafka Streams: both

// kafkaScan finds the client calls of one file.
type kafkaScan struct {
	src []byte
	jvm *kafkatopics.JVM
	// consts are the initial values of the file's `val`s outside functions, by the names
	// of the types around them and their own: `Topics.ORDERS`.
	consts    map[string]*sitter.Node
	resolving map[string]bool
	// types are the declared types of the file's properties, parameters and locals by
	// name, parted by "|" for a name declared with more than one.
	types map[string]string
	// values are the texts of the @Value annotations of the file's properties. A name
	// with two has "".
	values map[string]string
	calls  []kafkatopics.Call
	// env is set when text took the default of an environment variable.
	env bool
}

// kafkaScope is what a name may mean at a place in the file.
type kafkaScope struct {
	types  []string                // the types around, outermost first
	locals map[string]*sitter.Node // a parameter or a `var` is nil
	// it and this are the client types a scope function's lambda is called on.
	it, this string
	// values are the texts of the @Value annotations of the parameters around.
	values map[string]string
}

// addKafkaTopics adds to the file's facts the topics its client calls name, and records
// the constants another file may name one by.
func (w *astWalker) addKafkaTopics(root *sitter.Node) {
	client := kafkatopics.UsesJVMClient(w.src)
	if !client && !kafkatopics.MayHoldTopics(w.src) {
		return
	}
	s := &kafkaScan{
		src: w.src, jvm: kafkatopics.NewJVM(w.src),
		consts: map[string]*sitter.Node{}, resolving: map[string]bool{}, types: map[string]string{},
		values: map[string]string{},
	}
	s.collect(root, nil, false)
	consts := map[string]string{}
	for name, value := range s.consts {
		s.env = false
		if text, ok := s.text(value, constantScope(name)); ok {
			consts[s.jvm.Full(name)] = kafkatopics.Constant(text, s.env)
		}
	}
	kafkatopics.SetConstants(w.out, consts)
	if !client || jvmsrc.IsTestSource(w.relFile) || facts.IsTestPath(w.relFile) {
		return
	}
	s.walk(root, kafkaScope{})
	w.out = append(w.out, kafkatopics.Facts(w.out, s.calls, w.relFile, w.dir, "kotlin")...)
}

func constantScope(name string) kafkaScope {
	parts := strings.Split(name, ".")
	return kafkaScope{types: parts[:len(parts)-1]}
}

// ktTypeName is the name of a class or object declaration; a companion's members are its
// class's, so it has none.
func ktTypeName(n *sitter.Node, src []byte) (string, bool) {
	switch kindOf(n) {
	case "class_declaration", "object_declaration":
		for i := range n.NamedChildCount() {
			if c := n.NamedChild(i); kotlinIsIdentifier(c) {
				return nodeText(c, src), true
			}
		}
	}
	return "", false
}

// ktProperty reads a property declaration: its name, its initial value and whether it is
// a `val`.
func ktProperty(n *sitter.Node, src []byte) (name string, value *sitter.Node, val bool) {
	decl := false
	for i := range n.ChildCount() {
		c := n.Child(i)
		kind := kindOf(c)
		switch {
		case kind == "val":
			val = true
		case kind == "variable_declaration":
			decl = true
			if c.NamedChildCount() > 0 {
				name = nodeText(c.NamedChild(0), src)
			}
		case kind == "getter" || kind == "property_delegate":
			return name, nil, false
		case decl && c.IsNamed() && kind != "type_constraints" && value == nil:
			value = c
		}
	}
	return name, value, val
}

func (s *kafkaScan) collect(n *sitter.Node, types []string, local bool) {
	if name, ok := ktTypeName(n, s.src); ok {
		types = append(slices.Clip(types), name)
	}
	switch kindOf(n) {
	case "function_declaration", "lambda_literal", "anonymous_function", "getter", "setter", "anonymous_initializer", "secondary_constructor":
		local = true
	case "class_parameter", "parameter":
		if n.NamedChildCount() > 0 {
			s.declare(ktFirstIdentifier(n, s.src), lastTypeIdentifier(firstTypeChild(n), s.src))
		}
		if kindOf(n) == "class_parameter" {
			s.noteValue(ktFirstIdentifier(n, s.src), n)
		}
	case "property_declaration":
		name, value, val := ktProperty(n, s.src)
		typ := ""
		if decl := findChildByKind(n, "variable_declaration"); decl != nil {
			typ = lastTypeIdentifier(firstTypeChild(decl), s.src)
		}
		if typ == "" {
			typ = s.built(value)
		}
		if typ == "" && value != nil && s.onStream(value, kafkaScope{}) {
			typ = kafkatopics.StreamBuilt
		}
		s.declare(name, typ)
		if !local {
			s.noteValue(name, n)
		}
		if !local && val && value != nil {
			full := strings.Join(append(slices.Clip(types), name), ".")
			s.consts[full] = value
		}
	}
	for i := range n.NamedChildCount() {
		s.collect(n.NamedChild(i), types, local)
	}
}

// noteValue records the text of a property's @Value.
func (s *kafkaScan) noteValue(name string, decl *sitter.Node) {
	text := s.valueText(findChildByKind(decl, "modifiers"))
	if old, again := s.values[name]; again && old != text {
		text = ""
	}
	s.values[name] = text
}

func (s *kafkaScan) valueText(modifiers *sitter.Node) string {
	if modifiers == nil || !s.jvm.SpringValue() {
		return ""
	}
	for _, a := range parseKtAnnotations(modifiers, s.src) {
		if a.name != "Value" {
			continue
		}
		value := a.named["value"]
		if len(a.positional) > 0 {
			value = a.positional[0]
		}
		if value != nil {
			if text, ok := s.text(value, kafkaScope{}); ok && kafkatopics.HasPlaceholder(text) {
				return text
			}
		}
	}
	return ""
}

// parameterValues are the texts of the @Value annotations of a function's parameters.
func (s *kafkaScan) parameterValues(fn *sitter.Node, outer map[string]string) map[string]string {
	params := findChildByKind(fn, "function_value_parameters")
	if params == nil {
		return outer
	}
	out := maps.Clone(outer)
	if out == nil {
		out = map[string]string{}
	}
	text := ""
	for i := range params.NamedChildCount() {
		switch c := params.NamedChild(i); kindOf(c) {
		case "parameter_modifiers":
			text = s.valueText(c)
		case "parameter":
			out[ktFirstIdentifier(c, s.src)] = text
			text = ""
		}
	}
	return out
}

// onStream says whether a chain of calls begins at the Kafka Streams DSL.
func (s *kafkaScan) onStream(n *sitter.Node, at kafkaScope) bool {
	for {
		on, method := s.callee(n)
		if on == nil || method == "" {
			break
		}
		n = on
	}
	typ := ""
	if kindOf(n) == "call_expression" {
		typ = s.built(n)
	} else {
		typ = s.typeOf(n, at)
	}
	return s.jvm.Streams(typ)
}

func ktFirstIdentifier(n *sitter.Node, src []byte) string {
	for i := range n.NamedChildCount() {
		if c := n.NamedChild(i); kotlinIsIdentifier(c) {
			return nodeText(c, src)
		}
	}
	return ""
}

func (s *kafkaScan) declare(name, typ string) {
	if name != "" {
		kafkatopics.AddType(s.types, name, typ)
	}
}

// scopeFunctions give their lambda the receiver, as `it` or as `this`; the ones that
// return it build a client too.
var scopeFunctions = map[string]struct{ it, returns bool }{
	"use": {it: true}, "let": {it: true}, "also": {it: true, returns: true},
	"apply": {returns: true}, "run": {},
}

// built is the type an expression constructs: `KafkaConsumer<K, V>(props)`, also through
// `.apply { … }`.
func (s *kafkaScan) built(n *sitter.Node) string {
	callee, method := s.callee(n)
	switch {
	case callee == nil:
		return ""
	case method == "":
		return nodeText(callee, s.src)
	case scopeFunctions[method].returns:
		return s.built(callee)
	}
	return ""
}

// callee splits a call: the function's own name, or the receiver and the method.
func (s *kafkaScan) callee(n *sitter.Node) (on *sitter.Node, method string) {
	if n == nil || kindOf(n) != "call_expression" || n.NamedChildCount() == 0 {
		return nil, ""
	}
	f := n.NamedChild(0)
	if kotlinIsIdentifier(f) {
		return f, ""
	}
	if on, name := ktMember(f); name != nil {
		return on, nodeText(name, s.src)
	}
	return nil, ""
}

// ktMember splits `receiver.name`. A comment between the two, in a chain written over
// several lines, is a child as well.
func ktMember(n *sitter.Node) (on, name *sitter.Node) {
	if kindOf(n) != "navigation_expression" {
		return nil, nil
	}
	parts := 0
	for i := range n.NamedChildCount() {
		c := n.NamedChild(i)
		if k := kindOf(c); k == "line_comment" || k == "block_comment" {
			continue
		}
		if parts++; parts == 1 {
			on = c
		} else {
			name = c
		}
	}
	if parts != 2 || !kotlinIsIdentifier(name) {
		return nil, nil
	}
	return on, name
}

func (s *kafkaScan) arguments(call *sitter.Node) []*sitter.Node {
	args := findChildByKind(call, "value_arguments")
	if args == nil {
		return nil
	}
	var out []*sitter.Node
	for i := range args.NamedChildCount() {
		if a := args.NamedChild(i); kindOf(a) == "value_argument" && a.NamedChildCount() > 0 {
			out = append(out, a.NamedChild(a.NamedChildCount()-1))
		}
	}
	return out
}

// typeOf is the declared type of a receiver.
func (s *kafkaScan) typeOf(n *sitter.Node, at kafkaScope) string {
	text := nodeText(n, s.src)
	if text == "it" {
		return at.it
	}
	if name := strings.TrimPrefix(text, "this."); !strings.ContainsAny(name, ".(") {
		return s.types[strings.TrimRight(name, "!?")]
	}
	return s.built(n)
}

func (s *kafkaScan) walk(n *sitter.Node, at kafkaScope) {
	line := int(n.StartPosition().Row) + 1
	switch kind := kindOf(n); kind {
	case "import", "package_header", "line_comment", "block_comment":
		return
	case "class_declaration", "object_declaration":
		if name, ok := ktTypeName(n, s.src); ok {
			at = kafkaScope{types: append(slices.Clip(at.types), name)}
		}
		s.classListener(n, at)
	case "function_declaration", "anonymous_function", "secondary_constructor":
		if kind == "function_declaration" {
			s.listener(n, n, at)
		}
		at.values = s.parameterValues(n, at.values)
		at.locals = maps.Clone(at.locals)
		if at.locals == nil {
			at.locals = map[string]*sitter.Node{}
		}
		s.noteLocals(n, at.locals, true)
	case "lambda_literal":
		at.locals = maps.Clone(at.locals)
		if at.locals == nil {
			at.locals = map[string]*sitter.Node{}
		}
		s.noteLocals(n, at.locals, true)
	case "call_expression":
		s.call(n, at, line)
		if on, method := s.callee(n); method != "" {
			if f, ok := scopeFunctions[method]; ok {
				inner := at
				if typ := s.typeOf(on, at); f.it {
					inner.it = typ
				} else {
					inner.this = typ
				}
				s.walk(n.NamedChild(0), at)
				for i := uint(1); i < uint(n.NamedChildCount()); i++ {
					s.walk(n.NamedChild(i), inner)
				}
				return
			}
		}
	}
	for i := range n.NamedChildCount() {
		s.walk(n.NamedChild(i), at)
	}
}

// noteLocals adds the names a function or lambda declares itself, not those of the
// functions inside it.
func (s *kafkaScan) noteLocals(n *sitter.Node, locals map[string]*sitter.Node, top bool) {
	switch kindOf(n) {
	case "function_declaration", "anonymous_function", "lambda_literal", "class_declaration", "object_declaration", "object_literal":
		if !top {
			return
		}
	case "parameter":
		locals[ktFirstIdentifier(n, s.src)] = nil
		return
	case "property_declaration":
		name, value, val := ktProperty(n, s.src)
		if _, again := locals[name]; again || !val {
			value = nil
		}
		locals[name] = value
	case "variable_declaration": // a loop's, a destructuring's or a lambda parameter
		if name := ktFirstIdentifier(n, s.src); locals[name] == nil {
			locals[name] = nil
		}
	}
	for i := range n.NamedChildCount() {
		s.noteLocals(n.NamedChild(i), locals, false)
	}
}

func (s *kafkaScan) call(n *sitter.Node, at kafkaScope, line int) {
	on, method := s.callee(n)
	args := s.arguments(n)
	if on == nil || len(args) == 0 {
		return
	}
	typ := ""
	if method == "" {
		method = nodeText(on, s.src)
		if method == "ProducerRecord" {
			if len(args) > 1 && s.jvm.Imports(method) {
				s.named(args[0], at, true, method, line)
			}
			return
		}
		typ = at.this
	} else {
		typ = s.typeOf(on, at)
	}
	switch {
	case method == "send" && len(args) > 1 && s.jvm.Sends(typ):
		s.named(args[0], at, true, method, line)
	case method == "subscribe" && s.jvm.Receives(typ):
		s.named(args[0], at, false, method, line)
	case s.jvm.StreamSource(typ, method):
		s.named(args[0], at, false, method, s.nameLine(n))
	case kafkatopics.StreamSink(method) && s.onStream(on, at):
		s.named(args[0], at, true, method, s.nameLine(n))
	}
}

// nameLine is the line of the method a call names, in a chain written over several.
func (s *kafkaScan) nameLine(call *sitter.Node) int {
	f := call.NamedChild(0)
	if _, name := ktMember(f); name != nil {
		f = name
	}
	return int(f.StartPosition().Row) + 1
}

// listener reads the topics of decl's @KafkaListener. Messages arrive at method.
func (s *kafkaScan) listener(decl, method *sitter.Node, at kafkaScope) {
	line := int(method.StartPosition().Row) + 1
	for i := range method.NamedChildCount() {
		if c := method.NamedChild(i); kotlinIsIdentifier(c) {
			line = int(c.StartPosition().Row) + 1
			break
		}
	}
	for _, a := range s.annotations(decl, "KafkaListener") {
		for _, topics := range []*sitter.Node{a.named["topics"], a.named["topic"]} {
			if topics != nil {
				s.named(topics, at, false, a.name, line)
			}
		}
		if parts := a.named["topicPartitions"]; parts != nil {
			s.partitions(parts, at, a.name, line)
		}
	}
}

// partitions reads the topic of each TopicPartition(topic = …) under n.
func (s *kafkaScan) partitions(n *sitter.Node, at kafkaScope, method string, line int) {
	if kindOf(n) == "value_argument" && n.NamedChildCount() == 2 && nodeText(n.NamedChild(0), s.src) == "topic" {
		s.named(n.NamedChild(1), at, false, method, line)
		return
	}
	for i := range n.NamedChildCount() {
		s.partitions(n.NamedChild(i), at, method, line)
	}
}

func (s *kafkaScan) annotations(decl *sitter.Node, want string) []ktAnnotation {
	if !s.jvm.Imports(want) {
		return nil
	}
	return slices.DeleteFunc(parseKtAnnotations(findChildByKind(decl, "modifiers"), s.src),
		func(a ktAnnotation) bool { return a.name != want })
}

// classListener gives the topics of a class-level @KafkaListener to the class's
// @KafkaHandler methods.
func (s *kafkaScan) classListener(class *sitter.Node, at kafkaScope) {
	body := findChildByKind(class, "class_body")
	if body == nil || len(s.annotations(class, "KafkaListener")) == 0 {
		return
	}
	for i := range body.NamedChildCount() {
		if m := body.NamedChild(i); kindOf(m) == "function_declaration" && len(s.annotations(m, "KafkaHandler")) > 0 {
			s.listener(class, m, at)
		}
	}
}

// named records the topics an expression names.
func (s *kafkaScan) named(n *sitter.Node, at kafkaScope, publish bool, method string, line int) {
	if n == nil {
		return
	}
	// Several topics given a name in this file.
	if id, value, in := s.valueOf(strings.TrimPrefix(nodeText(n, s.src), "this."), at); value != nil && !s.resolving[id] {
		switch kindOf(value) {
		case "call_expression", "collection_literal":
			s.resolving[id] = true
			s.named(value, in, publish, method, line)
			delete(s.resolving, id)
			return
		}
	}
	call := kafkatopics.Call{Publish: publish, Name: method, Line: line, Spring: method == "KafkaListener"}
	if text := s.valueAt(nodeText(n, s.src), at); text != "" {
		call.Topic, call.Spring = text, true
		s.calls = append(s.calls, call)
		return
	}
	switch kindOf(n) {
	case "collection_literal":
		for i := range n.NamedChildCount() {
			s.named(n.NamedChild(i), at, publish, method, line)
		}
		return
	case "call_expression":
		on, name := s.callee(n)
		if name == "" && on != nil {
			name = nodeText(on, s.src)
		}
		if kafkatopics.CollectionCalls[name] {
			for _, arg := range s.arguments(n) {
				s.named(arg, at, publish, method, line)
			}
		}
		return
	}
	s.env = false
	if text, ok := s.text(n, at); ok {
		call.Topic, call.EnvDefault = text, s.env
	} else if name := s.foreign(n, at); name != "" {
		call.Refs = s.jvm.Refs(name)
	}
	s.calls = append(s.calls, call)
}

// valueAt is the text of the @Value of a name.
func (s *kafkaScan) valueAt(name string, at kafkaScope) string {
	own, field := strings.CutPrefix(name, "this.")
	if _, local := at.locals[name]; local && !field {
		return at.values[name]
	}
	return s.values[own]
}

// foreign is the name of a constant the file does not declare.
func (s *kafkaScan) foreign(n *sitter.Node, at kafkaScope) string {
	if k := kindOf(n); k != "navigation_expression" && !kotlinIsIdentifier(n) {
		return ""
	}
	name := nodeText(n, s.src)
	first, _, _ := strings.Cut(name, ".")
	if _, local := at.locals[first]; local || first == "this" || strings.ContainsAny(name, "(?!") {
		return ""
	}
	if _, declared := s.types[first]; declared {
		return ""
	}
	return name
}

// text evaluates a string expression from literals, `+`, templates and the file's `val`s.
func (s *kafkaScan) text(n *sitter.Node, at kafkaScope) (string, bool) {
	switch kindOf(n) {
	case "string_literal":
		return s.template(n, at)
	case "parenthesized_expression":
		if n.NamedChildCount() == 1 {
			return s.text(n.NamedChild(0), at)
		}
	case "binary_expression":
		l, r := n.ChildByFieldName("left"), n.ChildByFieldName("right")
		if l == nil || r == nil || l.NextSibling() == nil {
			return "", false
		}
		if op := kindOf(l.NextSibling()); op == "?:" && kafkatopics.ReadsEnv(nodeText(l, s.src)) {
			text, ok := s.text(r, at)
			s.env = s.env || ok
			return text, ok
		} else if op != "+" {
			return "", false
		}
		left, ok := s.text(l, at)
		if !ok {
			return "", false
		}
		right, ok := s.text(r, at)
		return left + right, ok
	case "identifier", "simple_identifier", "navigation_expression":
		return s.constant(strings.TrimPrefix(nodeText(n, s.src), "this."), at)
	}
	return "", false
}

// simpleTemplate is `$name` in a string, which the grammar leaves in the text.
var simpleTemplate = regexp.MustCompile(`\$([A-Za-z_]\w*)`)

func (s *kafkaScan) template(n *sitter.Node, at kafkaScope) (string, bool) {
	var out, run strings.Builder
	ok := true
	flush := func() {
		out.WriteString(simpleTemplate.ReplaceAllStringFunc(run.String(), func(ref string) string {
			text, known := s.constant(ref[1:], at)
			ok = ok && known
			return text
		}))
		run.Reset()
	}
	for i := range n.NamedChildCount() {
		part := n.NamedChild(i)
		if text := nodeText(part, s.src); text == `\$` {
			flush()
			out.WriteString("$")
			continue
		} else if kindOf(part) != "interpolation" {
			run.WriteString(text)
			continue
		}
		flush()
		if part.NamedChildCount() != 1 {
			return "", false
		}
		text, known := s.text(part.NamedChild(0), at)
		ok = ok && known
		out.WriteString(text)
	}
	flush()
	return out.String(), ok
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
	for depth := len(at.types); depth >= 0; depth-- {
		full := strings.Join(append(slices.Clip(at.types[:depth]), name), ".")
		if value, ok := s.consts[full]; ok {
			return "." + full, value, constantScope(full)
		}
	}
	return "", nil, at
}
