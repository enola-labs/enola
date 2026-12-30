// Package pythonimports links Python code to the functions and classes it imports from
// another loaded repository.
//
// The extractor sees one repository, so a call to an imported function of another is a
// library call to it and gets no edge. It lists those references on the caller
// (facts.PropOutsideRefs), and this binder adds the relation of each one that a loaded
// repository declares. The target is the dotted path as the caller imports it
// (`moneylib.amounts.round_up`), which is unique, and the import-aliases binder says which
// fact it means, as it does for Go and TypeScript.
//
// The list stays on the caller. A repository may be added to a snapshot, or read again,
// after the caller was linked, and the links are then worked out from it anew.
package pythonimports

import (
	"context"
	"log"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// Name is the binder's name, for a binder that has to run after it.
const Name = "python-imports"

// Binder implements plugin.Binder.
type Binder struct{}

// New returns the binder.
func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return Name }

// Stage is pre-link, so everything that reads class trees and calls sees the links.
func (b *Binder) Stage() plugin.BindStage { return plugin.StagePreLink }

// ref is one entry of facts.PropOutsideRefs.
type ref struct{ kind, target, written string }

func parseRef(s string) ref {
	kind, rest, _ := strings.Cut(s, " ")
	target, written, _ := strings.Cut(rest, " ")
	return ref{kind: kind, target: target, written: written}
}

// eachEntry calls fn for each string of a list prop, without the copy PropStrings makes
// of a list read back from JSON: these passes run over every fact each time a graph loads.
func eachEntry(f *facts.Fact, key string, fn func(string)) {
	switch p := f.PropAny(key).(type) {
	case []string:
		for _, s := range p {
			fn(s)
		}
	case []any:
		for _, e := range p {
			if s, ok := e.(string); ok {
				fn(s)
			}
		}
	}
}

// memberRef is one entry of facts.PropOutsideMembers.
type memberRef struct {
	super           bool
	member, written string
	bases           []string
}

func parseMemberRef(s string) memberRef {
	parts := strings.Split(s, " ")
	if len(parts) < 4 {
		return memberRef{}
	}
	m := memberRef{super: parts[0] == "super", member: parts[1], bases: parts[3:]}
	if parts[2] != "-" {
		m.written = parts[2]
	}
	return m
}

// Inherited links the calls to members a class inherits from another repository. Its
// entries come from the inherited-calls binder, which runs after linking.
type Inherited struct{}

// NewInherited returns the binder.
func NewInherited() *Inherited { return &Inherited{} }

func (b *Inherited) Name() string { return "python-inherited" }

func (b *Inherited) Stage() plugin.BindStage { return plugin.StagePostLink }

func (b *Inherited) RunsAfter() []string { return []string{"inherited-calls"} }

func (b *Inherited) Bind(_ context.Context, store *facts.Store) error {
	x := NewIndex(store)
	type key struct{ repo, entry string }
	found := map[key]string{}
	if x != nil {
		for _, f := range store.FactsRef() {
			for _, s := range f.PropStrings(facts.PropOutsideMembers) {
				if _, done := found[key{f.Repo, s}]; !done {
					found[key{f.Repo, s}], _ = x.inherited(f.Repo, parseMemberRef(s))
				}
			}
		}
	}
	links := 0
	store.UpdateWhere(func(f *facts.Fact) {
		entries := f.PropStrings(facts.PropOutsideMembers)
		if len(entries) == 0 {
			return
		}
		// Drop what an earlier run added, except what the code also calls by its path.
		called := map[string]bool{}
		for _, s := range f.PropStrings(facts.PropOutsideRefs) {
			if r := parseRef(s); r.kind == facts.RelCalls {
				called[r.target] = true
			}
		}
		for _, s := range entries {
			for m, i := parseMemberRef(s), 0; i < len(m.bases); i++ {
				if path := m.bases[i] + "." + m.member; !called[path] {
					removeRelation(f, facts.RelCalls, path)
				}
			}
		}
		for _, s := range entries {
			m, path := parseMemberRef(s), found[key{f.Repo, s}]
			switch {
			case path != "":
				removeRelation(f, facts.RelCalls, m.written)
				addRelation(f, facts.RelCalls, path)
				links++
			case m.written != "":
				addRelation(f, facts.RelCalls, m.written)
			}
		}
	})
	if links > 0 {
		log.Printf("[binder:python-inherited] %d call(s) resolved to a member another repository declares", links)
	}
	return nil
}

