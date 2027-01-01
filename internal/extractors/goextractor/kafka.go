package goextractor

import (
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// extractKafkaFacts emits a topic-reference fact (KindStorage, storage_kind=topic)
// for every Kafka topic a Go file names. Configuration-only references retain no
// direction, while Kafka publish/subscribe call sites carry the shared messaging
// operation contract and their enclosing code symbol. It resolves the two ways a topic
// string reaches the code without a bare literal at the call site:
//
//   - a config struct field whose name ends in "Topic" carrying an envconfig
//     `default:"<topic>"` tag (the value used unless the env var overrides it), and
//   - an `env.Get("<KEY>_TOPIC", "<topic>")` lookup, whose second argument is the
//     default topic.
//
// Both anchor on an explicit "topic" marker (field-name suffix / env-key substring),
// so an in-process event bus — whose Subscribe takes a Go event symbol, not a topic
// string — never produces a fact here, and is thereby excluded by construction.
func extractKafkaFacts(fset *token.FileSet, f *ast.File, relFile, pkgDir string, names *topicNames) []facts.Fact {
	var out []facts.Fact
	seen := map[string]bool{}

	emit := func(topic string, line int, source string) {
		topic = strings.TrimSpace(topic)
		if topic == "" || seen[topic] {
			return
		}
		seen[topic] = true
		out = append(out, facts.Fact{
			Kind: facts.KindStorage,
			Name: topic,
			File: relFile,
			Line: line,
			Props: map[string]any{
				"storage_kind":      facts.StorageKindTopic,
				facts.PropMessaging: "kafka",
				"language":          "go",
				"source":            source,
			},
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: pkgDir}},
		})
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.Field:
			// A config field whose name ends in "Topic" with a default tag: the
			// default is the topic used absent an env override.
			if node.Tag == nil || !fieldNameHasTopicSuffix(node.Names) {
				return true
			}
			tag, err := strconv.Unquote(node.Tag.Value)
			if err != nil {
				return true
			}
			if def := reflect.StructTag(tag).Get("default"); def != "" {
				emit(def, fset.Position(node.Pos()).Line, "config_default")
			}
		case *ast.CallExpr:
			// env.Get("<...>_TOPIC", "<default topic>")
			if topic, ok := envGetTopicDefault(node); ok {
				emit(topic, fset.Position(node.Pos()).Line, "env_default")
			}
		}
		return true
	})

	out = append(out, extractKafkaOperationFacts(fset, f, relFile, pkgDir, names)...)
	return out
}

var kafkaPublishMethods = map[string]bool{
	"Publish": true, "Produce": true, "SendMessage": true, "WriteMessages": true,
}

var kafkaSubscribeMethods = map[string]bool{
	"Subscribe": true, "Consume": true, "ConsumeTopic": true, "ConsumePartition": true,
}

// messagingCallRole reads which side of a topic a call is on from its name: the
// exact client methods above, or a name that says so (PublishEvent,
// RegisterSubscription, NewBatchConsumer). The second form is only trusted for a
// topic the code marks as one, a Topic or TopicName field; see topicArg.
func messagingCallRole(name string, marked bool) (operation, role string) {
	switch {
	case kafkaPublishMethods[name]:
		return facts.MessagingOperationPublish, facts.MessagingRoleProducer
	case kafkaSubscribeMethods[name]:
		return facts.MessagingOperationSubscribe, facts.MessagingRoleConsumer
	case !marked:
		return "", ""
	case strings.Contains(name, "Publish") || strings.Contains(name, "Produce"):
		return facts.MessagingOperationPublish, facts.MessagingRoleProducer
	case strings.Contains(name, "Subscri") || strings.Contains(name, "Consume"):
		return facts.MessagingOperationSubscribe, facts.MessagingRoleConsumer
	}
	return "", ""
}

// topicFields are the struct fields whose value is a topic: a client's message or
// writer config (Topic) and a subscription's config (TopicName). A retry or
// dead-letter topic beside them is the service's own plumbing, not the topic it is
// subscribed to.
var topicFields = map[string]bool{"Topic": true, "TopicName": true}

// callName is the name a call is made by: the function's, or the method's.
func callName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}

// namespacedTopic is the bar for a topic found without a Kafka client import: the
// field marks it, and the name is dotted like a topic rather than a word.
func namespacedTopic(topic string) bool {
	return strings.Contains(topic, ".") && plausibleKafkaTopic(topic)
}

