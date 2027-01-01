package goextractor

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Kafka clients that are given their topic when they are made, and messages that carry it:
//
//	kafka.NewReader(kafka.ReaderConfig{Topic: "orders"})   // segmentio/kafka-go
//	&kafka.Writer{Topic: "orders"}
//	&sarama.ProducerMessage{Topic: "orders"}
//
// A reader subscribes where messages are read from it and a writer publishes where it is
// written to, which is often another method of the type that holds it. One whose use is
// not seen counts where it is made.

// kafkaClient is a client made with its topics.
type kafkaClient struct {
	topics  []string
	publish bool
	call    string
	symbol  string
	relFile string
	line    int
	used    bool
}

// kafkaClientConfigs are the structs of segmentio/kafka-go that hold a client's topics.
var kafkaClientConfigs = map[string]struct {
	fields  []string
	publish bool
}{
	"ReaderConfig":        {fields: []string{"Topic", "GroupTopics"}},
	"ConsumerGroupConfig": {fields: []string{"Topics"}},
	"Writer":              {fields: []string{"Topic"}, publish: true},
	"WriterConfig":        {fields: []string{"Topic"}, publish: true},
}

// kafkaClientUses are the methods a client's messages go through.
var kafkaClientUses = map[string]bool{"ReadMessage": false, "FetchMessage": false, "WriteMessages": true}

// kafkaClientScan reads one package.
type kafkaClientScan struct {
	fset    *token.FileSet
	pkgDir  string
	clients []*kafkaClient
	// held are the clients a struct field is given, by `Type.field`. One given different
	// topics is used for neither.
	held map[string][]*kafkaClient
	out  []facts.Fact
	seen map[string]bool
}

// kafkaClientFunc is one function, read twice: for the clients it makes and the ones it uses.
type kafkaClientFunc struct {
	fn       *ast.FuncDecl
	symbol   string
	relFile  string
	bindings map[string]string
	kafka    string // the names the file imports the two packages by
	sarama   string
	// locals are the clients of its variables; one given two has nil.
	locals map[string]*kafkaClient
}

// extractKafkaClientFacts returns the topics of a package's clients. found are the facts
// already read from it: a call known to send or receive a topic in a function is enough.
func extractKafkaClientFacts(fset *token.FileSet, pp *parsedPkg, pkgDir string, names *topicNames, found []facts.Fact) []facts.Fact {
	s := &kafkaClientScan{fset: fset, pkgDir: pkgDir, held: map[string][]*kafkaClient{}, seen: map[string]bool{}}
	var funcs []*kafkaClientFunc
	for _, relFile := range pp.relFiles {
		f := pp.fileMap[relFile]
		if f == nil || isGoTestFile(relFile) || devUtility(f, relFile) {
			continue
		}
		kafka, sarama := clientImports(f)
		if kafka == "" && sarama == "" {
			continue
		}
		known := names.inFile(pkgDir, f)
		maps.Copy(known, kafkaPackageStringBindings(f))
		kafkaFuncs(f, pkgDir, known, func(fn *ast.FuncDecl, symbol string, bindings map[string]string) {
			funcs = append(funcs, &kafkaClientFunc{
				fn: fn, symbol: symbol, relFile: relFile, bindings: bindings,
				kafka: kafka, sarama: sarama, locals: map[string]*kafkaClient{},
			})
		})
	}
	if len(funcs) == 0 {
		return nil
	}
	for i := range found {
		if f := &found[i]; f.Kind == facts.KindStorage && f.PropString(facts.PropSource) == facts.MessagingSourceGoKafkaCall {
			s.seen[f.PropString("code_symbol")+"\x00"+f.Name+"\x00"+f.PropString(facts.PropMessagingOperation)] = true
		}
	}
	for _, fn := range funcs {
		s.made(fn)
	}
	for _, fn := range funcs {
		s.uses(fn)
	}
	for _, c := range s.clients {
		if !c.used {
			s.emit(c, c.call, c.symbol, c.relFile, c.line)
		}
	}
	return s.out
}

// clientImports returns the names a file imports segmentio/kafka-go and a sarama by.
func clientImports(f *ast.File) (kafka, sarama string) {
	for _, imp := range f.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch {
		case importPath == "github.com/segmentio/kafka-go":
			if kafka = name; name == "" {
				kafka = "kafka"
			}
		case path.Base(importPath) == "sarama":
			if sarama = name; name == "" {
				sarama = "sarama"
			}
		}
	}
	return kafka, sarama
}

func (s *kafkaClientScan) emit(c *kafkaClient, call, symbol, relFile string, line int) {
	operation, role := facts.MessagingOperationSubscribe, facts.MessagingRoleConsumer
	if c.publish {
		operation, role = facts.MessagingOperationPublish, facts.MessagingRoleProducer
	}
	for _, topic := range c.topics {
		name := strings.TrimSuffix(topic, envTopic)
		if key := symbol + "\x00" + name + "\x00" + operation; !s.seen[key] {
			s.seen[key] = true
			s.out = append(s.out, kafkaCallFact(topic, operation, role, call, symbol, relFile, s.pkgDir, line))
		}
	}
}

