package pythonextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Which classes implement a Protocol of the repository, for the I/O closure.
//
//	class Explorable(Protocol):
//	    def get_query_result(self, query_object): ...
//	    def get_query_str(self, query_obj): ...
//
//	class ExploreMixin:                          # declares nothing
//	    def get_query_result(self, query_object):
//	        ... self.database.get_df(sql) ...
//
// A typing.Protocol is satisfied by structure, not by a base list, so no
// implements edge leads from the class that does the work to the Protocol. A call
// typed by the Protocol stopped at its stub, which has no body and no I/O, and a
// loop calling a wrapper around it read as in-memory.
//
// A class implements a Protocol when it, or a class of the repository it derives
// from, defines every plain method the Protocol declares. Properties are left
// out: an attribute or a column satisfies one as well as a def does. So are
// dunder methods. A Protocol with fewer than two plain methods is matched by too
// many classes by accident (`close`, `__call__`), and is left alone.

// A method of a class matches a method of the Protocol when it takes the
// arguments a call on the Protocol passes: the Protocol's required parameters,
// by name and in order, and no required parameter past the Protocol's. A type
// checker compares the names too. Without it, any class with an encrypt and a
// decrypt implemented a two-method Fernet Protocol, a cloud KMS client among
// them, and a decryption read as a request.

// propParamShape is a method's positional parameters after self, as the walker
// read them: their names, then "*" for each that has a default, then "*args" when
// it takes any number. Working data, removed by structuralImplementers.
const propParamShape = "py_param_shape"

// pyParamShape reads a parameter list into the propParamShape form.
func pyParamShape(params *sitter.Node, src []byte) []string {
	var names, defaults []string
	varargs := false
	if params != nil {
		first := true
	loop:
		for i := uint(0); i < params.NamedChildCount(); i++ {
			c := params.NamedChild(i)
			name, hasDefault := "", false
			switch kindOf(c) {
			case "identifier":
				name = pyText(c, src)
			case "typed_parameter":
				if n := c.NamedChild(0); n != nil && kindOf(n) == "identifier" {
					name = pyText(n, src)
				}
				if n := c.NamedChild(0); n != nil && kindOf(n) == "list_splat_pattern" {
					varargs = true
					break loop
				}
			case "default_parameter", "typed_default_parameter":
				if n := c.ChildByFieldName("name"); n != nil {
					name = pyText(n, src)
				}
				hasDefault = true
			case "list_splat_pattern":
				varargs = true
				break loop
			case "keyword_separator":
				break loop
			case "positional_separator", "dictionary_splat_pattern":
				continue
			default:
				continue
			}
			if first {
				first = false // self or cls
				continue
			}
			if name == "" {
				continue
			}
			names = append(names, name)
			if hasDefault {
				defaults = append(defaults, name)
			}
		}
	}
	shape := append([]string{}, names...)
	for range defaults {
		shape = append(shape, "*")
	}
	if varargs {
		shape = append(shape, "*args")
	}
	return shape
}

// pyShape is a parameter shape read back: the names, how many are required (the
// names before the first default), and whether it takes any number.
type pyShape struct {
	names    []string
	required int
	varargs  bool
}

func readParamShape(v any) (pyShape, bool) {
	raw, ok := v.([]string)
	if !ok {
		return pyShape{}, false
	}
	var s pyShape
	defaults := 0
	for _, x := range raw {
		switch x {
		case "*":
			defaults++
		case "*args":
			s.varargs = true
		default:
			s.names = append(s.names, x)
		}
	}
	s.required = len(s.names) - defaults
	return s, true
}

// accepts reports whether a method of shape m takes every call a method of
// shape p takes: p's required parameters by name and in order, and nothing
// required past p's parameters.
func (m pyShape) accepts(p pyShape) bool {
	for i := 0; i < p.required; i++ {
		if i >= len(m.names) {
			return m.varargs
		}
		if m.names[i] != p.names[i] {
			return false
		}
	}
	return m.required <= len(p.names) || p.varargs
}

// pyMinProtocolMethods is how many plain methods a Protocol must declare to be
// matched by structure.
const pyMinProtocolMethods = 2

