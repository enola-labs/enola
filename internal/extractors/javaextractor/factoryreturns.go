package javaextractor

import (
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// What a factory returns.
//
//	var engine = EngineFactory.makeEngine();      // declared: Engine makeEngine()
//	engine.run();                                 // Engine.run
//	EngineFactory.makeEngine().run();             // the same, chained
//
// A `var` was typed only by the `new` it is initialised with, and a call on a call's
// result only where the method is the enclosing class's own. The method's return
// type is in its declaration, often in another file, so the walker writes the
// receiver's type as the method's owner and name with callMark after it
// (`com.acme.EngineFactory.makeEngine()`), and each method records the type it
// returns (propReturnType). resolveTypedCalls reads the mark as that type before
// it reads any typed call, so a declared library type is classed as it is for a
// local written with that type.
//
// A field of another type is written the same way with fieldMark before its name
// (`com.acme.Holder#SVC`), and read from the field types of the type or the nearest
// supertype that declares it.

const (
	// callMark follows a method whose result a receiver is.
	callMark = "()"
	// fieldMark precedes a field a receiver is.
	fieldMark = "#"
	// elementMark follows a collection an element of which a receiver is.
	elementMark = "[]"
	// valueMark follows a map, or an entry of one, a value of which a receiver is
	// (mapvalues.go).
	valueMark = "[v]"
	// propReturnType holds, on a method, its return type's fully-qualified name.
	// It does not leave the extractor.
	propReturnType = "return_type_fqn"
)

// callResultType returns the type of what a method invocation yields: the
// declared return type of a method of the enclosing classes, or, for a method of
// a typed receiver, that receiver's type and the method, marked. "" otherwise.
func (w *astWalker) callResultType(inv *sitter.Node) string {
	if inv == nil || kindOf(inv) != "method_invocation" {
		return ""
	}
	name := inv.ChildByFieldName("name")
	if name == nil {
		return ""
	}
	obj := inv.ChildByFieldName("object")
	if obj == nil || kindOf(obj) == "this" {
		// `getRepo().save(x)`, `this.getRepo().save(x)`.
		key := nodeText(name, w.src) + "()"
		for i := len(w.fieldTypes) - 1; i >= 0; i-- {
			if t, ok := w.fieldTypes[i][key]; ok {
				return t
			}
		}
		return ""
	}
	if kindOf(obj) == "super" {
		return ""
	}
	method := nodeText(name, w.src)
	if mapValueMethods[method] {
		if v := w.mapValue(obj); v != "" {
			return v
		}
	}
	if recv := w.receiverType(obj); recv != "" {
		return recv + "." + method + callMark
	}
	return ""
}

// resolveCallMarks replaces each marked receiver type in the walker's notes by the
// type the marked method returns or the marked field has, and drops the notes whose type is not known.
func resolveCallMarks(all []facts.Fact, typeIndex map[string]string, supers map[string][]string, declaring func(typ, method string) string) {
	returns := make(map[string]string)
	fields := make(map[string]map[string]string)
	for i := range all {
		if m, ok := all[i].PropAny(facts.PropFieldTypes).(map[string]string); ok {
			fields[all[i].Name] = m
		}
		if t, ok := all[i].PropAny(propReturnType).(string); ok {
			returns[all[i].Name] = t
			all[i].DelProp(propReturnType)
		}
	}
	// fieldType is the type of a field of sym, its own or the nearest supertype's.
	fieldType := func(sym, field string) string {
		seen := map[string]bool{}
		for queue := []string{sym}; len(queue) > 0; {
			t := queue[0]
			queue = queue[1:]
			if seen[t] {
				continue
			}
			seen[t] = true
			if ft := fields[t][field]; ft != "" {
				return ft
			}
			queue = append(queue, supers[t]...)
		}
		return ""
	}
	var typeOf, follow func(t string) string
	// A step may ask for its receiver twice, and a builder's chain is long.
	known := make(map[string]string)
	typeOf = func(t string) string {
		if !strings.ContainsAny(t, "()[]"+fieldMark) {
			return t // a written type
		}
		r, ok := known[t]
		if !ok {
			r = follow(t)
			known[t] = r
		}
		return r
	}
	// follow reads the last step of a marked type. What it asks of typeOf is shorter, or
	// the written type of a declaration.
	follow = func(t string) string {
		if a, b, ok := cutConditional(t); ok {
			// `x ? local() : remote()`: a type only when both branches give it.
			if a = typeOf(a); a != "" && a == typeOf(b) {
				return a
			}
			return ""
		}
		if path, mark := cutHolder(t); mark != "" {
			// What a field or what a method returns holds, under the key the declaring
			// type records it by.
			whole := path
			key, sep := "", fieldMark
			if p, isCall := strings.CutSuffix(path, callMark); isCall {
				path, key, sep = p, callMark, "."
			}
			at := strings.LastIndex(path, sep)
			if at <= 0 {
				return ""
			}
			sym, ok := typeIndex[typeOf(path[:at])]
			if !ok {
				if recv, isValues := strings.CutSuffix(whole, ".values"+callMark); isValues && mark == elementMark {
					return typeOf(recv + valueMark) // `h.links.values()`
				}
				return ""
			}
			return typeOf(fieldType(sym, path[at+len(sep):]+key+mark))
		}
		path, isCall := strings.CutSuffix(t, callMark)
		sep := "."
		if !isCall {
			sep = fieldMark
		}
		at := strings.LastIndex(path, sep)
		if at <= 0 {
			if isCall {
				return ""
			}
			return t // a written type
		}
		recv, member := typeOf(path[:at]), path[at+1:]
		sym, ok := typeIndex[recv]
		if !ok {
			if isCall && mapValueMethods[member] {
				return typeOf(path[:at] + valueMark) // `h.links.get(id)`
			}
			return "" // a library's member: what it holds or returns is not read
		}
		if isCall {
			if m := declaring(sym, member); m != "" {
				return returns[m]
			}
			return fieldType(sym, member+callMark) // an enum's valueOf
		}
		if ft := fieldType(sym, member); ft != "" {
			return ft
		}
		if nested := recv + "." + member; typeIndex[nested] != "" {
			return nested // `Outer.Inner.parse(x)`: a type, not a field
		}
		return ""
	}
	for i := range all {
		if reads, ok := all[i].PropAny(propFieldReads).([]fieldRead); ok {
			for k := range reads {
				reads[k].typ = typeOf(reads[k].typ)
			}
		}
		calls, ok := all[i].PropAny(propTypedCalls).([]typedCall)
		if !ok {
			continue
		}
		kept := calls[:0]
		for _, c := range calls {
			if c.typ = typeOf(c.typ); c.typ != "" {
				kept = append(kept, c)
			}
		}
		all[i].SetProp(propTypedCalls, kept)
	}
}
