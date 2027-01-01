// Package topiccalls links the code that sends to or receives from a message topic to it.
//
// An extractor records a topic at each call site that names one, with the line and the
// direction. The relation belongs on the function around that line, which publishes or
// subscribes to the topic, so that a walk goes from the one to the other
// (facts/topicwalk.go). It is the same step for every language, so it is done here once.
package topiccalls

import (
	"context"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

type Binder struct{}

func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return "topic-calls" }

// Stage is before linking: it reads one repository's facts at a time.
func (b *Binder) Stage() plugin.BindStage { return plugin.StagePreLink }

type file struct{ repo, path string }

type call struct {
	topic, relation, symbol string
	line                    int
	owner                   facts.FactKey
	ownerLine, ownerSpan    int
}

func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	calls := map[file][]*call{}
	topics := map[string]bool{}
	for f := range store.OfKind(facts.KindStorage) {
		if f.PropString("storage_kind") != facts.StorageKindTopic || !facts.IsMessagingCodeSource(f.PropString(facts.PropSource)) {
			continue
		}
		c := &call{topic: f.Name, line: f.Line, symbol: f.PropString("code_symbol")}
		switch f.PropString(facts.PropMessagingOperation) {
		case facts.MessagingOperationPublish:
			c.relation = facts.RelPublishes
		case facts.MessagingOperationSubscribe:
			c.relation = facts.RelSubscribes
		default:
			continue
		}
		at := file{f.Repo, f.File}
		calls[at] = append(calls[at], c)
		topics[f.Name] = true
	}
	if len(calls) == 0 {
		return nil
	}

	// A node of the topic's name, a package say, is the same node in the graph, so a
	// relation to the topic would reach the package.
	taken := map[string]bool{}
	all := store.FactsRef()
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindStorage && topics[f.Name] {
			taken[f.Name] = true
		}
		if f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef {
			continue
		}
		for _, c := range calls[file{f.Repo, f.File}] {
			c.consider(f)
		}
	}
	links := map[owned][]facts.Relation{}
	for _, cs := range calls {
		for _, c := range cs {
			if c.owner != (facts.FactKey{}) && !taken[c.topic] {
				at := owned{c.owner, c.ownerLine}
				links[at] = append(links[at], facts.Relation{Kind: c.relation, Target: c.topic})
			}
		}
	}
	store.UpdateWhere(func(f *facts.Fact) {
		if f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef {
			return
		}
		for _, r := range links[owned{keyOf(f), f.Line}] {
			if !f.HasRelation(r.Kind, r.Target) {
				f.Relations = append(f.Relations, r)
			}
		}
	})
	return nil
}

type owned struct {
	key  facts.FactKey
	line int
}

func keyOf(f *facts.Fact) facts.FactKey {
	return facts.FactKey{Repo: f.Repo, Kind: f.Kind, Name: f.Name, File: f.File}
}

// Spans to rank the owners a line may have: the innermost function, then the variable or
// class the extractor named, then the file's own code.
const (
	namedSpan = 1 << 30
	fileSpan  = namedSpan + 1
)

// consider makes f the call's owner when it is a better one than the last.
func (c *call) consider(f *facts.Fact) {
	span := 0
	switch kind := f.PropString("symbol_kind"); {
	case f.Kind == facts.KindFileRef:
		span = fileSpan
	case (kind == facts.SymbolFunc || kind == facts.SymbolMethod) && f.Line <= c.line && c.line <= f.EndLine:
		span = f.EndLine - f.Line
	case f.Name == c.symbol:
		span = namedSpan
	default:
		return
	}
	if c.owner == (facts.FactKey{}) || span < c.ownerSpan {
		c.owner, c.ownerLine, c.ownerSpan = keyOf(f), f.Line, span
	}
}
