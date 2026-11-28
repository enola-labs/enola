package swiftextractor

import (
	"context"
	"os"
	"path/filepath"
	"slices"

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
// name does not. The pass runs in repositories that have shaders and no others.

// metalSink is a parameter whose value names a Metal function: the simple name of the
// function it belongs to, or of the type for an init, and the argument's label.
type metalSink struct{ callee, label string }

// metalAPISinks are the parameters of Metal's and SwiftUI's own API.
var metalAPISinks = map[metalSink]bool{
	{"makeFunction", "name"}:   true,
	{"ShaderFunction", "name"}: true,
}

// shaderLibraryType is SwiftUI's type whose dynamic members are shaders.
const shaderLibraryType = "ShaderLibrary"

// metalNameUse is a name a file gives to Metal, and where.
type metalNameUse struct {
	line int
	name string
}

// recordMetalFunctions adds facts.PropMetalFunctions to the symbols of swiftFiles.
func recordMetalFunctions(ctx context.Context, repoPath string, files, swiftFiles []string, all []facts.Fact) {
	if !slices.ContainsFunc(files, cfamily.IsMetal) {
		return
	}
	perFile := parallel.MapFiles(ctx, swiftFiles, func(relFile string) []metalNameUse {
		src, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(relFile)))
		if err != nil {
			return nil
		}
		return metalNameUses(src)
	})
	uses := map[string][]metalNameUse{}
	for i, u := range perFile {
		if len(u) > 0 {
			uses[swiftFiles[i]] = u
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

// metalNameUses are the names a source gives to Metal.
func metalNameUses(src []byte) []metalNameUse {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(swift.Language())); err != nil {
		return nil
	}
	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil
	}
	defer tree.Close()
	w := &metalHostWalker{src: src}
	w.walk(tree.RootNode())
	return w.uses
}

type metalHostWalker struct {
	src  []byte
	uses []metalNameUse
}

func (w *metalHostWalker) walk(node *sitter.Node) {
	switch kindOf(node) {
	case "call_expression":
		w.call(node)
	case "navigation_expression":
		// ShaderLibrary.ripple, whether called or passed on.
		if member := navMember(node, w.src); member != "" && member != "bundle" && member != "default" &&
			w.isLibrary(node.ChildByFieldName("target")) {
			w.use(node, member)
		}
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		w.walk(node.Child(i))
	}
}

// call records the literal a call gives to a sink.
func (w *metalHostWalker) call(node *sitter.Node) {
	callee := firstNamedChild(node)
	subscript := isSubscriptCall(node, w.src)
	for _, arg := range callArguments(node) {
		label, value := argumentLabel(arg, w.src), arg.ChildByFieldName("value")
		name := plainString(value, w.src)
		if name == "" {
			continue
		}
		if subscript {
			if label == "dynamicMember" && w.isLibrary(callee) {
				w.use(arg, name)
			}
		} else if metalAPISinks[metalSink{calleeSimpleName(callee, w.src), label}] {
			w.use(arg, name)
		}
	}
}

func (w *metalHostWalker) use(at *sitter.Node, name string) {
	w.uses = append(w.uses, metalNameUse{line: int(at.StartPosition().Row) + 1, name: name})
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
