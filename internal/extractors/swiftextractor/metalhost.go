package swiftextractor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	swift "github.com/enola-labs/enola/internal/extractors/swiftextractor/grammar"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A Metal function reaches Swift as a string, or as a member of SwiftUI's dynamic
// ShaderLibrary:
//
//	library.makeFunction(name: "scale_values")
//	ShaderLibrary.bundle(.module).ripple(.float(t))
//
// Each name is recorded on the symbol that writes it (facts.PropMetalFunctions), and
// the swift-metal binder binds it to the one function of that name. Only a name in
// reach of one of Metal's own APIs counts; a string that happens to equal a kernel's
// name does not. A function that passes a parameter on to such an API makes that
// parameter one too (init(fragmentFunctionName:) of a filter class), so the name is
// recorded where it is written, however many functions hand it along. The pass runs in
// repositories that have shaders and no others.

// metalSink is a parameter whose value names a Metal function: the simple name of the
// function it belongs to, or of the type for an init or subscript, and the label its
// argument is written with (_0 for the first argument when it has none).
type metalSink struct{ callee, label string }

// metalAPISinks are the parameters of Metal's and SwiftUI's own API.
var metalAPISinks = []metalSink{
	{"makeFunction", "name"},
	{"ShaderFunction", "name"},
	{shaderLibraryType, dynamicMember},
}

const (
	// shaderLibraryType is SwiftUI's type whose dynamic members are shaders.
	shaderLibraryType = "ShaderLibrary"
	dynamicMember     = "dynamicMember"
)

// metalNameUse is a literal a file gives to a parameter, and where.
type metalNameUse struct {
	line int
	name string
	to   metalSink
}

// metalFlow is a parameter a function passes on to another.
type metalFlow struct{ from, to metalSink }

// metalFileNames is what a file gives and passes on.
type metalFileNames struct {
	uses  []metalNameUse
	flows []metalFlow
}

// recordMetalFunctions adds facts.PropMetalFunctions to the symbols of swiftFiles.
func recordMetalFunctions(ctx context.Context, repoPath string, files, swiftFiles []string, all []facts.Fact) {
	if !slices.ContainsFunc(files, cfamily.IsMetal) {
		return
	}
	perFile := parallel.MapFiles(ctx, swiftFiles, func(relFile string) metalFileNames {
		src, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(relFile)))
		if err != nil {
			return metalFileNames{}
		}
		return metalNamesIn(src)
	})
	sinks := metalSinks(perFile)
	uses := map[string][]metalNameUse{}
	for i, f := range perFile {
		for _, u := range f.uses {
			if sinks[u.to] {
				uses[swiftFiles[i]] = append(uses[swiftFiles[i]], u)
			}
		}
	}
	if len(uses) == 0 {
		return
	}
	symbols := map[string][]int{}
	for i := range all {
		if all[i].Kind == facts.KindSymbol && len(uses[all[i].File]) > 0 {
			symbols[all[i].File] = append(symbols[all[i].File], i)
		}
	}
	for file, us := range uses {
		for _, u := range us {
			if i := innermostSymbol(all, symbols[file], u.line); i >= 0 {
				all[i].AddPropStrings(facts.PropMetalFunctions, u.name)
			}
		}
	}
}

// metalSinks are the parameters that reach Metal's API, however many functions on.
func metalSinks(perFile []metalFileNames) map[metalSink]bool {
	into := map[metalSink][]metalSink{}
	for _, f := range perFile {
		for _, fl := range f.flows {
			into[fl.to] = append(into[fl.to], fl.from)
		}
	}
	sinks := map[metalSink]bool{}
	stack := slices.Clone(metalAPISinks)
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !sinks[s] {
			sinks[s] = true
			stack = append(stack, into[s]...)
		}
	}
	return sinks
}

// innermostSymbol is the index of the shortest of a file's symbols that spans a line,
// or -1.
func innermostSymbol(all []facts.Fact, symbols []int, line int) int {
	best := -1
	for _, i := range symbols {
		f := &all[i]
		if line < f.Line || line > f.EndLine {
			continue
		}
		if best < 0 || f.EndLine-f.Line < all[best].EndLine-all[best].Line {
			best = i
		}
	}
	return best
}

