package pythonextractor

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/kafkatopics"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Kafka topics named in Python, through kafka-python, aiokafka and confluent-kafka.
//
//	consumer = AIOKafkaConsumer("orders", topics.REFUNDS)   # subscribes
//	consumer.subscribe(["orders"])                          # subscribes
//	await producer.send_and_wait("orders", value)           # publishes
//	producer.produce(topic=settings.orders_topic, ...)      # publishes
//
// A topic is mostly a constant of another module, so a call keeps the parts of its topic
// until the constants of the repository are known (composeKafkaTopics).

// pyTopicCall is a client call whose topic is not known yet.
type pyTopicCall struct {
	parts   []pyPathPart
	client  string // the key of the imported name it is called on, when another file binds it
	publish bool
	name    string
	line    int
}

// pyKafka is what one file adds to the repository's topics.
type pyKafka struct {
	calls []pyTopicCall
	// consts replace the file's constants when topics are resolved: they also hold the
	// defaults of environment variables, the locals and attributes a call names, and the
	// clients the module binds.
	consts []pyConst
}

// envDefaultMark stands before a text that is an environment variable's default, and
// clientMark before the name of a client class in the constant that stands for a client.
const (
	envDefaultMark = "\x01"
	clientMark     = "\x02"
)

var (
	pyKafkaPackages = map[string]bool{"kafka": true, "aiokafka": true, "confluent_kafka": true}
	pyEnvRead       = regexp.MustCompile(`^(os\.)?(getenv|environ\.get)$`)
	// pyKafkaCalls are the methods that take a topic, and whether they publish.
	pyKafkaCalls = map[string]bool{"send": true, "send_and_wait": true, "produce": true, "subscribe": false}
)

// pyClient is the side a class name of a client is on: "Producer", "Consumer" or "".
func pyClient(name string) string {
	switch {
	case strings.Contains(name, "Producer"):
		return "Producer"
	case strings.Contains(name, "Consumer"):
		return "Consumer"
	}
	return ""
}

type kafkaScan struct {
	*sqlScan
	module  string
	imports map[string]string
	// classes are the names the file imports from a client library, by the name it uses.
	classes map[string]string
	// clients are what the file's names are bound to: a client's side, or "other".
	clients map[string]string
	// attrs are the values methods give attributes of self, nil after a second one.
	attrs   map[string]*pyLocal
	made    map[string]bool // the keys already in out.consts
	uses    bool            // the file imports a client library
	out     pyKafka
	current *pyFunction
	root    *sitter.Node
	bound   *pyBindings // see bindings
}

// bindings are the names the file binds at module level.
func (s *kafkaScan) bindings() *pyBindings {
	if s.bound == nil {
		b := pyModuleBindings(s.root, s.src)
		s.bound = &b
	}
	return s.bound
}

// pyFunction is a function being walked: its names, and the value of each one bound once.
type pyFunction struct {
	outer  *pyFunction
	class  string
	start  uint
	bound  map[string]bool
	values map[string]*sitter.Node
}

type pyLocal struct {
	value *sitter.Node
	in    *pyFunction
}

// collectKafka finds the client calls of one file.
func collectKafka(root *sitter.Node, src []byte, relFile, module string, imports map[string]string) *pyKafka {
	uses := bytes.Contains(src, []byte("kafka"))
	calls := uses || bytes.Contains(src, []byte("roducer.")) || bytes.Contains(src, []byte("onsumer."))
	env := kafkatopics.MayHoldTopics(src) && (bytes.Contains(src, []byte("getenv")) || bytes.Contains(src, []byte("environ")))
	if !calls && !env {
		return nil
	}
	s := &kafkaScan{
		sqlScan: &sqlScan{src: src, consts: map[string]*sitter.Node{}},
		module:  module, imports: imports, root: root,
		classes: map[string]string{}, clients: map[string]string{}, attrs: map[string]*pyLocal{}, made: map[string]bool{},
	}
	s.out.consts = collectConstsWith(root, src, module, imports, s.env)
	if calls {
		s.collectImports(root)
		s.collectClients(root)
		if !facts.IsTestPath(relFile) {
			s.collectConsts(root, "")
			s.visit(root, "", func(n *sitter.Node, class string) { s.collectAttrs(n, class) })
			s.visit(root, "", func(n *sitter.Node, class string) { s.call(n, class) })
		}
	}
	return &s.out
}

