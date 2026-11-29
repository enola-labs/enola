package cppextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// cppOpaqueToIO names the functions ioclosure does not pass through: the severity
// methods of loggers, and lazy accessors, whose work runs once per process and not
// each time they are called. It clears propLazyAccessor.
func cppOpaqueToIO(all []facts.Fact) map[string]bool {
	out := cppLoggerMethods(all)
	for i := range all {
		if all[i].PropBool(propLazyAccessor) {
			out[all[i].Name] = true
			all[i].DelProp(propLazyAccessor)
		}
	}
	return out
}

// propLazyAccessor marks a lazy accessor; it does not leave the extractor.
const propLazyAccessor = "lazy_accessor"

// isLazyAccessor reports whether a function body is only
// `if(!x) { x = ...; ... } return x;`: what it does, it does the first time.
func isLazyAccessor(kinds *tsutil.KindTable, body *sitter.Node, src []byte) bool {
	if body == nil {
		return false
	}
	var stmts []*sitter.Node
	for i := range body.NamedChildCount() {
		if c := body.NamedChild(i); kindOf(kinds, c) != "comment" {
			stmts = append(stmts, c)
		}
	}
	if len(stmts) != 2 || kindOf(kinds, stmts[0]) != "if_statement" || kindOf(kinds, stmts[1]) != "return_statement" {
		return false
	}
	guard := stmts[0]
	then := guard.ChildByFieldName("consequence")
	if then == nil || guard.ChildByFieldName("alternative") != nil || stmts[1].NamedChildCount() != 1 {
		return false
	}
	text := func(n *sitter.Node) string { return strings.Join(strings.Fields(nodeText(n, src)), "") }
	name := strings.Trim(text(guard.ChildByFieldName("condition")), "()")
	switch {
	case strings.HasPrefix(name, "!"):
		name = name[1:]
	default:
		v, null, ok := strings.Cut(name, "==")
		if !ok || null != "nullptr" && null != "NULL" && null != "0" {
			return false
		}
		name = v
	}
	returned := strings.TrimSuffix(strings.TrimPrefix(text(stmts[1].NamedChild(0)), "*"), ".get()")
	if name == "" || returned != name {
		return false
	}
	assigns := func(n *sitter.Node) bool {
		if kindOf(kinds, n) == "expression_statement" && n.NamedChildCount() == 1 {
			n = n.NamedChild(0)
		}
		left := n.ChildByFieldName("left")
		return kindOf(kinds, n) == "assignment_expression" && left != nil && text(left) == name
	}
	if assigns(then) {
		return true
	}
	for i := range then.NamedChildCount() {
		if assigns(then.NamedChild(i)) {
			return true
		}
	}
	return false
}

// cppLogLevels are the method names a logger has one of per severity.
var cppLogLevels = map[string]bool{
	"trace": true, "debug": true, "verbose": true, "info": true, "notice": true,
	"warn": true, "warning": true, "error": true, "fatal": true,
}

// cppLoggerLevels is how many of them make a class or namespace a logger.
const cppLoggerLevels = 3

// cppLoggerMethods returns the severity methods of the repository's loggers.
//
// Such a method reaches I/O (a log line ends at a file or a window), and carrying that
// to its callers makes "performs I/O" true of every function that logs, which says
// nothing about any of them: on gmsh, 3,700 functions of which 2,200 only through its
// message class. So the flag stops there (ioclosure.Options.Opaque). Only the severity
// methods are opaque: a socket class with an Error() beside its Send() does its I/O.
func cppLoggerMethods(all []facts.Fact) map[string]bool {
	methods := map[string]map[string][]string{} // owner → level → names
	for i := range all {
		if !cppCallable(all[i]) {
			continue
		}
		owner, member, ok := cutLast(all[i].Name, "::")
		if !ok {
			continue
		}
		level := strings.ToLower(member)
		if !cppLogLevels[level] {
			continue
		}
		if methods[owner] == nil {
			methods[owner] = map[string][]string{}
		}
		methods[owner][level] = append(methods[owner][level], all[i].Name)
	}
	out := map[string]bool{}
	for _, levels := range methods {
		if len(levels) < cppLoggerLevels {
			continue
		}
		for _, names := range levels {
			for _, name := range names {
				out[name] = true
			}
		}
	}
	return out
}
