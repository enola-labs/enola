package cppextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

func cppSmartPointee(raw string) string {
	raw = normalizeCppSignature(raw)
	for _, prefix := range []string{"std::shared_ptr<", "std::unique_ptr<"} {
		if !strings.HasPrefix(raw, prefix) || !strings.HasSuffix(raw, ">") {
			continue
		}
		target := strings.TrimSuffix(strings.TrimPrefix(raw, prefix), ">")
		target = strings.TrimPrefix(target, "const ")
		if target != "" && !strings.ContainsAny(target, "<>,*& ") {
			return target
		}
	}
	return ""
}

func (w *astWalker) receiverExpressionType(node *sitter.Node) string {
	if node == nil {
		return ""
	}
	switch kindOf(w.kinds, node) {
	case "identifier":
		return w.receiverTypes[nodeText(node, w.src)]
	case "parenthesized_expression":
		return w.receiverExpressionType(firstNamedChild(node))
	case "call_expression":
		fn := node.ChildByFieldName("function")
		name, kind, root := calleeInfo(w.kinds, fn, w.src)
		if name == "" {
			return ""
		}
		switch kind {
		case calleeQualified:
			if !systemNamespaces[root] {
				return root + "::" + name + callMark
			}
		case calleePlain:
			return name + callMark
		case calleeField:
			if receiver := w.receiverExpressionType(fn.ChildByFieldName("argument")); receiver != "" {
				return receiver + cppReceiverSeparator(fn, w.src) + name + callMark
			}
		}
	}
	return ""
}

func cppReceiverSeparator(field *sitter.Node, src []byte) string {
	if op := field.ChildByFieldName("operator"); op != nil && nodeText(op, src) == "->" {
		return "->::"
	}
	return "::"
}

type cppFieldIndex map[string]*facts.Fact

func newCppFieldIndex(all []facts.Fact) cppFieldIndex {
	out := cppFieldIndex{}
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			out[all[i].Name] = &all[i]
		}
	}
	return out
}

// Nested C++ classes can name an outer class's static members. An outer instance
// field needs an object, so it cannot supply the receiver here.
func (fields cppFieldIndex) receiver(caller *facts.Fact, field string, bases baseIndex, types typeIndex, visibility *includeVisibility) string {
	owner, _, ok := cutLast(caller.Name, "::")
	if !ok {
		return ""
	}
	outer := false
	for owner != "" {
		candidates := append([]string{owner}, bases.ancestors(owner)...)
		var found string
		for _, class := range candidates {
			f := fields[class]
			if f == nil {
				continue
			}
			if outer && !slices.Contains(f.PropStrings("cpp_static_fields"), field) {
				if fields[class+"::"+field] != nil {
					return ""
				}
				continue
			}
			declared, _ := f.PropAny(facts.PropFieldTypes).(map[string]string)
			if typ := declared[field]; typ != "" {
				dir := types.resolve(typ, sourceDir(f), visibility, nil)
				if dir == "" {
					return ""
				}
				canonical := types.canonical(dir, typ)
				if found != "" && found != canonical {
					return ""
				}
				found = canonical
				if class == owner {
					break
				}
			} else if fields[class+"::"+field] != nil {
				return ""
			}
		}
		if found != "" {
			return found
		}
		owner, _, ok = cutLast(owner, "::")
		if !ok {
			break
		}
		outer = true
	}
	return ""
}
