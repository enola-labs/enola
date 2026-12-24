// The handler of a file route.
//
// Nuxt and SvelteKit route by file: `pages/home.vue` is the page at /home, and
// `routes/article/[slug]/+page.svelte` the one at /article/[slug]. The route fact
// names the file. What serves it is the component the file declares, and for
// SvelteKit also the `load` beside it, in +page.server.js or +page.js, which the
// framework calls before the component renders and which is where the page's data
// comes from.
//
// A SvelteKit page also takes the form actions its +page.server file exports in
// `actions`: each is a POST to the page, the default one at the page's path and a
// named one at `?/<name>`, which is where most of a form-driven app's writes are.
package tsextractor

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// segmentComponentTypes are the route types a component serves: the page, and the
// segment files Next.js renders around or instead of it (layout, loading, error,
// template, not-found), each a component its file default-exports.
var segmentComponentTypes = map[string]bool{
	"page": true, "layout": true, "loading": true, "error": true, "template": true, "not-found": true,
}

// isPagesAPIRoute reports whether f is a Next.js Pages Router API route (pages/api/),
// an endpoint its file's default export serves, as a page is served by its component.
func isPagesAPIRoute(f facts.Fact) bool {
	return f.PropString("framework") == "nextjs" && f.PropString("router") == "pages" && f.PropString("type") == "route"
}

// fileRouteFrameworks are the frameworks whose page routes are named by file.
var fileRouteFrameworks = map[string]bool{"nuxt": true, "sveltekit": true, "nextjs": true}

// svelteKitLoadFiles are the files beside a +page.svelte that may declare its load.
var svelteKitLoadFiles = []string{"+page.server.ts", "+page.server.js", "+page.ts", "+page.js"}

// bindFileRouteHandlers adds handled_by to each page route: the component its file
// declares, and a SvelteKit page's load. The component is the function the file
// tags as one (a Next.js page exports generateMetadata beside it), or else the
// file's one exported function.
//
// A page that re-exports a named component as its default (`export { X as default }
// from '…'`, or `import { X } from '…'; export default X`), from a feature's barrel,
// is served by X wherever the barrel chain declares it; reach holds the barrels.
func bindFileRouteHandlers(allFacts []facts.Fact, reach []*fileReach) {
	var byFile map[string]*fileReach
	var components map[string]string // file -> its one exported function, "" when several
	var tagged map[string]string     // file -> its one function tagged a component
	var loads map[string]string      // file -> the load it declares
	var defaults map[string]string   // file -> the function it default-exports
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind != facts.KindRoute || !fileRouteFrameworks[f.PropString("framework")] ||
			!segmentComponentTypes[f.PropString("type")] && !isPagesAPIRoute(*f) {
			continue
		}
		if components == nil {
			components, tagged, loads, defaults = map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
			for j := range allFacts {
				s := &allFacts[j]
				if s.Kind != facts.KindSymbol || s.PropString("symbol_kind") != facts.SymbolFunc || !s.PropBool("exported") {
					continue
				}
				if prior, seen := components[s.File]; seen && prior != s.Name {
					components[s.File] = ""
				} else {
					components[s.File] = s.Name
				}
				if s.PropString("web_component") == "component" {
					if prior, seen := tagged[s.File]; seen && prior != s.Name {
						tagged[s.File] = ""
					} else {
						tagged[s.File] = s.Name
					}
				}
				if facts.ShortName(s.Name) == "load" {
					loads[s.File] = s.Name
				}
				if s.PropBool(propDefaultExport) {
					defaults[s.File] = s.Name
				}
			}
		}
		target, ok := tagged[f.File]
		if !ok {
			target = components[f.File]
		}
		if from := f.PropString(propDefaultFrom); from != "" {
			f.DelProp(propDefaultFrom)
			if target == "" {
				target = defaults[from]
			}
		}
		if named := f.PropString(propDefaultNamed); named != "" {
			f.DelProp(propDefaultNamed)
			if target == "" {
				if byFile == nil {
					byFile = map[string]*fileReach{}
					for _, r := range reach {
						if r != nil {
							byFile[r.file] = r
						}
					}
				}
				file, name, _ := strings.Cut(named, "\x00")
				found := map[string]bool{}
				for _, k := range newExportIndex(byFile).resolve(file, name) {
					found[symbolOf(k)] = true
				}
				if len(found) == 1 {
					for s := range found {
						target = s
					}
				}
			}
		}
		if target != "" {
			f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelHandledBy, Target: target})
		}
		if f.PropString("framework") != "sveltekit" {
			continue
		}
		dir := factpath.Dir(f.File)
		for _, name := range svelteKitLoadFiles {
			if target := loads[dir+"/"+name]; target != "" && !f.HasRelation(facts.RelHandledBy, target) {
				f.Relations = append(f.Relations, facts.Relation{Kind: facts.RelHandledBy, Target: target})
			}
		}
	}
}