// env reads `os.getenv("TOPIC", "orders")` as the default it names.
func (s *kafkaScan) env(call *sitter.Node) *sitter.Node {
	fn := call.ChildByFieldName("function")
	if fn == nil || !pyEnvRead.MatchString(pyText(fn, s.src)) {
		return nil
	}
	if args := positionalArgs(call); len(args) == 2 {
		return args[1]
	}
	return keywordArg(call, s.src, "default")
}

func (s *kafkaScan) collectImports(n *sitter.Node) {
	if kind := kindOf(n); kind == "import_from_statement" || kind == "import_statement" {
		pkg := ""
		module := n.ChildByFieldName("module_name")
		if module != nil {
			pkg = pyText(module, s.src)
		}
		for i := range n.NamedChildCount() {
			c := n.NamedChild(i)
			if module != nil && c.StartByte() == module.StartByte() {
				continue
			}
			name, as := c, c
			if kindOf(c) == "aliased_import" {
				name, as = c.ChildByFieldName("name"), c.ChildByFieldName("alias")
			}
			if name == nil || as == nil {
				continue
			}
			from := pkg
			if from == "" {
				from = pyText(name, s.src)
			}
			if top, _, _ := strings.Cut(from, "."); pyKafkaPackages[top] {
				s.classes[pyText(as, s.src)] = pyText(name, s.src)
				s.uses = true
			}
		}
		return
	}
	for i := range n.NamedChildCount() {
		s.collectImports(n.NamedChild(i))
	}
}

// clientClass is the client class a name or attribute of this file refers to.
func (s *kafkaScan) clientClass(text string) string {
	head, rest, dotted := strings.Cut(text, ".")
	class, ok := s.classes[head]
	if !ok {
		return ""
	}
	if dotted {
		class = rest[strings.LastIndexByte(rest, '.')+1:]
	}
	return class
}

// collectClients notes what the file's names are bound to: by a constructor, or by the
// type written beside them. The last part of a name counts, so self.producer is producer.
func (s *kafkaScan) collectClients(n *sitter.Node) {
	var name, typ, value *sitter.Node
	switch kindOf(n) {
	case "assignment":
		name, typ, value = n.ChildByFieldName("left"), n.ChildByFieldName("type"), n.ChildByFieldName("right")
	case "typed_parameter":
		name, typ = n.NamedChild(0), n.ChildByFieldName("type")
	case "typed_default_parameter":
		name, typ = n.ChildByFieldName("name"), n.ChildByFieldName("type")
	case "as_pattern":
		value, name = n.NamedChild(0), n.ChildByFieldName("alias")
	}
	if name != nil && (typ != nil || value != nil) {
		bound := ""
		if typ != nil {
			text := pyText(typ, s.src)
			bound = "other"
			for as, class := range s.classes {
				if strings.Contains(text, as) && (pyClient(class) != "" || strings.Contains(text, as+".")) {
					bound = pyClient(text)
				}
			}
			if pyClient(text) != "" && bound == "other" {
				bound = "" // a protocol or a wrapper: the name decides
			}
		} else if kindOf(value) == "await" && value.NamedChildCount() == 1 {
			value = value.NamedChild(0)
		}
		if typ == nil && kindOf(value) == "call" {
			if fn := value.ChildByFieldName("function"); fn != nil {
				class := s.clientClass(pyText(fn, s.src))
				if bound = pyClient(class); bound == "" {
					text := pyText(fn, s.src)
					text = text[strings.LastIndexByte(text, '.')+1:]
					if text != "" && text[0] >= 'A' && text[0] <= 'Z' && pyClient(text) == "" {
						bound = "other"
					}
				}
			}
		}
		if bound != "" {
			key := pyText(name, s.src)
			key = key[strings.LastIndexByte(key, '.')+1:]
			if old, again := s.clients[key]; again && old != bound {
				bound = "other"
			}
			s.clients[key] = bound
			if bound != "other" && kindOf(name) == "identifier" && atModuleLevel(n) {
				s.out.consts = append(s.out.consts, pyConst{key: s.module + "." + key, parts: []pyPathPart{{lit: clientMark + bound}}})
			}
		}
	}
	for i := range n.NamedChildCount() {
		s.collectClients(n.NamedChild(i))
	}
}

