package facts

import (
	"encoding/json"
	"slices"
	"strings"
)

// The wire shape of facts.jsonl.
//
// It differs from Fact and Relation by exactly the two id fields, and it exists
// as a separate type so those never reach the in-memory model. Embedding rather
// than restating the fields is what makes that safe: a field added to Fact
// appears here automatically, in the same position, so the two cannot drift.
//
// FIELD ORDER MATTERS. encoding/json emits fields in declaration order, so ID
// last keeps every line's prefix byte-identical to what it was before ids
// existed. WriteJSONL sorts the marshalled LINES, so a leading id would have
// re-ordered the whole file — and pkg/history stores each revision as a patch
// over those sorted lines, so the reordering would have cost a full rewrite of
// every stored revision rather than the one fresh base this actually costs.

// wireRelation is a Relation plus the identity of the fact its target names,
// when that name resolves to exactly one.
type wireRelation struct {
	Relation
	// TargetFile is the fact's PropImportFile, on its imports.
	TargetFile string `json:"target_file,omitempty"`
	// TargetID is omitted rather than emptied when the target does not resolve:
	// most unresolved targets are stdlib or third-party names with no fact in
	// the snapshot at all (42.8% of relations in a measured corpus), and an
	// empty string would present "nothing to point at" and "I could not decide"
	// as the same answer. Absent means "resolve this by name yourself", which is
	// what every consumer already does today.
	TargetID string `json:"target_id,omitempty"`
	// TargetOrigin says, of a target that names no fact, that it is not this
	// repository's: DepSourceStdlib, DepSourceExternal or DepSourceFramework, the
	// value the repository's own dependency facts give where the name was imported
	// from. A reader can then skip it without a lookup and count what is left as
	// unresolved. Absent where the writer cannot tell. See externalRoots.
	TargetOrigin string `json:"target_origin,omitempty"`
}

// externalRoots maps each repository to the names it imports from outside itself,
// each with the DepSource its dependency facts give it: `typing` stdlib, `react`
// external. A name two of them classify differently is left out. The caller must
// hold s.mu.
func (s *Store) externalRoots() map[string]map[string]string {
	out := map[string]map[string]string{}
	conflict := map[[2]string]bool{}
	for _, i := range s.byKind[KindDependency] {
		f := &s.facts[i]
		src := externalSource(f.PropString(PropSource))
		if src == "" {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind != RelImports || r.Target == "" {
				continue
			}
			k := [2]string{f.Repo, r.Target}
			if conflict[k] {
				continue
			}
			if out[f.Repo] == nil {
				out[f.Repo] = map[string]string{}
			}
			if prev, ok := out[f.Repo][r.Target]; ok && prev != src {
				delete(out[f.Repo], r.Target)
				conflict[k] = true
				continue
			}
			out[f.Repo][r.Target] = src
		}
	}
	return out
}

// externalSource is src when it says a dependency is not the repository's own.
func externalSource(src string) string {
	switch src {
	case DepSourceStdlib, DepSourceExternal, DepSourceFramework:
		return src
	}
	return ""
}

// targetOrigin is the TargetOrigin of a relation of f whose target names no fact:
// an import's is the dependency's own source; any other target's is that of the
// longest name the repository imports from outside that it starts with, as a whole
// segment (`react` for `react.useState`, `lodash/fp` for `lodash/fp.map`), unless the
// target is a path under one of the repository's own top-level directories.
func (s *Store) targetOrigin(f *Fact, r Relation, idx *wireIndex) string {
	if f.Kind == KindDependency && r.Kind == RelImports {
		// An import's origin is its own source, whatever else shares the name, and an
		// import the extractor classified as the repository's own has none.
		if src := f.PropString(PropSource); src != "" {
			return externalSource(src)
		}
	}
	if _, _, named := s.namedIdxs(r.Target); named {
		return "" // a fact carries the name; which one is not decided here
	}
	if idx == nil || len(idx.roots[f.Repo]) == 0 {
		return ""
	}
	// A target under one of the repository's own top-level directories is a path in
	// it (`svelte/src/lib/assets/cargo.png`), even where an imported package shares
	// the directory's name.
	if dir, _, ok := strings.Cut(r.Target, "/"); ok && idx.dirs[f.Repo][dir] {
		return ""
	}
	own := idx.roots[f.Repo]
	for t := r.Target; t != ""; {
		if src, ok := own[t]; ok {
			return src
		}
		i := strings.LastIndexAny(t, "./")
		if i <= 0 {
			break
		}
		t = t[:i]
	}
	return ""
}

