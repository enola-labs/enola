package dotnetextractor

import (
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A type written in a declaration or a body is a use of it, wherever it is written: a
// field, property, event, parameter or return type, a constraint, a base type's
// arguments, a local, a cast, a type test or pattern, a catch clause, a creation's or a
// generic name's type arguments, typeof and default. Each is a names edge from the
// declaration it is written in. A type owns what its fields, properties, events,
// primary constructor and base list write, whether or not the member is a symbol;
// a method, constructor, operator, indexer or delegate owns its parameters, return
// type, constraints and body. The type of a `new T(…)` is an instantiates edge and a
// base type an implements edge already.
//
// The walker writes the name as the source does, with a file-local alias substituted
// and a generic's arity after a backquote (`Box`1`), and bindTypeNames (typescope.go)
// keeps it only where it names a type the repository declares and the file can see.

// noteTypeNames adds a names edge from the current owner to every type a type node
// mentions: the type itself, the arguments of a generic, the element of an array, a
// nullable or a tuple. A type parameter and a predefined type record nothing.
func (w *astWalker) noteTypeNames(n *sitter.Node) {
	if n != nil {
		w.noteTypeNamesAt(*n)
	}
}

func (w *astWalker) noteTypeNamesAt(nv sitter.Node) {
	n := &nv
	switch kindOf(n) {
	case "identifier", "qualified_name", "alias_qualified_name":
		w.addTypeName(n)
		w.noteTypeArgs(n)
	case "generic_name":
		w.addTypeName(n)
		w.noteTypeArgs(n)
	case "tuple_element", "function_pointer_parameter":
		w.noteTypeNames(n.ChildByFieldName("type"))
	case "array_type", "nullable_type", "tuple_type", "pointer_type", "ref_type", "scoped_type",
		"function_pointer_type":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c, ok := n.NamedChildAt(i); ok {
				w.noteTypeNamesAt(c)
			}
		}
	}
}

// noteTypeArgs records the type arguments written anywhere in a type's name, without
// the name itself: those of a base type, or of `new List<Foo>()`.
func (w *astWalker) noteTypeArgs(n *sitter.Node) {
	if n != nil {
		w.noteTypeArgsAt(*n)
	}
}

func (w *astWalker) noteTypeArgsAt(nv sitter.Node) {
	n := &nv
	switch kindOf(n) {
	case "generic_name", "qualified_name", "alias_qualified_name", "nullable_type", "array_type":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c, ok := n.NamedChildAt(i); ok {
				w.noteTypeArgsAt(c)
			}
		}
	case "type_argument_list":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c, ok := n.NamedChildAt(i); ok {
				w.noteTypeNamesAt(c)
			}
		}
	}
}

// noteBaseTypeArgs records the type arguments of a declaration's base list.
func (w *astWalker) noteBaseTypeArgs(decl *sitter.Node) {
	bl := findChildByKind(decl, "base_list")
	if bl == nil {
		return
	}
	for i := uint(0); i < bl.NamedChildCount(); i++ {
		c := bl.NamedChild(i)
		if kindOf(c) == "primary_constructor_base_type" {
			c = c.ChildByFieldName("type")
		}
		w.noteTypeArgs(c)
	}
}

// noteSignature records what a member's signature writes: the type it returns, its
// parameters, and the constraints and attributes of its type parameters.
func (w *astWalker) noteSignature(node *sitter.Node) {
	w.noteTypeNames(node.ChildByFieldName("returns"))
	w.noteTypeNames(node.ChildByFieldName("type"))
	w.noteParameters(node.ChildByFieldName("parameters"))
	w.noteConstraints(node)
	w.noteTypeParameterAttributes(node)
}

// The receiver of a static reference, and the type a `new` creates, carry one of these
// until they are bound. bindTypeNames looks the first two up where they are written, as it
// does the types a declaration names.
const (
	// scopedPrefix marks one a signature makes, dropped when it names no type the
	// repository declares.
	scopedPrefix = "\x00"
	// bodyPrefix marks one a body makes, left as written then: the dead-code detector
	// reads its last part.
	bodyPrefix = "\x01"
	// settledPrefix marks one that is bound, or left as written, for good.
	settledPrefix = "\x02"
)