func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	x := NewIndex(store)
	// Decided before anything is written: a lookup takes the store's read lock, which
	// UpdateWhere holds for writing.
	type key struct{ repo, target string }
	found := map[key]Target{}
	if x != nil {
		for _, f := range store.FactsRef() {
			for _, s := range f.PropStrings(facts.PropOutsideRefs) {
				r := parseRef(s)
				k := key{f.Repo, r.target}
				if _, done := found[k]; !done {
					found[k], _ = x.Resolve(f.Repo, r.target)
				}
			}
		}
	}
	links := 0
	store.UpdateWhere(func(f *facts.Fact) {
		for _, s := range f.PropStrings(facts.PropOutsideRefs) {
			r := parseRef(s)
			t := found[key{f.Repo, r.target}]
			kind := r.kind
			if t.Member {
				kind = facts.RelNames
			}
			// Drop what an earlier run added, whichever kind it had then.
			for _, old := range [...]string{r.kind, facts.RelNames} {
				removeRelation(f, old, r.target)
			}
			if t.Key.Name == "" {
				if r.written != "" {
					addRelation(f, r.kind, r.written)
				}
				continue
			}
			if r.written != "" {
				removeRelation(f, r.kind, r.written)
			}
			addRelation(f, kind, r.target)
			links++
		}
	})
	if links > 0 {
		log.Printf("[binder:python-imports] %d reference(s) resolved to another repository", links)
	}
	return nil
}

func addRelation(f *facts.Fact, kind, target string) {
	if !f.HasRelation(kind, target) {
		f.Relations = append(f.Relations, facts.Relation{Kind: kind, Target: target})
	}
}

func removeRelation(f *facts.Fact, kind, target string) {
	if !f.HasRelation(kind, target) {
		return
	}
	kept := make([]facts.Relation, 0, len(f.Relations))
	for _, r := range f.Relations {
		if r.Kind != kind || r.Target != target {
			kept = append(kept, r)
		}
	}
	f.Relations = kept
}

// Aliases adds an alias for each relation target the binder wrote, and returns how many.
func Aliases(store *facts.Store, aliases map[string]facts.FactKey) int {
	x := NewIndex(store)
	if x == nil {
		return 0
	}
	n := 0
	add := func(repo, target string) {
		if _, done := aliases[target]; done || len(store.LookupByExactName(target)) > 0 {
			return
		}
		if t, ok := x.Resolve(repo, target); ok {
			aliases[target] = t.Key
			n++
		}
	}
	// Most entries name a library no loaded repository declares, and most repeat, so each
	// is looked at once per repository and only when its package is loaded.
	type key struct{ repo, entry string }
	seen := map[key]bool{}
	first := func(repo, entry string) bool {
		k := key{repo, entry}
		if seen[k] {
			return false
		}
		seen[k] = true
		return true
	}
	all := store.FactsRef()
	for i := range all {
		f := &all[i]
		eachEntry(f, facts.PropOutsideRefs, func(s string) {
			if t := parseRef(s).target; x.loaded(t) && first(f.Repo, t) {
				add(f.Repo, t)
			}
		})
		eachEntry(f, facts.PropOutsideMembers, func(s string) {
			if !x.anyBaseLoaded(s) || !first(f.Repo, s) {
				return
			}
			if path, ok := x.inherited(f.Repo, parseMemberRef(s)); ok {
				add(f.Repo, path)
			}
		})
	}
	return n
}