// wireFact is a Fact plus its identity, with its relations widened to carry
// theirs.
type wireFact struct {
	// FactJSON, not Fact: Fact's MarshalJSON would be promoted to this type and
	// encode only the embedded fact, dropping the two fields below.
	FactJSON
	// Relations shadows Fact.Relations: a field at depth 0 wins over a promoted
	// one at depth 1, so this is what marshals, under the same key.
	Relations []wireRelation `json:"relations,omitempty"`
	ID        string         `json:"id"`
}

// PropMatchedRoutes is the prop on a client route listing the server routes the
// cross-repo HTTP linker resolved it to. Each entry is a map carrying the target's
// repo, name and file (plus method and confidence), which is its full identity.
//
// It is a prop and not a relation because a relation names its target by NAME, and a
// client call site and the server route it reaches usually share one: from the
// client's repository, name resolution prefers the client fact itself, and the graph,
// which is name-keyed, would draw the link as a self-loop. The entry names the target
// by identity instead, and the writer adds that identity's id beside it.
const PropMatchedRoutes = "matched_routes"

// PropCaller is the prop on a client route naming the symbol whose body makes the
// call: the innermost function or method containing the call site that the
// extractor emitted as a symbol. That symbol is declared in the call site's own
// file, so the writer derives its id from the route's repo and file and writes it
// beside the name as PropCallerID. A prop for the reason PropMatchedRoutes is one:
// a relation to the route would name it by a name other call sites share.
const (
	PropCaller   = "caller"
	PropCallerID = "caller_id"
)

// PropClientReachable is the prop on a client route saying whether the application
// can run the code that makes the call: true when its caller is reached from the
// application's entry points, false when nothing that runs reaches it (a client
// method no page, component or store calls). Absent when the extractor could not
// tell, which is not a verdict either way.
const PropClientReachable = "client_reachable"

// PropTestImports is the prop on a Go test_ref listing the packages its test file
// imports from inside the repository's own modules, sorted. A test can only run code
// linked into its test binary, so these imports bound which changes it can observe.
const PropTestImports = "test_imports"

// PropEmbeds lists the //go:embed patterns of a Go package (on its module fact) or of
// one test file (on its test_ref), as written: relative to the package directory, an
// "all:" prefix kept. A file they match is part of the package's build.
const PropEmbeds = "embeds"

// PropSpecDeclaration is true on an operation of a client spec whose generated client
// the repo's code is seen calling. The calls are routes of their own, at the code
// making them, so the operation is a declaration: it records what the client could
// call, not a call, and HTTP matching leaves it alone.
const PropSpecDeclaration = "spec_declaration"

// PropSpecTitle and PropSpecServerHost are, on an OpenAPI operation, its spec's
// info.title and the host of its first absolute server URL: what the spec says it
// describes. A copy of another service's spec names that service in one of them.
const (
	PropSpecTitle      = "spec_title"
	PropSpecServerHost = "spec_server_host"
)

// How a reachable client call is triggered, read from the code that runs it, on a
// client route and, for a server route, the strongest among the client calls that
// match it. PropClientTrigger is ClientTriggerPoll (a timer or a query's refetch
// interval runs it), ClientTriggerMount (a page or the app runs it as it loads) or
// ClientTriggerAction (an event handler runs it). PropClientEveryPage is true when it
// runs whichever page is open: from the root layout, the app shell or an entry file.
// PropClientPollMs is a poll's interval in milliseconds, when the code states it.
const (
	PropClientTrigger   = "client_trigger"
	PropClientEveryPage = "client_every_page"
	PropClientPollMs    = "client_poll_ms"
	// PropClientTriggerFrom names, on a server route, the client function whose call
	// gives the route its trigger.
	PropClientTriggerFrom = "client_trigger_from"
	// PropClientPages lists, on a reachable client route, the page files whose code
	// reaches the call: the screens a change to the endpoint it calls is felt on. A call
	// reached only from code every page runs (the root layout, an entry file) names no
	// page; PropClientEveryPage says so instead.
	PropClientPages = "client_pages"

	ClientTriggerPoll   = "poll"
	ClientTriggerMount  = "mount"
	ClientTriggerAction = "action"
)

