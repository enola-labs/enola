package cppextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// A wrapper inheriting its type parameter inherits the concrete argument at a
// use site: BufferWithOwnMemory<WriteBuffer> exposes WriteBuffer's members.
// The specialization stays in the lookup index; it is not an extra declaration.
func (w *astWalker) recordBaseParameters(f *facts.Fact, node *sitter.Node) {
	if len(w.templateParams) > 0 {
		f.SetProp("type_parameters", append([]string{}, w.templateParams[len(w.templateParams)-1]...))
	}
	clause := findChildByKind(w.kinds, node, "base_class_clause")
	if clause == nil {
		return
	}
	bindings := map[string][]string{}
	for i := range clause.NamedChildCount() {
		base := clause.NamedChild(i)
		if kindOf(w.kinds, base) != "template_type" {
			continue
		}
		args := base.ChildByFieldName("arguments")
		if args == nil {
			args = findChildByKind(w.kinds, base, "template_argument_list")
		}
		if args == nil {
			continue
		}
		var names []string
		for j := range args.NamedChildCount() {
			name := strings.TrimSpace(nodeText(args.NamedChild(j), w.src))
			if name == "" || strings.ContainsAny(name, "<>&* ,()[]") {
				names = nil
				break
			}
			names = append(names, name)
		}
		if len(names) > 0 {
			bindings[simpleTypeName(base, w.src)] = names
		}
	}
	if len(bindings) > 0 {
		f.SetProp("template_bases", bindings)
	}
}

func instantiateBaseParameters(out baseIndex, all []facts.Fact, types typeIndex, visibility *includeVisibility) baseIndex {
	classes := map[string]*facts.Fact{}
	for i := range all {
		if all[i].Kind == facts.KindSymbol {
			classes[all[i].Name] = &all[i]
		}
	}
	for i := range all {
		f := &all[i]
		bindings, _ := f.PropAny("template_bases").(map[string][]string)
		for base, args := range bindings {
			dir := types.resolve(base, sourceDir(f), visibility, nil)
			if dir == "" {
				continue
			}
			canonical := types.canonical(dir, base)
			declaration := classes[canonical]
			if declaration == nil {
				continue
			}
			parameters := declaration.PropStrings("type_parameters")
			if len(parameters) != len(args) {
				continue
			}
			resolved := map[string]string{}
			for j, arg := range args {
				dir := types.resolve(arg, sourceDir(f), visibility, nil)
				if dir != "" {
					resolved[parameters[j]] = types.canonical(dir, arg)
				}
			}
			if len(resolved) != len(args) {
				continue
			}
			var identities []string
			for _, parameter := range parameters {
				identities = append(identities, resolved[parameter])
			}
			specialized := canonical + "<" + strings.Join(identities, ",") + ">"
			var bases []string
			for _, r := range declaration.Relations {
				if r.Kind != facts.RelImplements {
					continue
				}
				if slices.Contains(parameters, r.Target) {
					if target := resolved[r.Target]; target != "" {
						bases = append(bases, target)
					}
				} else if dir := types.resolve(r.Target, sourceDir(declaration), visibility, nil); dir != "" {
					bases = append(bases, types.canonical(dir, r.Target))
				}
			}
			if len(bases) == 0 {
				continue
			}
			out[specialized] = bases
			for j, existing := range out[f.Name] {
				if existing == canonical {
					out[f.Name][j] = specialized
				}
			}
		}
	}
	return out
}