// svelteKitActionFiles are the files beside a +page.svelte that may export its actions.
var svelteKitActionFiles = []string{"+page.server.ts", "+page.server.js"}

// svelteKitActionRoutes returns a POST route per form action of each SvelteKit page,
// handled by the action. Its type is "action": the page's own form posts it, so like
// the page it is no server route another service calls.
func svelteKitActionRoutes(allFacts []facts.Fact) []facts.Fact {
	var actions map[string][]facts.Fact // file -> the actions it exports
	var out []facts.Fact
	done := map[string]bool{} // a page directory, whose +page.svelte and +page.js are both routes
	for i := range allFacts {
		page := &allFacts[i]
		if page.Kind != facts.KindRoute || page.PropString("type") != "page" ||
			page.PropString("framework") != "sveltekit" || !strings.HasPrefix(factpath.Base(page.File), "+page.") {
			continue
		}
		if actions == nil {
			actions = map[string][]facts.Fact{}
			for _, s := range allFacts {
				if s.Kind != facts.KindSymbol || s.PropString("symbol_kind") != facts.SymbolFunc {
					continue
				}
				if i := strings.LastIndex(s.Name, ".actions."); i >= 0 && !strings.Contains(s.Name[i+len(".actions."):], ".") {
					actions[s.File] = append(actions[s.File], s)
				}
			}
		}
		dir := factpath.Dir(page.File)
		if done[dir] {
			continue
		}
		done[dir] = true
		for _, file := range svelteKitActionFiles {
			for _, action := range actions[dir+"/"+file] {
				name := page.Name
				if short := facts.ShortName(action.Name); short != "default" {
					name += "?/" + short
				}
				out = append(out, facts.Fact{
					Kind: facts.KindRoute,
					Name: name,
					File: action.File,
					Line: action.Line,
					Props: map[string]any{
						"method":    "POST",
						"type":      "action",
						"router":    "sveltekit",
						"language":  "typescript",
						"framework": "sveltekit",
					},
					Relations: []facts.Relation{{Kind: facts.RelHandledBy, Target: action.Name}},
				})
			}
		}
	}
	return out
}

// isVerbFileRoute reports whether f is a route whose file serves one handler per
// exported verb: a Next.js App Router route.ts or a SvelteKit +server endpoint.
func isVerbFileRoute(f facts.Fact) bool {
	if f.Kind != facts.KindRoute {
		return false
	}
	switch f.PropString("framework") {
	case "nextjs":
		return f.PropString("type") == "route" && f.PropString("router") == "app"
	case "sveltekit":
		return f.PropString("type") == "server"
	}
	return false
}

// fileRouteVerbs splits each Next.js App Router route.ts and SvelteKit +server
// endpoint into one route per HTTP verb the file exports, handled by the symbol
// exported under that verb: `export async function POST()` is the POST route, and
// so are `export const POST = withAuth(handler)` and `export { handler as POST }`.
// A SvelteKit fallback export is the route of every other method (facts.MethodAny).
// A route.ts that exports no verb keeps its one ALL route; a +server file that
// exports none is no route.
func fileRouteVerbs(allFacts []facts.Fact, reach []*fileReach) []facts.Fact {
	type verbHandler struct {
		verb, symbol string
		line         int
	}
	var verbs map[string][]verbHandler // file -> the verbs it exports and their symbols
	out := allFacts[:0:0]
	for _, f := range allFacts {
		if !isVerbFileRoute(f) {
			out = append(out, f)
			continue
		}
		if verbs == nil {
			verbs = map[string][]verbHandler{}
			for _, s := range allFacts {
				if s.Kind != facts.KindSymbol {
					continue
				}
				if s.PropString("web_component") == "route_handler" && s.PropBool("exported") && s.PropString("method") != "" {
					verbs[s.File] = append(verbs[s.File], verbHandler{s.PropString("method"), s.Name, s.Line})
				}
				if aliased := s.PropString(propVerbAliases); aliased != "" {
					for _, v := range strings.Split(aliased, "\n") {
						if !slices.ContainsFunc(verbs[s.File], func(h verbHandler) bool { return h.verb == v }) {
							verbs[s.File] = append(verbs[s.File], verbHandler{v, s.Name, s.Line})
						}
					}
				}
			}
		}
		handlers := verbs[f.File]
		if len(handlers) == 0 {
			if routes := reexportedVerbRoutes(f, reach); len(routes) > 0 {
				out = append(out, routes...)
				continue
			}
			if f.PropString("framework") == "sveltekit" {
				continue
			}
			f.DelProp(propVerbsFrom)
			out = append(out, f)
			continue
		}
		f.DelProp(propVerbsFrom)
		for _, h := range handlers {
			route := f
			route.Props = maps.Clone(f.Props)
			route.Props["method"] = h.verb
			route.Line = h.line
			route.Relations = append(slices.Clone(f.Relations), facts.Relation{Kind: facts.RelHandledBy, Target: h.symbol})
			out = append(out, route)
		}
	}
	for i := range out {
		if out[i].Kind == facts.KindSymbol && out[i].PropString(propVerbAliases) != "" {
			out[i].DelProp(propVerbAliases)
		}
	}
	return out
}

