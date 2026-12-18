package perf

import (
	"strconv"
	"strings"
)

// Overloads share one name, and the analysis keys functions by name: byName keeps one
// fact per name, and the depth a call compounds with was that fact's, whichever
// overload came last. A call to `pnt(u, v, w, p)` was charged the loop of
// `pnt(const std::vector<double> &sf, SPoint3 &p)`, which it does not call.
//
// Where the extractor reports how many arguments each in-loop call passes
// (calls_in_scaling_loop_args) and every overload of the name reports its parameters
// (parameter_count, with parameter_min and parameter_variadic where they differ), a
// call reaches only the overloads that can take that many arguments. Each overload
// gets an entry of its own in byName under an overload key.
//
// The count decides only what it proves. While the name's one fact can still take
// the call, it is the one read, as before: two overloads of one count differ by
// type, which the count cannot tell (`GetTopLevelObject(i)` fits both `(int nr)` and
// `(const Solid *sol, const Surface *surf = NULL)`), and charging the deeper one
// reported a search the call never makes. When the count rules that fact out, the
// call compounds with the deepest overload it can reach.
//
// Where either side is missing, or no overload takes the count, the call reads the
// name's one fact as before. The keys never reach a finding's text: overloadName
// strips them.

const (
	propParameterCount    = "parameter_count"
	propParameterMin      = "parameter_min"
	propParameterVariadic = "parameter_variadic"
	// extractor: for each entry of calls_in_scaling_loop, in order, the number of
	// arguments the call passes (-1 when its calls disagree or it is unknown)
	propCallsInScalingLoopArgs = "calls_in_scaling_loop_args"

	// overloadMark separates a name from the position of one of its overloads.
	overloadMark = "\x00"
)

// params is what a function accepts: from min to max arguments, max -1 when it
// takes any number more.
type params struct {
	known    bool
	min, max int
}

func (p params) accepts(n int) bool {
	return p.known && n >= p.min && (p.max < 0 || n <= p.max)
}

// paramsOf reads a function's parameter counts; known is false when its extractor
// does not report them.
func paramsOf(props map[string]any) params {
	if _, ok := props[propParameterCount]; !ok {
		return params{}
	}
	p := params{known: true, max: intProp(props, propParameterCount)}
	p.min = p.max
	if _, ok := props[propParameterMin]; ok {
		p.min = intProp(props, propParameterMin)
	}
	if boolProp(props, propParameterVariadic) {
		p.max = -1
	}
	return p
}

// callArgsProp reads calls_in_scaling_loop_args against the call list. A name the
// list holds twice (two calls a binder named alike) keeps a count only when both
// agree. nil when the prop is absent or out of step.
func callArgsProp(props map[string]any, calls []string) map[string]int {
	vals, ok := intsProp(props, propCallsInScalingLoopArgs)
	if !ok || len(vals) != len(calls) {
		return nil
	}
	out := make(map[string]int, len(calls))
	for i, c := range calls {
		if prev, seen := out[c]; seen && prev != vals[i] {
			out[c] = -1
			continue
		}
		out[c] = vals[i]
	}
	return out
}

// overloadName is the function name an overload key stands for.
func overloadName(key string) string {
	name, _, _ := strings.Cut(key, overloadMark)
	return name
}

// targets is the byName keys an in-loop call of f to callee can reach: the overloads
// its argument count fits, or the name itself.
func (f funcInfo) targets(callee string) []string {
	if ks, ok := f.Reach[callee]; ok {
		return ks
	}
	return []string{callee}
}

// resolveOverloads gives every overload of a name whose overloads all report their
// parameters an entry of its own in byName, and records on each function which of
// them each of its in-loop calls can reach (funcInfo.Reach). It runs before any depth
// is computed, and after markNonScaling, whose flags the entries copy.
func resolveOverloads(funcs []funcInfo, byName map[string]funcInfo) {
	byNameIdx := map[string][]int{}
	for i := range funcs {
		byNameIdx[funcs[i].Name] = append(byNameIdx[funcs[i].Name], i)
	}
	keys := map[string][]string{} // name -> overload keys, in fact order
	accept := map[string]params{} // overload key -> what it accepts
	own := map[string]string{}    // name -> the key of the fact byName keeps for it
	for name, idx := range byNameIdx {
		if len(idx) < 2 {
			continue
		}
		all := true
		for _, i := range idx {
			if !funcs[i].Params.known {
				all = false
				break
			}
		}
		if !all {
			continue
		}
		for k, i := range idx {
			key := name + overloadMark + strconv.Itoa(k)
			keys[name] = append(keys[name], key)
			accept[key] = funcs[i].Params
			if sel, ok := byName[name]; ok && sameFact(sel, funcs[i]) {
				own[name] = key
			}
		}
	}
	if len(keys) == 0 {
		return
	}
	for i := range funcs {
		f := &funcs[i]
		for callee, n := range f.CallArgs {
			ks, ok := keys[callee]
			if !ok || n < 0 {
				continue
			}
			if accept[own[callee]].accepts(n) {
				continue // the name's own fact can take it: the count proves nothing
			}
			var reach []string
			for _, k := range ks {
				if accept[k].accepts(n) {
					reach = append(reach, k)
				}
			}
			if len(reach) == 0 {
				continue
			}
			if f.Reach == nil {
				f.Reach = map[string][]string{}
			}
			f.Reach[callee] = reach
		}
	}
	// byName holds copies: refresh the name's one fact with what was just set, as
	// markNonScaling does, then add the overload entries.
	for i := range funcs {
		if sel, ok := byName[funcs[i].Name]; ok && sameFact(sel, funcs[i]) {
			byName[funcs[i].Name] = funcs[i]
		}
	}
	for name, ks := range keys {
		for k, key := range ks {
			byName[key] = funcs[byNameIdx[name][k]]
		}
	}
}

// sameFact reports whether two funcInfo values describe one declaration.
func sameFact(a, b funcInfo) bool {
	return a.File == b.File && a.Line == b.Line && a.Repo == b.Repo && a.Accessor == b.Accessor
}
