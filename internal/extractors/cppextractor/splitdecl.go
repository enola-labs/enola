package cppextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// splitDeclarations joins a function's bodiless declaration to its definition when
// the two live in different directories: a header under include/ and its source
// under src/. Names carry their directory, so dedupeSymbols never sees them as one,
// and two facts of one name otherwise leave a call ambiguous between them or bound
// to the declaration, and the declaration a dead orphan.
//
// A declaration joins only when every definition of its scoped name lies in one
// other directory (two definitions are two candidates, and stay apart), when that
// directory's includes reach the declaring one (for a namespace- or
// class-qualified name, may reach it through an include the index cannot place;
// for any name, through an include the build configures per alternative: generic
// code's <asm/preempt.h> is each architecture's, and each architecture's prototype
// is of the generic definition, while arch/sh reads only its own), when a header
// defining it is read by a directory that reaches the declaring one (lib/crypto
// reads lib/crypto/arm64/aes.h and include/crypto/aes.h), or the declaring directory's includes reach the definition's (a prototype
// written beside its callers, an extern char *mono_type_full_name(MonoType *);
// in a source or architecture header no definition includes, of a function a
// source file defines: a header's inline definition the declaring directory
// reaches is another platform's, as pal.h's _InterlockedCompareExchange128 is to
// the intrinsic a Windows header declares), and when each
// declaration of the name has a definition of its signature there.
// Only definitions in a file production reads count (production, when set, says
// which): a test's own helper of a production header's name does not take the
// declaration over. Nor does a definition its own directory has a prototype of
// (prototyped, read before dedupeSymbols merged them): a header elsewhere declaring
// the same name is a copy of that one (a vendored duplicate), not its declaration.
//
// The joined function is the definition, at its place. Calls resolve with the
// definition's name, as they did before, and the declaration's name is an alias of
// it. A class member then takes the declaration's name and module (finish): its
// class gives it that name, and what finds a class's members finds them by it.
type splitDeclarations struct {
	// aliases maps a joined declaration's name to its definition's.
	aliases map[string]string
	// declaredIn maps a definition's name to the directories that declared it, so
	// a caller that includes only the header still sees the definition.
	declaredIn map[string][]string
	// members maps a joined member definition's name to its declaration's, and
	// memberDirs to the declaration's directory.
	members, memberDirs map[string]string
}

func joinSplitDeclarations(in []facts.Fact, prototyped map[string]bool, types typeIndex, visibility *includeVisibility, isMacro func(string) bool, production func(file string) bool) ([]facts.Fact, splitDeclarations) {
	joined := splitDeclarations{aliases: map[string]string{}, declaredIn: map[string][]string{},
		members: map[string]string{}, memberDirs: map[string]string{}}
	eligible := func(f *facts.Fact) bool {
		return cppCallable(*f) && !cppInternalName(f.Name) &&
			(f.PropString("symbol_kind") != facts.SymbolFunc || !f.PropBool("static"))
	}
	defDirs := map[string]map[string]bool{} // scoped name -> directories defining it
	defs := map[string][]int{}              // definition name -> fact indices
	decls := map[string][]int{}             // declaration name -> fact indices
	declDirs := map[string]int{}            // scoped name -> directories declaring it
	var declOrder []string
	for i := range in {
		f := &in[i]
		if !eligible(f) {
			continue
		}
		dir, scoped, ok := cutFactDir(f.Name)
		if !ok || dir != factpath.Dir(f.File) {
			continue
		}
		if f.PropBool("has_body") {
			if production != nil && !production(f.File) {
				continue
			}
			if defDirs[scoped] == nil {
				defDirs[scoped] = map[string]bool{}
			}
			defDirs[scoped][dir] = true
			defs[f.Name] = append(defs[f.Name], i)
			continue
		}
		if decls[f.Name] == nil {
			declOrder = append(declOrder, f.Name)
			declDirs[scoped]++
		}
		decls[f.Name] = append(decls[f.Name], i)
	}
	drop := map[int]bool{}
	for _, name := range declOrder {
		declDir, scoped, _ := cutFactDir(name)
		if len(defDirs[scoped]) != 1 || defDirs[scoped][declDir] {
			continue
		}
		var defDir string
		for d := range defDirs[scoped] {
			defDir = d
		}
		if prototyped[defDir+"."+scoped] {
			continue // its own directory declares it: this header is another copy's
		}
		qualified := strings.Contains(scoped, "::")
		target := defDir + "." + scoped
		if !visibility.reaches(defDir, declDir) && (!qualified || !visibility.mayReach(defDir, declDir)) && !visibility.alternativesReach(defDir, declDir) &&
			!slices.ContainsFunc(defs[target], func(i int) bool {
				return cfamily.IsHeader(in[i].File) && visibility.includersReach(in[i].File, declDir)
			}) &&
			(!visibility.reaches(declDir, defDir) || slices.ContainsFunc(defs[target], func(i int) bool { return cfamily.IsHeader(in[i].File) })) {
			continue
		}
		into := map[int]int{}
		for _, di := range decls[name] {
			j := matchingDefinition(in, in[di], defs[target], isMacro)
			if j < 0 {
				into = nil
				break
			}
			into[di] = j
		}
		if into == nil {
			continue
		}
		withoutDeclares := func(f facts.Fact) facts.Fact {
			f.Relations = slices.DeleteFunc(slices.Clone(f.Relations), func(r facts.Relation) bool {
				return r.Kind == facts.RelDeclares
			})
			return f
		}
		if scope, _, ok := cutLast(scoped, "::"); ok && slices.Contains(types.dirs[templateBase(scope)], declDir) {
			// The definition's name stands for the member only when the header alone
			// declares it and every definition of the name joins.
			if declDirs[scoped] > 1 || len(into) != len(defs[target]) || !distinct(into) {
				continue
			}
			joined.members[target] = name
			joined.memberDirs[target] = declDir
		}
		for _, di := range decls[name] {
			// The definition's own directory declares it; the header's does not too.
			mergeSymbol(&in[into[di]], withoutDeclares(in[di]))
			drop[di] = true
		}
		joined.aliases[name] = target
		joined.declaredIn[target] = append(joined.declaredIn[target], declDir)
	}
	if len(drop) == 0 {
		return in, joined
	}
	out := in[:0]
	for i := range in {
		if !drop[i] {
			out = append(out, in[i])
		}
	}
	return out, joined
}

