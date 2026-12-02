package diff

import (
	"encoding/json"

	"github.com/enola-labs/enola/internal/facts"
)

// factWithID is a fact as the delta writes it: the fact's own fields, then its id,
// the one facts.jsonl gives it. Without the id a reader of the delta could join a fact
// back to a snapshot only by repeating the identity rule itself.
type factWithID struct {
	facts.FactJSON
	ID string `json:"id"`
}

func withID(f facts.Fact) factWithID {
	return factWithID{FactJSON: f.JSONView(), ID: f.Identity()}
}

// FactList is the delta's list of added or removed facts. It is a []facts.Fact in
// every respect but its encoding, which adds each fact's id. A named slice rather than
// a MarshalJSON on SnapshotDiff, which could only shadow the lists and would move them
// to the end of the document.
type FactList []facts.Fact

// MarshalJSON writes the facts with their ids.
func (l FactList) MarshalJSON() ([]byte, error) {
	if l == nil {
		return []byte("null"), nil
	}
	out := make([]factWithID, len(l))
	for i, f := range l {
		out[i] = withID(f)
	}
	return json.Marshal(out)
}

// MarshalJSON writes both sides with their ids. The id is the same on both, since a
// changed fact is one paired by identity, and is written on each so either side reads
// alone.
func (c FactChange) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Before factWithID `json:"before"`
		After  factWithID `json:"after"`
	}{withID(c.Before), withID(c.After)})
}
