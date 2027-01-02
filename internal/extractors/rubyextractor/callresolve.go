package rubyextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Call resolution.
//
// The walker records a call as the method's file writes it: `process_status!` for a
// call on self, `Admin::Report.build` for a class method, and "PostStatusService#call"
// for `PostStatusService.new.call`. A graph edge needs the name the callee is declared
// under, and three things that decide it are visible only with every class in hand:
//
//   - A call on self is a method of the caller's class, or of the module mixed into it
//     or the ancestor that declares it.
//   - A constant is looked up from the scopes it is written in outward, so `Report`
//     inside `module Admin` is `Admin::Report` when that is declared (constants.go).
//   - A method a class inherits is declared on the ancestor, and a singleton method
//     may be the instance method of a module the class extends.
//
// A call this cannot settle keeps the name the walker gave it. The one exception is a
// call on a new instance, which falls back to the spelling it had before this pass
// existed.

// resolveRubyCalls rewrites the calls of every method to the method they reach, where
// one declared method fits.
func resolveRubyCalls(allFacts []facts.Fact, consts *constTable) {
	ix := buildHandlerIndex(allFacts)
	ix.consts = consts
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef {
			continue
		}
		if f.PropString("language") != "ruby" || len(f.Relations) == 0 {
			continue
		}
		at := consts.scopeOf(f)
		f.DelProp(propSingletonBody)
		classCalls := f.PropStrings(propClassCalls)
		f.DelProp(propClassCalls)
		f.DelProp(propHookMethod)
		// The walker gives a class method the function kind.
		if k := f.PropString("symbol_kind"); k != facts.SymbolMethod && k != facts.SymbolFunc {
			consts.bindRelations(f, at)
			continue
		}
		owner, sep := methodOwner(f.Name)
		if owner == "" {
			for _, name := range classCalls {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelCalls, Target: name})
			}
			consts.bindRelations(f, at)
			continue
		}
		seen := map[string]bool{}
		inTest := facts.IsTestPath(f.File)
		var named []string
		var renames map[string]string
		out := f.Relations[:0]
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls {
				orig := r.Target
				var class string
				r.Target, class = ix.resolveCall(r.Target, owner, sep, at, inTest)
				if class != "" && !slices.Contains(named, class) {
					named = append(named, class)
				}
				if class != "" && r.Target != orig {
					if renames == nil {
						renames = map[string]string{}
					}
					renames[orig] = r.Target
				}
				if seen[r.Target] {
					continue
				}
				seen[r.Target] = true
			}
			if r.Kind == facts.RelInstantiates {
				r.Target = consts.bindCall(r.Target, at)
				if slices.Contains(out, r) {
					continue
				}
			}
			out = append(out, r)
		}
		for _, name := range classCalls {
			target := ix.classCall(owner, name, inTest)
			if !seen[target] {
				seen[target] = true
				out = append(out, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
		}
		f.Relations = out
		if len(renames) > 0 {
			renameInLoopProps(f, renames)
		}
		if len(named) > 0 {
			f.SetProp(propNamedReceivers, named)
		}
	}
	resolveTypedCalls(allFacts, ix)
}

// inLoopProps are the lists of calls made in a loop that must name the resolved
// callee. calls_in_scaling_loop_depth runs parallel to calls_in_scaling_loop, so
// entries are replaced in place to keep order and length aligned.
var inLoopProps = []string{"calls_in_loop", "calls_in_scaling_loop", "calls_on_loop_element"}