// bodilessCallables names every function a bodiless declaration declares.
func bodilessCallables(in []facts.Fact) map[string]bool {
	out := map[string]bool{}
	for i := range in {
		if cppCallable(in[i]) && !in[i].PropBool("has_body") {
			out[in[i].Name] = true
		}
	}
	return out
}

// distinct reports whether no two declarations joined one definition.
func distinct(into map[int]int) bool {
	seen := map[int]bool{}
	for _, j := range into {
		if seen[j] {
			return false
		}
		seen[j] = true
	}
	return true
}

// matchingDefinition is the definition among candidates of decl's signature: the
// one spelled the same, else the one compatible definition. -1 when there is none.
func matchingDefinition(in []facts.Fact, decl facts.Fact, candidates []int, isMacro func(string) bool) int {
	sig := decl.PropString("signature")
	compatible := -1
	for _, j := range candidates {
		other := in[j].PropString("signature")
		if other == sig {
			return j
		}
		if cppSignaturesCompatible(sig, other, isMacro) {
			if compatible >= 0 {
				return -1
			}
			compatible = j
		}
	}
	return compatible
}

// finish names each joined member as its declaration did, in its declaration's
// module, and points every edge and loop call naming a joined function by a name
// it no longer bears at the one it does. all are the facts the join was over;
// others (test references) take only the edges.
func (joined splitDeclarations) finish(all, others []facts.Fact) {
	if len(joined.aliases) == 0 {
		return
	}
	final := map[string]string{}
	for decl, def := range joined.aliases {
		final[decl] = def
		if name, ok := joined.members[def]; ok {
			final[decl], final[def] = name, name
		}
	}
	for i := range all {
		name, ok := joined.members[all[i].Name]
		if !ok || all[i].Kind != facts.KindSymbol {
			continue
		}
		module := joined.memberDirs[all[i].Name]
		all[i].Name = name
		for j := range all[i].Relations {
			if all[i].Relations[j].Kind == facts.RelDeclares {
				all[i].Relations[j].Target = module
			}
		}
	}
	for _, fs := range [2][]facts.Fact{all, others} {
		for i := range fs {
			renameTargets(&fs[i], final)
		}
	}
}

func renameTargets(f *facts.Fact, final map[string]string) {
	delete(final, "")
	renameLoopCalls(f, func(c string) string {
		if to := final[c]; to != c {
			return to
		}
		return ""
	})
	rels := f.Relations
	changed := false
	for j := range rels {
		if to, ok := final[rels[j].Target]; ok && to != rels[j].Target {
			rels[j].Target = to
			changed = true
		}
	}
	if !changed {
		return
	}
	kept := rels[:0]
	for _, r := range rels {
		if !containsRelation(kept, r) {
			kept = append(kept, r)
		}
	}
	f.Relations = kept
}

// withAliases lets resolution find a joined declaration by the name it had: it is
// known, callable as its definition is, and found by its qualified suffixes in its
// own directory. The short and repository-wide indices name the definition only.
func (fn functionNames) withAliases(joined splitDeclarations) functionNames {
	fn.aliases = joined.aliases
	for alias, to := range joined.aliases {
		dir, qualified, _ := cutFactDir(alias)
		for candidate := qualified; strings.Contains(candidate, "::"); {
			if candidate != qualified {
				indexUniqueName(fn.scoped, dir+"."+candidate, to)
			}
			candidate = candidate[strings.Index(candidate, "::")+2:]
		}
	}
	return fn
}
