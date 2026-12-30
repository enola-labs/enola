// Package inheritedcalls points a call at the member a type inherits.
//
// An extractor spells a call by the receiver's type as the file shows it, so
// `c.run()` on a Concrete is a call to `Concrete.run`. When run is declared on a
// base class, often in another file, no symbol has that name: the edge dangles,
// impact on Base.run misses the caller, Base.run reads as unused, and a flow stops.
// Only the assembled facts hold the class tree, so this is a binder.
//
// A calls target `T.m` that names no symbol, where T is a type of the caller's
// repository and an ancestor of T declares m, is rewritten to the nearest such
// declaration, a method first and else, in TypeScript, a field holding a function. The spelling it replaced is recorded on the caller under
// PropInheritedCalls, because the type a call went through is the type a self-call
// inside the inherited member dispatches on, and the edge no longer says it.
//
// A target that names a symbol is never touched, so a second run is a no-op.
//
// The binder also resolves the calls an extractor could not, on the object a method
// runs on: PropMemberCalls lists them (`common` for self.common(), `helper.work` for
// self.helper.work()), because what they name is declared in another file, on a base
// class. Each is looked up from the method's type through its ancestors, an
// attribute's type read from PropFieldTypes on the type or ancestor declaring it,
// and becomes a calls relation only when it lands on a symbol. PropMemberNames lists
// the members read without a call (`handler` for `return self.handler`), looked up
// the same way from the method's type, and each becomes a names relation when it
// lands on a method. The props are working data and are removed once read. A resolved
// member call also replaces its written text in the in-loop lists, as an extractor
// does for a receiver it types itself, so the performance analyzer reads the callee,
// and so does a call through a type that inherits the member. PropSuperCalls lists
// the members a method calls through super(), each resolved in the method's type's
// method resolution order, after the type itself (see superEdges).
//
// A call whose search leaves the repository at a base imported from another one is
// listed on the caller (facts.PropOutsideMembers) for the python-imports binder.
package inheritedcalls

import (
	"context"
	"log"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/hierarchy"
	"github.com/enola-labs/enola/pkg/plugin"
)

type Binder struct{}

func New() *Binder { return &Binder{} }

func (b *Binder) Name() string { return "inherited-calls" }

func (b *Binder) Stage() plugin.BindStage { return plugin.StagePostLink }

