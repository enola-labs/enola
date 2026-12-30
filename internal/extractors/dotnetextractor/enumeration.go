package dotnetextractor

import (
	"slices"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// A foreach runs the query it is given:
//
//	foreach (var i in _items.Where(i => i.Id > 0)) { … }   // one round trip
//	foreach (var i in _items.ToList()) { … }               // one, at ToList
//
// The compiler writes the call, `GetEnumerator()`, so the walker notes it on the
// loop's source as it would a written one. Only a query's counts, and which sources are
// queries is known once every file has been read.

// csEnumerates are the members that hand a query to a loop as it is.
var csEnumerates = map[string]bool{
	"AsEnumerable": true, "AsAsyncEnumerable": true, "WithCancellation": true, "ConfigureAwait": true,
}

// noteEnumeration records that a foreach enumerates source, in the scope around the loop.
func (w *astWalker) noteEnumeration(source *sitter.Node) {
	if w.metrics == nil {
		return
	}
	for source != nil {
		var inner *sitter.Node
		switch kindOf(source) {
		case "parenthesized_expression":
			inner = source.NamedChild(0)
		case "invocation_expression":
			if fn := source.ChildByFieldName("function"); fn != nil && kindOf(fn) == "member_access_expression" {
				if name := fn.ChildByFieldName("name"); name != nil && csEnumerates[nodeText(name, w.src)] {
					inner = fn.ChildByFieldName("expression")
				}
			}
		}
		if inner == nil {
			break
		}
		source = inner
	}
	typ := w.receiverType(source)
	if typ == "" {
		return
	}
	text := "(...)"
	if kindOf(source) != "query_expression" {
		text = w.chainText(source)
	}
	w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{
		written: text + ".GetEnumerator", typ: typ, method: "GetEnumerator", inside: w.insideQueries,
		loop: &loopSite{inside: w.loopDepth > 0, repeats: w.repeatDepth > 0, depth: w.scalingDepth},
	})
}

// loopSite is where among the member's other loops a foreach stands: inside one, inside
// one that repeats, and how many of them scale with the input.
type loopSite struct {
	inside, repeats bool
	depth           int
}

// record adds the enumeration to f's in-loop lists, as noteInLoop does for a call the
// walker can judge by itself.
func (l *loopSite) record(f *facts.Fact, call string) {
	if !l.inside {
		return
	}
	all, _ := f.PropAny("calls_in_loop").([]string)
	if !slices.Contains(all, call) {
		f.SetProp("calls_in_loop", append(slices.Clip(all), call))
	}
	scaling, _ := f.PropAny("calls_in_scaling_loop").([]string)
	depths, _ := f.PropAny("calls_in_scaling_loop_depth").([]int)
	scaling, depths = append([]string{}, scaling...), append([]int{}, depths...)
	if l.repeats {
		if i := slices.Index(scaling, call); i < 0 {
			scaling, depths = append(scaling, call), append(depths, l.depth)
		} else {
			depths[i] = max(depths[i], l.depth)
		}
	}
	f.SetProp("calls_in_scaling_loop", scaling)
	f.SetProp("calls_in_scaling_loop_depth", depths)
}