// withFactRefIDs returns a route's props with the ids of the facts they name: an
// "id" on every entry of PropMatchedRoutes, computed from the entry's repo, name and
// file, and PropCallerID for PropCaller, computed from the route's own repo and file.
// Each is derived exactly as the named fact's own id is. It returns props unchanged
// when there is nothing to add, and otherwise a copy: the store's maps are shared and
// must not be written here.
//
// An id already present is recomputed rather than trusted, so a snapshot read back
// from disk and written again cannot carry an id its entry no longer agrees with.
func withFactRefIDs(props map[string]any, repo, file string, prefixed bool, scratch []byte) (map[string]any, []byte) {
	refs, hasRefs := props[PropMatchedRoutes].([]any)
	hasRefs = hasRefs && len(refs) > 0
	caller, _ := props[PropCaller].(string)
	_, staleCallerID := props[PropCallerID]
	if !hasRefs && caller == "" && !staleCallerID {
		return props, scratch
	}
	out := make(map[string]any, len(props)+1)
	for k, v := range props {
		out[k] = v
	}
	delete(out, PropCallerID)
	if caller != "" {
		out[PropCallerID], scratch = factIDInto(scratch, repo, KindSymbol, caller, identityFile(repo, file, prefixed))
	}
	if !hasRefs {
		return out, scratch
	}
	widened := make([]any, len(refs))
	for i, r := range refs {
		entry, ok := r.(map[string]any)
		if !ok {
			widened[i] = r
			continue
		}
		repo, _ := entry["repo"].(string)
		name, _ := entry["name"].(string)
		file, _ := entry["file"].(string)
		copied := make(map[string]any, len(entry)+1)
		for k, v := range entry {
			copied[k] = v
		}
		if repo != "" && name != "" {
			copied["id"], scratch = factIDInto(scratch, repo, KindRoute, name, identityFile(repo, file, prefixed))
		} else {
			delete(copied, "id")
		}
		widened[i] = copied
	}
	out[PropMatchedRoutes] = widened
	return out, scratch
}

// dropWireIDs removes from a fact read back from facts.jsonl the ids only the writer
// adds (PropCallerID, and the id of each PropMatchedRoutes entry), the same way
// target_id is dropped by decoding into Relation. They are derived on every write and
// never stored, so a fact read back must equal the fact that was written: kept, they
// made every client route with a caller or a matched route differ from its in-memory
// self, and a diff against a snapshot on disk reported those routes as changed on a
// tree nothing had touched.
func dropWireIDs(f *Fact) {
	if f.Kind != KindRoute || f.Props == nil {
		return
	}
	delete(f.Props, PropCallerID)
	refs, _ := f.Props[PropMatchedRoutes].([]any)
	for _, r := range refs {
		if entry, ok := r.(map[string]any); ok {
			delete(entry, "id")
		}
	}
}

// targetFactFor resolves a relation target NAME to the index of the fact it
// names, or -1 when the snapshot cannot answer that unambiguously. The caller
// turns the index into an id, so resolution and hashing stay separable and the
// hash can reuse one scratch buffer for the whole pass.
//
// Two ways it declines. The name may match no fact — the common case, and not a
// defect: an edge to fmt.Sprintf or to a third-party package names something
// this repository does not contain. Or it may match facts of more than one
// identity, and there is no honest way to choose; enola's own graph does not
// choose either (it is name-keyed, and reports the residual as Conflated), so
// emitting a pick here would invent a precision the analysis does not have.
//
// Facts in the caller's own repository win over facts elsewhere in a multi-repo
// snapshot, matching how a consumer already resolves these by hand. The result
// does not depend on the order of the byName bucket: an id is returned only when
// every candidate agrees on it.
//
// The caller must hold s.mu.
func (s *Store) targetFactFor(target, fromRepo string) int {
	first, rest, ok := s.namedIdxs(target)
	if !ok {
		return -1
	}

	pick := -1
	if s.facts[first].Repo == fromRepo {
		pick = first
	}
	for _, i32 := range rest {
		i := int(i32)
		if s.facts[i].Repo != fromRepo {
			continue
		}
		if pick == -1 {
			pick = i
			continue
		}
		if !sameIdentity(s.facts[pick], s.facts[i]) {
			return -1 // ambiguous inside the repository that made the reference
		}
	}

	if pick == -1 {
		// No fact in this repository carries the name, so the reference points
		// outward: consider the whole snapshot, under the same all-or-nothing rule.
		pick = first
		for _, i := range rest {
			if !sameIdentity(s.facts[pick], s.facts[i]) {
				return -1
			}
		}
	}

	return pick
}

