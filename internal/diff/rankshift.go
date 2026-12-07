package diff

import "github.com/enola-labs/enola/internal/facts"

// hotspotsExplainerName is an explainer whose findings rankJudge can judge. Named
// here rather than imported, as intentExplainerName is: diff reads findings, it does
// not depend on the passes that produce them.
const hotspotsExplainerName = "hotspots"

// deadCodeExplainerName and orphanClassProp are the dead-code explainer's Source and the
// prop its analyzer writes on every high-confidence orphan, spelled here for the same
// reason.
const (
	deadCodeExplainerName = "dead-code"
	orphanClassProp       = "orphan_class"
	orphanClassTestOnly   = "test-only"
)

// rankJudge tells a finding that entered or left a capped, ranked list because its own
// measure moved from one that did so only because others around it moved.
//
// The structural-cause test asks whether the change touched anything a finding cites,
// and a hotspot cites its neighbours: up to five callers and five callees. A refactor
// that moves code out of a large class touches most of what sits near it, so on a real
// one (a few hundred lines out of a 12,000-line component) two hotspots with exactly
// their old scores were reported as new and one as resolved: three functions tied at
// the cut of a top-20 list, reordered. A hotspot's score is its own architectural
// fan-in times fan-out and nothing else, so the exact question is whether those two
// numbers changed; if neither did, its place in the list moved for someone else.
//
// A dead-code finding is judged by its subject's own orphan mark (deadOnBothSides).
//
// The graphs are built only when a hotspot finding is to be judged.
type rankJudge struct {
	base, cur *facts.Snapshot
	bg, cg    *facts.Graph
}

// onlyReRanked reports a hotspot finding whose subject has the same fan-in and fan-out
// on both sides, or a dead-code finding whose subject was dead on both. A subject
// missing on either side was added or removed, which is a change of its own.
func (j *rankJudge) onlyReRanked(in facts.Insight) bool {
	if len(in.Evidence) == 0 || in.Evidence[0].Symbol == "" || j.base == nil || j.cur == nil {
		return false
	}
	switch in.Source {
	case hotspotsExplainerName:
		return j.sameDegree(in.Evidence[0].Symbol)
	case deadCodeExplainerName:
		return j.deadOnBothSides(in.Evidence[0].Symbol)
	}
	return false
}

// deadOnBothSides reports a dead-code subject the analyzer marked a high-confidence
// orphan in both snapshots, dead or test-only alike on both. The list is capped at 50 per
// repository, so when entries leave it, symbols that were already dead move up into the
// freed places, and a wide change has often touched them somewhere (an outgoing call
// removed, which cannot make anything dead). The structural-cause test filed those as
// regressions.
//
// The mark is the analyzer's own verdict, so this guesses nothing about what keeps a
// symbol alive: a handler kept alive by a route's prop, which no incoming edge shows,
// carries no mark while it is alive, and a symbol that became dead is unmarked in the
// baseline and keeps the structural-cause test. Only the high tier is marked; a medium or
// low finding keeps that test too.
func (j *rankJudge) deadOnBothSides(name string) bool {
	bc, ok := orphanClassOf(j.base.Facts, name)
	if !ok {
		return false
	}
	cc, ok := orphanClassOf(j.cur.Facts, name)
	if !ok {
		return false
	}
	return (bc == orphanClassTestOnly) == (cc == orphanClassTestOnly)
}

// orphanClassOf is the orphan class of the symbol named name. A name with no symbol, or
// one whose symbols disagree or include one unmarked (namesakes in several repositories),
// has none.
func orphanClassOf(ff []facts.Fact, name string) (string, bool) {
	class, found := "", false
	for i := range ff {
		if ff[i].Kind != facts.KindSymbol || ff[i].Name != name {
			continue
		}
		c, _ := ff[i].Props[orphanClassProp].(string)
		if c == "" || (found && c != class) {
			return "", false
		}
		class, found = c, true
	}
	return class, found
}

// sameDegree reports a hotspot subject with the same architectural fan-in and fan-out
// on both sides.
func (j *rankJudge) sameDegree(name string) bool {
	if j.bg == nil {
		j.bg, j.cg = facts.NewGraph(j.base.Facts), facts.NewGraph(j.cur.Facts)
	}
	bk, ok := symbolKey(j.bg, j.base.Facts, name)
	if !ok {
		return false
	}
	ck, ok := symbolKey(j.cg, j.cur.Facts, name)
	if !ok {
		return false
	}
	return j.bg.ArchitecturalFanIn(bk) == j.cg.ArchitecturalFanIn(ck) &&
		j.bg.ArchitecturalFanOut(bk) == j.cg.ArchitecturalFanOut(ck)
}

// symbolKey is the graph key of the symbol named name, as the explainer scored it.
func symbolKey(g *facts.Graph, ff []facts.Fact, name string) (string, bool) {
	for i := range ff {
		if ff[i].Kind == facts.KindSymbol && ff[i].Name == name {
			return g.KeyOf(&ff[i]), true
		}
	}
	return "", false
}
