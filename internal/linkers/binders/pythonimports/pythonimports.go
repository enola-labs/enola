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
	parts := strings.SplitN(s, " ", 3)
	r := ref{kind: parts[0]}
	if len(parts) > 1 {
		r.target = parts[1]
	}
	if len(parts) > 2 {
		r.written = parts[2]
	}
	return r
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
	for _, f := range store.FactsRef() {
		for _, s := range f.PropStrings(facts.PropOutsideRefs) {
			r := parseRef(s)
			if _, done := aliases[r.target]; done || len(store.LookupByExactName(r.target)) > 0 {
				continue
			}
			if t, ok := x.Resolve(f.Repo, r.target); ok {
				aliases[r.target] = t.Key
				n++
			}
		}
	}
	return n
}
