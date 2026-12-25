package pythonextractor

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// contractTopicFacts extracts one repository of handlers and contracts.
func contractTopicFacts(t *testing.T, sources map[string]string) []facts.Fact {
	t.Helper()
	repo := t.TempDir()
	files := slices.Sorted(maps.Keys(sources))
	for _, file := range files {
		writePy(t, repo, file, sources[file])
	}
	ff, err := New().Extract(context.Background(), repo, files)
	if err != nil {
		t.Fatal(err)
	}
	return ff
}

// topicEdges lists "<source> <relation> <topic>" for every edge to a topic, sorted.
func topicEdges(ff []facts.Fact) []string {
	var out []string
	for _, f := range ff {
		for _, r := range f.Relations {
			if r.Kind == facts.RelSubscribes || r.Kind == facts.RelPublishes {
				out = append(out, f.Name+" "+r.Kind+" "+r.Target)
			}
		}
	}
	slices.Sort(out)
	return out
}

const topicHandlers = `class HandlerA:
    def handle(self, m): return m
class HandlerB:
    def handle(self, m): return m
HandlerOld = HandlerA
`

func TestContractTopicsLinkOnlyTheHandlerTheContractSays(t *testing.T) {
	cases := []struct {
		name, contract string
		want           []string
	}{
		{"the only handler receives every subscribed topic, and publishes none", `
handler_routing:
  handlers:
    - handler: {name: HandlerA, module: app.h}
event_bus:
  subscribe_topics: [cmd.a.v1, cmd.b.v1]
  publish_topics: [evt.c.v1]
`, []string{
			"app/h.HandlerA subscribes cmd.a.v1", "app/h.HandlerA subscribes cmd.b.v1",
			"c/contract.yaml publishes evt.c.v1", "c/contract.yaml subscribes cmd.a.v1", "c/contract.yaml subscribes cmd.b.v1",
		}},
		{"each handler receives the topic its own entry names", `
handler_routing:
  handlers:
    - {topic: cmd.a.v1, handler: {name: HandlerA, module: app.h}}
    - {topic: cmd.b.v1, handler: {name: HandlerB, module: app.h}}
event_bus: {subscribe_topics: [cmd.a.v1, cmd.b.v1]}
`, []string{
			"app/h.HandlerA subscribes cmd.a.v1", "app/h.HandlerB subscribes cmd.b.v1",
			"c/contract.yaml subscribes cmd.a.v1", "c/contract.yaml subscribes cmd.b.v1",
		}},
		{"two handlers and no entry topic: the contract alone", `
handler_routing:
  handlers:
    - handler: {name: HandlerA, module: app.h}
    - handler: {name: HandlerB, module: app.h}
event_bus: {subscribe_topics: [cmd.a.v1]}
`, []string{"c/contract.yaml subscribes cmd.a.v1"}},
		{"a topic no entry claims beside one that is claimed", `
handler_routing:
  handlers:
    - {topic: cmd.a.v1, handler: {name: HandlerA, module: app.h}}
    - handler: {name: HandlerB, module: app.h}
event_bus: {subscribe_topics: [cmd.a.v1, cmd.b.v1]}
`, []string{
			"app/h.HandlerA subscribes cmd.a.v1",
			"c/contract.yaml subscribes cmd.a.v1", "c/contract.yaml subscribes cmd.b.v1",
		}},
		{"a handler that does not exist", `
handler_routing:
  handlers:
    - handler: {name: HandlerGone, module: app.gone}
event_bus: {subscribe_topics: [cmd.a.v1]}
`, []string{"c/contract.yaml subscribes cmd.a.v1"}},
		{"entries naming one handler, one of them by its alias", `
handler_routing:
  handlers:
    - {operation: x, handler: {name: HandlerA, module: app.h}}
    - {operation: y, handler: {name: HandlerOld, module: app.h}}
event_bus: {subscribe_topics: [cmd.a.v1]}
`, []string{"app/h.HandlerA subscribes cmd.a.v1", "c/contract.yaml subscribes cmd.a.v1"}},
		{"an entry whose handler does not read counts as another handler", `
handler_routing:
  handlers:
    - handler: {name: HandlerA, module: app.h}
    - operation: y
event_bus: {subscribe_topics: [cmd.a.v1]}
`, []string{"c/contract.yaml subscribes cmd.a.v1"}},
		{"the root handler receives when no entry routes", `
handler: {class: HandlerA, module: app.h}
event_bus: {subscribe_topics: [cmd.a.v1]}
`, []string{"app/h.HandlerA subscribes cmd.a.v1", "c/contract.yaml subscribes cmd.a.v1"}},
		{"the routed handler receives, not the root beside it", `
handler: {class: HandlerA, module: app.h}
handler_routing:
  handlers:
    - handler: {name: HandlerB, module: app.h}
event_bus: {subscribe_topics: [cmd.a.v1]}
`, []string{"app/h.HandlerB subscribes cmd.a.v1", "c/contract.yaml subscribes cmd.a.v1"}},
		{"two entries naming one topic both receive it", `
handler_routing:
  handlers:
    - {topic: cmd.a.v1, handler: {name: HandlerA, module: app.h}}
    - {topic: cmd.a.v1, handler: {name: HandlerB, module: app.h}}
event_bus: {subscribe_topics: [cmd.a.v1]}
`, []string{
			"app/h.HandlerA subscribes cmd.a.v1", "app/h.HandlerB subscribes cmd.a.v1",
			"c/contract.yaml subscribes cmd.a.v1",
		}},
		{"a topic outside event_bus is no declaration", `
description: Turns cmd.mentioned.v1 into nothing.
handler_routing:
  handlers:
    - {topic: cmd.undeclared.v1, handler: {name: HandlerA, module: app.h}}
event_bus: {publish_topics: [evt.c.v1]}
`, []string{"c/contract.yaml publishes evt.c.v1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ff := contractTopicFacts(t, map[string]string{
				"app/h.py":        topicHandlers,
				"c/contract.yaml": "name: c\nnode_type: effect" + tc.contract,
			})
			if got := topicEdges(ff); !slices.Equal(got, tc.want) {
				t.Errorf("topic edges\n got %q\nwant %q", got, tc.want)
			}
			// Every edge lands on a topic fact, and there is no topic without an edge.
			named := map[string]bool{}
			for _, f := range ff {
				for _, r := range f.Relations {
					if r.Kind == facts.RelSubscribes || r.Kind == facts.RelPublishes {
						named[r.Target] = true
					}
				}
			}
			declared := map[string]bool{}
			for _, f := range ff {
				if f.Kind == facts.KindStorage {
					declared[f.Name] = true
				}
			}
			if !maps.Equal(named, declared) {
				t.Errorf("edges name %v, topic facts are %v", named, declared)
			}
		})
	}
}