// extractKafkaOperationFacts recognizes conservative Kafka call-site shapes. The
// whole pass is gated by an imported Kafka client package, which keeps identically
// named in-process Publish/Subscribe methods out of the architecture graph.
func extractKafkaOperationFacts(fset *token.FileSet, f *ast.File, relFile, pkgDir string, names *topicNames) []facts.Fact {
	if devUtility(f, relFile) {
		return nil
	}
	client := importsKafkaClient(f)
	known := names.inFile(pkgDir, f)
	maps.Copy(known, kafkaPackageStringBindings(f))
	seen := map[string]bool{}
	var out []facts.Fact
	kafkaFuncs(f, pkgDir, known, func(fn *ast.FuncDecl, symbol string, bindings map[string]string) {
		carriers := collectTopicCarriers(fn.Body, bindings, nil, true)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := callName(call)
			topic, marked := "", false
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && client && (kafkaPublishMethods[sel.Sel.Name] || kafkaSubscribeMethods[sel.Sel.Name]) {
				topic = kafkaCallTopic(call, sel.Sel.Name, bindings)
			}
			if topic == "" {
				topic, marked = carriedTopic(call, carriers, bindings, true)
			}
			if topic == "" && registersSubscription(name) {
				// A subscription registered with its topic written out: the call's
				// name marks it as one. An in-process bus subscribes and publishes;
				// it does not register subscriptions.
				topic, marked = subscriptionLiteral(call, bindings)
			}
			operation, role := messagingCallRole(name, marked)
			if operation == "" || topic == "" || !plausibleKafkaTopic(topic) {
				return true
			}
			// Without a Kafka client in sight, only a topic the code marks as one, in a
			// Topic or TopicName field, and named like one.
			if !client && (!marked || !namespacedTopic(topic)) {
				return true
			}
			line := fset.Position(call.Pos()).Line
			key := topic + "\x00" + operation + "\x00" + strconv.Itoa(line)
			if seen[key] {
				return true
			}
			seen[key] = true
			out = append(out, kafkaCallFact(topic, operation, role, name, symbol, relFile, pkgDir, line))
			return true
		})
	})
	return out
}

// kafkaCallFact is the fact of a topic a call publishes or subscribes to.
func kafkaCallFact(topic, operation, role, call, symbol, relFile, pkgDir string, line int) facts.Fact {
	topic, env := strings.CutSuffix(topic, envTopic)
	props := map[string]any{
		"storage_kind": facts.StorageKindTopic, facts.PropMessaging: "kafka",
		facts.PropMessagingRole: role, facts.PropMessagingOperation: operation,
		facts.PropSource: facts.MessagingSourceGoKafkaCall,
		"language":       "go", "code_symbol": symbol, "call": call,
	}
	if env {
		props["topic_from"] = "env_default"
	}
	return facts.Fact{
		Kind: facts.KindStorage, Name: topic, File: relFile, Line: line, Props: props,
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: pkgDir}},
	}
}

// collectTopicCarriers maps each local variable that holds a value carrying a topic
// to that topic: a struct literal with a Topic or TopicName field, at any depth,
// or the result of one of ctors, a package helper that builds one from its
// argument. Assigned twice, a variable carries neither: which reaches the call
// would be a guess.
func collectTopicCarriers(body ast.Node, bindings map[string]string, ctors map[string]kafkaTopicCtor, literals bool) map[string]string {
	out := map[string]string{}
	ambiguous := map[string]bool{}
	bind := func(name, topic string) {
		if topic == "" || ambiguous[name] {
			return
		}
		if _, seen := out[name]; seen {
			delete(out, name)
			ambiguous[name] = true
			return
		}
		out[name] = topic
	}
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range assign.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || i >= len(assign.Rhs) {
				continue
			}
			switch rhs := assign.Rhs[i].(type) {
			case *ast.CallExpr:
				if ctor, ok := ctors[callName(rhs)]; ok && ctor.param < len(rhs.Args) {
					bind(id.Name, kafkaTopicExpr(rhs.Args[ctor.param], bindings))
				}
			default:
				if literals {
					bind(id.Name, markedTopic(rhs, bindings))
				}
			}
		}
		return true
	})
	return out
}

// markedTopic is the topic a struct literal (or its address) holds in a Topic or
// TopicName field, at any depth.
func markedTopic(expr ast.Expr, bindings map[string]string) string {
	switch node := expr.(type) {
	case *ast.UnaryExpr:
		return markedTopic(node.X, bindings)
	case *ast.CompositeLit:
		for _, elt := range node.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if id, ok := kv.Key.(*ast.Ident); ok && topicFields[id.Name] {
				if topic := kafkaTopicExpr(kv.Value, bindings); topic != "" {
					return topic
				}
			}
			if topic := markedTopic(kv.Value, bindings); topic != "" {
				return topic
			}
		}
	}
	return ""
}