// targetFactIn resolves a relation target NAME inside one repository, for a relation
// the fact's PropTargetRepos places there: the index of the fact, or -1 when the
// repository holds none or several identities of that name.
//
// The caller must hold s.mu.
func (s *Store) targetFactIn(target, repo string) int {
	first, rest, ok := s.namedIdxs(target)
	if !ok {
		return -1
	}
	pick := -1
	for _, i := range append([]int32{int32(first)}, rest...) {
		if s.facts[i].Repo != repo {
			continue
		}
		if pick == -1 {
			pick = int(i)
		} else if !sameIdentity(s.facts[pick], s.facts[i]) {
			return -1
		}
	}
	return pick
}

// RouteRef is one server route a client route's matched_routes names: the repository
// and file that complete its identity beside the name. File is as the server route's
// fact carries it.
type RouteRef struct{ Repo, File string }

// RequestedRoutes reads a client route's PropMatchedRoutes as the server routes its
// requests relations name, by route name, each distinct (repo, file) once and only in
// another repository, in the order the entries list them: the relations the
// unmatched-routes binder wrote from the same entries. Nil when there are none.
func RequestedRoutes(f *Fact) map[string][]RouteRef {
	refs, _ := f.PropAny(PropMatchedRoutes).([]any)
	var out map[string][]RouteRef
	for _, r := range refs {
		entry, ok := r.(map[string]any)
		if !ok {
			continue
		}
		repo, _ := entry["repo"].(string)
		name, _ := entry["name"].(string)
		file, _ := entry["file"].(string)
		if repo == "" || name == "" || repo == f.Repo {
			continue
		}
		ref := RouteRef{Repo: repo, File: file}
		if slices.Contains(out[name], ref) {
			continue
		}
		if out == nil {
			out = map[string][]RouteRef{}
		}
		out[name] = append(out[name], ref)
	}
	return out
}

// targetRepos reads a fact's PropTargetRepos as the repositories its relations land
// in, by kind and target, each list sorted. Nil when the fact has none.
func targetRepos(f *Fact) map[Relation][]string {
	var entries []map[string]any
	switch list := f.PropAny(PropTargetRepos).(type) {
	case []map[string]any:
		entries = list
	case []any:
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				entries = append(entries, m)
			}
		}
	}
	if len(entries) == 0 {
		return nil
	}
	out := map[Relation][]string{}
	for _, e := range entries {
		kind, _ := e["kind"].(string)
		target, _ := e["target"].(string)
		repo, _ := e["repo"].(string)
		if kind == "" || target == "" || repo == "" {
			continue
		}
		k := Relation{Kind: kind, Target: target}
		out[k] = append(out[k], repo)
	}
	for _, repos := range out {
		slices.Sort(repos)
	}
	return out
}

// LandsByName reports whether a relation whose target names to by name alone
// can land on it. A call or an instantiation reaches a symbol or an
// association wherever it is declared, and anything else only inside the
// caller's own repository, where the same-named route an Ember link or a
// navigate() names is the language's own answer. In a union the lookup reaches
// every repository once the caller's holds nothing of the name, and there a
// derived Rust default() meets a Ruby job queue named default, or an Ember
// link meets another application's route: coincidences of names, never what
// the call reaches. A service node stands for a repository, so no
// call lands on one even in its own, while a service's depends_on onto another
// service is what the node is for. Every other relation kind lands as before.
func LandsByName(from Fact, rel Relation, to Fact) bool {
	if rel.Kind != RelCalls && rel.Kind != RelInstantiates {
		return true
	}
	if to.Kind == KindSymbol || to.Kind == KindAssociation {
		return true
	}
	return to.Kind != KindService && to.Repo == from.Repo
}

// The wire shape of insights.json.
//
// Evidence cites a fact by NAME, so a consumer linking a finding to the code it
// is about re-runs the same name matching relations needed, and drops what it
// cannot resolve. fact_id answers it directly, from the same identity the facts
// carry.

// wireEvidence is an Evidence plus the identity of the fact it cites, when that
// citation resolves to exactly one.
//
// Absent is not a defect and must not be read as one. Some findings cite names
// that are SUPPOSED to be missing — "this route names a handler that is not
// defined here" is a finding about absence, and its evidence resolving to
// nothing is the finding being true. Others cite third-party symbols the
// repository calls but does not contain.
type wireEvidence struct {
	Evidence
	FactID string `json:"fact_id,omitempty"`
}