// propDefaultExport marks the symbol a file default-exports, and propDefaultFrom the
// file a page re-exports its screen from. Both are notes to bindFileRouteHandlers
// and leave the extractor with neither.
const (
	propDefaultExport = "default_export"
	propDefaultFrom   = "default_from"
	// propDefaultNamed is, on a page route, the file and name (joined by \x00) of the
	// named export the page re-exports as its default.
	propDefaultNamed = "default_named"
	// propVerbsFrom is, on a route handler file, the HTTP verbs it exports without
	// declaring them: "VERB\x00file\x00name", one per line.
	propVerbsFrom = "verbs_from"
	// propVerbAliases is, on a symbol of a route handler file, the HTTP verbs it is
	// exported as under an alias (`export { handler as GET, handler as POST }`), one
	// per line. A note to fileRouteVerbs.
	propVerbAliases = "verb_aliases"
)

// reexportedVerbRoutes splits a route file that re-exports its verb handlers into one
// route per verb, each handled by the function the barrel chain declares.
func reexportedVerbRoutes(f facts.Fact, reach []*fileReach) []facts.Fact {
	spec := f.PropString(propVerbsFrom)
	if spec == "" {
		return nil
	}
	byFile := map[string]*fileReach{}
	for _, r := range reach {
		if r != nil {
			byFile[r.file] = r
		}
	}
	var out []facts.Fact
	for _, line := range strings.Split(spec, "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 {
			continue
		}
		route := f
		route.Props = maps.Clone(f.Props)
		delete(route.Props, propVerbsFrom)
		route.Props["method"] = parts[0]
		found := map[string]bool{}
		for _, k := range newExportIndex(byFile).resolve(parts[1], parts[2]) {
			found[symbolOf(k)] = true
		}
		route.Relations = slices.Clone(f.Relations)
		if len(found) == 1 {
			for s := range found {
				route.Relations = append(route.Relations, facts.Relation{Kind: facts.RelHandledBy, Target: s})
			}
		}
		out = append(out, route)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PropString("method") < out[j].PropString("method") })
	return out
}

// markDefaultExport marks the first symbol of a default export declaration.
func markDefaultExport(ff []facts.Fact, isDefault bool) []facts.Fact {
	if !isDefault {
		return ff
	}
	for i := range ff {
		if ff[i].Kind == facts.KindSymbol {
			ff[i].SetProp(propDefaultExport, true)
			break
		}
	}
	return ff
}

// markDefaultExportedName marks the symbol `export default Name;` names.
func markDefaultExportedName(kinds *tsutil.KindTable, root *sitter.Node, ctx *extractCtx, decls []facts.Fact) {
	for i := range root.NamedChildCount() {
		stmt := root.NamedChild(i)
		if kindOf(kinds, stmt) != "export_statement" || !hasChildKind(kinds, stmt, "default") {
			continue
		}
		id := findChildByKind(kinds, stmt, "identifier")
		if id == nil {
			continue
		}
		name := ctx.dir + "." + nodeText(id, ctx.src)
		for j := range decls {
			if decls[j].Kind == facts.KindSymbol && decls[j].Name == name {
				decls[j].SetProp(propDefaultExport, true)
			}
		}
	}
}

