package inheritedcalls

import (
	"slices"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/hierarchy"
)

// opaqueBases are bases outside the repository that declare no member a subclass
// reaches through super(), so the search goes on past them. Any other outside base
// ends it: it may declare the member itself.
var opaqueBases = map[string]bool{
	"object": true, "Generic": true, "typing.Generic": true, "Protocol": true,
	"typing.Protocol": true, "ABC": true, "abc.ABC": true,
}

// superEdges resolves every PropSuperCalls entry to the member it reaches, per
// calling symbol: the first type after the method's own in its C3 method resolution
// order that declares it. A base outside the repository ends the search with no edge,
// and so does a hierarchy C3 cannot order.
func superEdges(fs []facts.Fact, ix *hierarchy.Index, outside *outside) map[[2]string][]string {
	var callers []int
	for i := range fs {
		if fs[i].Kind == facts.KindSymbol && len(fs[i].PropStrings(facts.PropSuperCalls)) > 0 {
			callers = append(callers, i)
		}
	}
	if len(callers) == 0 {
		return nil
	}
	m := newMRO(fs, ix)
	out := map[[2]string][]string{}
	for _, i := range callers {
		f := &fs[i]
		owner, _ := hierarchy.SplitMember(f.Name)
		if owner == "" || !ix.IsType(f.Repo, owner) {
			continue
		}
		order := m.of(f.Repo, owner)
		if len(order) == 0 {
			continue
		}
		for _, member := range f.PropStrings(facts.PropSuperCalls) {
			for _, t := range order[1:] {
				if t.external {
					if outside != nil {
						outside.super(f, owner, member, t.name)
					}
					break
				}
				if decl, ok := ix.Declares(f.Repo, t.name, member); ok {
					k := [2]string{f.Repo, f.Name}
					if decl != f.Name && !slices.Contains(out[k], decl) {
						out[k] = append(out[k], decl)
					}
					break
				}
			}
		}
	}
	return out
}

// mroNode is a type in a method resolution order: one of the repository's, or a base
// spelling no type of the repository answers to.
type mroNode struct {
	name     string
	external bool
}

type mro struct {
	ix    *hierarchy.Index
	bases map[[2]string][]mroNode // declared bases, in order
	memo  map[[2]string][]mroNode
	busy  map[[2]string]bool
}

func newMRO(fs []facts.Fact, ix *hierarchy.Index) *mro {
	m := &mro{ix: ix, bases: map[[2]string][]mroNode{}, memo: map[[2]string][]mroNode{}, busy: map[[2]string]bool{}}
	for i := range fs {
		f := &fs[i]
		if f.Kind != facts.KindSymbol || !ix.IsType(f.Repo, f.Name) {
			continue
		}
		k := [2]string{f.Repo, f.Name}
		if _, done := m.bases[k]; done {
			continue
		}
		// The declared order when the type has several bases (relations are
		// sorted); one base is its only implements relation.
		raws := f.PropStrings(facts.PropBaseOrder)
		if len(raws) == 0 {
			for _, r := range f.Relations {
				if r.Kind == facts.RelImplements {
					raws = append(raws, r.Target)
				}
			}
		}
		// A base is the repository's type only when the extractor named it exactly:
		// a bare spelling it could not resolve is an import from outside more often
		// than a namesake of a type here, and a guess would run the search past it.
		var bases []mroNode
		for _, raw := range raws {
			switch {
			case raw == f.Name:
			case ix.IsType(f.Repo, raw):
				bases = append(bases, mroNode{name: raw})
			case !opaqueBases[raw]:
				bases = append(bases, mroNode{name: raw, external: true})
			}
		}
		m.bases[k] = bases
	}
	return m
}

// of is the C3 linearization of a type, the type first; nil when it has none.
func (m *mro) of(repo, typ string) []mroNode {
	k := [2]string{repo, typ}
	if l, ok := m.memo[k]; ok {
		return l
	}
	if m.busy[k] {
		return nil // a cycle
	}
	m.busy[k] = true
	defer delete(m.busy, k)
	bases := m.bases[k]
	seqs := make([][]mroNode, 0, len(bases)+1)
	for _, b := range bases {
		if b.external {
			seqs = append(seqs, []mroNode{b})
			continue
		}
		l := m.of(repo, b.name)
		if l == nil {
			m.memo[k] = nil
			return nil
		}
		seqs = append(seqs, l)
	}
	seqs = append(seqs, bases)
	l := c3Merge([]mroNode{{name: typ}}, seqs)
	m.memo[k] = l
	return l
}

// c3Merge appends the C3 merge of seqs to out, or returns nil when they admit no
// consistent order.
func c3Merge(out []mroNode, seqs [][]mroNode) []mroNode {
	seqs = slices.Clone(seqs)
	for {
		live := seqs[:0]
		for _, s := range seqs {
			if len(s) > 0 {
				live = append(live, s)
			}
		}
		seqs = live
		if len(seqs) == 0 {
			return out
		}
		var head *mroNode
		for _, s := range seqs {
			cand := s[0]
			inTail := false
			for _, t := range seqs {
				if slices.Contains(t[1:], cand) {
					inTail = true
					break
				}
			}
			if !inTail {
				head = &cand
				break
			}
		}
		if head == nil {
			return nil
		}
		out = append(out, *head)
		for i, s := range seqs {
			if s[0] == *head {
				seqs[i] = s[1:]
			}
		}
	}
}
