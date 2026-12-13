package swiftextractor

import (
	"bytes"
	"regexp"
	"sort"
	"strings"
	"sync"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// Declarations the compiler or the linker enters, never a call by name.
//
//   - @_cdecl("x") exports a function under the C symbol x, for C callers or for a
//     @_silgen_name("x") declaration elsewhere; @_silgen_name("x") on a function
//     with a body does the same. Nothing in Swift names it, so it is an entry
//     point, like @main. It carries c_symbol.
//   - An operator function (`static func + (lhs:rhs:)`) is reached by the syntax of
//     an expression, not by its name.
//   - The build… static methods of a @resultBuilder type are what the compiler
//     rewrites a builder closure into.
//   - callAsFunction is what calling a value of its type (`shout("x")`) runs, and
//     an appendInterpolation method of a StringInterpolation type is what an
//     interpolation segment (`"\(path)"`) runs. Neither is written by name at the
//     call site.
//
// Each is framework_registered, the prop the dead-code detector already reads for
// what a runtime enters. A @_silgen_name("x") declaration without a body is a
// Swift name for x: a call to it is a call to the function that exports x, and is
// bound to it once every call is resolved (bindSilgenCalls).

// propCSymbol is the C symbol a function is exported under.
const propCSymbol = "c_symbol"

// propResultBuilder marks a @resultBuilder type.
const propResultBuilder = "result_builder"

var (
	cdeclRe    = regexp.MustCompile(`@_cdecl\(\s*"([^"]+)"\s*\)`)
	silgenRe   = regexp.MustCompile(`@_silgen_name\(\s*"([^"]+)"\s*\)`)
	silgenDecl = regexp.MustCompile(`@_silgen_name\(\s*"([^"]+)"\s*\)(?:\s*@\w+(?:\([^)]*\))?|\s*(?:public|internal|private|fileprivate|package))*\s*func\s+(\w+)`)
)

// markCompilerEntered marks f, the function or method named name, when the
// compiler or the linker enters it.
func markCompilerEntered(f *facts.Fact, name string, modifiers *sitter.Node, src []byte) {
	if isOperatorName(name) {
		f.SetProp("operator", true)
		f.SetProp("framework_registered", true)
		return
	}
	if isSyntaxEntered(name, f.PropString("receiver")) {
		f.SetProp("framework_registered", true)
		return
	}
	if modifiers == nil {
		return
	}
	text := nodeText(modifiers, src)
	for _, re := range []*regexp.Regexp{cdeclRe, silgenRe} {
		if m := re.FindStringSubmatch(text); m != nil {
			f.SetProp(propCSymbol, m[1])
			f.SetProp("framework_registered", true)
			return
		}
	}
}

// isSyntaxEntered reports a method the compiler calls for a piece of syntax: a
// call on a value runs callAsFunction, an interpolation segment runs the
// interpolation type's appendInterpolation.
func isSyntaxEntered(name, receiver string) bool {
	switch name {
	case "callAsFunction":
		return receiver != ""
	case "appendInterpolation":
		return strings.HasSuffix(receiver, "StringInterpolation")
	}
	return false
}

// isOperatorName reports a function name made of operator characters.
func isOperatorName(name string) bool {
	if name == "" {
		return false
	}
	c := name[0]
	return !isIdentStart(c) && c != '`'
}

// markResultBuilderMethods marks the build… methods of every @resultBuilder type.
func markResultBuilderMethods(allFacts []facts.Fact) {
	builders := map[string]bool{}
	for _, f := range allFacts {
		if f.Kind == facts.KindSymbol && f.PropBool(propResultBuilder) {
			builders[f.Name] = true
		}
	}
	if len(builders) == 0 {
		return
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol || f.PropString("symbol_kind") != facts.SymbolMethod {
			continue
		}
		if builders[ownerOf(f.Name)] && strings.HasPrefix(lastDotComponent(f.Name), "build") {
			f.SetProp("framework_registered", true)
		}
	}
}

// silgenAlias is a bodiless @_silgen_name declaration: the Swift name a module
// calls and the symbol it stands for.
type silgenAlias struct {
	module, name, symbol string
}

// silgenAliases collects the bodiless @_silgen_name declarations of each file, as
// the parallel file walk reads them.
type silgenAliases struct {
	mu     sync.Mutex
	byFile map[string][]silgenAlias
}

// note records the bodiless declarations src makes, for the file in module.
func (s *silgenAliases) note(relFile, module string, src []byte) {
	if !bytes.Contains(src, []byte("@_silgen_name")) {
		return
	}
	m := codeMask(src)
	var found []silgenAlias
	for _, loc := range silgenDecl.FindAllSubmatchIndex(src, -1) {
		if !m[loc[0]] {
			continue
		}
		if _, bodiless := bodilessFuncEnd(src, m, loc[3]); !bodiless {
			continue
		}
		found = append(found, silgenAlias{module: module, name: string(src[loc[4]:loc[5]]), symbol: string(src[loc[2]:loc[3]])})
	}
	if len(found) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byFile == nil {
		s.byFile = map[string][]silgenAlias{}
	}
	s.byFile[relFile] = found
}

// bindSilgenCalls rebinds each call to a bodiless @_silgen_name declaration, which
// the walk wrote as a call to <module>.<name> (the declaration has no symbol), to
// the function that exports its symbol, when one function in the snapshot does.
func bindSilgenCalls(allFacts []facts.Fact, aliases *silgenAliases) {
	if len(aliases.byFile) == 0 {
		return
	}
	exporters := map[string][]string{}
	for _, f := range allFacts {
		if sym := f.PropString(propCSymbol); sym != "" && f.Kind == facts.KindSymbol {
			exporters[sym] = append(exporters[sym], f.Name)
		}
	}
	files := make([]string, 0, len(aliases.byFile))
	for file := range aliases.byFile {
		files = append(files, file)
	}
	sort.Strings(files)
	rebind := map[string]string{}
	for _, file := range files {
		for _, a := range aliases.byFile[file] {
			if names := exporters[a.symbol]; len(names) == 1 {
				rebind[a.module+"."+a.name] = names[0]
			}
		}
	}
	if len(rebind) == 0 {
		return
	}
	for i := range allFacts {
		f := &allFacts[i]
		for j, r := range f.Relations {
			if r.Kind != facts.RelCalls {
				continue
			}
			if to, ok := rebind[r.Target]; ok && !f.HasRelation(facts.RelCalls, to) {
				f.Relations[j].Target = to
			}
		}
	}
}
