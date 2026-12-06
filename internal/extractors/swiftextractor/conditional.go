package swiftextractor

import (
	"bytes"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Conditional compilation.
//
// Every branch of a #if block is read, because an architecture check wants the
// edges of every build: an import inside `#if WITH_FAULTS` is a real edge that a
// manifest read without the flag misses. What a reader needs besides is which build
// the edge holds in, so a fact read inside a block carries conditional=true and the
// branch's condition as written: a declaration, a dependency fact for an import,
// and, since relations carry no props, a call listed in the caller's
// conditional_calls with its condition beside it (facts.PropConditionalCalls).
//
// A call counts as conditional only when every call of that name the function
// makes sits inside a block: one made outside as well is made in every build.

// condFrame is one open #if block: the conditions of its #if and #elseif branches
// so far, and the condition the current branch compiles under.
type condFrame struct {
	branches []string
	current  string
}

// propCondNotes holds the walker's notes on a caller's calls (short name to
// condition, "" when one is made outside a block) for markConditionalCalls. It
// does not leave the extractor.
const propCondNotes = "swift_cond_notes"

// applyCondition opens, switches or closes a block for the directive keyword and
// the condition written after it.
func (w *astWalker) applyCondition(keyword, cond string) {
	switch keyword {
	case "#if":
		w.condStack = append(w.condStack, condFrame{branches: []string{cond}, current: cond})
	case "#elseif":
		if top := w.topCond(); top != nil {
			top.current = joinConditions(append(negated(top.branches), cond))
			top.branches = append(top.branches, cond)
		}
	case "#else":
		if top := w.topCond(); top != nil {
			top.current = joinConditions(negated(top.branches))
		}
	case "#endif":
		if n := len(w.condStack); n > 0 {
			w.condStack = w.condStack[:n-1]
		}
	}
}

func (w *astWalker) topCond() *condFrame {
	if len(w.condStack) == 0 {
		return nil
	}
	return &w.condStack[len(w.condStack)-1]
}

// condition is the condition the code at the walk's position compiles under: the
// current branch of every open block, outermost first.
func (w *astWalker) condition() string {
	parts := make([]string, 0, len(w.condStack))
	for _, f := range w.condStack {
		parts = append(parts, f.current)
	}
	return joinConditions(parts)
}

// joinConditions joins conditions with &&, parenthesizing one that holds || when
// it is not alone.
func joinConditions(parts []string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		if strings.Contains(p, "||") {
			p = "(" + p + ")"
		}
		out[i] = p
	}
	return strings.Join(out, " && ")
}

// negated returns each condition negated: !X for a bare name, !(…) otherwise.
func negated(conds []string) []string {
	out := make([]string, len(conds))
	for i, c := range conds {
		if isSwiftIdentifier(c) {
			out[i] = "!" + c
		} else {
			out[i] = "!(" + c + ")"
		}
	}
	return out
}

func isSwiftIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// noteCallCondition notes a call the owner at idx makes to target: inside a block,
// with the block's condition; outside one, only when the owner's source holds a
// #if, the one case a call of the same name can also be made inside one.
func (w *astWalker) noteCallCondition(idx int, target string) {
	short := lastDotComponent(target)
	if short == "" {
		return
	}
	notes, _ := w.out[idx].PropAny(propCondNotes).(map[string]string)
	if len(w.condStack) == 0 {
		if notes == nil && !w.ownerHasIf(idx) {
			return
		}
		if notes == nil {
			notes = map[string]string{}
			w.out[idx].SetProp(propCondNotes, notes)
		}
		notes[short] = ""
		return
	}
	if notes == nil {
		notes = map[string]string{}
		w.out[idx].SetProp(propCondNotes, notes)
	}
	if prior, seen := notes[short]; !seen {
		notes[short] = w.condition()
	} else if prior != "" && prior != w.condition() {
		// Called under two conditions: either compiles it.
		notes[short] = prior + " || " + w.condition()
	}
}

// ownerHasIf reports whether the source lines of the owner at idx hold a #if.
func (w *astWalker) ownerHasIf(idx int) bool {
	if has, ok := w.condTracked[idx]; ok {
		return has
	}
	if w.condTracked == nil {
		w.condTracked = map[int]bool{}
	}
	f := w.out[idx]
	has := false
	if f.Line > 0 {
		end := f.EndLine
		if end < f.Line {
			end = f.Line
		}
		has = bytes.Contains(sourceLines(w.src, f.Line, end), []byte("#if"))
	}
	w.condTracked[idx] = has
	return has
}

// sourceLines returns lines from..to (1-based, inclusive) of src.
func sourceLines(src []byte, from, to int) []byte {
	line, start := 1, -1
	for i := 0; i <= len(src); i++ {
		if line == from && start < 0 {
			start = i
		}
		if i == len(src) || src[i] == '\n' {
			if line == to {
				if start < 0 {
					return nil
				}
				return src[start:i]
			}
			line++
		}
	}
	if start < 0 {
		return nil
	}
	return src[start:]
}

// markConditionalCalls turns the walker's notes into conditional_calls: each
// calls or instantiates target whose short name the caller called only inside a
// block, with that block's condition. It runs after every call is bound, so the
// targets are the ones the facts keep.
func markConditionalCalls(allFacts []facts.Fact) {
	for i := range allFacts {
		f := &allFacts[i]
		notes, ok := f.PropAny(propCondNotes).(map[string]string)
		if !ok {
			continue
		}
		f.DelProp(propCondNotes)
		var targets []string
		for _, r := range f.Relations {
			if r.Kind != facts.RelCalls && r.Kind != facts.RelInstantiates {
				continue
			}
			if cond := notes[lastDotComponent(r.Target)]; cond != "" && !containsString(targets, r.Target) {
				targets = append(targets, r.Target)
			}
		}
		if len(targets) == 0 {
			continue
		}
		sort.Strings(targets)
		conds := make([]string, len(targets))
		for j, t := range targets {
			conds[j] = notes[lastDotComponent(t)]
		}
		f.SetProp(facts.PropConditionalCalls, targets)
		f.SetProp(facts.PropConditionalCallConditions, conds)
	}
}
