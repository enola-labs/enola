package facts

// A topic joins its two sides by name: the publisher and the subscriber both point at
// it, so following edges forward stops there. A walk that asks how one part reaches
// another goes on from the topic to whatever subscribes to it.
//
// It goes on only from a topic it published to, or started at. Reaching a topic
// because something subscribes to it says nothing about the topic's other subscribers.
// The two arrivals are therefore two states of the walk: the plain node id, where a
// walk ends as at any storage, and the id with pastTopic set, whose only way out is
// topicSubscribers.
//
// impact_analysis does not cross: a subscriber cannot break what publishes to it.

// pastTopic marks a walk state, never a node: ids are dense and far below it.
const pastTopic uint32 = 1 << 31

// nodeOf is the node a walk state stands at.
func nodeOf(state uint32) uint32 { return state &^ pastTopic }

// topicCrossing reports whether a walk under a relation filter goes on to subscribers,
// and the ID of the relation it crosses a topic after, noRel when nothing publishes.
func (g *Graph) topicCrossing(relSet map[uint16]struct{}) (publishes uint16, crosses bool) {
	subscribes, ok := g.relIDs[RelSubscribes]
	if !ok {
		return noRel, false
	}
	if relSet != nil {
		if _, ok := relSet[subscribes]; !ok {
			return noRel, false
		}
	}
	if id, ok := g.relIDs[RelPublishes]; ok {
		return id, true
	}
	return noRel, true
}

// topicSubscribers returns the walk states a walk goes on to from topic, in neighbour
// order. A node contract is one it ends at (pastTopic set): the contract calls every
// handler it declares, whatever the topic, and the handler this one reaches subscribes
// to it itself.
func (g *Graph) topicSubscribers(topic uint32) []uint32 {
	subscribes, ok := g.relIDs[RelSubscribes]
	if !ok {
		return nil
	}
	var out []uint32
	srcs, rels := g.adjOf(topic, true)
	for i, src := range srcs {
		if rels[i] != subscribes {
			continue
		}
		if g.isNodeContract(src) {
			src |= pastTopic
		}
		out = append(out, src)
	}
	return out
}

func (g *Graph) isNodeContract(id uint32) bool {
	for _, idx := range g.factIdxsOf(id) {
		if int(idx) < len(g.facts) && g.facts[idx].Kind == KindFileRef && g.facts[idx].PropString(PropContractName) != "" {
			return true
		}
	}
	return false
}