// carriedTopic is the topic a call's arguments carry in a marked field: a struct
// literal written in the call, or a variable holding one.
func carriedTopic(call *ast.CallExpr, carriers, bindings map[string]string, literals bool) (string, bool) {
	for _, arg := range call.Args {
		if !literals {
			// Variables only: a literal in the call is the file pass's to read.
		} else if topic := markedTopic(arg, bindings); topic != "" {
			return topic, true
		}
		if id, ok := arg.(*ast.Ident); ok {
			if topic, ok := carriers[id.Name]; ok {
				return topic, true
			}
		}
	}
	return "", false
}

func importsKafkaClient(f *ast.File) bool {
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err == nil && (strings.Contains(path, "kafka") || strings.Contains(path, "sarama")) {
			return true
		}
	}
	return false
}

func kafkaPackageStringBindings(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			if values, ok := spec.(*ast.ValueSpec); ok {
				collectKafkaValueSpec(values, out)
			}
		}
	}
	return out
}

// collectKafkaStringBindings adds the strings a function gives its locals. A local hides a
// name of the package, and one given two strings has neither.
func collectKafkaStringBindings(root ast.Node, out map[string]string) {
	local, ambiguous := map[string]bool{}, map[string]bool{}
	bind := func(name, value string, declares bool) {
		switch {
		case ambiguous[name]:
		case declares && !local[name]:
			local[name] = true
			delete(out, name)
			if value != "" {
				out[name] = value
			}
		case value == "":
		case out[name] != "":
			delete(out, name)
			ambiguous[name] = true
		default:
			out[name] = value
		}
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			for i, name := range node.Names {
				value := ""
				if i < len(node.Values) {
					value = kafkaTopicExpr(node.Values[i], out)
				}
				bind(name.Name, value, true)
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				value := ""
				if len(node.Lhs) == len(node.Rhs) {
					value = kafkaTopicExpr(node.Rhs[i], out)
				}
				bind(id.Name, value, node.Tok == token.DEFINE)
			}
		}
		return true
	})
}

func collectKafkaValueSpec(node *ast.ValueSpec, out map[string]string) {
	for i, name := range node.Names {
		if i < len(node.Values) {
			if value := kafkaTopicExpr(node.Values[i], out); value != "" {
				out[name.Name] = value
			}
		}
	}
}

func kafkaCallTopic(call *ast.CallExpr, method string, bindings map[string]string) string {
	for _, arg := range call.Args {
		if topic := topicFromComposite(arg, bindings); topic != "" {
			return topic
		}
	}
	// These APIs take the topic as their first argument. Producer APIs such as
	// SendMessage/Produce and kafka-go WriteMessages carry it in a message struct;
	// falling back to their first argument would mistake a payload/context for a topic.
	if len(call.Args) > 0 && (method == "Publish" || method == "Subscribe" || method == "Consume" ||
		method == "ConsumeTopic" || method == "ConsumePartition") {
		return kafkaTopicExpr(call.Args[0], bindings)
	}
	return ""
}

func topicFromComposite(expr ast.Expr, bindings map[string]string) string {
	switch node := expr.(type) {
	case *ast.UnaryExpr:
		return topicFromComposite(node.X, bindings)
	case *ast.CompositeLit:
		for _, elt := range node.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Topic" {
				if topic := kafkaTopicExpr(kv.Value, bindings); topic != "" {
					return topic
				}
			}
			if topic := topicFromComposite(kv.Value, bindings); topic != "" {
				return topic
			}
		}
	}
	return ""
}

func kafkaTopicExpr(expr ast.Expr, bindings map[string]string) string {
	if unary, ok := expr.(*ast.UnaryExpr); ok {
		return kafkaTopicExpr(unary.X, bindings)
	}
	if value, ok := stringLitValue(expr); ok {
		return value
	}
	if id, ok := expr.(*ast.Ident); ok {
		return bindings[id.Name]
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		return bindings[typeExprToString(sel)]
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		if value, ok := envGetTopicDefault(call); ok {
			return value
		}
		return callTopic(call, bindings)
	}
	return ""
}

func plausibleKafkaTopic(topic string) bool {
	topic = strings.TrimSuffix(topic, envTopic)
	topic = strings.TrimSpace(topic)
	return topic != "" && len(topic) <= 249 && !strings.ContainsAny(topic, " /\\:?#")
}

