package pythonextractor

import (
	"slices"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"gopkg.in/yaml.v3"
)

// contractTopics is what a node contract says about messaging: the topics its
// event_bus subscribes to and publishes, and the topic each routing entry names.
type contractTopics struct {
	subscribes []contractTopic
	publishes  []contractTopic
	routes     []contractRoute // whether or not it subscribes to anything
}

type contractTopic struct {
	name string
	line int
}

// contractRoute is one handler_routing.handlers entry. handler is its position in
// the contract's handler mappings, or -1 when the entry names no handler that reads.
type contractRoute struct {
	handler int
	topic   string
}

// readContractTopics reads event_bus.subscribe_topics and publish_topics, and the
// routing entries. Only those paths declare a topic: one in a description, or under
// any other key, is a mention. handlers are the contract's, from contractHandlers.
func readContractTopics(doc *yaml.Node, handlers []handlerRef) contractTopics {
	bus := yamlKey(doc, "event_bus")
	out := contractTopics{
		subscribes: topicList(yamlKey(bus, "subscribe_topics")),
		publishes:  topicList(yamlKey(bus, "publish_topics")),
	}
	byPath := make(map[string]int, len(handlers))
	for i, h := range handlers {
		byPath[h.path] = i
	}
	entries := yamlKey(yamlKey(doc, "handler_routing"), "handlers")
	if entries != nil && entries.Kind == yaml.SequenceNode {
		for i, entry := range entries.Content {
			handler, ok := byPath[routedHandlerPath(i)]
			if !ok {
				handler = -1
			}
			out.routes = append(out.routes, contractRoute{handler: handler, topic: yamlScalar(yamlKey(entry, "topic"))})
		}
	}
	// The root handler receives messages only where no entry routes them: beside
	// entries it may be a part the routed handler calls in process.
	if root, ok := byPath[rootHandlerPath]; ok && len(out.routes) == 0 {
		out.routes = []contractRoute{{handler: root}}
	}
	return out
}

// topicList reads a sequence of topic names, each once.
func topicList(list *yaml.Node) []contractTopic {
	if list == nil || list.Kind != yaml.SequenceNode {
		return nil
	}
	var out []contractTopic
	seen := make(map[string]bool, len(list.Content))
	for _, item := range list.Content {
		if name := yamlScalar(item); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, contractTopic{name: name, line: item.Line})
		}
	}
	return out
}

// receivers returns the handler symbols a subscribed topic reaches, in entry order.
// records are the contract's handler_refs, by handler position. A contract routing to
// one handler hands it every topic. With several, an entry's own topic says which, and
// a topic no entry names reaches none: the contract does not say, so nothing is
// guessed. A handler that did not resolve is no symbol to link.
func (t contractTopics) receivers(topic string, records []map[string]any) []string {
	var out []string
	add := func(r contractRoute) {
		if r.handler < 0 {
			return
		}
		target, _ := records[r.handler]["target"].(string)
		if target != "" && !slices.Contains(out, target) {
			out = append(out, target)
		}
	}
	if only := t.onlyHandler(records); only != "" {
		return []string{only}
	}
	for _, r := range t.routes {
		if r.topic == topic {
			add(r)
		}
	}
	return out
}

// onlyHandler returns the symbol of the one handler the contract routes to, "" when it
// routes to several, to none, or to one that did not resolve.
func (t contractTopics) onlyHandler(records []map[string]any) string {
	if !t.singleHandler(records) {
		return ""
	}
	target, _ := records[t.routes[0].handler]["target"].(string)
	return target
}

// singleHandler reports a contract whose routes all name the same handler. An entry
// whose handler does not read counts as another one.
func (t contractTopics) singleHandler(records []map[string]any) bool {
	first := ""
	for i, r := range t.routes {
		if r.handler < 0 {
			return false
		}
		record := records[r.handler]
		id, _ := record["target"].(string)
		if id == "" {
			module, _ := record["module"].(string)
			class, _ := record["class"].(string)
			id = module + ":" + class
		}
		if i == 0 {
			first = id
		} else if id != first {
			return false
		}
	}
	return len(t.routes) > 0
}

// topicFacts returns a topic fact per topic and direction the contract declares, and
// the contract's own relations to them. Topics are joined by name: the same name in
// two contracts is one topic, with a fact in each. A contract often sits in a directory
// with no Python in it, which is no module to declare the topic in.
func (t contractTopics) topicFacts(file string, modules map[string]bool) ([]facts.Fact, []facts.Relation) {
	var out []facts.Fact
	var rels []facts.Relation
	var declares []facts.Relation
	if dir := factpath.Dir(file); modules[dir] {
		declares = []facts.Relation{{Kind: facts.RelDeclares, Target: dir}}
	}
	add := func(topics []contractTopic, role, operation, relation string) {
		for _, topic := range topics {
			out = append(out, facts.Fact{
				Kind: facts.KindStorage, Name: topic.name, File: file, Line: topic.line,
				Props: map[string]any{
					"storage_kind":               facts.StorageKindTopic,
					facts.PropMessagingRole:      role,
					facts.PropMessagingOperation: operation,
					facts.PropSource:             facts.SourceNodeContract,
					"language":                   "python",
				},
				Relations: slices.Clone(declares),
			})
			rels = append(rels, facts.Relation{Kind: relation, Target: topic.name})
		}
	}
	add(t.subscribes, facts.MessagingRoleConsumer, facts.MessagingOperationSubscribe, facts.RelSubscribes)
	add(t.publishes, facts.MessagingRoleProducer, facts.MessagingOperationPublish, facts.RelPublishes)
	return out, rels
}
