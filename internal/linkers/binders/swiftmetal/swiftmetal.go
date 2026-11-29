// Package swiftmetal binds the name Swift code gives to Metal to the Metal function
// it names.
//
// A Metal function is loaded from a library by its name, so no call joins the two
// languages. The Swift extractor records the names a symbol hands to Metal
// (facts.PropMetalFunctions), and the C/C++ extractor the functions a library exposes:
// those with a stage, under their own name or the host names their instantiations are
// given. A name binds to the one function it names in the Swift symbol's own module,
// since a target's shaders make up its default library, and otherwise to the one in
// the repository. Several, or none, bind nothing.
//
// The edge is a names relation: Swift asks for the function and the GPU runs it, so
// it is a dependency and not a call.
package swiftmetal

import (
	"context"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/plugin"
)

// Binder implements plugin.Binder.
type Binder struct{}

// New returns the binder.
func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return "swift-metal" }

// Stage is post-link: it resolves references within a repository.
func (b *Binder) Stage() plugin.BindStage { return plugin.StagePostLink }

type key struct{ repo, name string }

// function is a Metal function a library exposes.
type function struct{ module, name string }

func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	dropSharedModules(store)
	exposed := map[key][]function{}
	users := false
	all := store.FactsRef()
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		users = users || f.PropAny(facts.PropMetalFunctions) != nil
		if f.PropString("language") != "metal" || f.PropString(facts.PropMetalStage) == "" {
			continue
		}
		for _, name := range append(f.PropStrings(facts.PropMetalHostNames), simpleName(f.Name)) {
			k := key{f.Repo, name}
			exposed[k] = append(exposed[k], function{module(f), f.Name})
		}
	}
	if !users || len(exposed) == 0 {
		return nil
	}
	store.UpdateWhere(func(f *facts.Fact) {
		if f.Kind != facts.KindSymbol {
			return
		}
		for _, name := range f.PropStrings(facts.PropMetalFunctions) {
			target := resolve(exposed[key{f.Repo, name}], module(f))
			if target == "" || f.HasRelation(facts.RelNames, target) {
				continue
			}
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelNames, Target: target})
			f.AddPropStrings(facts.PropCrossLanguage, target)
		}
	})
	return nil
}

// dropSharedModules removes the Metal module fact of a directory another language has
// a module for: the shaders of a target are in the target's module, and only the
// extractor of that language knows which directories its targets cover.
func dropSharedModules(store *facts.Store) {
	metal, other := map[key]bool{}, map[key]bool{}
	all := store.FactsRef()
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindModule {
			continue
		}
		if f.PropString("language") == "metal" {
			metal[key{f.Repo, f.Name}] = true
		} else {
			other[key{f.Repo, f.Name}] = true
		}
	}
	for k := range metal {
		if !other[k] {
			delete(metal, k)
		}
	}
	if len(metal) == 0 {
		return
	}
	store.RemoveWhere(func(f facts.Fact) bool {
		return f.Kind == facts.KindModule && f.PropString("language") == "metal" && metal[key{f.Repo, f.Name}]
	})
}

// resolve is the one function of a name in a module, or else in the repository.
func resolve(fns []function, mod string) string {
	var own, every []string
	for _, fn := range fns {
		if fn.module == mod && !slices.Contains(own, fn.name) {
			own = append(own, fn.name)
		}
		if !slices.Contains(every, fn.name) {
			every = append(every, fn.name)
		}
	}
	switch {
	case len(own) == 1:
		return own[0]
	case len(own) == 0 && len(every) == 1:
		return every[0]
	}
	return ""
}

// module is the module a symbol declares itself in.
func module(f *facts.Fact) string {
	for _, r := range f.Relations {
		if r.Kind == facts.RelDeclares {
			return r.Target
		}
	}
	return ""
}

// simpleName is a Metal function's own name: "Lib.ns::blur@A_metal" gives "blur".
func simpleName(name string) string {
	name, _, _ = strings.Cut(name, "@")
	if i := strings.LastIndex(name, "::"); i >= 0 {
		return name[i+2:]
	}
	return name[strings.LastIndexByte(name, '.')+1:]
}