// metalNamesIn reads a source's literals and flows.
func metalNamesIn(src []byte) metalFileNames {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(swift.Language())); err != nil {
		return metalFileNames{}
	}
	tree := parser.Parse(src, nil)
	if tree == nil {
		return metalFileNames{}
	}
	defer tree.Close()
	w := &metalHostWalker{src: src}
	w.walk(tree.RootNode())
	return w.out
}

type metalHostWalker struct {
	src    []byte
	out    metalFileNames
	types  []metalHostType
	params map[string]metalSink // the enclosing function's parameters, by their inner name
}

// metalHostType is an enclosing type and the class it inherits, as written.
type metalHostType struct{ name, super string }

func (w *metalHostWalker) walk(node *sitter.Node) {
	switch kindOf(node) {
	case "class_declaration":
		w.types = append(w.types, w.typeOf(node))
		defer func() { w.types = w.types[:len(w.types)-1] }()
	case "function_declaration":
		if name := node.ChildByFieldName("name"); name != nil {
			defer w.enter(node, swiftIdentifier(name, w.src))()
		}
	case "init_declaration", "subscript_declaration":
		defer w.enter(node, w.enclosing().name)()
	case "call_expression":
		w.call(node)
	case "navigation_expression":
		w.member(node)
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.walk(node.Child(i))
	}
}

func (w *metalHostWalker) typeOf(node *sitter.Node) metalHostType {
	var t metalHostType
	if name := node.ChildByFieldName("name"); name != nil {
		t.name = lastDotComponent(nodeText(name, w.src))
	}
	if inherit := findChildByKind(node, "inheritance_specifier"); inherit != nil {
		t.super = simpleTypeName(inherit.ChildByFieldName("inherits_from"), w.src)
	}
	return t
}

func (w *metalHostWalker) enclosing() metalHostType {
	if len(w.types) == 0 {
		return metalHostType{}
	}
	return w.types[len(w.types)-1]
}

// enter reads a function's parameters, and returns what leaves it. A nested function
// sees its own parameters and, under the names they do not take, the outer ones.
func (w *metalHostWalker) enter(node *sitter.Node, callee string) func() {
	outer := w.params
	w.params = map[string]metalSink{}
	for k, v := range outer {
		w.params[k] = v
	}
	n := 0
	var last *metalSink
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		switch kindOf(c) {
		case "parameter":
			last = nil
			name := c.ChildByFieldName("name")
			if name == nil {
				n++
				continue
			}
			label := nodeText(name, w.src)
			if ext := c.ChildByFieldName("external_name"); ext != nil {
				label = nodeText(ext, w.src)
			}
			last = &metalSink{callee, positional(label, n)}
			w.params[swiftIdentifier(name, w.src)] = *last
			n++
		case "line_string_literal":
			// The parameter's default value.
			if s := plainString(c, w.src); s != "" && last != nil {
				w.use(c, s, *last)
			}
		}
	}
	return func() { w.params = outer }
}

// positional is a parameter's label, or its position when it has none.
func positional(label string, n int) string {
	if label == "_" {
		return "_" + strconv.Itoa(n)
	}
	return label
}

// call records what a call's or subscript's arguments give.
func (w *metalHostWalker) call(node *sitter.Node) {
	callee := w.calleeOf(node)
	if callee == "" {
		return
	}
	for i, arg := range callArguments(node) {
		to := metalSink{callee, positional(argumentLabel(arg, w.src), i)}
		value := arg.ChildByFieldName("value")
		if value == nil {
			continue
		}
		if name := plainString(value, w.src); name != "" {
			w.use(arg, name, to)
		} else if kindOf(value) == "simple_identifier" {
			if from, ok := w.params[swiftIdentifier(value, w.src)]; ok {
				w.out.flows = append(w.out.flows, metalFlow{from, to})
			}
		}
	}
}

