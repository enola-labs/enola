package cppextractor

import (
	"context"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/extractors/spmmanifest"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// Metal Shading Language is C++ with address-space qualifiers, function-stage
// keywords and attributes, so the C++ grammar reads it once those are blanked out
// (maskMetal). It is a pass of its own: a shader calls no C++ function that is not in
// a header both include, and no C++ code calls a shader, so resolving the two
// together could only bind a call across that line or make a name ambiguous.

const langMetal = "metal"

// Props of a Metal function.
const (
	// propMetalStage is how the GPU runs the function (kernel, vertex, fragment,
	// mesh, object, intersection), or how the host composes it into one
	// (stitchable, visible).
	propMetalStage = "metal_stage"
	// propHostNames are the names a template's explicit instantiations give it with
	// [[host_name("...")]]: what the host asks the library for.
	propHostNames = "metal_host_names"
)

// rootMetal marks a function the host loads from a library by its name
// (facts.PropFrameworkRoot): what it runs starts there, and nothing need call it.
const rootMetal = "metal"

// metalUnits are the files the Metal pass parses: the shaders, the headers that are
// theirs, and the ones they share with the host.
func metalUnits(files []string, headers metalHeaderSet, read readFile) unitSet {
	u := unitSet{langByFile: map[string]string{}, read: read, parse: parseMetal}
	for _, f := range files {
		if cfamily.IsMetal(f) || headers.own[f] || headers.shared[f] {
			u.files = append(u.files, f)
			u.langByFile[f] = langCpp // the grammar and lookup rules; relabelled below
		}
	}
	return u
}

// extractMetal is the Metal pass. cFacts is what the C pass emitted: its modules, and
// its declarations in the headers the two share, are not emitted again.
func extractMetal(ctx context.Context, repoPath string, files []string, units unitSet, headers metalHeaderSet, cFacts []facts.Fact) []facts.Fact {
	targets := spmCTargets(repoPath, units.files)
	units.qualify = func(perFile [][]facts.Fact) {
		qualifyMetalNames(perFile, units.files, func(relFile string) string {
			dir := factpath.Dir(relFile)
			if t := enclosingTarget(dir, targets); t != "" {
				return t
			}
			return dir
		}, headers.inc)
	}
	all := extractUnits(ctx, repoPath, units, nil, nil)
	for i := range all {
		if all[i].PropString("language") == langCpp {
			all[i].SetProp("language", langMetal)
		}
	}
	nameMetalTypes(all, headers.inc)
	dropUnknownTargets(all)
	all = foldSPMTargets(all, targets)

	cModules := map[string]bool{}
	for i := range cFacts {
		if cFacts[i].Kind == facts.KindModule {
			cModules[cFacts[i].Name] = true
		}
	}
	cSymbols := symbolNames(cFacts)
	out := all[:0]
	for _, f := range all {
		switch {
		case f.Kind == facts.KindModule:
			if cModules[f.Name] || targets[f.Name].target.Name != "" && manifestEmits(targets[f.Name].target, files, len(cFacts) > 0) {
				continue
			}
		case len(cFacts) > 0 && headers.shared[f.File] && (f.Kind != facts.KindSymbol || cSymbols[f.Name]):
			continue
		}
		out = append(out, f)
	}
	return out
}

// manifestEmits reports whether the Swift extractor emits a SwiftPM target's module
// from its manifest: it does for every target but one of C-family files alone, which
// it leaves to this extractor (cRan: the C pass of it).
func manifestEmits(t spmmanifest.Target, files []string, cRan bool) bool {
	header := false
	for _, f := range files {
		if !strings.HasPrefix(f, t.Dir+"/") {
			continue
		}
		if strings.HasSuffix(f, ".swift") {
			return true
		}
		header = header || cfamily.IsBareHeader(f)
	}
	return !header || !cRan
}

// parseMetal extracts one Metal file.
func parseMetal(src []byte, relFile, lang string, macros macroTable) []facts.Fact {
	masked, marks := maskMetal(src)
	out := extractFileAST(masked, relFile, lang, macros)
	for i := range out {
		f := &out[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		// read and write are texture members in Metal, and nothing in a shader does I/O.
		delete(f.Props, "io_direct")
		if k := f.PropString("symbol_kind"); k != facts.SymbolFunc && k != facts.SymbolMethod {
			continue
		}
		for _, m := range marks {
			if m.name != lastScopeComponent(f.Name) {
				continue
			}
			switch {
			case m.hostName != "":
				f.AddPropStrings(propHostNames, m.hostName)
				// A function among the template arguments is one the kernel calls.
				for _, arg := range m.args {
					f.Relations = append(f.Relations, facts.Relation{Kind: relFuncPtrCandidate, Target: factpath.Dir(relFile) + "." + arg})
				}
			case m.line < f.Line || m.line > f.EndLine:
				continue
			}
			if m.stage != "" {
				f.SetProp(propMetalStage, m.stage)
				f.SetProp(facts.PropFrameworkRoot, rootMetal)
			}
		}
	}
	return out
}

// dropUnknownTargets removes the calls and constructions that name no Metal symbol:
// the standard library's. Written as calls into the caller's own module, one would
// otherwise bind to the host-language function of that name a module shared with
// Swift or C happens to declare.
func dropUnknownTargets(all []facts.Fact) {
	known := symbolNames(all)
	for i := range all {
		f := &all[i]
		rels := f.Relations[:0]
		for _, r := range f.Relations {
			if (r.Kind != facts.RelCalls && r.Kind != facts.RelInstantiates) || known[r.Target] {
				rels = append(rels, r)
			}
		}
		f.Relations = rels
		if names, ok := f.PropAny("calls_in_loop").([]string); ok {
			f.SetProp("calls_in_loop", slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !known[n] }))
		}
		if names, ok := f.PropAny("calls_in_scaling_loop").([]string); ok {
			depths, _ := f.PropAny("calls_in_scaling_loop_depth").([]int)
			keptNames, keptDepths := []string{}, []int{}
			for i, n := range names {
				if known[n] && i < len(depths) {
					keptNames, keptDepths = append(keptNames, n), append(keptDepths, depths[i])
				}
			}
			f.SetProp("calls_in_scaling_loop", keptNames)
			f.SetProp("calls_in_scaling_loop_depth", keptDepths)
		}
	}
}

// dropCallsOf removes the calls that name one of the Metal symbols: C code cannot call
// a shader, so such a call is one to a function the repository does not declare.
func dropCallsOf(cFacts, metal []facts.Fact) {
	known := symbolNames(metal)
	declared := symbolNames(cFacts)
	for i := range cFacts {
		f := &cFacts[i]
		rels := f.Relations[:0]
		for _, r := range f.Relations {
			if r.Kind != facts.RelCalls || !known[r.Target] || declared[r.Target] {
				rels = append(rels, r)
			}
		}
		f.Relations = rels
	}
}

func symbolNames(all []facts.Fact) map[string]bool {
	names := map[string]bool{}
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			names[all[i].Name] = true
		}
	}
	return names
}