func atModuleLevel(n *sitter.Node) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if k := kindOf(p); k == "function_definition" || k == "class_definition" || k == "lambda" {
			return false
		}
	}
	return true
}

// visit calls do on every node, with the class around it and s.current the function.
func (s *kafkaScan) visit(n *sitter.Node, class string, do func(n *sitter.Node, class string)) {
	switch kindOf(n) {
	case "import_statement", "import_from_statement", "comment":
		return
	case "class_definition":
		class = sqlMember(class, pyFuncName(n, s.src))
	case "function_definition":
		body := n.ChildByFieldName("body")
		if body == nil {
			return
		}
		f := &pyFunction{outer: s.current, class: class, start: uint(n.StartByte()), values: map[string]*sitter.Node{}}
		f.bound = collectLocalBoundNames(n.ChildByFieldName("parameters"), body, s.src)
		params := map[string]bool{}
		pyParamBoundNames(n.ChildByFieldName("parameters"), s.src, params)
		for name := range params {
			f.values[name] = nil
		}
		s.noteValues(body, f.values)
		s.current = f
		defer func() { s.current = f.outer }()
	case "lambda":
		f := &pyFunction{outer: s.current, class: class, start: uint(n.StartByte()), bound: map[string]bool{}, values: map[string]*sitter.Node{}}
		pyParamBoundNames(n.ChildByFieldName("parameters"), s.src, f.bound)
		s.current = f
		defer func() { s.current = f.outer }()
	case "for_in_clause":
		// A comprehension's names are its own. They hold no one value either.
		if s.current != nil {
			pyBindTargets(n.ChildByFieldName("left"), s.src, s.current.bound)
		}
	}
	do(n, class)
	for i := range n.NamedChildCount() {
		s.visit(n.NamedChild(i), class, do)
	}
}

// noteValues records the value of each name a function binds by one plain assignment.
func (s *kafkaScan) noteValues(n *sitter.Node, values map[string]*sitter.Node) {
	set := func(target, value *sitter.Node) {
		names := map[string]bool{}
		pyBindTargets(target, s.src, names)
		for name := range names {
			if _, again := values[name]; again || kindOf(target) != "identifier" {
				value = nil
			}
			values[name] = value
		}
	}
	switch kindOf(n) {
	case "function_definition", "class_definition", "decorated_definition", "lambda":
		return
	case "assignment":
		if n.ChildByFieldName("right") != nil {
			set(n.ChildByFieldName("left"), n.ChildByFieldName("right"))
		}
	case "augmented_assignment", "for_statement", "for_in_clause":
		set(n.ChildByFieldName("left"), nil)
	case "named_expression":
		set(n.ChildByFieldName("name"), nil)
	case "with_item":
		if v := n.ChildByFieldName("value"); v != nil && kindOf(v) == "as_pattern" {
			set(v.ChildByFieldName("alias"), nil)
		}
	}
	for i := range n.NamedChildCount() {
		s.noteValues(n.NamedChild(i), values)
	}
}

func (s *kafkaScan) collectAttrs(n *sitter.Node, class string) {
	if kindOf(n) != "assignment" && kindOf(n) != "augmented_assignment" || class == "" || s.current == nil {
		return
	}
	left := n.ChildByFieldName("left")
	if left == nil || kindOf(left) != "attribute" {
		return
	}
	name, ok := strings.CutPrefix(pyText(left, s.src), "self.")
	if !ok || strings.Contains(name, ".") {
		return
	}
	key := class + "." + name
	if _, again := s.attrs[key]; again || kindOf(n) != "assignment" {
		s.attrs[key] = nil
		return
	}
	s.attrs[key] = &pyLocal{value: n.ChildByFieldName("right"), in: s.current}
}

