package dartextractor

import (
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A closure's untyped parameter takes its type from the parameter the closure is
// passed to: `register((s) => s.save())` against `void register(void Function(Store
// s) cb)` gives s the type Store, as the Dart analyzer infers it. The walker records,
// per callable, the function types its parameters declare, and per closure argument
// which call slot it fills. The resolution pass joins the two once every file is
// known, because the callee is usually declared in another file. Nothing is guessed:
// the callee must resolve to exactly one declaration, the slot must declare a
// function type (inline, an initializing formal's field, or a non-generic typedef),
// its positional arity must equal the closure's, and a type naming a type parameter
// is left untyped.

// dartFunctionShape is a declared function type: the written types of its
// positional parameters, or the typedef name that holds them.
type dartFunctionShape struct {
	Params []string `json:"params,omitempty"`
	Inline bool     `json:"inline,omitempty"`
	Alias  string   `json:"alias,omitempty"`
}

// dartParamShape is one parameter of a callable whose declared type is a function
// type. Pos is its index among the positional parameters; a named one has Pos -1.
type dartParamShape struct {
	Name  string `json:"name"`
	Named bool   `json:"named,omitempty"`
	Pos   int    `json:"pos"`
	dartFunctionShape
}

const (
	propDartParams         = "_dart_params"
	propDartFunctionParams = "_dart_function_params"
)

// dartPositionalAndNamed splits a formal_parameter_list into its positional
// parameters, in order, and its named ones.
func dartPositionalAndNamed(list *sitter.Node, src []byte) (positional, named []*sitter.Node) {
	for _, c := range namedChildren(list) {
		switch kindOf(c) {
		case "formal_parameter":
			positional = append(positional, c)
		case "optional_formal_parameters":
			isNamed := strings.HasPrefix(strings.TrimSpace(c.Utf8Text(src)), "{")
			for _, p := range namedChildren(c) {
				if kindOf(p) != "formal_parameter" {
					continue
				}
				if isNamed {
					named = append(named, p)
				} else {
					positional = append(positional, p)
				}
			}
		}
	}
	return positional, named
}

// dartFormalName is the name a formal parameter binds, initializing formals
// included.
func dartFormalName(p *sitter.Node, src []byte) string {
	if cp := childOfKind(p, "constructor_param", "super_formal_parameter"); cp != nil {
		if id := childOfKind(cp, "identifier"); id != nil {
			return id.Utf8Text(src)
		}
		return ""
	}
	if id := p.ChildByFieldName("name"); id != nil {
		return id.Utf8Text(src)
	}
	if id := childOfKind(p, "identifier"); id != nil {
		return id.Utf8Text(src)
	}
	return ""
}

// dartFunctionTypeShape reads `R Function(A a, [B b])`: the positional parameter
// types, by their written spelling.
func dartFunctionTypeShape(fn *sitter.Node, src []byte) (dartFunctionShape, bool) {
	list := childOfKind(fn, "parameter_type_list")
	if list == nil {
		return dartFunctionShape{Inline: true}, true
	}
	var params []string
	add := func(n *sitter.Node) bool {
		typ := dartParameterTypeText(n, src)
		if typ == "" {
			return false
		}
		params = append(params, typ)
		return true
	}
	for _, c := range namedChildren(list) {
		switch kindOf(c) {
		case "normal_parameter_type":
			if !add(c) {
				return dartFunctionShape{}, false
			}
		case "optional_parameter_types":
			for _, o := range namedChildren(c) {
				if kindOf(o) != "optional_positional_parameter_types" {
					continue
				}
				for _, p := range namedChildren(o) {
					if kindOf(p) == "normal_parameter_type" && !add(p) {
						return dartFunctionShape{}, false
					}
				}
			}
		}
	}
	return dartFunctionShape{Params: params, Inline: true}, true
}

// dartParameterTypeText is the written type of a function type's parameter:
// `EditorState state` and a bare `EditorState` both give EditorState.
func dartParameterTypeText(n *sitter.Node, src []byte) string {
	if typed := childOfKind(n, "typed_identifier"); typed != nil {
		kids := namedChildren(typed)
		if len(kids) < 2 || kindOf(kids[len(kids)-1]) != "identifier" {
			return ""
		}
		return strings.TrimSpace(string(src[kids[0].StartByte():kids[len(kids)-2].EndByte()]))
	}
	return strings.TrimSpace(n.Utf8Text(src))
}

// dartOldStyleShape reads a function-typed formal `void cb(Store s)` or an
// old-style typedef's parameter list.
func dartOldStyleShape(list *sitter.Node, src []byte) (dartFunctionShape, bool) {
	positional, _ := dartPositionalAndNamed(list, src)
	params := make([]string, 0, len(positional))
	for _, p := range positional {
		typ := dartWrittenType(p, src)
		if typ == "" || childOfKind(p, "function_type", "formal_parameter_list", "constructor_param", "super_formal_parameter") != nil {
			return dartFunctionShape{}, false
		}
		params = append(params, typ)
	}
	return dartFunctionShape{Params: params, Inline: true}, true
}

// dartDeclaredFunctionShape is the function type a parameter or field declares:
// written inline, in the old function-typed form, or as a type name that may be a
// typedef (decided when the resolution pass finds the declaration).
func dartDeclaredFunctionShape(n *sitter.Node, src []byte) (dartFunctionShape, bool) {
	if fn := childOfKind(n, "function_type"); fn != nil {
		return dartFunctionTypeShape(fn, src)
	}
	if list := childOfKind(n, "formal_parameter_list"); list != nil {
		return dartOldStyleShape(list, src)
	}
	if childOfKind(n, "type_arguments") != nil {
		return dartFunctionShape{}, false
	}
	if alias := declaredReceiverType(n, src); alias != "" {
		return dartFunctionShape{Alias: alias}, true
	}
	return dartFunctionShape{}, false
}

// memberFunctionShapes indexes the class's fields whose declared type may be a
// function type, so an initializing formal `this.onTap` reads its field's type.
func (w *walker) memberFunctionShapes(body *sitter.Node) map[string]dartFunctionShape {
	out := map[string]dartFunctionShape{}
	seen := map[string]bool{}
	for _, n := range namedChildren(body) {
		if kindOf(n) != "declaration" {
			continue
		}
		for _, c := range namedChildren(n) {
			if kindOf(c) != "initialized_identifier_list" && kindOf(c) != "static_final_declaration_list" {
				continue
			}
			shape, ok := dartDeclaredFunctionShape(n, w.src)
			for _, name := range identifierNames(c, w.src) {
				if seen[name] || !ok {
					delete(out, name)
					seen[name] = true
					continue
				}
				seen[name] = true
				out[name] = shape
			}
		}
	}
	return out
}

// paramShapes records the parameters of a callable's signature that declare a
// function type.
func (w *walker) paramShapes(sig *sitter.Node) []dartParamShape {
	list := firstOfKind(sig, "formal_parameter_list")
	if list == nil {
		return nil
	}
	positional, named := dartPositionalAndNamed(list, w.src)
	var out []dartParamShape
	add := func(p *sitter.Node, pos int) {
		name := dartFormalName(p, w.src)
		if name == "" {
			return
		}
		var shape dartFunctionShape
		ok := false
		if cp := childOfKind(p, "constructor_param"); cp != nil {
			if childOfKind(cp, "this") != nil {
				shape, ok = w.fieldShapes[name]
			}
		} else if childOfKind(p, "super_formal_parameter") == nil {
			shape, ok = dartDeclaredFunctionShape(p, w.src)
		}
		if !ok {
			return
		}
		out = append(out, dartParamShape{Name: name, Named: pos < 0, Pos: pos, dartFunctionShape: shape})
	}
	for i, p := range positional {
		add(p, i)
	}
	for _, p := range named {
		add(p, -1)
	}
	return out
}

func (w *walker) recordParamShapes(props map[string]any, sig *sitter.Node) {
	if shapes := w.paramShapes(sig); len(shapes) > 0 {
		props[propDartParams] = shapes
	}
}

// typedefFunctionParams is a non-generic typedef's positional parameter types.
// The old form `typedef void H(A a)` is read only where the name precedes the
// parameter list directly, so a written return type is never taken for the name.
func typedefFunctionParams(n *sitter.Node, name string, src []byte) ([]string, bool) {
	if childOfKind(n, "type_parameters") != nil {
		return nil, false
	}
	if fn := childOfKind(n, "function_type"); fn != nil {
		shape, ok := dartFunctionTypeShape(fn, src)
		return shape.Params, ok
	}
	list := childOfKind(n, "formal_parameter_list")
	if list == nil {
		return nil, false
	}
	prev := list.PrevNamedSibling()
	if kindOf(prev) != "type_identifier" || prev.Utf8Text(src) != name {
		return nil, false
	}
	shape, ok := dartOldStyleShape(list, src)
	return shape.Params, ok
}

// recordClosureCallee notes the call a closure argument list belongs to, as the
// resolution pass will read it: the call target and whether it is an implicit or
// instance call.
func (b *bodyWalk) recordClosureCallee(args *sitter.Node, target string) {
	if args == nil || target == "" || strings.Contains(target, "|") {
		return
	}
	hasClosure := false
	for _, a := range namedChildren(args) {
		if childOfKind(a, "function_expression") != nil {
			hasClosure = true
			break
		}
	}
	if !hasClosure {
		return
	}
	flags := ""
	if b.implicitCalls[target] {
		flags += "i"
	}
	if b.instanceCalls[target] {
		flags += "n"
	}
	if b.closureCallees == nil {
		b.closureCallees = map[uintptr]string{}
	}
	b.closureCallees[args.Id()] = flags + "|" + target
}

// closureParamTypes types the untyped positional parameters of closure n from the
// call slot it fills. Each gets an inference expression the resolution pass
// evaluates; a parameter it cannot type stays untyped there.
func (w *walker) closureParamTypes(n *sitter.Node, b *bodyWalk, bindings *dartReceiverBindings) {
	if len(b.closureCallees) == 0 {
		return
	}
	arg := n.Parent()
	args := arg.Parent()
	if kindOf(args) != "arguments" {
		return
	}
	callee, ok := b.closureCallees[args.Id()]
	if !ok {
		return
	}
	slot := ""
	switch kindOf(arg) {
	case "argument":
		k := 0
		for _, a := range namedChildren(args) {
			if a.Id() == arg.Id() {
				break
			}
			if kindOf(a) == "argument" {
				k++
			}
		}
		slot = "#" + strconv.Itoa(k)
	case "named_argument":
		slot = identifierChild(childOfKind(arg, "label"), w.src)
	}
	if slot == "" {
		return
	}
	list := childOfKind(n, "formal_parameter_list")
	if list == nil {
		return
	}
	positional, _ := dartPositionalAndNamed(list, w.src)
	for i, p := range positional {
		kids := namedChildren(p)
		if len(kids) != 1 || kindOf(kids[0]) != "identifier" {
			continue
		}
		name := kids[0].Utf8Text(w.src)
		if strings.Trim(name, "_") == "" || bindings.seen[name] {
			continue
		}
		bindings.record(name, "@infer:@param{"+callee+"|"+slot+"|"+strconv.Itoa(i)+"/"+strconv.Itoa(len(positional))+"}")
	}
}

// closureParamType evaluates `@param{flags|target|slot|index/arity}`.
func (r *dartMemberResolver) closureParamType(spec string, from *facts.Fact) dartValueType {
	flags, rest, ok := strings.Cut(spec, "|")
	if !ok {
		return dartValueType{}
	}
	cut := strings.LastIndexByte(rest, '|')
	if cut < 0 {
		return dartValueType{}
	}
	position := rest[cut+1:]
	rest = rest[:cut]
	cut = strings.LastIndexByte(rest, '|')
	if cut < 0 {
		return dartValueType{}
	}
	target, slot := rest[:cut], rest[cut+1:]
	index, arity, ok := strings.Cut(position, "/")
	if !ok {
		return dartValueType{}
	}
	i, err1 := strconv.Atoi(index)
	n, err2 := strconv.Atoi(arity)
	if err1 != nil || err2 != nil || i < 0 || i >= n {
		return dartValueType{}
	}
	name := r.call(target, from, strings.Contains(flags, "i"), strings.Contains(flags, "n"), nil)
	entry := r.members[name]
	if entry.count != 1 || entry.fact == nil {
		return dartValueType{}
	}
	callee := entry.fact
	shapes, _ := callee.Props[propDartParams].([]dartParamShape)
	var shape *dartParamShape
	for k := range shapes {
		s := &shapes[k]
		if (strings.HasPrefix(slot, "#") && !s.Named && "#"+strconv.Itoa(s.Pos) == slot) || (!strings.HasPrefix(slot, "#") && s.Named && s.Name == slot) {
			shape = s
			break
		}
	}
	if shape == nil {
		return dartValueType{}
	}
	params, file := shape.Params, callee.File
	if !shape.Inline {
		td := r.typeNamed(shape.Alias, callee.File)
		if td == nil || td.PropString("dart_construct") != "typedef" {
			return dartValueType{}
		}
		aliased, ok := td.Props[propDartFunctionParams].([]string)
		if !ok {
			return dartValueType{}
		}
		params, file = aliased, td.File
	}
	if len(params) != n {
		return dartValueType{}
	}
	typ := params[i]
	if typ == "" || typ == "dynamic" || (shape.Inline && r.typeHasParameter(typ, callee)) {
		return dartValueType{}
	}
	return dartValueType{Name: typ, File: file}
}

// constructionCallee is the constructor `new Foo(...)` or `const Foo.named(...)`
// runs, spelled as a call target. A construction through an import prefix is left
// out.
func (w *walker) constructionCallee(n *sitter.Node, created string) string {
	if created == "" || strings.Contains(created, ".") {
		return ""
	}
	seenType := false
	for _, c := range namedChildren(n) {
		switch kindOf(c) {
		case "type_identifier":
			seenType = true
		case "identifier":
			if seenType {
				return created + "." + c.Utf8Text(w.src)
			}
		}
	}
	return created
}

// untypedClosureRoot reports a local's initializer read through a closure
// parameter its callee does not type. Such a local stays unknown, as a local read
// through any untyped parameter does; only the chain written inline is typed by a
// provider read alone.
func (r *dartMemberResolver) untypedClosureRoot(expr string, from *facts.Fact, locals map[string]dartLocalValue) bool {
	root := dartExpressionParts(strings.TrimPrefix(expr, "await "))[0]
	binding, ok := locals[root]
	if !ok || !strings.HasPrefix(binding.Expression, "@param{") || !strings.HasSuffix(binding.Expression, "}") {
		return false
	}
	return r.closureParamType(binding.Expression[len("@param{"):len(binding.Expression)-1], from).Name == ""
}
