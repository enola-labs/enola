package pythonextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// pytest runs a fixture for every test or fixture that takes a parameter of its name.
// The two never call each other in source, so without a relation between them a change
// to what a fixture calls reaches the fixture and none of its tests.

// Working props of linkFixtures, removed there.
const (
	// propFixtureName is the name a fixture is requested by.
	propFixtureName = "fixture_name"
	// propFixtureWants lists the names a test or fixture may take from a fixture.
	propFixtureWants = "fixture_wants"
)

// noteFixtures records what a function definition says about fixtures.
func noteFixtures(props map[string]any, def *sitter.Node, name string, decorators []string, src []byte) {
	isFixture := false
	for _, d := range decorators {
		isFixture = isFixture || lastComponent(d) == "fixture"
	}
	if !isFixture && !strings.HasPrefix(name, "test") {
		return
	}
	requested, wants := name, fixtureParams(def.ChildByFieldName("parameters"), src)
	if outer := def.Parent(); kindOf(outer) == "decorated_definition" {
		for i := uint(0); i < uint(outer.ChildCount()); i++ {
			call := firstChildOfKind(outer.Child(i), "call")
			if kindOf(outer.Child(i)) != "decorator" || call == nil {
				continue
			}
			args := call.ChildByFieldName("arguments")
			switch lastComponent(pyText(call.ChildByFieldName("function"), src)) {
			case "fixture":
				if n := plainStrings(keywordValue(args, "name", src), src); len(n) == 1 {
					requested = n[0]
				}
			case "usefixtures":
				wants = append(wants, plainStrings(args, src)...)
			case "parametrize":
				// The values come from the decorator, unless it passes them to a fixture.
				if args == nil || args.NamedChildCount() == 0 || keywordValue(args, "indirect", src) != nil {
					continue
				}
				for _, s := range plainStrings(args.NamedChild(0), src) {
					for _, given := range strings.Split(s, ",") {
						wants = slices.DeleteFunc(wants, func(w string) bool { return w == strings.TrimSpace(given) })
					}
				}
			}
		}
	}
	if isFixture {
		props[propFixtureName] = requested
	}
	if len(wants) > 0 {
		props[propFixtureWants] = wants
	}
}

// fixtureParams are the parameters pytest fills: the named ones without a default.
func fixtureParams(params *sitter.Node, src []byte) []string {
	if params == nil {
		return nil
	}
	var out []string
	for i := uint(0); i < uint(params.NamedChildCount()); i++ {
		c := params.NamedChild(i)
		if kindOf(c) == "typed_parameter" {
			c = c.NamedChild(0)
		}
		if kindOf(c) != "identifier" {
			continue
		}
		if n := pyText(c, src); n != "self" && n != "cls" {
			out = append(out, n)
		}
	}
	return out
}

func keywordValue(args *sitter.Node, name string, src []byte) *sitter.Node {
	if args == nil {
		return nil
	}
	for i := uint(0); i < uint(args.NamedChildCount()); i++ {
		if c := args.NamedChild(i); kindOf(c) == "keyword_argument" && pyText(c.ChildByFieldName("name"), src) == name {
			return c.ChildByFieldName("value")
		}
	}
	return nil
}

// plainStrings are the plain strings n is or directly holds.
func plainStrings(n *sitter.Node, src []byte) []string {
	if n == nil {
		return nil
	}
	if kindOf(n) == "string" {
		if c := firstChildOfKind(n, "string_content"); c != nil && firstChildOfKind(n, "interpolation") == nil {
			return []string{pyText(c, src)}
		}
		return nil
	}
	var out []string
	for i := uint(0); i < uint(n.NamedChildCount()); i++ {
		if c := n.NamedChild(i); kindOf(c) == "string" {
			out = append(out, plainStrings(c, src)...)
		}
	}
	return out
}

// linkFixtures adds an injects relation from each test and fixture to the fixtures it
// takes, found where pytest looks: the test's class, its file, then the conftest.py of
// its directory and of each directory above.
func linkFixtures(all []facts.Fact) {
	type scoped struct{ scope, name string }
	declared := map[scoped]string{}
	for i := range all {
		f := &all[i]
		if name := f.PropString(propFixtureName); f.Kind == facts.KindSymbol && name != "" {
			declared[scoped{f.Name[:strings.LastIndexByte(f.Name, '.')], name}] = f.Name
		}
	}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		wants := stringSliceProp(f.Props, propFixtureWants)
		f.DelProp(propFixtureWants)
		f.DelProp(propFixtureName)
		if len(wants) == 0 || len(declared) == 0 {
			continue
		}
		module := strings.TrimSuffix(f.File, ".py")
		var scopes []string
		for s := f.Name; len(s) > len(module); {
			s = s[:strings.LastIndexByte(s, '.')]
			scopes = append(scopes, s)
		}
		for dir := fileDir(f.File); ; dir = fileDir(dir) {
			if dir == "" || dir == "." {
				scopes = append(scopes, "conftest")
				break
			}
			scopes = append(scopes, dir+"/conftest")
		}
		for _, want := range wants {
			for _, scope := range scopes {
				// A fixture that takes its own name extends the one further out.
				if t := declared[scoped{scope, want}]; t != "" && t != f.Name {
					if !f.HasRelation(facts.RelInjects, t) {
						f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelInjects, Target: t})
					}
					break
				}
			}
		}
	}
}

// replacesByPath reports whether a call swaps out what a string argument names, as
// patch("shop.till.close") and monkeypatch.setattr("shop.till.close", fake) do. The
// path is then named and not called.
func replacesByPath(call *sitter.Node, src []byte) bool {
	fn := pyText(call.ChildByFieldName("function"), src)
	parts := strings.Split(fn, ".")
	switch last := parts[len(parts)-1]; last {
	case "patch":
		return true
	case "dict", "multiple":
		return len(parts) > 1 && parts[len(parts)-2] == "patch"
	case "setattr", "delattr", "setitem", "delitem":
		return len(parts) == 2 && strings.Contains(parts[0], "monkeypatch")
	}
	return false
}