func (s *kafkaScan) call(n *sitter.Node, class string) {
	if kindOf(n) != "call" {
		return
	}
	fn := n.ChildByFieldName("function")
	if fn == nil {
		return
	}
	line := int(n.StartPosition().Row) + 1
	if made := s.clientClass(pyText(fn, s.src)); made == "KafkaConsumer" || made == "AIOKafkaConsumer" {
		args := n.ChildByFieldName("arguments")
		for i := range args.NamedChildCount() {
			switch a := args.NamedChild(i); kindOf(a) {
			case "keyword_argument", "dictionary_splat", "comment":
			case "list_splat":
				s.topics(a.NamedChild(0), class, pyTopicCall{name: made, line: line})
			default:
				s.topics(a, class, pyTopicCall{name: made, line: line})
			}
		}
		return
	}
	object, method := fn.ChildByFieldName("object"), fn.ChildByFieldName("attribute")
	if kindOf(fn) != "attribute" || object == nil || method == nil {
		return
	}
	call := pyTopicCall{name: pyText(method, s.src), line: line}
	publish, ok := pyKafkaCalls[call.name]
	if !ok {
		return
	}
	call.publish = publish
	side := "Consumer"
	if publish {
		side = "Producer"
	}
	if call.client, ok = s.receiver(object, side); !ok {
		return
	}
	var topic *sitter.Node
	if args := positionalArgs(n); len(args) > 0 {
		topic = args[0]
	} else if topic = keywordArg(n, s.src, "topic"); topic == nil {
		topic = keywordArg(n, s.src, "topics")
	}
	if topic != nil {
		s.topics(topic, class, call)
	}
}

// receiver says whether a method is called on a client of a side: a name the file binds
// to one, one it calls that in a file that imports a client library, or one another file
// binds, whose key it returns.
func (s *kafkaScan) receiver(object *sitter.Node, side string) (imported string, ok bool) {
	text := pyText(object, s.src)
	if k := kindOf(object); k != "identifier" && k != "attribute" {
		return "", false
	}
	head, _, _ := strings.Cut(text, ".")
	if head != "self" && !s.isBound(head) {
		if key, known := s.imports[head]; known {
			if key == "" {
				return "", false
			}
			return constRefKey(text, s.module, s.imports), true
		}
	}
	last := text[strings.LastIndexByte(text, '.')+1:]
	if bound := s.clients[last]; bound != "" {
		return "", bound == side
	}
	return "", s.uses && strings.HasSuffix(strings.ToLower(last), strings.ToLower(side))
}

func (s *kafkaScan) isBound(name string) bool {
	for f := s.current; f != nil; f = f.outer {
		if f.bound[name] {
			return true
		}
	}
	return false
}

// topics records a call for each topic an expression names.
func (s *kafkaScan) topics(n *sitter.Node, class string, call pyTopicCall) {
	if n == nil {
		return
	}
	switch kindOf(n) {
	case "list", "tuple", "set":
		for i := range n.NamedChildCount() {
			s.topics(n.NamedChild(i), class, call)
		}
		return
	case "identifier", "attribute":
		// A list of topics given a name in this file.
		if value := s.valueOf(n, class); value != nil {
			switch kindOf(value.value) {
			case "list", "tuple", "set":
				saved := s.current
				s.current = value.in
				s.topics(value.value, class, call)
				s.current = saved
				return
			}
		}
	}
	if parts, ok := s.parts(n, class); ok {
		call.parts = parts
		s.out.calls = append(s.out.calls, call)
	}
}

// valueOf is the value this file gives a name once, nil when it gives none or several.
func (s *kafkaScan) valueOf(n *sitter.Node, class string) *pyLocal {
	name := pyText(n, s.src)
	if attr, ok := strings.CutPrefix(name, "self."); ok {
		return s.attrs[class+"."+attr]
	}
	for f := s.current; f != nil; f = f.outer {
		if f.bound[name] {
			if value := f.values[name]; value != nil {
				return &pyLocal{value: value, in: f}
			}
			return nil
		}
	}
	if value := s.consts[name]; value != nil && len(s.bindings().at[name]) == 1 && !s.bindings().global[name] {
		return &pyLocal{value: value}
	}
	return nil
}

// parts reads a topic expression, with a name of a function or of self as a constant of
// its own.
func (s *kafkaScan) parts(n *sitter.Node, class string) ([]pyPathPart, bool) {
	if kindOf(n) == "call" {
		if value := s.env(n); value != nil {
			parts, ok := s.parts(value, class)
			return append([]pyPathPart{{lit: envDefaultMark}}, parts...), ok
		}
	}
	return pathTemplate(n, s.src, func(name string) string { return s.ref(name, class) })
}

