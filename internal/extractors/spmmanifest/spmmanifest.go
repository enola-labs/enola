// Package spmmanifest reads the targets a Swift Package Manager manifest
// (Package.swift) declares. It parses and emits no facts: the Swift extractor turns
// the targets into modules and dependencies, and the C/C++ extractor uses them to
// give a SwiftPM C target's sources, header directory included, the one module the
// target is.
package spmmanifest

import (
	"path"
	"path/filepath"
	"strings"

	swift "github.com/enola-labs/enola/internal/extractors/swiftextractor/grammar"
	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Target kinds, the name of the call that declares the target.
const (
	KindTarget     = "target"
	KindExecutable = "executableTarget"
	KindTest       = "testTarget"
	KindMacro      = "macro"
	KindPlugin     = "plugin"
	KindSystemLib  = "systemLibrary"
	KindBinary     = "binaryTarget"
)

// Target is a target declared in a Package.swift manifest.
type Target struct {
	Name string
	Kind string // the declaring call: target, executableTarget, testTarget, plugin, ...
	// Dir is the module directory, repo-relative: the target's `path:` when the
	// manifest gives one, else SwiftPM's default for its kind.
	Dir  string
	Deps []Dep
	Line int
	// Sources, Exclude and PublicHeaders are the `sources:`, `exclude:` and
	// `publicHeadersPath:` arguments, relative to Dir; empty when absent or not a
	// literal.
	Sources       []string
	Exclude       []string
	PublicHeaders string
	// TestOnly marks a library target that ships in no product and that only test
	// code depends on: test support whatever its name says.
	TestOnly bool
}

// Contains reports whether the files directly in dir (repo-relative) can belong to
// the target: dir is the target's directory or under it, no `exclude:` entry covers
// it, and, when the target lists `sources:`, an entry covers it or it is the
// public headers directory.
func (t Target) Contains(dir string) bool {
	if dir == t.Dir {
		return true
	}
	rel, ok := strings.CutPrefix(dir, t.Dir+"/")
	if !ok {
		return false
	}
	under := func(p string) bool { return rel == p || strings.HasPrefix(rel, p+"/") }
	for _, e := range t.Exclude {
		if under(cleanEntry(e)) {
			return false
		}
	}
	if len(t.Sources) == 0 {
		return true
	}
	headers := cleanEntry(t.PublicHeaders)
	if headers == "." {
		headers = "include"
	}
	if under(headers) {
		return true
	}
	for _, s := range t.Sources {
		s = cleanEntry(s)
		// An entry may name a file, whose directory then holds one of the sources.
		if s == "." || under(s) || (path.Ext(s) != "" && path.Dir(s) == rel) {
			return true
		}
	}
	return false
}

func cleanEntry(p string) string { return path.Clean(filepath.ToSlash(p)) }

// IsTest reports whether the target is a testTarget.
func (t Target) IsTest() bool { return t.Kind == KindTest }

// IsTestCode reports a target of test code: a test target, or a library whose name
// says it supports tests (VaporTesting, LibTestSupport), wherever the manifest puts
// its directory.
// A library no product exports and only test code depends on is test code too.
func (t Target) IsTestCode() bool {
	return t.IsTest() || t.TestOnly || t.Kind == KindTarget && facts.IsSPMTestSupportTargetName(t.Name)
}

// Dep is one element of a target's `dependencies:` array.
type Dep struct {
	Name     string // target name, or product name
	External bool   // a .product(...): another package's
}

// Manifest is a parsed Package.swift.
type Manifest struct {
	Package string
	Targets []Target
}

var kinds = tsutil.KindsFor(swift.Language())

func kindOf(node *sitter.Node) string { return kinds.Of(node) }

// Parse reads the targets of the manifest at manifestRel (repo-relative). ok is
// false when the source has no Package(...) call.
func Parse(src []byte, manifestRel string) (m Manifest, ok bool) {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(swift.Language())); err != nil {
		return Manifest{}, false
	}
	tree := parser.Parse(src, nil)
	if tree == nil {
		return Manifest{}, false
	}
	defer tree.Close()
	return targets(tree.RootNode(), src, manifestRel)
}