func TestContractTopicFactsStateDirectionAndPlace(t *testing.T) {
	ff := contractTopicFacts(t, map[string]string{
		"c/contract.yaml": `name: c
node_type: effect
event_bus:
  subscribe_topics:
    - cmd.a.v1
    - cmd.a.v1
    - 7
  publish_topics:
    - cmd.a.v1
`,
		// No node_type: not a node contract, so its event_bus declares nothing.
		"c/overlay.yaml": "name: o\nevent_bus: {subscribe_topics: [cmd.other.v1]}\n",
	})
	var got []string
	for _, f := range ff {
		if f.Kind != facts.KindStorage {
			continue
		}
		if f.PropString("storage_kind") != facts.StorageKindTopic || f.PropString(facts.PropSource) != facts.MessagingSourceNodeContract {
			t.Errorf("%s: props %v", f.Name, f.Props)
		}
		if facts.IsMessagingCodeSource(f.PropString(facts.PropSource)) {
			t.Error("a declaration must not read as a call site: messaging-coverage would ask for a spec")
		}
		line := map[int]string{5: "5", 9: "9"}[f.Line]
		got = append(got, f.Name+" "+f.PropString(facts.PropMessagingRole)+" "+f.PropString(facts.PropMessagingOperation)+" "+line)
	}
	if want := []string{"cmd.a.v1 consumer subscribe 5", "cmd.a.v1 producer publish 9"}; !slices.Equal(got, want) {
		t.Errorf("topics %q, want %q", got, want)
	}
}