// spelled is a name the walker wrote as the source has it, without the arity.
func spelled(target string) string {
	target = strings.TrimPrefix(target, globalPrefix)
	i := strings.IndexByte(target, '`')
	if i < 0 {
		return target
	}
	j := i + 1
	for j < len(target) && (target[j] >= '0' && target[j] <= '9' || target[j] == '-') {
		j++
	}
	return target[:i] + target[j:]
}

// enterSignature has the references walked next looked up where they are written. The
// caller restores w.signature to what it returns.
func (w *astWalker) enterSignature() bool {
	saved := w.signature
	w.signature = true
	return saved
}

// noteParameters records the type, attributes and default value of each parameter.
func (w *astWalker) noteParameters(params *sitter.Node) {
	if params == nil {
		return
	}
	saved := w.enterSignature()
	defer func() { w.signature = saved }()
	// `params T[] rest` is not a node of its own: its type is a field of the list, its
	// attributes children of it.
	w.noteTypeNames(params.ChildByFieldName("type"))
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p, ok := params.NamedChildAt(i)
		if !ok {
			continue
		}
		switch kindOf(&p) {
		case "attribute_list":
			w.noteAttributeList(&p, false)
		case "parameter":
			w.noteTypeNames(p.ChildByFieldName("type"))
			w.noteAttributes(&p)
			w.noteDefaultValue(&p)
		}
	}
}

// noteDefaultValue walks the constant a parameter defaults to, which the grammar writes
// after an `=` and gives no field.
func (w *astWalker) noteDefaultValue(param *sitter.Node) {
	after := false
	for i := uint(0); i < uint(param.ChildCount()); i++ {
		c, ok := param.ChildAt(i)
		switch {
		case !ok:
		case after:
			w.walkForCallsAt(c)
		case kindOf(&c) == "=":
			after = true
		}
	}
}

// noteTypeParameterAttributes records the attributes on a declaration's type parameters,
// `<[DynamicallyAccessedMembers(Trim.Members)] T>`.
func (w *astWalker) noteTypeParameterAttributes(decl *sitter.Node) {
	list := findChildByKind(decl, "type_parameter_list")
	if list == nil {
		return
	}
	saved := w.enterSignature()
	defer func() { w.signature = saved }()
	for i := uint(0); i < list.NamedChildCount(); i++ {
		if p, ok := list.NamedChildAt(i); ok && kindOf(&p) == "type_parameter" {
			w.noteAttributes(&p)
		}
	}
}

func (w *astWalker) noteConstraints(decl *sitter.Node) {
	for i := uint(0); i < decl.NamedChildCount(); i++ {
		clause, ok := decl.NamedChildAt(i)
		if !ok || kindOf(&clause) != "type_parameter_constraints_clause" {
			continue
		}
		for j := uint(0); j < clause.NamedChildCount(); j++ {
			if c, ok := clause.NamedChildAt(j); ok && kindOf(&c) == "type_parameter_constraint" {
				w.noteTypeNames(c.ChildByFieldName("type"))
			}
		}
	}
}

// pushTypeParams brings a declaration's type parameters into scope and returns the
// length to cut w.typeParams back to.
func (w *astWalker) pushTypeParams(decl *sitter.Node) int {
	saved := len(w.typeParams)
	list := findChildByKind(decl, "type_parameter_list")
	if list == nil {
		return saved
	}
	for i := uint(0); i < list.NamedChildCount(); i++ {
		if p := list.NamedChild(i); kindOf(p) == "type_parameter" {
			if id := p.ChildByFieldName("name"); id != nil {
				w.typeParams = append(w.typeParams, nodeText(id, w.src))
			}
		}
	}
	return saved
}

// typeParamCount is the arity a declaration is looked up by.
func typeParamCount(decl *sitter.Node) int {
	n := 0
	if list := findChildByKind(decl, "type_parameter_list"); list != nil {
		for i := uint(0); i < list.NamedChildCount(); i++ {
			if p, ok := list.NamedChildAt(i); ok && kindOf(&p) == "type_parameter" {
				n++
			}
		}
	}
	return n
}