// targets reads every target a manifest declares: the elements of the
// `Package(targets: [...])` literal, then, in source order, those added to the
// Package binding afterwards with `<binding>.targets.append(contentsOf: [...])`,
// `<binding>.targets.append(.target(...))` or `<binding>.targets += [...]`,
// wherever they sit (an `if` that adds server-only targets included). A name
// declared twice keeps its first declaration.
func targets(root *sitter.Node, src []byte, manifestRel string) (Manifest, bool) {
	pkgCall := findPackageCall(root, src)
	if pkgCall == nil {
		return Manifest{}, false
	}
	args := callValueArguments(pkgCall)
	if args == nil {
		return Manifest{}, false
	}
	pkgDir := factpath.Dir(manifestRel)
	m := Manifest{Package: argString(args, "name", src)}

	elems := arrayElements(argValue(args, "targets", src))
	if binding := packageBinding(pkgCall, src); binding != "" {
		walkAppendedTargets(root, binding, src, &elems)
	}

	seen := make(map[string]bool, len(elems))
	for _, elem := range elems {
		t, ok := targetOf(elem, src, pkgDir)
		if !ok || seen[t.Name] {
			continue
		}
		seen[t.Name] = true
		m.Targets = append(m.Targets, t)
	}
	if exported, ok := productTargets(root, pkgCall, args, src); ok {
		markTestOnly(m.Targets, exported)
	}
	return m, true
}

// productTargets is the set of target names the manifest's products export. ok is
// false when the products are not all known: none declared (a package that says
// nothing about what ships, whose libraries may be the code its tests test), a
// `products:` value that is not an array literal, or products added to the
// Package binding later.
func productTargets(root, pkgCall, args *sitter.Node, src []byte) (map[string]bool, bool) {
	exported := map[string]bool{}
	if v := argValue(args, "products", src); v != nil {
		if kindOf(v) != "array_literal" {
			return nil, false
		}
		for _, p := range arrayElements(v) {
			if kindOf(p) != "call_expression" {
				return nil, false
			}
			pArgs := callValueArguments(p)
			names := argStrings(pArgs, "targets", src)
			if tv := argValue(pArgs, "targets", src); tv != nil && (kindOf(tv) != "array_literal" || len(names) != len(arrayElements(tv))) {
				return nil, false
			}
			for _, n := range names {
				exported[n] = true
			}
		}
	}
	if binding := packageBinding(pkgCall, src); binding != "" && mentionsMember(root, binding, "products", src) {
		return nil, false
	}
	return exported, len(exported) > 0
}

// markTestOnly sets TestOnly on every library target that no product exports and
// that has dependents, all of them test code. A dependent marked here counts as
// test code for the targets it depends on, so the marking runs to a fixpoint.
func markTestOnly(ts []Target, exported map[string]bool) {
	for changed := true; changed; {
		changed = false
		for i := range ts {
			t := &ts[i]
			if t.Kind != KindTarget || t.TestOnly || exported[t.Name] {
				continue
			}
			dependents, prod := 0, false
			for _, d := range ts {
				for _, dep := range d.Deps {
					if dep.External || dep.Name != t.Name {
						continue
					}
					dependents++
					if !d.IsTestCode() {
						prod = true
					}
				}
			}
			if dependents > 0 && !prod {
				t.TestOnly = true
				changed = true
			}
		}
	}
}

// mentionsMember reports whether `<binding>.<member>` appears anywhere under node.
func mentionsMember(node *sitter.Node, binding, member string, src []byte) bool {
	if node == nil {
		return false
	}
	if kindOf(node) == "navigation_expression" && navigationSuffix(node, src) == member {
		if base := node.ChildByFieldName("target"); base != nil && kindOf(base) == "simple_identifier" && text(base, src) == binding {
			return true
		}
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if mentionsMember(node.Child(i), binding, member, src) {
			return true
		}
	}
	return false
}

// targetOf reads one `.target(...)`-style element of a targets array.
func targetOf(elem *sitter.Node, src []byte, pkgDir string) (Target, bool) {
	if kindOf(elem) != "call_expression" {
		return Target{}, false
	}
	callName := memberCallName(elem, src)
	switch callName {
	case KindTarget, KindExecutable, KindTest, KindMacro, KindPlugin, KindSystemLib, KindBinary:
	default:
		return Target{}, false
	}
	tArgs := callValueArguments(elem)
	if tArgs == nil {
		return Target{}, false
	}
	name := argString(tArgs, "name", src)
	if name == "" {
		return Target{}, false
	}
	t := Target{
		Name: name,
		Kind: callName,
		Dir:  TargetDir(pkgDir, callName, name, argString(tArgs, "path", src)),
		Line: int(elem.StartPosition().Row) + 1,

		Sources:       argStrings(tArgs, "sources", src),
		Exclude:       argStrings(tArgs, "exclude", src),
		PublicHeaders: argString(tArgs, "publicHeadersPath", src),
	}
	if depsArr := argValue(tArgs, "dependencies", src); depsArr != nil {
		t.Deps = parseDeps(depsArr, src)
	}
	return t, true
}

