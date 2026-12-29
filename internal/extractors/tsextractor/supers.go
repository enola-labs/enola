package tsextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
)

// superCall returns the method a call written `super.method()` runs on the parent of
// the class being walked, or "".
func (w *tsBodyWalker) superCall(call *sitter.Node) string {
	fn := call.ChildByFieldName("function")
	if fn == nil || kindOf(w.kinds, fn) != "member_expression" {
		return ""
	}
	object, property := fn.ChildByFieldName("object"), fn.ChildByFieldName("property")
	if object == nil || kindOf(w.kinds, object) != "super" || kindOf(w.kinds, property) != "property_identifier" {
		return ""
	}
	// `super` is the parent of the nearest class, or an object literal's prototype.
	for n := call.Parent(); n != nil; n = n.Parent() {
		switch kindOf(w.kinds, n) {
		case "method_definition":
			if kindOf(w.kinds, n.Parent()) == "object" {
				return ""
			}
		case "class_declaration", "abstract_class_declaration", "class":
			// A class expression may have no name; one inside another class is not the
			// class being walked.
			if name := n.ChildByFieldName("name"); name != nil && nodeText(name, w.src) == w.className ||
				!insideClass(w.kinds, n) {
				return nodeText(property, w.src)
			}
			return ""
		}
	}
	return ""
}

func insideClass(kinds *tsutil.KindTable, n *sitter.Node) bool {
	for n = n.Parent(); n != nil; n = n.Parent() {
		if kindOf(kinds, n) == "class_body" {
			return true
		}
	}
	return false
}

// superBase names the class a class extends, for supercalls.Bind: the declaration the
// file sees under that name, else what the source writes, which names no fact.
func (c *extractCtx) superBase(kinds *tsutil.KindTable, node *sitter.Node) string {
	value := tsExtendsValue(kinds, node)
	if value == nil {
		return ""
	}
	name := nodeText(value, c.src)
	switch kindOf(kinds, value) {
	case "identifier":
		if t := c.values[name]; t != "" {
			return t
		}
		if t := c.importMap[name]; t != "" {
			return t
		}
		if c.typeNames == nil {
			c.typeNames = &typeNameCache{}
		}
		if c.typeNames.of(kinds, node, c.src)[name] {
			return c.dir + "." + name
		}
	case "member_expression": // `extends ns.Base`, on `import * as ns`
		object, property := value.ChildByFieldName("object"), value.ChildByFieldName("property")
		if object != nil && property != nil && kindOf(kinds, object) == "identifier" {
			if root := c.memberRoots[nodeText(object, c.src)]; root != "" {
				return root + "." + nodeText(property, c.src)
			}
		}
	}
	return name
}

// propSuperFrom is where a class's file takes its base class from, for bindBases, which
// removes it: a module specifier, or superFromObject.
const (
	propSuperFrom   = "super_from"
	superFromObject = "."
)

// superFrom returns where the file takes the class a class extends from: the module it
// imports or loads it from (`const { Base } = load("ext:web/base.js")`), superFromObject
// when it takes it off an object under its own name (`const Base = App.Classes.Base`),
// or "" for a name the file does not bind, which is a global's.
func (c *extractCtx) superFrom(kinds *tsutil.KindTable, node *sitter.Node) string {
	name := tsSuperclassName(kinds, node, c.src)
	if name == "" {
		return ""
	}
	for scope := node.Parent(); scope != nil; scope = scope.Parent() {
		if from, bound := c.scopeSource(kinds, scope, name); bound {
			return from
		}
	}
	return ""
}

// scopeSource finds the declaration of a name among a block's own statements and
// returns where its value comes from. bound is whether the block declares it.
func (c *extractCtx) scopeSource(kinds *tsutil.KindTable, scope *sitter.Node, name string) (from string, bound bool) {
	for i := range scope.NamedChildCount() {
		stmt := scope.NamedChild(i)
		if kindOf(kinds, stmt) == "import_statement" && importsName(kinds, stmt, name, c.src) {
			// As written: an alias may lead to generated typings, not to the source.
			return strings.Trim(nodeText(findChildByKind(kinds, stmt, "string"), c.src), "\"'"), true
		}
		if k := kindOf(kinds, stmt); k != "lexical_declaration" && k != "variable_declaration" {
			continue
		}
		for j := range stmt.NamedChildCount() {
			d := stmt.NamedChild(j)
			if kindOf(kinds, d) != "variable_declarator" {
				continue
			}
			target, value := d.ChildByFieldName("name"), d.ChildByFieldName("value")
			switch kindOf(kinds, target) {
			case "identifier":
				if nodeText(target, c.src) != name {
					continue
				}
				if kindOf(kinds, value) == "member_expression" {
					if nodeText(value.ChildByFieldName("property"), c.src) != name {
						return "", true
					}
					value = value.ChildByFieldName("object")
				} else if kindOf(kinds, value) != "call_expression" {
					return "", true
				}
				return c.valueSource(kinds, value), true
			case "object_pattern":
				for k := range target.NamedChildCount() {
					if p := target.NamedChild(k); kindOf(kinds, p) == "shorthand_property_identifier_pattern" && nodeText(p, c.src) == name {
						return c.valueSource(kinds, value), true
					}
				}
			}
		}
	}
	return "", false
}