// calleeOf is the name a sink of a call's callee goes by.
func (w *metalHostWalker) calleeOf(node *sitter.Node) string {
	callee := firstNamedChild(node)
	if callee == nil {
		return ""
	}
	if isSubscriptCall(node, w.src) {
		if w.isLibrary(callee) {
			return shaderLibraryType
		}
		return calleeSimpleName(callee, w.src)
	}
	name := calleeSimpleName(callee, w.src)
	if name != "init" || kindOf(callee) != "navigation_expression" {
		return name
	}
	target := callee.ChildByFieldName("target")
	switch text := nodeText(target, w.src); text {
	case "super":
		return w.enclosing().super
	case "self", "Self":
		return w.enclosing().name
	default:
		return lastDotComponent(text)
	}
}

// member records Type.name, which names a shader when Type is a shader library:
// ShaderLibrary.ripple, whether called or passed on.
func (w *metalHostWalker) member(node *sitter.Node) {
	name, target := navMember(node, w.src), node.ChildByFieldName("target")
	switch {
	case name == "" || target == nil:
	case w.isLibrary(target):
		if name != "bundle" && name != "default" {
			w.use(node, name, metalSink{shaderLibraryType, dynamicMember})
		}
	case kindOf(target) == "simple_identifier" && isCapitalized(nodeText(target, w.src)):
		w.use(node, name, metalSink{nodeText(target, w.src), dynamicMember})
	}
}

func (w *metalHostWalker) use(at *sitter.Node, name string, to metalSink) {
	w.out.uses = append(w.out.uses, metalNameUse{line: int(at.StartPosition().Row) + 1, name: name, to: to})
}

// isLibrary reports an expression that is a shader library: ShaderLibrary, its
// default, one of a bundle, or one constructed.
func (w *metalHostWalker) isLibrary(node *sitter.Node) bool {
	if node == nil {
		return false
	}
	switch kindOf(node) {
	case "simple_identifier":
		return nodeText(node, w.src) == shaderLibraryType
	case "navigation_expression":
		return navMember(node, w.src) == "default" && w.isLibrary(node.ChildByFieldName("target"))
	case "call_expression":
		callee := firstNamedChild(node)
		if callee == nil || isSubscriptCall(node, w.src) {
			return false
		}
		if kindOf(callee) == "navigation_expression" {
			return navMember(callee, w.src) == "bundle" && w.isLibrary(callee.ChildByFieldName("target"))
		}
		return kindOf(callee) == "simple_identifier" && w.isLibrary(callee)
	}
	return false
}

// navMember is the member a navigation expression ends in.
func navMember(node *sitter.Node, src []byte) string {
	suffix := node.ChildByFieldName("suffix")
	if suffix == nil {
		return ""
	}
	if id := suffix.ChildByFieldName("suffix"); id != nil {
		return swiftIdentifier(id, src)
	}
	return ""
}

// calleeSimpleName is the name a call's callee ends in.
func calleeSimpleName(callee *sitter.Node, src []byte) string {
	if callee == nil {
		return ""
	}
	switch kindOf(callee) {
	case "simple_identifier":
		return swiftIdentifier(callee, src)
	case "navigation_expression":
		return navMember(callee, src)
	}
	return ""
}

// callArguments are a call's or subscript's value_argument nodes.
func callArguments(call *sitter.Node) []*sitter.Node {
	suffix := findChildByKind(call, "call_suffix")
	if suffix == nil {
		return nil
	}
	args := findChildByKind(suffix, "value_arguments")
	if args == nil {
		return nil
	}
	var out []*sitter.Node
	for i := uint(0); i < uint(args.ChildCount()); i++ {
		if a := args.Child(i); kindOf(a) == "value_argument" {
			out = append(out, a)
		}
	}
	return out
}

// argumentLabel is a value_argument's label, "_" when it has none.
func argumentLabel(arg *sitter.Node, src []byte) string {
	if lbl := arg.ChildByFieldName("name"); lbl != nil {
		if id := findFirstIdentifier(lbl, src); id != nil {
			return swiftIdentifier(id, src)
		}
	}
	return "_"
}

// plainString is the text of a string literal with no interpolation, else "".
func plainString(node *sitter.Node, src []byte) string {
	if node == nil || kindOf(node) != "line_string_literal" || node.NamedChildCount() != 1 {
		return ""
	}
	if t := node.ChildByFieldName("text"); t != nil {
		return nodeText(t, src)
	}
	return ""
}