// TargetDir is a target's module directory, repo-relative: its `path:` when the
// manifest gives one, else SwiftPM's default, `Tests/<name>` for a testTarget,
// `Plugins/<name>` for a plugin and `Sources/<name>` for every other kind.
func TargetDir(pkgDir, kind, name, dir string) string {
	if dir != "" {
		return filepath.ToSlash(filepath.Join(pkgDir, dir))
	}
	switch kind {
	case KindTest:
		return factpath.Join(pkgDir, "Tests", name)
	case KindPlugin:
		return factpath.Join(pkgDir, "Plugins", name)
	}
	return factpath.Join(pkgDir, "Sources", name)
}

// parseDeps reads a target's `dependencies:` array. Each element is a bare string
// ("Foo"), a `.product(name:package:)` (external), or a
// `.target(name:)`/`.byName(name:)` (internal-by-name).
func parseDeps(arr *sitter.Node, src []byte) []Dep {
	var deps []Dep
	for _, elem := range arrayElements(arr) {
		switch kindOf(elem) {
		case "line_string_literal":
			if name := stringLiteralText(elem, src); name != "" {
				deps = append(deps, Dep{Name: name})
			}
		case "call_expression":
			member := memberCallName(elem, src)
			name := argString(callValueArguments(elem), "name", src)
			if name == "" {
				continue
			}
			deps = append(deps, Dep{Name: name, External: member == "product"})
		}
	}
	return deps
}

// packageBinding is the name the Package(...) call is bound to
// (`let package = Package(...)` gives "package"), or "".
func packageBinding(pkgCall *sitter.Node, src []byte) string {
	decl := pkgCall.Parent()
	if decl == nil || kindOf(decl) != "property_declaration" {
		return ""
	}
	if v := decl.ChildByFieldName("value"); v == nil || v.StartByte() != pkgCall.StartByte() || v.EndByte() != pkgCall.EndByte() {
		return ""
	}
	pat := decl.ChildByFieldName("name")
	if pat == nil {
		return ""
	}
	if id := pat.ChildByFieldName("bound_identifier"); id != nil {
		return text(id, src)
	}
	return ""
}

// walkAppendedTargets appends to elems, in source order, the target elements
// added to `<binding>.targets` after the Package literal.
func walkAppendedTargets(node *sitter.Node, binding string, src []byte, elems *[]*sitter.Node) {
	if node == nil {
		return
	}
	switch kindOf(node) {
	case "call_expression":
		if nav := firstNamedChild(node); nav != nil && kindOf(nav) == "navigation_expression" &&
			navigationSuffix(nav, src) == "append" && isBindingTargets(nav.ChildByFieldName("target"), binding, src) {
			for _, arg := range namedChildren(callValueArguments(node), "value_argument") {
				v := arg.ChildByFieldName("value")
				if v == nil {
					continue
				}
				if label := arg.ChildByFieldName("name"); label != nil {
					if argLabelText(label, src) == "contentsOf" {
						*elems = append(*elems, arrayElements(v)...)
					}
					continue
				}
				*elems = append(*elems, v)
			}
			return
		}
	case "assignment":
		if op := node.ChildByFieldName("operator"); op != nil && text(op, src) == "+=" {
			if t := node.ChildByFieldName("target"); t != nil && isBindingTargets(firstNamedChild(t), binding, src) {
				*elems = append(*elems, arrayElements(node.ChildByFieldName("result"))...)
				return
			}
		}
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		walkAppendedTargets(node.Child(i), binding, src, elems)
	}
}

// isBindingTargets reports whether node is the expression `<binding>.targets`.
func isBindingTargets(node *sitter.Node, binding string, src []byte) bool {
	if node == nil || kindOf(node) != "navigation_expression" || navigationSuffix(node, src) != "targets" {
		return false
	}
	base := node.ChildByFieldName("target")
	return base != nil && kindOf(base) == "simple_identifier" && text(base, src) == binding
}

// navigationSuffix is the member name of a navigation_expression (`a.b` gives "b").
func navigationSuffix(nav *sitter.Node, src []byte) string {
	suffix := nav.ChildByFieldName("suffix")
	if suffix == nil {
		return ""
	}
	if id := suffix.ChildByFieldName("suffix"); id != nil {
		return text(id, src)
	}
	return ""
}

// --- tree-sitter helpers ---

func text(node *sitter.Node, src []byte) string { return tsutil.Text(node, src) }

// namedChildren returns node's direct children of the given kind.
func namedChildren(node *sitter.Node, kind string) []*sitter.Node {
	var out []*sitter.Node
	if node == nil {
		return out
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); kindOf(c) == kind {
			out = append(out, c)
		}
	}
	return out
}

