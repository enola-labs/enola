package cppextractor

import (
	"slices"
	"strings"
	"unicode"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A base class written with a scope (`public ext::Message`) is the type that scope
// holds. Bound by its last name alone it is whichever type of the project bears that
// name, which for a base from a library the project does not hold is a stranger.

// relScopeAlias is the provisional relation a module holds for each name its
// namespaces take from another scope, "scope::name=target": a using-declaration
// (`using impl::Base;`) or a namespace alias. qualifyBases reads and drops it.
const relScopeAlias = "scope_alias"

func (w *astWalker) recordScopeAlias(node *sitter.Node) {
	if w.lang != langCpp || w.anonDepth > 0 || len(w.typeStack) > 0 {
		return
	}
	var name string
	target := node.NamedChild(node.NamedChildCount() - 1)
	if alias := node.ChildByFieldName("name"); alias != nil {
		name = nodeText(alias, w.src)
	} else if kindOf(w.kinds, target) == "qualified_identifier" && len(w.nsStack) > 0 {
		_, name = splitQualified(w.kinds, target, w.src)
	}
	if name == "" || target == nil {
		return
	}
	w.pushOwner(w.moduleOwner())
	w.addOwnerEdge(relScopeAlias, w.qualify(name)+"="+strings.Join(strings.Fields(nodeText(target, w.src)), ""))
	w.popOwner()
}

// scopeAliases lists the relScopeAlias relations of a module.
func scopeAliases(f *facts.Fact) []facts.Relation {
	var out []facts.Relation
	for _, r := range f.Relations {
		if r.Kind == relScopeAlias {
			out = append(out, r)
		}
	}
	return out
}

// writtenBase is a qualified base as written, without template arguments and spaces:
// `ns::Base<int>::Inner` is ns::Base::Inner. A leading `::` is kept.
func writtenBase(node *sitter.Node, src []byte) string {
	var b strings.Builder
	depth := 0
	for _, r := range nodeText(node, src) {
		switch {
		case r == '<':
			depth++
		case r == '>':
			depth--
		case depth == 0 && !unicode.IsSpace(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// qualifyBases binds every base written with a scope to the type it names, as C++
// looks the scope up: from the innermost scope of the class outwards. One that names
// no type of the project stays as written.
func qualifyBases(allFacts []facts.Fact, types typeIndex, visibility *includeVisibility) {
	var b *baseScopes
	aliases := map[string][]scopeAlias{}
	for i := range allFacts {
		if f := &allFacts[i]; f.Kind == facts.KindModule {
			f.Relations = slices.DeleteFunc(f.Relations, func(r facts.Relation) bool {
				if name, target, ok := strings.Cut(r.Target, "="); ok && r.Kind == relScopeAlias {
					aliases[name] = append(aliases[name], scopeAlias{f.Name, target})
				}
				return r.Kind == relScopeAlias
			})
		}
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		for j, r := range f.Relations {
			if r.Kind != facts.RelImplements || strings.Contains(r.Target, ".") || !strings.Contains(r.Target, "::") {
				continue
			}
			if b == nil {
				b = newBaseScopes(allFacts, types, visibility)
				b.aliases = aliases
			}
			if class := b.resolve(f, r.Target); class != "" {
				f.Relations[j].Target = class
			}
		}
	}
}

type baseScopes struct {
	types      typeIndex
	visibility *includeVisibility
	// suffixes maps the qualified name of each type, and every scoped suffix of it,
	// to the facts that bear it.
	suffixes map[string][]string
	// aliases holds the names the namespaces take from another scope, by the name
	// qualified.
	aliases map[string][]scopeAlias
}

type scopeAlias struct{ dir, target string }

func newBaseScopes(allFacts []facts.Fact, types typeIndex, visibility *includeVisibility) *baseScopes {
	b := &baseScopes{types: types, visibility: visibility, suffixes: map[string][]string{}}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		switch f.PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolStruct:
			qualified, _ := strings.CutPrefix(f.Name, factpath.Dir(f.File)+".")
			for strings.Contains(qualified, "::") {
				if !slices.Contains(b.suffixes[qualified], f.Name) {
					b.suffixes[qualified] = append(b.suffixes[qualified], f.Name)
				}
				_, qualified, _ = strings.Cut(qualified, "::")
			}
		}
	}
	return b
}

// resolve names the type that the base written in class f means, or "".
func (b *baseScopes) resolve(f *facts.Fact, written string) string {
	source := sourceDir(f)
	if first, _, _ := strings.Cut(written, "::"); slices.Contains(f.PropStrings("type_parameters"), first) {
		return ""
	}
	qualified, _ := strings.CutPrefix(f.Name, source+".")
	scopes := strings.Split(qualified, "::")
	if class := b.lookup(scopes[:len(scopes)-1], written, source, 0); class != "" || strings.HasPrefix(written, "::") {
		return class
	}
	// A using-directive opens a namespace the walker does not know about.
	found := ""
	for _, class := range b.suffixes[written] {
		dir, _, _ := cutFactDir(class)
		if !b.visibility.mayReach(source, dir) {
			continue
		}
		if found != "" {
			return ""
		}
		found = class
	}
	return found
}

// lookup finds the type written means inside scopes, from the innermost outwards. Where
// a scope does not declare it, it or a scope in it may be a name taken from elsewhere.
func (b *baseScopes) lookup(scopes []string, written, source string, depth int) string {
	name, global := strings.CutPrefix(written, "::")
	if global {
		scopes = nil
	}
	parts := strings.Split(name, "::")
	for n := len(scopes); n >= 0; n-- {
		if class := b.exactly(strings.Join(append(scopes[:n:n], name), "::"), source); class != "" {
			return class
		}
		if len(b.aliases) == 0 || depth > 3 {
			continue
		}
		for k := len(parts); k > 0; k-- {
			scope := append(scopes[:n:n], parts[:k]...)
			for _, alias := range b.aliases[strings.Join(scope, "::")] {
				if !b.visibility.mayReach(source, alias.dir) {
					continue
				}
				target := strings.Join(append([]string{alias.target}, parts[k:]...), "::")
				if class := b.lookup(scope[:len(scope)-1], target, source, depth+1); class != "" {
					return class
				}
			}
		}
	}
	return ""
}

// exactly names the type in sight of source whose qualified name is name.
func (b *baseScopes) exactly(name, source string) string {
	dir := b.types.resolve(name, source, b.visibility, nil)
	if dir == "" {
		return ""
	}
	if class := b.types.canonical(dir, name); class == dir+"."+name {
		return class
	}
	return ""
}