// fieldNameHasTopicSuffix reports whether any of a struct field's names ends in
// "Topic" (e.g. AttributeEventTopic), the marker that its string value is a topic.
func fieldNameHasTopicSuffix(names []*ast.Ident) bool {
	for _, n := range names {
		if strings.HasSuffix(n.Name, "Topic") {
			return true
		}
	}
	return false
}

// envGetTopicDefault recognizes env.Get("<KEY>", "<default>") where the key names a
// topic (contains "TOPIC"), returning the default-topic literal. The env-var default
// is what the running service uses unless overridden, so it is the topic to bind on.
func envGetTopicDefault(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Get" || len(call.Args) != 2 {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "env" {
		return "", false
	}
	key, ok := stringLitValue(call.Args[0])
	if !ok || !strings.Contains(strings.ToUpper(key), "TOPIC") {
		return "", false
	}
	def, ok := stringLitValue(call.Args[1])
	if !ok {
		return "", false
	}
	return def, true
}

// kafkaTopicCtor is a function of the package that turns one of its parameters into
// the Topic of a Kafka subscription or producer config it builds. A call to it that
// passes a topic string at that parameter references the topic as plainly as a
// Subscribe call does; the literal just sits one call further out.
type kafkaTopicCtor struct {
	param     int
	role      string
	operation string
}

// kafkaGroupFields mark a composite as a consumer: only a consumer joins a group.
var kafkaGroupFields = map[string]bool{"ConsumerGroup": true, "GroupID": true, "GroupId": true, "Group": true}

// kafkaProducerTypeWords mark a composite as producer config by its type name.
var kafkaProducerTypeWords = []string{"Producer", "Publisher", "Writer"}

// extractKafkaConstructorFacts emits a topic fact for every call, anywhere in the
// package, to a package function that sets a Kafka Topic field from a parameter.
// It runs over the whole package because the constructor and its callers usually
// live in different files: a handler file declares NewXSubscription(..., topic, ...)
// and a wiring file lists the subscriptions with their topic literals.
//
// The shape is the gate, not an import: the composite must set Topic from the
// parameter and either set a consumer-group field (consumer) or be a type named as
// a producer, publisher or writer (producer). A Topic field alone stays unread,
// since an in-process bus can have one too.
func extractKafkaConstructorFacts(fset *token.FileSet, pp *parsedPkg, pkgDir string, names *topicNames) []facts.Fact {
	ctors := collectKafkaTopicCtors(pp.parsedFiles)
	if len(ctors) == 0 {
		return nil
	}
	pkgBindings := map[string]string{}
	for _, f := range pp.parsedFiles {
		for name, value := range kafkaPackageStringBindings(f) {
			pkgBindings[name] = value
		}
	}
	var out []facts.Fact
	for _, relFile := range pp.relFiles {
		f, ok := pp.fileMap[relFile]
		if !ok || devUtility(f, relFile) {
			continue
		}
		seen := map[string]bool{}
		known := names.inFile(pkgDir, f)
		maps.Copy(known, pkgBindings)
		kafkaFuncs(f, pkgDir, known, func(fn *ast.FuncDecl, symbol string, bindings map[string]string) {
			carriers := collectTopicCarriers(fn.Body, bindings, ctors, false)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := callName(call)
				ctor, ok := ctors[name]
				topic := ""
				switch {
				case ok && ctor.role != "" && ctor.param < len(call.Args):
					topic = kafkaTopicExpr(call.Args[ctor.param], bindings)
				default:
					// A helper's result, held in a variable, passed to a call that
					// says which side it is.
					var marked bool
					if topic, marked = carriedTopic(call, carriers, bindings, false); !marked {
						return true
					}
					ctor.operation, ctor.role = messagingCallRole(name, true)
					if ctor.role == "" || !namespacedTopic(topic) {
						return true
					}
				}
				if topic == "" || !plausibleKafkaTopic(topic) {
					return true
				}
				line := fset.Position(call.Pos()).Line
				key := topic + "\x00" + ctor.operation + "\x00" + strconv.Itoa(line)
				if seen[key] {
					return true
				}
				seen[key] = true
				out = append(out, kafkaCallFact(topic, ctor.operation, ctor.role, name, symbol, relFile, pkgDir, line))
				return true
			})
		})
	}
	return out
}