// findPackageCall returns the first `Package(...)` call_expression in the tree.
func findPackageCall(node *sitter.Node, src []byte) *sitter.Node {
	if node == nil {
		return nil
	}
	if kindOf(node) == "call_expression" {
		if callee := firstNamedChild(node); callee != nil &&
			(kindOf(callee) == "simple_identifier" || kindOf(callee) == "identifier") &&
			text(callee, src) == "Package" {
			return node
		}
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if found := findPackageCall(node.Child(i), src); found != nil {
			return found
		}
	}
	return nil
}

// callValueArguments returns the value_arguments node of a call_expression.
func callValueArguments(call *sitter.Node) *sitter.Node {
	if call == nil {
		return nil
	}
	if suffix := findChildByKind(call, "call_suffix"); suffix != nil {
		return findChildByKind(suffix, "value_arguments")
	}
	return findChildByKind(call, "value_arguments")
}

// argValue returns the value node of the labeled argument `label` within a
// value_arguments node, or nil.
func argValue(valueArgs *sitter.Node, label string, src []byte) *sitter.Node {
	if valueArgs == nil {
		return nil
	}
	for i := uint(0); i < uint(valueArgs.ChildCount()); i++ {
		arg := valueArgs.Child(i)
		if kindOf(arg) != "value_argument" {
			continue
		}
		nameNode := arg.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		if argLabelText(nameNode, src) == label {
			if v := arg.ChildByFieldName("value"); v != nil {
				return v
			}
			// Fall back: the value is the last named child after the label.
			return lastNamedChildExcept(arg, nameNode)
		}
	}
	return nil
}

// argString returns the string value of labeled argument `label`, or "".
func argString(valueArgs *sitter.Node, label string, src []byte) string {
	return stringLiteralText(argValue(valueArgs, label, src), src)
}

// argStrings returns the string elements of the array argument `label`.
func argStrings(valueArgs *sitter.Node, label string, src []byte) []string {
	var out []string
	for _, e := range arrayElements(argValue(valueArgs, label, src)) {
		if s := stringLiteralText(e, src); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// argLabelText returns the identifier text of a value_argument_label node.
func argLabelText(nameNode *sitter.Node, src []byte) string {
	if nameNode == nil {
		return ""
	}
	if id := findFirstIdentifier(nameNode); id != nil {
		return text(id, src)
	}
	return strings.TrimSpace(text(nameNode, src))
}

// memberCallName returns the called member/function name of a call_expression:
// the trailing identifier of an implicit-member callee (`.target` -> "target"),
// or a bare identifier callee (`Package` -> "Package").
func memberCallName(call *sitter.Node, src []byte) string {
	callee := firstNamedChild(call)
	if callee == nil {
		return ""
	}
	switch kindOf(callee) {
	case "simple_identifier", "identifier":
		return text(callee, src)
	case "prefix_expression":
		if t := callee.ChildByFieldName("target"); t != nil {
			return text(t, src)
		}
		if id := findFirstIdentifier(callee); id != nil {
			return text(id, src)
		}
	}
	return ""
}

// stringLiteralText returns the unquoted text of a line_string_literal node (its
// `text` field), or "" for nil / empty / non-string nodes.
func stringLiteralText(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	if kindOf(node) == "line_string_literal" {
		if t := node.ChildByFieldName("text"); t != nil {
			return text(t, src)
		}
		// Empty string literal "" has no text child.
		return strings.Trim(text(node, src), `"`)
	}
	return ""
}

// arrayElements returns the element expression nodes of an array_literal.
func arrayElements(arr *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	if arr == nil || kindOf(arr) != "array_literal" {
		return out
	}
	for i := uint(0); i < uint(arr.ChildCount()); i++ {
		if c := arr.Child(i); c.IsNamed() {
			out = append(out, c)
		}
	}
	return out
}

// lastNamedChildExcept returns the last named child of node that is not `except`
// (compared by source span).
func lastNamedChildExcept(node, except *sitter.Node) *sitter.Node {
	var last *sitter.Node
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if c.IsNamed() && (c.StartByte() != except.StartByte() || c.EndByte() != except.EndByte()) {
			last = c
		}
	}
	return last
}

func findChildByKind(node *sitter.Node, kind string) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); kindOf(c) == kind {
			return c
		}
	}
	return nil
}

func firstNamedChild(node *sitter.Node) *sitter.Node {
	if node == nil {
		return nil
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		if c := node.Child(i); c.IsNamed() {
			return c
		}
	}
	return nil
}

func findFirstIdentifier(node *sitter.Node) *sitter.Node {
	if node == nil {
		return nil
	}
	switch kindOf(node) {
	case "identifier", "simple_identifier", "type_identifier":
		return node
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		c := node.Child(i)
		if !c.IsNamed() {
			continue
		}
		if found := findFirstIdentifier(c); found != nil {
			return found
		}
	}
	return nil
}
