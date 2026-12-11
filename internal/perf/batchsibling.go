package perf

import (
	"slices"
	"strings"
	"unicode"
)

// batchSibling returns the function declared beside callee, in the same class or
// file, whose name is callee's in batch form: `findById` beside `findByIds`,
// `getResponseSchedule` beside `getResponseSchedules`, `get_user` beside `get_users`,
// `findUser` beside `findManyUser`. Empty when there is none, or when the only one is
// caller itself: a batch function that loops over its single-item version is the
// finding, not its fix.
//
// Of the call-in-loop findings read by hand on one TypeScript codebase, the ones
// where the codebase already had the batched version were the clearest to act on.
// The name alone does not say that it takes the same items; the message says so.
// A plural that only loops over callee is not offered.
func batchSibling(callee, caller string, byName map[string]funcInfo) string {
	i := strings.LastIndex(callee, ".")
	if i <= 0 || i == len(callee)-1 {
		return ""
	}
	container, method := callee[:i+1], callee[i+1:]
	for _, form := range batchForms(method) {
		name := container + form
		if name == caller || name == callee {
			continue
		}
		sib, ok := byName[name]
		if !ok {
			continue
		}
		// A plural that loops over the single-item version makes the same calls
		// one by one: `ToUsers` calling `ToUser` per user, `GetParents` walking
		// `GetParent`. It is a loop, not a batch.
		if slices.Contains(sib.CallsInLoop, callee) {
			continue
		}
		return name
	}
	return ""
}

// batchForms are the names a batch version of method is commonly given, most
// specific first: the last word plural, the noun before "By" plural (with and
// without the last word), and "Many" after the leading verb.
func batchForms(method string) []string {
	words, sep := splitWords(method)
	if len(words) == 0 {
		return nil
	}
	var forms []string
	add := func(ws []string) {
		f := joinWords(ws, sep)
		if f != method && !containsString(forms, f) {
			forms = append(forms, f)
		}
	}
	last := len(words) - 1
	by := -1
	for k := 1; k < len(words); k++ {
		if strings.EqualFold(words[k], "by") {
			by = k
		}
	}
	if by > 0 && by < last {
		// findUserById: findUsersByIds, findUserByIds, findUsersById.
		both := cloneWords(words)
		both[by-1] = plural(both[by-1])
		both[last] = plural(both[last])
		add(both)
	}
	lastPl := cloneWords(words)
	lastPl[last] = plural(lastPl[last])
	add(lastPl)
	if by > 1 {
		noun := cloneWords(words)
		noun[by-1] = plural(noun[by-1])
		add(noun)
	}
	if len(words) > 1 {
		many := "Many"
		if sep == "_" {
			many = "many"
		}
		add(append([]string{words[0], many}, words[1:]...))
	}
	return forms
}

// splitWords splits a snake_case or camelCase name into its words, and says which.
func splitWords(name string) ([]string, string) {
	if strings.Contains(name, "_") {
		var ws []string
		for _, w := range strings.Split(name, "_") {
			if w != "" {
				ws = append(ws, w)
			}
		}
		return ws, "_"
	}
	var ws []string
	start := 0
	rs := []rune(name)
	for k := 1; k < len(rs); k++ {
		if unicode.IsUpper(rs[k]) && !unicode.IsUpper(rs[k-1]) {
			ws = append(ws, string(rs[start:k]))
			start = k
		}
	}
	ws = append(ws, string(rs[start:]))
	return ws, ""
}

func joinWords(ws []string, sep string) string { return strings.Join(ws, sep) }

func cloneWords(ws []string) []string { return append([]string(nil), ws...) }

func containsString(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// plural is the English plural of a word as identifiers spell it. An all-caps word
// (ID, URL) takes a lower-case s, as `IDs` and `URLs` are written.
func plural(w string) string {
	if w == "" {
		return w
	}
	lower := strings.ToLower(w)
	switch {
	case w == strings.ToUpper(w) && len(w) > 1:
		return w + "s"
	case strings.HasSuffix(lower, "s"), strings.HasSuffix(lower, "x"),
		strings.HasSuffix(lower, "ch"), strings.HasSuffix(lower, "sh"):
		return w + "es"
	case strings.HasSuffix(lower, "y") && len(lower) > 1 && !strings.ContainsRune("aeiou", rune(lower[len(lower)-2])):
		return w[:len(w)-1] + "ies"
	}
	return w + "s"
}