// client is the client an expression makes: a config, its address, or a call of the
// package that takes one.
func (s *kafkaClientScan) client(expr ast.Expr, in *kafkaClientFunc, made map[*ast.CompositeLit]*kafkaClient) *kafkaClient {
	switch node := expr.(type) {
	case *ast.UnaryExpr:
		return s.client(node.X, in, made)
	case *ast.CompositeLit:
		return made[node]
	case *ast.CallExpr:
		if pkg, name, ok := strings.Cut(typeExprToString(node.Fun), "."); ok && pkg == in.kafka && strings.HasPrefix(name, "New") && len(node.Args) == 1 {
			return s.client(node.Args[0], in, made)
		}
	case *ast.Ident:
		return in.locals[node.Name]
	}
	return nil
}

// made finds the clients a function makes, and the variables and fields it gives them to.
func (s *kafkaClientScan) made(in *kafkaClientFunc) {
	made := map[*ast.CompositeLit]*kafkaClient{}
	ast.Inspect(in.fn.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		pkg, name, _ := strings.Cut(typeExprToString(lit.Type), ".")
		c := &kafkaClient{symbol: in.symbol, relFile: in.relFile, line: s.fset.Position(lit.Pos()).Line, call: name}
		if config, ok := kafkaClientConfigs[name]; ok && pkg == in.kafka && pkg != "" {
			c.publish, c.topics = config.publish, topicsIn(lit, config.fields, in.bindings)
			if len(c.topics) > 0 {
				made[lit] = c
			}
		} else if name == "ProducerMessage" && pkg == in.sarama && pkg != "" {
			c.publish, c.topics = true, topicsIn(lit, []string{"Topic"}, in.bindings)
		}
		if len(c.topics) > 0 {
			s.clients = append(s.clients, c)
		}
		return true
	})
	assigned := map[string]bool{}
	ast.Inspect(in.fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) != len(node.Rhs) {
				return true
			}
			for i, lhs := range node.Lhs {
				c := s.client(node.Rhs[i], in, made)
				switch target := lhs.(type) {
				case *ast.Ident:
					if assigned[target.Name] {
						c = nil
					}
					assigned[target.Name] = true
					in.locals[target.Name] = c
				case *ast.SelectorExpr:
					s.hold(in.field(target), c)
				}
			}
		case *ast.CompositeLit:
			for _, elt := range node.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok {
						s.hold(typeExprToString(node.Type)+"."+key.Name, s.client(kv.Value, in, made))
					}
				}
			}
		}
		return true
	})
}

func (s *kafkaClientScan) hold(field string, c *kafkaClient) {
	if c != nil && field != "" && !strings.HasPrefix(field, ".") {
		s.held[field] = append(s.held[field], c)
	}
}

// field names a field of the function's receiver, as `Type.field`.
func (in *kafkaClientFunc) field(sel *ast.SelectorExpr) string {
	id, ok := sel.X.(*ast.Ident)
	if !ok || in.fn.Recv == nil || len(in.fn.Recv.List[0].Names) == 0 || in.fn.Recv.List[0].Names[0].Name != id.Name {
		return ""
	}
	return receiverType(in.fn) + "." + sel.Sel.Name
}

// uses records the calls a function makes on a client, or passes one to.
func (s *kafkaClientScan) uses(in *kafkaClientFunc) {
	held := func(expr ast.Expr) []*kafkaClient {
		switch node := expr.(type) {
		case *ast.Ident:
			if c := in.locals[node.Name]; c != nil {
				return []*kafkaClient{c}
			}
		case *ast.SelectorExpr:
			clients := s.held[in.field(node)]
			for _, c := range clients {
				if !slices.Equal(c.topics, clients[0].topics) {
					return nil
				}
			}
			return clients
		}
		return nil
	}
	ast.Inspect(in.fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := callName(call)
		use := func(clients []*kafkaClient) {
			for _, c := range clients {
				c.used = true
				s.emit(c, name, in.symbol, in.relFile, s.fset.Position(call.Pos()).Line)
			}
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if publish, ok := kafkaClientUses[name]; ok {
				if clients := held(sel.X); len(clients) > 0 && clients[0].publish == publish {
					use(clients)
				}
			}
		}
		for _, arg := range call.Args {
			// A client handed to a method that reads or writes it: `p.publish(ctx, p.failed, event)`.
			if sel, ok := arg.(*ast.SelectorExpr); ok {
				use(held(sel))
			}
		}
		return true
	})
}

// topicsIn are the topics a config's fields name, each a string or a list of them.
func topicsIn(lit *ast.CompositeLit, fields []string, bindings map[string]string) []string {
	var out []string
	add := func(expr ast.Expr) {
		if topic := kafkaTopicExpr(expr, bindings); topic != "" && plausibleKafkaTopic(topic) {
			out = append(out, topic)
		}
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		for _, field := range fields {
			if key.Name != field {
				continue
			}
			if list, ok := kv.Value.(*ast.CompositeLit); ok {
				for _, item := range list.Elts {
					add(item)
				}
			} else {
				add(kv.Value)
			}
		}
	}
	return out
}
