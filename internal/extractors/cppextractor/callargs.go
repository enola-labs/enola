package cppextractor

import (
	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
)

// Per-call argument count, so the analyzer can tell which overload an in-loop call
// reaches. Overloads share one name, and a call named only by it was charged the loop
// depth of whichever overload came last: `pnt(u, v, w, p)` borrowed the nest of
// `pnt(const std::vector<double> &sf, SPoint3 &p)`.
//
// calls_in_scaling_loop_args is a slice parallel to calls_in_scaling_loop. An entry is
// -1 when the calls of that target disagree, or when the call's arguments were not
// read (a call the walker did not reach through handleCall).

// noteCallArgs records the argument count target is called with: the first one
// seen, or -1 once two differ.
func noteCallArgs(m map[string]int, target string, n int) map[string]int {
	if m == nil {
		m = make(map[string]int)
	}
	if prev, seen := m[target]; seen && prev != n {
		n = -1
	}
	m[target] = n
	return m
}

// callArgCounts lays the recorded counts out in the order of calls.
func callArgCounts(calls []string, m map[string]int) []int {
	out := make([]int, len(calls))
	for i, c := range calls {
		n, ok := m[c]
		if !ok {
			n = -1
		}
		out[i] = n
	}
	return out
}

// cppArgumentCount is the number of arguments a call passes, or -1 when it has no
// argument list (a call written with braces, or one the parser did not read).
func cppArgumentCount(kinds *tsutil.KindTable, args *sitter.Node, src []byte) int {
	if args == nil || kindOf(kinds, args) != "argument_list" {
		return -1
	}
	n := 0
	for i := uint(0); i < args.NamedChildCount(); i++ {
		switch kindOf(kinds, args.NamedChild(i)) {
		case "comment":
		case "preproc_if", "preproc_ifdef", "preproc_else", "preproc_elif", "preproc_defined":
			return -1 // an argument list split by the preprocessor has no one count
		default:
			n++
		}
	}
	return n
}