// importsName reports whether an import statement binds a name: its default, or one it
// imports without renaming.
func importsName(kinds *tsutil.KindTable, stmt *sitter.Node, name string, src []byte) bool {
	clause := findChildByKind(kinds, stmt, "import_clause")
	if clause == nil {
		return false
	}
	if d := findChildByKind(kinds, clause, "identifier"); d != nil && nodeText(d, src) == name {
		return true
	}
	named := findChildByKind(kinds, clause, "named_imports")
	if named == nil {
		return false
	}
	for i := range named.NamedChildCount() {
		is := named.NamedChild(i)
		if kindOf(kinds, is) == "import_specifier" && is.ChildByFieldName("alias") == nil && nodeText(is.ChildByFieldName("name"), src) == name {
			return true
		}
	}
	return false
}

// valueSource names what an object a file takes a class off is: the module a call loads
// by its only argument, or superFromObject for a name or a member of one. An object
// imported from a module holds that module's classes, which bindBases cannot place.
func (c *extractCtx) valueSource(kinds *tsutil.KindTable, value *sitter.Node) string {
	switch kindOf(kinds, value) {
	case "call_expression":
		args := namedArgs(kinds, value.ChildByFieldName("arguments"))
		if len(args) == 1 && kindOf(kinds, args[0]) == "string" {
			return strings.Trim(nodeText(args[0], c.src), "\"'")
		}
	case "identifier", "member_expression":
		for kindOf(kinds, value) == "member_expression" {
			value = value.ChildByFieldName("object")
		}
		if kindOf(kinds, value) == "identifier" && c.imports.modules[nodeText(value, c.src)] == "" {
			return superFromObject
		}
	}
	return ""
}

// languageClasses are the classes JavaScript itself defines and code extends: taken off
// an object (`const { Error } = primordials`) they are still the language's.
var languageClasses = map[string]bool{
	"AggregateError": true, "Array": true, "ArrayBuffer": true, "Date": true, "Error": true,
	"EvalError": true, "Function": true, "Map": true, "Object": true, "Promise": true,
	"RangeError": true, "ReferenceError": true, "RegExp": true, "Set": true, "String": true,
	"SyntaxError": true, "TypeError": true, "URIError": true, "WeakMap": true, "WeakRef": true,
	"WeakSet": true,
}

// bindBases gives a class an implements relation to the class it extends, once every
// file is read. The name in the extends clause identifies nothing by itself, so only a
// base that resolves to a class of the repository gets one: by the name the file binds,
// else by where the file takes it from (superFrom). A class of that name is the base
// when the unresolved module path names its file, or when it is the only one and the
// file takes the name off an object of its own.
func bindBases(all []facts.Fact, barrels map[string]string) {
	isClass := func(f *facts.Fact) bool {
		return f.Kind == facts.KindSymbol && f.PropString("symbol_kind") == facts.SymbolClass
	}
	classes := map[string]bool{}
	byShort := map[string][]*facts.Fact{}
	for i := range all {
		if f := &all[i]; isClass(f) {
			classes[f.Name] = true
			short := f.Name[strings.LastIndexByte(f.Name, '.')+1:]
			byShort[short] = append(byShort[short], f)
		}
	}
	placed := func(f *facts.Fact, from string) string {
		super := f.PropString(superclassProp)
		if from == superFromObject && languageClasses[super] {
			return ""
		}
		base := ""
		for _, c := range byShort[super] {
			if c.Name == f.Name || from != superFromObject && !specifierNamesFile(from, c.File) {
				continue
			}
			if base != "" && base != c.Name {
				return ""
			}
			base = c.Name
		}
		return base
	}
	for i := range all {
		f := &all[i]
		if !isClass(f) {
			continue
		}
		from := f.PropString(propSuperFrom)
		f.DelProp(propSuperFrom)
		base := f.PropString(facts.PropSuperBase)
		if !classes[base] {
			base = barrels[base]
		}
		if !classes[base] && from != "" {
			if base = placed(f, from); base != "" {
				f.SetProp(facts.PropSuperBase, base) // for supercalls.Bind
			}
		}
		if classes[base] && base != f.Name && !f.HasRelation(facts.RelImplements, base) {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelImplements, Target: base})
		}
	}
}

// specifierNamesFile reports whether a module specifier nothing resolved still names a
// file: below its first segment, the alias or package, it spells the end of the file's
// path (`app/core/state/store` and frontend/src/app/core/state/store.ts). One segment
// alone is a name libraries share (`lib/Button`), so it counts only below an alias no
// package can be called (`~/store`, `@/store`, `ext:web/store`).
func specifierNamesFile(spec, file string) bool {
	first, rest, ok := strings.Cut(moduleStem(spec), "/")
	if !ok || strings.HasPrefix(first, ".") {
		return false
	}
	alias := strings.Trim(first, "~@") == "" || first[0] == '#' || strings.Contains(first, ":")
	if !alias && first[0] == '@' { // a scoped package: @scope/name/path
		if _, rest, ok = strings.Cut(rest, "/"); !ok {
			return false
		}
	}
	if !alias && !strings.Contains(rest, "/") {
		return false
	}
	return rest != "" && strings.HasSuffix("/"+moduleStem(file), "/"+rest)
}

// moduleStem is a module path as an import may spell it: no query, no source extension,
// no index file.
func moduleStem(p string) string {
	p, _, _ = strings.Cut(p, "?")
	for _, ext := range tsModuleExts {
		if s, ok := strings.CutSuffix(p, ext); ok {
			p = s
			break
		}
	}
	return strings.TrimSuffix(p, "/index")
}
