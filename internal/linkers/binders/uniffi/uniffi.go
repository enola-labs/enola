// Package uniffi binds a Kotlin call to a function UniFFI generated from a Rust
// `#[uniffi::export]` function to that Rust function.
//
// UniFFI writes the Kotlin binding at build time, so the repository holds no Kotlin
// declaration of `uniffi.<crate>.readAudioMetadata`: the Kotlin extractor sees an
// import of a package nothing declares and records the call by its imported name
// (facts.PropUniFFICalls). The Rust extractor stamps each exported function with
// the name its binding gets (facts.PropUniFFIName). This binder adds the calls edge
// when exactly one Rust function in the caller's repository carries that name.
package uniffi

import (
	"context"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// Binder implements plugin.Binder.
type Binder struct{}

// New returns the binder.
func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return "uniffi" }

// Stage is post-link: it resolves references within a repository.
func (b *Binder) Stage() plugin.BindStage { return plugin.StagePostLink }

type key struct{ repo, name string }

func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	all := store.FactsRef()
	exports := map[key][]string{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if n := f.PropString(facts.PropUniFFIName); n != "" {
			k := key{f.Repo, n}
			exports[k] = append(exports[k], f.Name)
		}
	}
	if len(exports) == 0 {
		return nil
	}
	store.UpdateWhere(func(f *facts.Fact) {
		if f.Kind != facts.KindSymbol {
			return
		}
		for _, c := range f.PropStrings(facts.PropUniFFICalls) {
			targets := exports[key{f.Repo, c}]
			if len(targets) != 1 {
				continue // none, or two crates with one library name
			}
			t := targets[0]
			if !f.HasRelation(facts.RelCalls, t) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: t})
			}
			// Kotlin and Rust are different families: without it the graph drops the edge.
			f.AddPropStrings(facts.PropCrossLanguage, t)
		}
	})
	return nil
}