// reexportedDefaultFile returns the file a module re-exports as its default,
// `export { default } from "@/views/admin/AgentsPage"`: the way a Next.js page hands
// its screen to a component that lives elsewhere. "" when it does not, or when the
// specifier names no file of this repository.
func reexportedDefaultFile(kinds *tsutil.KindTable, root *sitter.Node, ctx *extractCtx) string {
	for i := range root.NamedChildCount() {
		stmt := root.NamedChild(i)
		if kindOf(kinds, stmt) != "export_statement" {
			continue
		}
		clause, source := findChildByKind(kinds, stmt, "export_clause"), findChildByKind(kinds, stmt, "string")
		if clause == nil || source == nil {
			continue
		}
		exportsDefault := false
		for j := range clause.NamedChildCount() {
			spec := clause.NamedChild(j)
			name, alias := spec.ChildByFieldName("name"), spec.ChildByFieldName("alias")
			if name != nil && nodeText(name, ctx.src) == "default" && (alias == nil || nodeText(alias, ctx.src) == "default") {
				exportsDefault = true
			}
		}
		if !exportsDefault {
			continue
		}
		spec := strings.Trim(nodeText(source, ctx.src), `"'`)
		if resolved, external := resolveImportPath(spec, ctx.dir, ctx.aliases); !external {
			if file, _, ok := resolveModuleFile(resolved, ctx.knownFiles); ok {
				return file
			}
		}
		if file, ok := ctx.files.resolve(spec, ctx.relFile); ok {
			return file
		}
	}
	return ""
}

// reexportedNames maps each name a file exports without declaring it to the file and
// name it comes from: `export { X as Y } from '…'`, `export { Y }` or
// `export { X as Y }` of an imported name, and `export default X` of one. A route file
// exporting `GET` that it imported under another name is the common case.
func reexportedNames(kinds *tsutil.KindTable, root *sitter.Node, ctx *extractCtx) map[string][2]string {
	resolve := func(source *sitter.Node) string {
		spec := strings.Trim(nodeText(source, ctx.src), `"'`)
		if resolved, external := resolveImportPath(spec, ctx.dir, ctx.aliases); !external {
			if file, _, ok := resolveModuleFile(resolved, ctx.knownFiles); ok {
				return file
			}
		}
		if file, ok := ctx.files.resolve(spec, ctx.relFile); ok {
			return file
		}
		return ""
	}
	imported := map[string][2]string{} // local name -> file, exported name
	out := map[string][2]string{}
	type local struct{ exported, local string }
	var locals []local
	for i := range root.NamedChildCount() {
		stmt := root.NamedChild(i)
		switch kindOf(kinds, stmt) {
		case "import_statement":
			source := findChildByKind(kinds, stmt, "string")
			clause := findChildByKind(kinds, stmt, "import_clause")
			if source == nil || clause == nil {
				continue
			}
			named := findChildByKind(kinds, clause, "named_imports")
			if named == nil {
				continue
			}
			file := resolve(source)
			if file == "" {
				continue
			}
			for j := range named.NamedChildCount() {
				spec := named.NamedChild(j)
				name, alias := spec.ChildByFieldName("name"), spec.ChildByFieldName("alias")
				if name == nil {
					continue
				}
				as := name
				if alias != nil {
					as = alias
				}
				imported[nodeText(as, ctx.src)] = [2]string{file, nodeText(name, ctx.src)}
			}
		case "export_statement":
			clause, source := findChildByKind(kinds, stmt, "export_clause"), findChildByKind(kinds, stmt, "string")
			if clause != nil {
				file := ""
				if source != nil {
					if file = resolve(source); file == "" {
						continue
					}
				}
				for j := range clause.NamedChildCount() {
					spec := clause.NamedChild(j)
					name, alias := spec.ChildByFieldName("name"), spec.ChildByFieldName("alias")
					if name == nil {
						continue
					}
					exported := nodeText(name, ctx.src)
					if alias != nil {
						exported = nodeText(alias, ctx.src)
					}
					if file != "" {
						if nodeText(name, ctx.src) != "default" {
							out[exported] = [2]string{file, nodeText(name, ctx.src)}
						}
						continue
					}
					locals = append(locals, local{exported, nodeText(name, ctx.src)})
				}
				continue
			}
			if v := stmt.ChildByFieldName("value"); v != nil && kindOf(kinds, v) == "identifier" {
				locals = append(locals, local{"default", nodeText(v, ctx.src)})
			}
		}
	}
	for _, l := range locals {
		if e, ok := imported[l.local]; ok {
			out[l.exported] = e
		}
	}
	return out
}