func (s *kafkaScan) ref(name, class string) string {
	if attr, ok := strings.CutPrefix(name, "self."); ok || strings.HasPrefix(name, "cls.") {
		if !ok {
			attr = strings.TrimPrefix(name, "cls.")
		}
		if class == "" || strings.Contains(attr, ".") {
			return ""
		}
		key := class + "." + attr
		value, assigned := s.attrs[key]
		if !assigned {
			return s.module + "." + key
		}
		if _, declared := s.consts[key]; declared || value == nil {
			return "" // the class body says one thing and a method another
		}
		return s.local("self."+key, value, class)
	}
	head, _, dotted := strings.Cut(name, ".")
	for f := s.current; f != nil; f = f.outer {
		if !f.bound[head] {
			continue
		}
		if value := f.values[head]; value != nil && !dotted {
			return s.local(strconv.Itoa(int(f.start))+"."+name, &pyLocal{value: value, in: f}, f.class)
		}
		return ""
	}
	if _, imported := s.imports[head]; imported && s.consts[head] != nil {
		return "" // imported and assigned
	}
	return constRefKey(name, s.module, s.imports)
}

// local is the key of a constant that stands for a value inside this file.
func (s *kafkaScan) local(id string, value *pyLocal, class string) string {
	key := s.module + ".\x00" + id
	if s.made[key] {
		return key
	}
	s.made[key] = true
	saved := s.current
	s.current = value.in
	defer func() { s.current = saved }()
	if value.value != nil {
		if parts, ok := s.parts(value.value, class); ok {
			s.out.consts = append(s.out.consts, pyConst{key: key, parts: parts})
		}
	}
	return key
}

// composeKafkaTopics names the topics of every client call and returns their facts.
func composeKafkaTopics(repoPath string, allFacts []facts.Fact, topos []pyRouterTopology, resolver func([]pyRouterTopology) *constResolver) []facts.Fact {
	files := map[string][]facts.Fact{}
	for i := range topos {
		if k := topos[i].kafka; k != nil && len(k.calls) > 0 {
			files[topos[i].relFile] = nil
		}
	}
	if len(files) == 0 {
		return nil
	}
	for i := range allFacts {
		if symbols, ok := files[allFacts[i].File]; ok && allFacts[i].Kind == facts.KindSymbol {
			files[allFacts[i].File] = append(symbols, allFacts[i])
		}
	}
	named := make([]pyRouterTopology, len(topos))
	for i := range topos {
		named[i] = pyRouterTopology{relFile: topos[i].relFile, consts: topos[i].consts}
		if k := topos[i].kafka; k != nil {
			named[i].consts = k.consts
		}
	}
	r := resolver(named)
	settled := &settledNames{repoPath: repoPath, files: map[string]*fileBindings{}, written: map[string]bool{}}
	for i := range topos {
		for _, key := range topos[i].assigned {
			if d, ok := r.lookup(key, fileDir(topos[i].relFile)); ok {
				settled.written[d.key] = true
			}
		}
	}
	r.trust = settled.trust
	var out []facts.Fact
	for i := range topos {
		k, relFile := topos[i].kafka, topos[i].relFile
		if k == nil {
			continue
		}
		var calls []kafkatopics.Call
		for _, c := range k.calls {
			side := "Consumer"
			if c.publish {
				side = "Producer"
			}
			if c.client != "" {
				if on, ok := r.render([]pyPathPart{{ref: c.client}}, fileDir(relFile)); !ok || on != clientMark+side {
					continue
				}
			}
			topic, ok := r.render(c.parts, fileDir(relFile))
			if !ok {
				continue
			}
			calls = append(calls, kafkatopics.Call{
				Topic: strings.ReplaceAll(topic, envDefaultMark, ""), EnvDefault: strings.Contains(topic, envDefaultMark),
				Publish: c.publish, Name: c.name, Line: c.line,
			})
		}
		out = append(out, kafkatopics.Facts(files[relFile], calls, relFile, factpath.Dir(relFile), "python")...)
	}
	return out
}