func (b *Binder) Bind(_ context.Context, store *facts.Store) error {
	ix := hierarchy.Build(store.FactsRef())

	// Decided before anything is written: a lookup takes the store's read lock,
	// which UpdateWhere holds for writing. A rewrite depends only on the repository
	// and the target, never on the caller.
	type key = [2]string
	rewrite := map[key]string{}
	decided := map[key]bool{}
	dangling := map[key]bool{}
	inherited := map[key]string{}
	out := newOutside(store.FactsRef(), ix)
	for _, f := range store.FactsRef() {
		if f.Kind != facts.KindSymbol && out == nil {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind != facts.RelCalls {
				continue
			}
			k := key{f.Repo, r.Target}
			if decided[k] {
				// Only a symbol's call is rewritten. A test's is read for out alone.
				if d := inherited[k]; d != "" && f.Kind == facts.KindSymbol {
					rewrite[k] = d
				}
				continue
			}
			decided[k] = true
			owner, member := hierarchy.SplitMember(r.Target)
			if owner == "" || !ix.IsType(f.Repo, owner) || namesSymbol(store, f.Repo, r.Target) {
				continue
			}
			decl, ok := ix.Lookup(f.Repo, owner, member)
			if !ok {
				decl, ok = ix.LookupField(f.Repo, owner, member)
			}
			if ok && decl != r.Target {
				inherited[k] = decl
				if f.Kind == facts.KindSymbol {
					rewrite[k] = decl
				}
			}
			dangling[k] = !ok
		}
	}
	members, written := memberEdges(store.FactsRef(), ix)
	named := memberNames(store.FactsRef(), ix)
	supers := superEdges(store.FactsRef(), ix, out)
	if out != nil {
		out.collect(store.FactsRef(), dangling)
	}
	if len(rewrite) == 0 && len(members) == 0 && len(named) == 0 && len(supers) == 0 && (out == nil || len(out.entries) == 0) && !hasWorkingProps(store.FactsRef()) {
		return nil
	}

	rewritten, callers, added := 0, 0, 0
	store.UpdateWhere(func(f *facts.Fact) {
		out.write(f)
		if f.Kind != facts.KindSymbol {
			return
		}
		f.DelProp(facts.PropMemberCalls)
		f.DelProp(facts.PropMemberNames)
		f.DelProp(facts.PropSuperCalls)
		f.DelProp(facts.PropBaseOrder)
		f.DelProp(facts.PropFieldTypes)
		for _, t := range named[key{f.Repo, f.Name}] {
			if !f.HasRelation(facts.RelNames, t) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelNames, Target: t})
				added++
			}
		}
		for _, t := range append(members[key{f.Repo, f.Name}], supers[key{f.Repo, f.Name}]...) {
			if !f.HasRelation(facts.RelCalls, t) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: t})
				added++
			}
		}
		renameInLoop(f, inLoopRenames(f, written[key{f.Repo, f.Name}], rewrite))
		var via []string
		kept := f.Relations[:0:0]
		changed := false
		for _, r := range f.Relations {
			decl, ok := rewrite[key{f.Repo, r.Target}]
			if r.Kind != facts.RelCalls || !ok {
				kept = append(kept, r)
				continue
			}
			changed = true
			via = append(via, r.Target)
			rewritten++
			if f.HasRelation(facts.RelCalls, decl) || containsCall(kept, decl) {
				continue // the caller already calls the declaration
			}
			kept = append(kept, facts.Relation{Kind: facts.RelCalls, Target: decl})
		}
		if !changed {
			return
		}
		f.Relations = kept
		f.AddInheritedCalls(via...)
		callers++
	})
	log.Printf("[inherited-calls] %d call(s) from %d caller(s) resolved to an inherited member; %d call(s) on self or an attribute resolved", rewritten, callers, added)
	return nil
}

// inLoopProps are the lists of calls made in a loop, which name a call as written
// until something resolves it. calls_on_loop_element is among them: the analyzer
// matches it against the in-loop callee to tell a callee that walks the element it
// was handed from a nested loop, so the two lists must name the callee alike.
var inLoopProps = []string{"calls_in_loop", "calls_in_scaling_loop", "calls_on_loop_element"}

// renameInLoop replaces resolved member calls' written text in the in-loop lists. It
// replaces in place, so a list's parallel depths stay aligned.
func renameInLoop(f *facts.Fact, to map[string]string) {
	if len(to) == 0 {
		return
	}
	for _, key := range inLoopProps {
		list := f.PropStrings(key)
		changed := false
		for i, c := range list {
			if d, ok := to[c]; ok {
				list[i] = d
				changed = true
			}
		}
		if changed {
			f.SetProp(key, list)
		}
	}
}

// inLoopRenames is what renameInLoop replaces in f's in-loop lists: the member calls
// resolved on f, and every call through a type whose member it inherits, which the
// rewrite map holds per repository and written target.
func inLoopRenames(f *facts.Fact, written map[string]string, rewrite map[[2]string]string) map[string]string {
	var out map[string]string
	for _, key := range inLoopProps {
		for _, c := range f.PropStrings(key) {
			d, ok := rewrite[[2]string{f.Repo, c}]
			if !ok {
				continue
			}
			if out == nil {
				out = make(map[string]string, len(written)+1)
				for k, v := range written {
					out[k] = v
				}
			}
			out[c] = d
		}
	}
	if out == nil {
		return written
	}
	return out
}

