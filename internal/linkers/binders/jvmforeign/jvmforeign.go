// Package jvmforeign binds a Java call on a type another JVM language declares to
// that declaration.
//
// Java calls a Scala `object` as a static class (`StringTools.asciiStringBytes(s)`)
// and a Kotlin class like any other, and each extractor sees only its own language.
// The Java extractor resolves the receiver type through the file's imports, finds
// it in a package of the repository that no Java file declares it in, and lists the
// method under every directory of that package (facts.PropJVMForeignCalls). This
// binder keeps a calls edge to the one candidate the store declares, in the caller's
// own repository. A candidate nothing declares, an inherited member or a library
// type in a package of the same name, binds nothing; two that both exist, a split
// package declaring the type twice, bind nothing either.
package jvmforeign

import (
	"context"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// Binder implements plugin.Binder.
type Binder struct{}

// New returns the binder.
func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return "jvm-foreign" }

// Stage is post-link: it resolves references within a repository.
func (b *Binder) Stage() plugin.BindStage { return plugin.StagePostLink }

type key struct{ repo, name string }

func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	all := store.FactsRef()
	wanted := map[key]bool{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		for _, c := range f.PropStrings(facts.PropJVMForeignCalls) {
			wanted[key{f.Repo, c}] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	declared := map[key]bool{}
	for i := range all {
		f := &all[i]
		if f.Kind == facts.KindSymbol {
			if k := (key{f.Repo, f.Name}); wanted[k] {
				declared[k] = true
			}
		}
	}
	if len(declared) == 0 {
		return nil
	}
	store.UpdateWhere(func(f *facts.Fact) {
		if f.Kind != facts.KindSymbol {
			return
		}
		cands := f.PropStrings(facts.PropJVMForeignCalls)
		if len(cands) == 0 {
			return
		}
		// Candidates for one call share a type and method and differ only by
		// directory; group them by what follows the directory.
		byCall := map[string][]string{}
		var order []string
		for _, c := range cands {
			if !declared[key{f.Repo, c}] {
				continue
			}
			tail := callTail(c)
			if _, seen := byCall[tail]; !seen {
				order = append(order, tail)
			}
			byCall[tail] = append(byCall[tail], c)
		}
		for _, tail := range order {
			hits := byCall[tail]
			if len(hits) != 1 || hits[0] == f.Name {
				continue
			}
			if !f.HasRelation(facts.RelCalls, hits[0]) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: hits[0]})
			}
		}
	})
	return nil
}

// callTail is a candidate past its directory: `Type.method` of `<dir>.Type.method`.
// The directory is the part before the first dot after the last slash.
func callTail(c string) string {
	start := 0
	for i := len(c) - 1; i >= 0; i-- {
		if c[i] == '/' {
			start = i + 1
			break
		}
	}
	for i := start; i < len(c); i++ {
		if c[i] == '.' {
			return c[i+1:]
		}
	}
	return c
}