// structuralImplementers maps each Protocol of the repository to the classes that
// implement it by structure, and to the classes they derive from that define one
// of its methods, which is where a call on the Protocol continues.
func structuralImplementers(all []facts.Fact) map[string][]string {
	defer func() {
		for i := range all {
			all[i].DelProp(propParamShape)
		}
	}()
	classes := make(map[string]bool)
	protocols := make(map[string]bool)
	bases := make(map[string][]string)
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolClass {
			continue
		}
		classes[f.Name] = true
		for _, r := range f.Relations {
			if r.Kind != facts.RelImplements {
				continue
			}
			if lastComponent(r.Target) == "Protocol" {
				protocols[f.Name] = true
				continue
			}
			bases[f.Name] = append(bases[f.Name], r.Target)
		}
	}
	if len(protocols) == 0 {
		return nil
	}
	// A Protocol's bases that are repository classes are Protocols too.
	plain := make(map[string]map[string]bool) // class → its plain methods
	defined := make(map[string]map[string]pyShape)
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolMethod {
			continue
		}
		owner, member := f.Name[:max(strings.LastIndexByte(f.Name, '.'), 0)], f.Name[strings.LastIndexByte(f.Name, '.')+1:]
		if !classes[owner] {
			continue
		}
		if defined[owner] == nil {
			defined[owner] = make(map[string]pyShape)
		}
		shape, _ := readParamShape(f.PropAny(propParamShape))
		if _, dup := defined[owner][member]; dup {
			shape = pyShape{varargs: true} // two defs of one name: either may run
		}
		defined[owner][member] = shape
		if b, _ := f.PropAny("property").(bool); b || strings.HasPrefix(member, "__") {
			continue
		}
		if plain[owner] == nil {
			plain[owner] = make(map[string]bool)
		}
		plain[owner][member] = true
	}
	protocolShape := func(p, m string) pyShape {
		if s, ok := defined[p][m]; ok {
			return s
		}
		for _, a := range ancestors0(bases, classes, p) {
			if s, ok := defined[a][m]; ok {
				return s
			}
		}
		return pyShape{varargs: true}
	}
	ancestors := func(c string) []string {
		var out []string
		seen := map[string]bool{c: true}
		work := []string{c}
		for len(work) > 0 {
			cur := work[len(work)-1]
			work = work[:len(work)-1]
			for _, b := range bases[cur] {
				if classes[b] && !seen[b] {
					seen[b] = true
					out = append(out, b)
					work = append(work, b)
				}
			}
		}
		return out
	}

	out := make(map[string][]string)
	for p := range protocols {
		want := make(map[string]bool)
		for m := range plain[p] {
			want[m] = true
		}
		for _, a := range ancestors(p) {
			if protocols[a] {
				for m := range plain[a] {
					want[m] = true
				}
			}
		}
		if len(want) < pyMinProtocolMethods {
			continue
		}
		impls := make(map[string]bool)
		for c := range classes {
			if protocols[c] {
				continue
			}
			line := append([]string{c}, ancestors(c)...)
			if slices.Contains(line, p) {
				continue // declares it: the implements edge already says so
			}
			// The method a call reaches is the first definition up the line.
			has := make(map[string]pyShape)
			for _, k := range line {
				for m, s := range defined[k] {
					if _, seen := has[m]; !seen {
						has[m] = s
					}
				}
			}
			ok := true
			for m := range want {
				s, found := has[m]
				if !found || !s.accepts(protocolShape(p, m)) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			impls[c] = true
			for _, k := range line[1:] {
				for m := range want {
					if _, ok := defined[k][m]; ok {
						impls[k] = true
						break
					}
				}
			}
		}
		if len(impls) == 0 {
			continue
		}
		list := make([]string, 0, len(impls))
		for c := range impls {
			list = append(list, c)
		}
		slices.Sort(list)
		out[p] = list
	}
	return out
}

// ancestors0 lists the repository classes c derives from.
func ancestors0(bases map[string][]string, classes map[string]bool, c string) []string {
	var out []string
	seen := map[string]bool{c: true}
	work := []string{c}
	for len(work) > 0 {
		cur := work[len(work)-1]
		work = work[:len(work)-1]
		for _, b := range bases[cur] {
			if classes[b] && !seen[b] {
				seen[b] = true
				out = append(out, b)
				work = append(work, b)
			}
		}
	}
	return out
}