// collectKafkaTopicCtors finds the package's plain functions whose parameter
// becomes the Topic of a consumer or producer composite. A function that does so
// with more than one parameter or role is left out: which call argument is the
// topic would be a guess.
func collectKafkaTopicCtors(files []*ast.File) map[string]kafkaTopicCtor {
	out := map[string]kafkaTopicCtor{}
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Type.Params == nil {
				continue
			}
			params := map[string]int{}
			idx := 0
			for _, field := range fn.Type.Params.List {
				if len(field.Names) == 0 {
					idx++
					continue
				}
				for _, name := range field.Names {
					params[name.Name] = idx
					idx++
				}
			}
			var found []kafkaTopicCtor
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if ctor, ok := kafkaTopicComposite(lit, params); ok {
					found = append(found, ctor)
					// The literal is read whole, its nested ones included.
					return false
				}
				return true
			})
			if len(found) == 0 {
				continue
			}
			ctor := found[0]
			unique := true
			for _, other := range found[1:] {
				if other != ctor {
					unique = false
				}
			}
			name := fn.Name.Name
			if _, clash := out[name]; clash {
				// Two functions or methods of the package by one name: a call by
				// that name could be either.
				unique = false
				delete(out, name)
			}
			if unique {
				out[name] = ctor
			}
		}
	}
	return out
}

// kafkaTopicComposite reads one composite literal: Topic set straight from a
// parameter, and consumer or producer evidence on the same literal.
func kafkaTopicComposite(lit *ast.CompositeLit, params map[string]int) (kafkaTopicCtor, bool) {
	param, grouped := -1, false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		if topicFields[key.Name] {
			if v, ok := kv.Value.(*ast.Ident); ok {
				if i, ok := params[v.Name]; ok {
					param = i
				}
			}
		}
		if kafkaGroupFields[key.Name] {
			grouped = true
		}
		// A message's metadata nests the struct that holds the topic.
		if inner, ok := kv.Value.(*ast.CompositeLit); ok && param < 0 {
			if ctor, ok := kafkaTopicComposite(inner, params); ok {
				param = ctor.param
				grouped = grouped || ctor.role == facts.MessagingRoleConsumer
			}
		}
	}
	if param < 0 {
		return kafkaTopicCtor{}, false
	}
	if grouped {
		return kafkaTopicCtor{param: param, role: facts.MessagingRoleConsumer, operation: facts.MessagingOperationSubscribe}, true
	}
	typeName := typeExprToString(lit.Type)
	if i := strings.LastIndex(typeName, "."); i >= 0 {
		typeName = typeName[i+1:]
	}
	for _, word := range kafkaProducerTypeWords {
		if strings.Contains(typeName, word) {
			return kafkaTopicCtor{param: param, role: facts.MessagingRoleProducer, operation: facts.MessagingOperationPublish}, true
		}
	}
	// Neither side shows here: the value carries the topic to a call that does.
	return kafkaTopicCtor{param: param}, true
}

// subscriptionVerbs are the words a call that sets a subscription up starts with.
// A store's billing client verifies, cancels and acknowledges subscriptions with an
// app's dotted package name, which is not a topic.
var subscriptionVerbs = []string{"Register", "New", "Add", "Create", "Subscribe"}

// registersSubscription reports whether a call's name says it sets up a subscription.
func registersSubscription(name string) bool {
	if !strings.Contains(name, "Subscription") {
		return false
	}
	for _, v := range subscriptionVerbs {
		if strings.HasPrefix(name, v) {
			return true
		}
	}
	return false
}

// subscriptionLiteral is the one namespaced topic a subscription call is given as a
// string, or in a string slice: more than one, and which is the topic is a guess.
func subscriptionLiteral(call *ast.CallExpr, bindings map[string]string) (string, bool) {
	found := ""
	for _, arg := range call.Args {
		var values []string
		if lit, ok := arg.(*ast.CompositeLit); ok {
			for _, elt := range lit.Elts {
				if v, ok := stringLitValue(elt); ok {
					values = append(values, v)
				}
			}
		} else if v := kafkaTopicExpr(arg, bindings); v != "" && !strings.HasSuffix(v, envTopic) {
			values = append(values, v)
		}
		for _, v := range values {
			if !namespacedTopic(v) {
				continue
			}
			if found != "" && found != v {
				return "", false
			}
			found = v
		}
	}
	return found, found != ""
}

// devUtilityDirs are the directories a repository keeps developer programs in.
var devUtilityDirs = map[string]bool{"tools": true, "scripts": true, "hack": true, "dev": true}

// devUtility reports whether f is a program a developer runs by hand: package main
// under one of devUtilityDirs. Such a program publishes to another service's topic to
// try something locally; it does not make its repository a producer of that topic.
// A service's own mains live elsewhere (cmd/) and are read as usual.
func devUtility(f *ast.File, relFile string) bool {
	if f.Name == nil || f.Name.Name != "main" {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(relFile), "/") {
		if devUtilityDirs[seg] {
			return true
		}
	}
	return false
}
