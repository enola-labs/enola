package facts

import (
	"slices"
	"testing"
)

// topicGraph is two node contracts joined by the topic "paid": shop publishes it, and
// ledger routes it to Post and another topic to Undo. Audit is a contract that
// subscribes without saying which of its handlers receives.
func topicGraph() *Graph {
	contract := func(name string, rels ...Relation) Fact {
		return Fact{Kind: KindFileRef, Name: name, File: name, Props: map[string]any{PropContractName: name}, Relations: rels}
	}
	sym := func(name string, rels ...Relation) Fact {
		return Fact{Kind: KindSymbol, Name: name, File: name + ".py", Props: map[string]any{"symbol_kind": SymbolClass}, Relations: rels}
	}
	topic := func(name, file string) Fact {
		return Fact{Kind: KindStorage, Name: name, File: file, Props: map[string]any{"storage_kind": StorageKindTopic}}
	}
	return NewGraph([]Fact{
		contract("shop.yaml", Relation{Kind: RelPublishes, Target: "paid"}, Relation{Kind: RelCalls, Target: "Pay"}),
		contract("ledger.yaml", Relation{Kind: RelSubscribes, Target: "paid"}, Relation{Kind: RelSubscribes, Target: "undo"},
			Relation{Kind: RelCalls, Target: "Post"}, Relation{Kind: RelCalls, Target: "Undo"}),
		contract("audit.yaml", Relation{Kind: RelSubscribes, Target: "paid"},
			Relation{Kind: RelCalls, Target: "AuditRead"}, Relation{Kind: RelCalls, Target: "AuditWrite"}),
		contract("flow.yaml", Relation{Kind: RelPublishes, Target: "paid"}, Relation{Kind: RelDependsOn, Target: "audit.yaml"}),
		sym("Pay"), sym("Post", Relation{Kind: RelSubscribes, Target: "paid"}, Relation{Kind: RelCalls, Target: "Write"}),
		sym("Undo", Relation{Kind: RelSubscribes, Target: "undo"}),
		sym("AuditRead"), sym("AuditWrite"), sym("Write"),
		topic("paid", "shop.yaml"), topic("paid", "ledger.yaml"), topic("undo", "ledger.yaml"),
	})
}

func topicPathNames(p PathResult) []string {
	var out []string
	for _, n := range p.Path {
		out = append(out, n.Name)
	}
	return out
}

func TestFindPathCrossesATopicFromPublisherToSubscriber(t *testing.T) {
	g := topicGraph()
	cases := []struct {
		from, to string
		kinds    []string
		want     []string
	}{
		{"shop.yaml", "Post", nil, []string{"shop.yaml", "paid", "Post"}},
		{"shop.yaml", "Write", nil, []string{"shop.yaml", "paid", "Post", "Write"}},
		{"shop.yaml", "ledger.yaml", nil, []string{"shop.yaml", "paid", "ledger.yaml"}},
		{"shop.yaml", "paid", nil, []string{"shop.yaml", "paid"}},
		// Started at, a topic leads to its subscribers, published by anyone or not.
		{"paid", "Post", nil, []string{"paid", "Post"}},
		{"undo", "Undo", nil, []string{"undo", "Undo"}},
		// The contract calls Undo, and this topic does not reach it. Nor does a contract
		// that names no receiver lead to its handlers.
		{"shop.yaml", "Undo", nil, nil},
		{"shop.yaml", "AuditRead", nil, nil},
		// A workflow's own edge to the contract is still walked on from.
		{"flow.yaml", "AuditRead", nil, []string{"flow.yaml", "audit.yaml", "AuditRead"}},
		// A subscriber does not reach another subscriber, nor the publisher.
		{"Post", "audit.yaml", nil, nil},
		{"Post", "shop.yaml", nil, nil},
		// A filter without the subscription does not cross.
		{"shop.yaml", "Post", []string{RelPublishes}, nil},
		{"shop.yaml", "Post", []string{RelPublishes, RelSubscribes}, []string{"shop.yaml", "paid", "Post"}},
	}
	for _, tc := range cases {
		single := g.FindPath(tc.from, tc.to, tc.kinds, 0)
		if got := topicPathNames(single); !slices.Equal(got, tc.want) {
			t.Errorf("%s to %s %v: path %v, want %v", tc.from, tc.to, tc.kinds, got, tc.want)
		}
		set := g.FindPathBetween([]string{tc.from}, []string{tc.to}, tc.kinds, 0)
		if got := topicPathNames(set.PathResult); !slices.Equal(got, tc.want) {
			t.Errorf("sets %s to %s %v: path %v, want %v", tc.from, tc.to, tc.kinds, got, tc.want)
		}
	}
}

func TestFindPathWritesTheSubscriptionAsItIs(t *testing.T) {
	p := topicGraph().FindPath("shop.yaml", "Write", nil, 0)
	want := []TraversalEdge{
		{Source: "shop.yaml", Target: "paid", Kind: RelPublishes},
		{Source: "Post", Target: "paid", Kind: RelSubscribes},
		{Source: "Post", Target: "Write", Kind: RelCalls},
	}
	if !slices.Equal(p.Edges, want) {
		t.Errorf("edges %+v, want %+v", p.Edges, want)
	}
	for _, n := range p.Path {
		if n.ThroughTopic != (n.Name == "Post") {
			t.Errorf("%s: through_topic %v", n.Name, n.ThroughTopic)
		}
		if n.Name == "Post" && n.Kind != KindSymbol {
			t.Errorf("Post is described as a %s", n.Kind)
		}
	}
}

func TestTraverseForwardCrossesATopic(t *testing.T) {
	g := topicGraph()
	walk := func(from string) (names []string, edges map[TraversalEdge]int) {
		r := g.TraverseDispatching([]string{from}, "forward", nil, nil, 5, 100, nil)
		edges = map[TraversalEdge]int{}
		for _, n := range r.Nodes {
			names = append(names, n.Name)
			if through := n.Name == "Post" || n.Name == "ledger.yaml" || n.Name == "audit.yaml"; from == "shop.yaml" && n.ThroughTopic != through {
				t.Errorf("%s: through_topic %v", n.Name, n.ThroughTopic)
			}
		}
		for _, e := range r.Edges {
			edges[e]++
		}
		if r.Stats.NodesVisited != len(r.Nodes) {
			t.Errorf("%s: %d nodes visited, %d listed", from, r.Stats.NodesVisited, len(r.Nodes))
		}
		slices.Sort(names)
		return names, edges
	}
	names, edges := walk("shop.yaml")
	if want := []string{"Pay", "Post", "Write", "audit.yaml", "ledger.yaml", "paid", "shop.yaml"}; !slices.Equal(names, want) {
		t.Errorf("shop reaches %v, want %v", names, want)
	}
	for e, n := range edges {
		if n != 1 {
			t.Errorf("edge %+v recorded %d times", e, n)
		}
	}
	// audit.yaml is met past the topic and by the workflow's own edge: listed once, and
	// walked on from.
	names, _ = walk("flow.yaml")
	if want := []string{"AuditRead", "AuditWrite", "Post", "Write", "audit.yaml", "flow.yaml", "ledger.yaml", "paid"}; !slices.Equal(names, want) {
		t.Errorf("flow reaches %v, want %v", names, want)
	}
	// A subscriber cannot break its publisher: impact's forward half does not cross.
	for _, n := range g.ImpactSet("shop.yaml", 5, 100, true).Forward.Nodes {
		if n.Name == "Post" {
			t.Error("impact_analysis crossed the topic")
		}
	}
}