func renameInLoopProps(f *facts.Fact, to map[string]string) {
	for _, key := range inLoopProps {
		list := f.PropStrings(key)
		if len(list) == 0 {
			continue
		}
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

// propSingletonBody marks a method of a `class << self` body. It does not leave the
// extractor.
const propSingletonBody = "rb_singleton_body"

// propClassCalls lists the methods a method calls on `self.class`, which the bare name of
// a call on self does not tell apart. It does not leave the extractor.
const propClassCalls = "rb_class_calls"

// propNamedReceivers lists, on a method, the classes it calls a singleton method
// on that an ancestor or an extended module declares: `User::Action::SuspendAll.call`
// resolved to `Service::ActionBase.call`. The call edge names the ancestor, but the code names
// the class, and the class is what the method couples to. resolveImports reads it
// and removes it.
const propNamedReceivers = "named_receivers"

// methodOwner splits a method's name into the class or module that declares it and
// the separator of its kind: "#" for an instance method, "." for a singleton one. ""
// for a method no class declares, which the walker names after its directory.
func methodOwner(name string) (owner, sep string) {
	if i := strings.LastIndexByte(name, '#'); i > 0 {
		return name[:i], "#"
	}
	if i := strings.LastIndexByte(name, '.'); i > 0 && !strings.Contains(name[:i], "/") {
		return name[:i], "."
	}
	return "", ""
}

// resolveCall returns the declared method a call target reaches from a method of
// owner, or the target as the walker wrote it. When a singleton method on a named
// class resolves to an ancestor's, it also returns the class.
func (ix *handlerIndex) resolveCall(target, owner, sep string, at scopeRef, inTest bool) (resolved, named string) {
	switch {
	case strings.HasPrefix(target, "#"):
		// `new(...).call` inside the class: an instance method of the class itself.
		if m := ix.instance(owner, target[1:], inTest); m != "" {
			return m, ""
		}
		if m := ix.concernInstanceMethod(owner, target[1:]); m != "" {
			return m, ""
		}
		return "new." + target[1:], ""

	case strings.Contains(target, "#"):
		// `Const.new.call`: an instance method of the class the constant names.
		recv, method, _ := strings.Cut(target, "#")
		if class := ix.consts.bind(recv, at); class != "" {
			if m := ix.instanceMethod(class, method, at, inTest); m != "" {
				return m, ""
			}
		}
		return "new." + method, ""

	case isBareMethodName(target):
		// A call on self: a method of the caller's own kind first.
		if sep == "." {
			if m := ix.singleton(owner, target, inTest); m != "" {
				return m, ""
			}
			if m := ix.concernClassMethod(owner, target); m != "" {
				return m, ""
			}
			return target, ""
		}
		if m := ix.instance(owner, target, inTest); m != "" {
			return m, ""
		}
		if m := ix.member(owner, ".", target); m != "" {
			return m, ""
		}
		// In a concern, `self.class` is the class it hands its class methods to.
		if m := ix.concernClassMethod(owner, target); m != "" {
			return m, ""
		}
		// A class method that defines a method or a callback names the instance's own in
		// the block: `define_method(:limit) { limiter }`.
		if m := ix.concernInstanceMethod(owner, target); m != "" {
			return m, ""
		}
		return target, ""
	}

	// `Const.method`: the constant from the caller's namespace outward, then the
	// singleton method on it or an ancestor.
	dot := strings.LastIndexByte(target, '.')
	if dot <= 0 {
		return ix.consts.bindCall(target, at), ""
	}
	if !startsUpper(stripLeadingColons(target)) {
		return target, ""
	}
	class := ix.consts.bind(target[:dot], at)
	if class == "" {
		return ix.consts.bindCall(target, at), ""
	}
	if m := ix.singleton(class, target[dot+1:], inTest); m != "" {
		// A module's own instance method (`extend self`) is not written as the class's.
		if declaring, kind := methodOwner(m); declaring != class || kind == "#" {
			return m, class
		}
		return m, ""
	}
	return constFullName(class) + target[dot:], ""
}

// classCall returns the class method `self.class.name` runs in a method of owner, or the
// name as written.
func (ix *handlerIndex) classCall(owner, name string, inTest bool) string {
	if m := ix.singleton(owner, name, inTest); m != "" {
		return m
	}
	if m := ix.concernClassMethod(owner, name); m != "" {
		return m
	}
	return name
}

// concernClassMethod returns the class method name that the concern owner belongs to
// hands to the class that includes it, or "". owner is the concern or its ClassMethods.
func (ix *handlerIndex) concernClassMethod(owner, name string) string {
	concern := strings.TrimSuffix(owner, "::"+classMethodsModule)
	if m := concern + "::" + classMethodsModule + "#" + name; ix.declared[m] {
		return m
	}
	if m := concern + "." + name; ix.hookMethods[m] {
		return m
	}
	return ""
}

// concernInstanceMethod returns the instance method name of the concern whose class
// methods owner holds, or "". It is one of the class those class methods end up in.
func (ix *handlerIndex) concernInstanceMethod(owner, name string) string {
	if concern, ok := strings.CutSuffix(owner, "::"+classMethodsModule); ok {
		return ix.member(concern, "#", name)
	}
	return ""
}

// instanceMethod returns the instance method name of an object of class: the class's
// own, a mixed-in module's or an ancestor's, or else the one a module of the same path declares in a
// namespace the caller is written in. `module Pro; module Mailer; def alert` is mixed
// into ::Mailer by code that computes its name, and a module is never the class an
// object was made from.
func (ix *handlerIndex) instanceMethod(class, name string, at scopeRef, inTest bool) string {
	if m := ix.instance(class, name, inTest); m != "" {
		return m
	}
	path := constFullName(class)
	for i := at.at; i >= 0; i = at.scopes[i].parent {
		mixin := at.scopes[i].name + "::" + path
		if ix.consts.modules[mixin] && ix.declared[mixin+"#"+name] {
			return mixin + "#" + name
		}
	}
	return ""
}

// bindRelations binds the constants a class body or a file's top level names.
func (t *constTable) bindRelations(f *facts.Fact, at scopeRef) {
	seen := map[facts.Relation]bool{}
	out := f.Relations[:0]
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls || r.Kind == facts.RelInstantiates {
			r.Target = t.bindCall(r.Target, at)
			if seen[r] {
				continue
			}
			seen[r] = true
		}
		out = append(out, r)
	}
	f.Relations = out
}

// isBareMethodName reports whether a call target is a method name with no receiver:
// lower-case or underscore first, and no namespace, receiver or path in it.
func isBareMethodName(target string) bool {
	if target == "" || strings.ContainsAny(target, ".#:/") {
		return false
	}
	c := target[0]
	return c == '_' || (c >= 'a' && c <= 'z')
}