// noteArity records how many type parameters a declared type takes, which C# lookup
// matches and a symbol's name does not carry.
func (w *astWalker) noteArity(fqn string, decl *sitter.Node) {
	if w.scaffold.typeArity == nil {
		w.scaffold.typeArity = map[string]uint64{}
	}
	w.scaffold.typeArity[fqn] |= 1 << min(typeParamCount(decl), 63)
}

func (w *astWalker) addTypeName(n *sitter.Node) {
	if t := w.typeTarget(n); t != "" {
		w.addEdge(facts.RelNames, t)
	}
}

// typeTarget renders the type a name node writes as bindTypeNames reads it, or "" for
// a type parameter, a predefined type or a name that is no type path.
func (w *astWalker) typeTarget(n *sitter.Node) string {
	if kindOf(n) == "identifier" {
		// The common case, rendered once per file.
		text := w.src[n.StartByte():n.EndByte()]
		for _, p := range w.typeParams {
			if p == string(text) {
				return ""
			}
		}
		if t, ok := w.typeTargets[string(text)]; ok {
			return t
		}
		name := string(text)
		t := ""
		if !predefinedTypes[name] && isIdentifierPath(name) {
			t = w.aliasedTarget(name)
		}
		if w.typeTargets == nil {
			w.typeTargets = map[string]string{}
		}
		w.typeTargets[name] = t
		return t
	}
	name, arity := w.typePath(n)
	if name == "" {
		return ""
	}
	if arity > 0 {
		name += "`" + strconv.Itoa(arity)
	}
	if strings.HasPrefix(name, globalPrefix) {
		return name
	}
	return w.aliasedTarget(name)
}

// globalPrefix marks a name written from the global namespace.
const globalPrefix = "global::"

// typePath returns the dotted name a type name node writes, without type arguments,
// and the arity of its last part.
func (w *astWalker) typePath(n *sitter.Node) (string, int) {
	if n == nil {
		return "", 0
	}
	switch kindOf(n) {
	case "identifier":
		if name := nodeText(n, w.src); isIdentifierPath(name) {
			return name, 0
		}
	case "generic_name":
		id := findChildByKind(n, "identifier")
		if id == nil {
			return "", 0
		}
		args := findChildByKind(n, "type_argument_list")
		arity := 1
		if args != nil {
			for i := uint(0); i < args.ChildCount(); i++ {
				if c, ok := args.ChildAt(i); ok && kindOf(&c) == "," {
					arity++
				}
			}
		}
		return nodeText(id, w.src), arity
	case "qualified_name":
		q, _ := w.typePath(n.ChildByFieldName("qualifier"))
		name, arity := w.typePath(n.ChildByFieldName("name"))
		if q != "" && name != "" {
			return q + "." + name, arity
		}
	case "alias_qualified_name":
		name, arity := w.typePath(n.ChildByFieldName("name"))
		alias := nodeText(n.ChildByFieldName("alias"), w.src)
		switch {
		case name == "":
		case alias == "global":
			return globalPrefix + name, arity
		case w.aliases[alias] != "":
			return alias + "." + name, arity
		}
	}
	return "", 0
}

// aliasedTarget substitutes a `using X = …` alias the name starts with. An alias of
// anything but a type name (a tuple, an array) names no one type and gives "".
func (w *astWalker) aliasedTarget(name string) string {
	if len(w.aliases) == 0 {
		return name
	}
	head, rest := name, ""
	if i := strings.IndexAny(name, ".`"); i >= 0 {
		head, rest = name[:i], name[i:]
	}
	path, ok := w.aliases[head]
	if !ok {
		return name
	}
	if i := strings.IndexByte(path, '<'); i >= 0 {
		args := path[i:]
		path = path[:i]
		if rest != "" || !strings.HasSuffix(args, ">") {
			return ""
		}
		depth, arity := 0, 1
		for j := 0; j < len(args); j++ {
			switch args[j] {
			case '<', '(', '[':
				depth++
			case '>', ')', ']':
				depth--
			case ',':
				if depth == 1 {
					arity++
				}
			}
			if depth == 0 && j < len(args)-1 {
				return "" // `Outer<A>.Inner`
			}
		}
		rest = "`" + strconv.Itoa(arity)
	}
	bare := strings.TrimPrefix(path, globalPrefix)
	if !isIdentifierPath(bare) {
		return ""
	}
	return path + rest
}