// memberEdges resolves every PropMemberCalls entry to the declaration it reaches,
// per calling symbol, and gives each resolved entry's written text.
func memberEdges(fs []facts.Fact, ix *hierarchy.Index) (map[[2]string][]string, map[[2]string]map[string]string) {
	fields := map[[2]string]map[string]string{}
	for _, f := range fs {
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch m := f.PropAny(facts.PropFieldTypes).(type) {
		case map[string]string:
			fields[[2]string{f.Repo, f.Name}] = m
		case map[string]any:
			out := make(map[string]string, len(m))
			for k, v := range m {
				if s, ok := v.(string); ok {
					out[k] = s
				}
			}
			fields[[2]string{f.Repo, f.Name}] = out
		}
	}
	out := map[[2]string][]string{}
	written := map[[2]string]map[string]string{}
	for _, f := range fs {
		calls := f.PropStrings(facts.PropMemberCalls)
		if f.Kind != facts.KindSymbol || len(calls) == 0 {
			continue
		}
		owner, _ := hierarchy.SplitMember(f.Name)
		if owner == "" || !ix.IsType(f.Repo, owner) {
			continue
		}
		for _, c := range calls {
			typ, method := owner, c
			if attr, m, ok := strings.Cut(c, "."); ok {
				if strings.Contains(m, ".") {
					continue
				}
				typ, method = fieldType(ix, fields, f.Repo, owner, attr), m
			}
			if typ == "" {
				continue
			}
			decl, ok := ix.Lookup(f.Repo, typ, method)
			if !ok || decl == f.Name {
				continue
			}
			k := [2]string{f.Repo, f.Name}
			if !slices.Contains(out[k], decl) {
				out[k] = append(out[k], decl)
			}
			if written[k] == nil {
				written[k] = map[string]string{}
			}
			written[k][c] = decl
		}
	}
	return out, written
}

// memberNames resolves every PropMemberNames entry to the method it reaches from the
// reading method's type, per reading symbol.
func memberNames(fs []facts.Fact, ix *hierarchy.Index) map[[2]string][]string {
	out := map[[2]string][]string{}
	for _, f := range fs {
		reads := f.PropStrings(facts.PropMemberNames)
		if f.Kind != facts.KindSymbol || len(reads) == 0 {
			continue
		}
		owner, _ := hierarchy.SplitMember(f.Name)
		if owner == "" || !ix.IsType(f.Repo, owner) {
			continue
		}
		for _, m := range reads {
			decl, ok := ix.Lookup(f.Repo, owner, m)
			if !ok || decl == f.Name {
				continue
			}
			k := [2]string{f.Repo, f.Name}
			if !slices.Contains(out[k], decl) {
				out[k] = append(out[k], decl)
			}
		}
	}
	return out
}

// fieldType is the repository type an attribute of a type holds: as declared on the
// type, else on the nearest ancestor declaring it.
func fieldType(ix *hierarchy.Index, fields map[[2]string]map[string]string, repo, typ, attr string) string {
	for _, t := range append([]string{typ}, ix.Ancestors(repo, typ)...) {
		if raw := fields[[2]string{repo, t}][attr]; raw != "" {
			return ix.ResolveType(repo, t, raw)
		}
	}
	return ""
}

func hasWorkingProps(fs []facts.Fact) bool {
	for _, f := range fs {
		if _, ok := f.Prop(facts.PropMemberCalls); ok {
			return true
		}
		if _, ok := f.Prop(facts.PropMemberNames); ok {
			return true
		}
		if _, ok := f.Prop(facts.PropSuperCalls); ok {
			return true
		}
		if _, ok := f.Prop(facts.PropBaseOrder); ok {
			return true
		}
		if _, ok := f.Prop(facts.PropFieldTypes); ok {
			return true
		}
	}
	return false
}

func namesSymbol(store *facts.Store, repo, name string) bool {
	for _, f := range store.LookupByExactName(name) {
		if f.Kind == facts.KindSymbol && f.Repo == repo {
			return true
		}
	}
	return false
}

func containsCall(rels []facts.Relation, target string) bool {
	for _, r := range rels {
		if r.Kind == facts.RelCalls && r.Target == target {
			return true
		}
	}
	return false
}