// wireInsight restates Insight's fields instead of embedding it, which is the
// one place this file does not mirror its model type.
//
// encoding/json orders an embedded struct's promoted fields before the outer
// struct's own, so shadowing `evidence` the way wireFact shadows `relations`
// would move it from the middle of the object to the end. That is invisible to a
// parser and expensive to a reader: it rewrites every line of every insights
// golden, which is exactly the diff a change to a finding needs to be legible
// in. TestWireFormat_WireInsightFields pins the two shapes against each other so
// restating them cannot drift.
type wireInsight struct {
	Title         string         `json:"title"`
	Source        string         `json:"source,omitempty"`
	Description   string         `json:"description"`
	Confidence    float64        `json:"confidence"`
	Evidence      []wireEvidence `json:"evidence"`
	Actions       []string       `json:"suggested_actions,omitempty"`
	Informational bool           `json:"informational,omitempty"`
	Metrics       map[string]any `json:"metrics,omitempty"`
}

// MarshalInsights renders insights as the bytes of insights.json, resolving each
// evidence entry's citation to the id of the fact it names.
//
// It marshals the slice it is given rather than normalising it: a nil slice
// still renders as `null`, so the callers keep whatever they promised before
// this existed, and adding ids cannot change anything else about the document.
func (s *Store) MarshalInsights(insights []Insight) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []wireInsight
	if insights != nil {
		out = make([]wireInsight, 0, len(insights))
	}
	var scratch []byte
	for _, in := range insights {
		var ev []wireEvidence
		if in.Evidence != nil {
			ev = make([]wireEvidence, 0, len(in.Evidence))
			for _, e := range in.Evidence {
				we := wireEvidence{Evidence: e}
				if i := s.evidenceFactFor(e); i >= 0 {
					f := s.facts[i]
					we.FactID, scratch = factIDInto(scratch, f.Repo, f.Kind, f.Name, f.IdentityFile())
				}
				ev = append(ev, we)
			}
		}
		out = append(out, wireInsight{
			Title:         in.Title,
			Source:        in.Source,
			Description:   in.Description,
			Confidence:    in.Confidence,
			Evidence:      ev,
			Actions:       in.Actions,
			Informational: in.Informational,
			Metrics:       in.Metrics,
		})
	}
	return json.MarshalIndent(out, "", "  ")
}

// evidenceFactFor resolves the fact an evidence entry cites to its index, or -1
// when the citation does not resolve to exactly one identity.
//
// An entry cites at most one of Symbol or Fact; both are fact names, and the
// kinds they conventionally name differ, not the lookup. Where the entry also
// names a file, that narrows the candidates — but only when some candidate
// agrees, since a finding may render a path differently from the fact it cites.
// In a measured corpus the file was set on 60 of 772 resolvable entries and
// agreed every time, so it is a tiebreaker rather than the mechanism.
//
// The caller must hold s.mu.
func (s *Store) evidenceFactFor(e Evidence) int {
	ref := e.Symbol
	if ref == "" {
		ref = e.Fact
	}
	if ref == "" {
		return -1
	}
	// A graph key naming one repository's node of a shared name cites that
	// repository's fact.
	repo, name := SplitScoped(ref)
	first, rest, ok := s.namedIdxs(name)
	if !ok {
		return -1
	}
	if repo != "" {
		var in []int32
		for _, i := range append([]int32{int32(first)}, rest...) {
			if s.facts[i].Repo == repo {
				in = append(in, i)
			}
		}
		if len(in) == 0 {
			return -1
		}
		first, rest = int(in[0]), in[1:]
	}

	pick := -1
	if e.File != "" {
		if s.facts[first].File == e.File {
			pick = first
		}
		for _, i32 := range rest {
			i := int(i32)
			if s.facts[i].File != e.File {
				continue
			}
			if pick == -1 {
				pick = i
				continue
			}
			if !sameIdentity(s.facts[pick], s.facts[i]) {
				return -1
			}
		}
	}

	if pick == -1 {
		pick = first
		for _, i := range rest {
			if !sameIdentity(s.facts[pick], s.facts[i]) {
				return -1
			}
		}
	}

	return pick
}
