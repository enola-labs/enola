package swiftextractor

import (
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A protocol's associated type is satisfied by a type of its name nested in a
// conforming type (`typealias Parameters = NullParameters`, `enum Parameters`). The
// protocol's users reach it through the conformance (`E.Parameters`), so no source
// names it, and it read as unused. For a protocol the repository declares, the
// conformance is recorded as naming its witness: the protocol is the one the
// conformance's name binds to through scope (typeuses.go), and the witness is the
// type of the associated type's name nested in the conforming type. The protocol's
// associated types include those of the repository protocols it refines, at any
// depth (`protocol Derived: Slot` has Slot's `Value`). A protocol the
// repository does not declare is read from a table in the dead-code analysis.

// propAssociatedTypes lists, comma-separated and sorted, the associated types a
// Swift protocol declares.
const propAssociatedTypes = "associated_types"

// associatedTypeNames returns the sorted associatedtype names a protocol body declares.
func associatedTypeNames(body *sitter.Node, src []byte) []string {
	if body == nil {
		return nil
	}
	var names []string
	for i := uint(0); i < body.ChildCount(); i++ {
		c := body.Child(i)
		if kindOf(c) != "associatedtype_declaration" {
			continue
		}
		if id := findChildByKind(c, "type_identifier"); id != nil {
			names = append(names, strings.Trim(nodeText(id, src), "`"))
		}
	}
	sort.Strings(names)
	return names
}

// protocolAssociatedTypes returns each repository protocol's associated types: its
// own and, transitively, those of the repository protocols it refines.
func protocolAssociatedTypes(allFacts []facts.Fact, vis *swiftTypeVisibility, named *swiftNamedTypes) map[string][]string {
	own := map[string][]string{}     // protocol fact name -> the associated types it declares
	parents := map[string][]string{} // protocol fact name -> the repository protocols it refines
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		if s, _ := f.PropAny(propAssociatedTypes).(string); s != "" {
			own[f.Name] = strings.Split(s, ",")
		}
		if sk, _ := f.PropAny("symbol_kind").(string); sk == facts.SymbolInterface {
			for _, r := range f.Relations {
				if r.Kind == facts.RelImplements {
					if p := named.resolve(f, r.Target, vis); p != "" && p != f.Name {
						parents[f.Name] = append(parents[f.Name], p)
					}
				}
			}
		}
	}
	if len(own) == 0 {
		return nil
	}
	// A protocol has the associated types of the protocols it refines too
	// (`protocol Derived: Slot` has Slot's Value), and a conformance names only the
	// protocol it writes, so collect them transitively.
	assoc := map[string][]string{}
	var collect func(proto string, seen map[string]bool, into map[string]bool)
	collect = func(proto string, seen map[string]bool, into map[string]bool) {
		if seen[proto] {
			return
		}
		seen[proto] = true
		for _, a := range own[proto] {
			into[a] = true
		}
		for _, p := range parents[proto] {
			collect(p, seen, into)
		}
	}
	for proto := range parents {
		set := map[string]bool{}
		collect(proto, map[string]bool{}, set)
		if len(set) > 0 {
			names := make([]string, 0, len(set))
			for a := range set {
				names = append(names, a)
			}
			sort.Strings(names)
			assoc[proto] = names
		}
	}
	for proto, a := range own {
		if _, ok := assoc[proto]; !ok {
			assoc[proto] = a
		}
	}
	return assoc
}

// nameAssociatedTypeWitnesses adds a names edge from each conformance (a type, or an
// extension fact) to the nested types that witness the associated types of a
// protocol it conforms to.
func nameAssociatedTypeWitnesses(allFacts []facts.Fact, vis *swiftTypeVisibility, named *swiftNamedTypes) {
	assoc := protocolAssociatedTypes(allFacts, vis, named)
	if len(assoc) == 0 {
		return
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindSymbol {
			continue
		}
		sk, _ := f.PropAny("symbol_kind").(string)
		if sk != facts.SymbolStruct && sk != facts.SymbolClass && sk != facts.SymbolExtension {
			continue
		}
		var adds []string
		for _, r := range f.Relations {
			if r.Kind != facts.RelImplements {
				continue
			}
			proto := named.resolve(f, r.Target, vis)
			for _, a := range assoc[proto] {
				if a == "CodingKeys" {
					continue // markSynthesizedCodingKeys
				}
				if w := witnessOf(f, sk, a, named.forFile(f.File)); w != "" {
					adds = append(adds, w)
				}
			}
		}
		for _, w := range adds {
			if !f.HasRelation(facts.RelNames, w) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelNames, Target: w})
			}
		}
	}
}

// witnessOf returns the declared type named assoc nested in the conforming type of
// f, or "". An extension fact (`<dir>.<Path>+<Proto>`) names its type by the path
// the extension writes; when that is not the declared name, a nested extended type
// is found by its tail, when one declaration of the module ends so.
func witnessOf(f *facts.Fact, kind, assoc string, set *swiftNamedTypeSet) string {
	if kind != facts.SymbolExtension {
		if set.full[f.Name+"."+assoc] {
			return f.Name + "." + assoc
		}
		return ""
	}
	base, _, ok := strings.Cut(f.Name, "+")
	if !ok {
		return ""
	}
	if set.full[base+"."+assoc] {
		return base + "." + assoc
	}
	dir := ""
	for _, r := range f.Relations {
		if r.Kind == facts.RelDeclares {
			dir = r.Target
		}
	}
	short, found := strings.CutPrefix(base, dir+".")
	if dir == "" || !found {
		return ""
	}
	var hits []string
	for _, c := range set.tails["."+short+"."+assoc] {
		if strings.HasPrefix(c, dir+".") {
			hits = append(hits, c)
		}
	}
	if len(hits) == 1 {
		return hits[0]
	}
	return ""
}
