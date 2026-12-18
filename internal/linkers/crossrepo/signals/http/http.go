// Package http links repos by HTTP/gRPC route role matching: a route one repo CALLS
// (role=client) resolving to a route another repo SERVES.
//
// It also owns the two inverse passes — which server routes no client calls, and which
// client calls resolve to no server. They live here rather than beside the linker
// because they must apply byte-identical matching rules; when they were separate
// helpers, "must stay in lockstep with linkHTTP" was a comment repeated three times.
package http

import (
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/endpoint"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/impact"
	"github.com/enola-labs/enola/internal/linkers/crossrepo/routeindex"
	"github.com/enola-labs/enola/internal/linkers/vocab"
	"github.com/enola-labs/enola/pkg/plugin"
)

// CoverageEdgeType is the edge class this signal reports coverage under.
const CoverageEdgeType = "http_client"

// Signal matches client call sites against server routes across repos.
type Signal struct {
	m *routeindex.Matcher
}

// New returns the signal, matching under the given vocabulary.
func New(v *vocab.Set) *Signal { return &Signal{m: routeindex.New(v)} }

func (s *Signal) Name() string { return "http" }

func (s *Signal) Phase() plugin.SignalPhase { return plugin.PhaseDirectional }

// --- signal (A): HTTP route role matching ---

func (s *Signal) Contribute(in plugin.SignalInput, out plugin.EvidenceSink) {
	m := s.m
	// Index server routes by normalized path-suffix + method (shared with the
	// unmatched-client pass so verdicts stay in lockstep).
	all := in.Facts()
	server := m.IndexServerRoutes(all)
	declaredTargets := soleDeclaredHTTPTargets(all)
	loaded := map[string]bool{}
	for r := range reposOf(all) {
		loaded[facts.NormalizeRepoLabel(r)] = true
		// As written too: a spec file name is compared with it word by word.
		loaded[strings.ToLower(r)] = true
	}
	var serverSuffixes map[string][]string // built on the first unresolved call

	// Match client routes against the server index.
	for _, f := range all {
		if f.Kind != facts.KindRoute || f.Repo == "" || routeindex.RoleOf(f) != facts.RoleClient ||
			routeindex.IsNonHTTPRoute(f) {
			continue
		}
		// Every client call site is a detected outbound edge. Counting here, before
		// the low-signal filters in resolveCall, means call sites we choose not to
		// resolve (no method, generic path) and call sites with no matching server
		// both fall into unresolved (detected - resolved - external - declared -
		// outside) — the blind spot the report exposes.
		out.Coverage(f.Repo, CoverageEdgeType).Detected++
		call := resolveCall(m, server, declaredTargets, f)
		switch call.bucket {
		case bucketResolved:
			// A non-empty provider means the call site matched a loaded service (a
			// self-match is internal, not a blind spot) — count it resolved either way.
			out.Coverage(f.Repo, CoverageEdgeType).Resolved++
			if call.provider == f.Repo {
				continue
			}
			e := out.Edge(f.Repo, call.provider)
			e.Via(httpVia(f))
			e.Sample(plugin.BucketEndpoints, call.method+" "+f.Name)
			if call.viaParam {
				// A server parameter absorbed a literal segment: evidence the exact
				// join could not give, so never verified, and named as such.
				e.Sample(plugin.BucketParamEndpoints, call.method+" "+f.Name)
				e.Confidence("probable")
			} else {
				e.Confidence(matchConfidence(call.matchedPath, call.np, call.provider, call.matches, call.unambiguous))
			}
		case bucketExternal:
			out.Coverage(f.Repo, CoverageEdgeType).External++
		case bucketDeclared:
			out.Coverage(f.Repo, CoverageEdgeType).Declared++
		case bucketUnresolved:
			if serverSuffixes == nil {
				serverSuffixes = m.IndexServerPathSuffixes(all)
			}
			if servedNowhere(m, call, server, serverSuffixes) && hintOutsideSnapshot(m, f, loaded) {
				out.Coverage(f.Repo, CoverageEdgeType).Outside++
			}
		}
	}
}

// servedNowhere reports an unresolved call no loaded server serves in any form: not
// ambiguous between providers, not at another verb or version. Only such a call can be
// a dependency on a service outside the snapshot; one a loaded server serves is a
// resolution question about the services that are there.
func servedNowhere(m *routeindex.Matcher, call callResolution, server map[string][]routeindex.RouteRef, serverSuffixes map[string][]string) bool {
	if call.reason != "" || len(call.matches) > 0 || call.clientPath == "" {
		return false
	}
	return !m.ServedAtAnotherVersion(server, call.clientPath, call.method) && !m.ClientPathHasServer(serverSuffixes, call.clientPath)
}

// hintOutsideSnapshot reports an unresolved call whose target hint names a service
// none of the loaded repositories is: `SVC_LEDGER_API_HOST` with no ledger loaded.
// The call is still unresolved, and stays counted, but as a dependency the snapshot
// does not hold rather than a call resolution could not follow.
func hintOutsideSnapshot(m *routeindex.Matcher, f facts.Fact, loaded map[string]bool) bool {
	// Only a hint that names a service can say where a call goes. One read off a
	// variable or field name (`baseUrl` -> "base", `this.FAVORITE_URL` -> "favorite")
	// names a resource as often, and a call it labelled outside was one the snapshot
	// serves under a prefix the linker did not compose: a blind spot, reported as
	// none. Without a service name the call stays path_unknown.
	if f.PropString(facts.PropTargetHintFrom) == "" {
		return specOutsideSnapshot(f, loaded)
	}
	raw := f.PropString("target_hint")
	hint := facts.NormalizeRepoLabel(raw)
	if len(hint) < 3 || genericHints[hint] {
		return false
	}
	if _, aliased := m.ServiceAlias(raw); aliased {
		return false // the configuration says which repository it is
	}
	for label := range loaded {
		if label == hint || strings.Contains(label, hint) || strings.Contains(hint, label) {
			return false
		}
	}
	return true
}

// specOutsideSnapshot reports a call read from a client spec whose file is named
// after a service none of the loaded repositories is: a copy of another service's
// API description (orders-api.yml, billing_client.yaml) kept to generate a client.
// The name is compared by its words, so orders-api.yml names a loaded orders-service.
func specOutsideSnapshot(f facts.Fact, loaded map[string]bool) bool {
	spec := f.PropString("spec_file")
	if spec == "" && f.PropString(facts.PropSource) == "openapi" {
		spec = f.File
	}
	if spec == "" {
		return false
	}
	words := serviceWords(strings.TrimSuffix(path.Base(spec), path.Ext(spec)))
	if len(words) == 0 {
		return false
	}
	for label := range loaded {
		for w := range serviceWords(label) {
			if words[w] {
				return false
			}
		}
	}
	return true
}

// specNameNoise are words a spec file name carries that say what the file is, not
// which service it describes.
var specNameNoise = map[string]bool{
	"api": true, "apis": true, "client": true, "clients": true, "spec": true, "openapi": true, "swagger": true,
	"service": true, "svc": true, "internal": true, "public": true, "external": true, "partial": true,
	"schema": true, "v1": true, "v2": true, "v3": true, "http": true, "rest": true, "mock": true,
}

// serviceWords are the words of a service or spec name that can tell services apart:
// at least three letters, and none of specNameNoise.
func serviceWords(name string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == ' '
	}) {
		if len(w) >= 3 && !specNameNoise[w] && !genericHints[w] {
			out[w] = true
		}
	}
	return out
}

// genericHints are hints that name the kind of thing a base is, not a service:
// API_BASE_URL -> "api" says only that the base is an API.
var genericHints = map[string]bool{
	"api": true, "base": true, "default": true, "remote": true, "root": true, "server": true, "backend": true, "app": true,
	"service": true, "gateway": true, "local": true, "internal": true, "public": true,
	"host": true, "web": true,
}

// RouteMatch is one server route a resolved client call reaches, named by the
// target fact's full identity (repo, name, file) plus the verb, because one path in
// one file can serve several verbs under a single identity.
type RouteMatch struct {
	Repo       string
	Method     string
	Name       string
	File       string
	Confidence string // "verified" or "probable", by the rule matchConfidence applies
}

// ClientCallKey identifies one client call site. RouteIdentity alone does not:
// the same verb and path called from two files are two call sites, and each is
// resolved on its own props (its target_hint, its declared client).
func ClientCallKey(f facts.Fact) string {
	return routeindex.RouteIdentity(f) + "\x00" + f.File + "\x00" + strconv.Itoa(f.Line)
}

// ClientRouteMatches returns, per client call site (keyed by ClientCallKey), the
// server routes the call resolved to. It runs resolveCall, the same decision
// Contribute draws its edges from, so a call gets matches exactly when it counted
// as resolved, and only the chosen provider's routes: the generous rule the
// used-route verdicts apply would link one call to every repo serving the path.
//
// A call its own repo serves keeps its matches. Contribute draws no service edge
// for it, since a repo does not depend on itself, but the call does reach that
// route, and that is what this records.
//
// Returns nil for a single-repo snapshot, like the verdicts beside it.
func ClientRouteMatches(m *routeindex.Matcher, all []facts.Fact) map[string][]RouteMatch {
	if len(reposOf(all)) < 2 {
		return nil
	}
	server := m.IndexServerRoutes(all)
	declaredTargets := soleDeclaredHTTPTargets(all)

	// The index carries repo, verb and path; the file completing each target's
	// identity comes from the server facts. Several files serving one identity each
	// get an entry, since nothing says which one the call reaches.
	files := map[string][]string{}
	for _, f := range all {
		if !routeindex.IsIndexedServerRoute(f) {
			continue
		}
		key := routeindex.RouteIdentity(f)
		files[key] = append(files[key], f.File)
	}

	out := map[string][]RouteMatch{}
	for _, f := range all {
		if f.Kind != facts.KindRoute || f.Repo == "" || routeindex.RoleOf(f) != facts.RoleClient ||
			routeindex.IsNonHTTPRoute(f) {
			continue
		}
		call := resolveCall(m, server, declaredTargets, f)
		if call.bucket != bucketResolved {
			continue
		}
		best := map[string]string{} // identity -> strongest confidence seen
		for _, ref := range call.matches {
			if ref.Repo != call.provider {
				continue
			}
			conf := "probable"
			if !call.viaParam && call.unambiguous && !strings.Contains(call.np, "{}") && ref.FullPath == call.clientPath {
				conf = "verified"
			}
			id := routeindex.RouteIdentityKey(ref.Repo, ref.Method, ref.Path)
			if best[id] != "verified" {
				best[id] = conf
			}
		}
		if len(best) == 0 {
			continue
		}
		var matches []RouteMatch
		for id, conf := range best {
			parts := strings.SplitN(id, "\x00", 3)
			seen := map[string]bool{}
			for _, file := range files[id] {
				if seen[file] {
					continue
				}
				seen[file] = true
				matches = append(matches, RouteMatch{Repo: parts[0], Method: parts[1], Name: parts[2], File: file, Confidence: conf})
			}
		}
		sort.Slice(matches, func(i, j int) bool {
			a, b := matches[i], matches[j]
			if a.Repo != b.Repo {
				return a.Repo < b.Repo
			}
			if a.Name != b.Name {
				return a.Name < b.Name
			}
			if a.Method != b.Method {
				return a.Method < b.Method
			}
			return a.File < b.File
		})
		// Two facts sharing a key are one call site recorded twice, resolved alike.
		out[ClientCallKey(f)] = matches
	}
	return out
}

// callBucket is where one client call lands in its service's edge coverage.
type callBucket int

const (
	bucketUnresolved callBucket = iota // detected, not resolved; carries a reason
	bucketResolved                     // matched a loaded service, its own included
	bucketExternal                     // aimed at a hardcoded third-party host
	bucketDeclared                     // attributed to the repo's sole declared seam
)

// callResolution is the one verdict on a client call that the edge pass and the
// unmatched pass both read.
type callResolution struct {
	bucket      callBucket
	method      string // normalized verb, "" when the call states none usable
	np          string // normalized client path
	clientPath  string // np with a canonical leading slash
	matches     []routeindex.RouteRef
	matchedPath string
	viaParam    bool
	provider    string
	unambiguous bool
	// reason explains an unresolved call. It is left empty only when no server
	// route matched the call's verb, where telling method_mismatch from path_unknown
	// needs the verb-agnostic suffix index that only the unmatched pass builds.
	reason string
}

// resolveCall decides what one client call resolved to. It is the ONLY place that
// decision is made: the edge pass counts from it and the unmatched pass stamps reasons
// from it, so a call can never be counted unresolved with no reason saying why, nor
// carry a reason while counted resolved. Two copies of these steps had already drifted:
// the single-segment rule below existed in the edge pass alone.
func resolveCall(m *routeindex.Matcher, server map[string][]routeindex.RouteRef, declaredTargets map[string]string, f facts.Fact) callResolution {
	var call callResolution
	call.method = routeindex.NormalizeMethod(f.PropString("method"))
	switch call.method {
	case "":
		call.reason = ReasonNoMethod
	default:
		call.np = m.NormalizePath(f.Name)
		if m.IsGenericPath(call.np) {
			call.reason = ReasonGenericPath
			break
		}
		// Canonicalize the leading slash so a base-relative client path
		// ("settings/x") matches the indexed suffix form ("/settings/x").
		call.clientPath = routeindex.CanonicalLeadingSlash(call.np)
		// Try the client path's trailing-segment suffixes against the server
		// suffix index, longest first. The server index already holds suffixes
		// of every server path, so matching client suffixes too makes the join
		// symmetric: it resolves a client call that carries an extra gateway/BFF
		// prefix ("/api/settings/tickets/{}/resolve") to a server serving the
		// un-prefixed path ("/tickets/{}/resolve"), as well as the reverse (a
		// base-relative client calling a longer server path).
		call.matches, call.matchedPath, call.viaParam = m.LookupClientMatchesDetailed(server, call.clientPath, call.method)
		call.matches = noLongerThanAbsolute(f, call.clientPath, call.matches)
		// A client path with one literal segment ("{}/prepare", an unknown base and a
		// word) only matches a server path that says no more than that. Joined to
		// "/admin/v1/shops/requests/{}/prepare" it shares one word, which is no
		// evidence the two are the same endpoint.
		// A rejected match is no verb problem: the verb fits, the path is too thin.
		if routeindex.SingleSegmentPath(call.np) && len(call.matches) > 0 {
			if call.matches = atMostOneLiteral(call.matches); len(call.matches) == 0 {
				call.reason = ReasonThinPath
			}
		}
		call.provider, call.unambiguous = pickProvider(m, f, call.matches)
		// A single-segment path (/activate) cleared the generic vocabulary but
		// is thinner evidence than a multi-segment one: there is less path to
		// coincide by accident, so a hint-disambiguated pick among several
		// candidate providers is normally not enough. Demand an outright
		// unambiguous match — with one carve-out: a hint whose normalized form
		// EQUALS a provider's label exactly is not a coincidence class (the
		// source names the host — `${config.ACME_HOST}/mcp` — and two
		// loaded repos serving /mcp is precisely the case that hint exists
		// for). Substring hint matches stay rejected for these paths. A service alias
		// the config declares names the repo just as outright.
		//
		// Only target_hint qualifies, for the same reason the external
		// classification below says so: serviceHint falls back to the `api`
		// prop, which is the client FILE's name. A file named api.ts would
		// otherwise elect the repo named api out of several candidates, and
		// renaming that file would move the dependency.
		if call.provider != "" && routeindex.SingleSegmentPath(call.np) && !call.unambiguous &&
			facts.NormalizeRepoLabel(namedProvider(m, f)) != facts.NormalizeRepoLabel(call.provider) {
			call.provider = ""
		}
		// A base-relative one-segment call ("banners") is a suffix of a URL whose base
		// was not read: any repository serving a path that ends in that segment could
		// be its provider, not only one serving it bare. Ambiguous unless the source
		// names the host.
		if call.provider != "" && baseRelativeSingleSegment(f.Name, call.np) &&
			facts.NormalizeRepoLabel(namedProvider(m, f)) != facts.NormalizeRepoLabel(call.provider) {
			if repos := routeindex.TailRepos(server, lastSegment(call.np), call.method); len(repos) > 1 {
				call.provider = ""
			}
		}
		if call.provider != "" {
			call.bucket = bucketResolved
			call.reason = ""
			return call
		}
		if len(call.matches) > 0 {
			// A server serves this path AND this verb, so the call matched and no
			// candidate was chosen: an alias naming none of them, or several repos
			// with nothing to pick between (the single-segment rule included).
			// Neither is a verb problem.
			if _, aliased := declaredProvider(m, f); aliased {
				call.reason = ReasonAliasNotServing
			} else {
				call.reason = ReasonAmbiguousProvider
			}
		}
	}

	// A call to a hardcoded external host (e.g. a third-party API) that matched
	// no loaded repo is bucketed separately instead of left in unresolved —
	// otherwise it reads as an internal blind spot it is not. Externality is
	// claimed from the URL literal naming a foreign host, and from nothing
	// else: a target_hint that resolves to no loaded repo is as consistent
	// with a derivation that named no provider as with a third-party call,
	// and filing a blind spot as an expected non-match stops it being
	// reported at all. Ordering matters: a route tagged external may still
	// target a hardcoded internal host that is loaded, and such a call keeps its
	// edge, which is why this is decided only after a failed match.
	if routeindex.IsExternalClient(f) {
		call.bucket = bucketExternal
		return call
	}
	// Attribution by declared intent: when the calling repo's declaration names
	// exactly one http-client seam, an unmatched call is attributed to that
	// declared target — counted in its own bucket, never as a resolved edge
	// endpoint. It applies to every unresolved call, the ones with no usable verb or
	// a generic path included, because the edge pass has always counted them there.
	if target, ok := declaredTargets[f.Repo]; ok && target != f.Repo {
		call.bucket = bucketDeclared
		call.reason = ReasonDeclaredTarget
		return call
	}
	call.bucket = bucketUnresolved
	return call
}

// soleDeclaredHTTPTargets maps every repo whose declaration names exactly ONE
// http-client seam to that seam's target. Repos naming several are absent: with
// more than one candidate the attribution would be a guess, and the whole point
// of the bucket is that it is stated rather than inferred.
//
// Built once per pass, deliberately. The lookup is needed per unmatched call
// site, and answering it by scanning every fact each time made both passes
// O(call sites × facts) — invisible on a fixture, quadratic on an estate.
func soleDeclaredHTTPTargets(all []facts.Fact) map[string]string {
	targets := map[string]string{}
	counts := map[string]int{}
	for _, f := range all {
		if f.Kind != facts.KindIntent || f.Repo == "" ||
			f.PropString("intent_kind") != "consumes" ||
			f.PropString("via") != facts.ViaHTTPClient {
			continue
		}
		counts[f.Repo]++
		targets[f.Repo] = f.PropString("target")
	}
	for repo, n := range counts {
		if n != 1 {
			delete(targets, repo)
		}
	}
	return targets
}

// pickProvider resolves which provider repo a client route points at, and
// whether that resolution was unambiguous. With a single candidate repo it
// returns (repo, true); with several it uses the client's service hint
// (target_hint / api / spec basename) to disambiguate, returning (repo, false),
// and ("", false) when still ambiguous.
//
// A call its OWN repo serves resolves to that repo: the nearest explanation for
// "this frontend calls /v1/search" is the backend sitting beside it, not an
// API-compatible reimplementation in some other loaded repo. Returning the self
// repo counts the call resolved for coverage while the caller's provider !=
// f.Repo guard keeps it from drawing an edge. Without this, a repo that both
// serves and calls a path is the one candidate that can never win, and any repo
// whose own routes extract thinly hands its whole client surface to a neighbour.
// The trade-off is a genuine BFF that proxies a path it also serves: its edge is
// dropped — a miss, in a linker that everywhere prefers missing to fabricating.
//
// A service alias the config declares for a configured client's service name is a
// constraint, not a preference: only the aliased repo may provide the call. When it
// serves none of the matches there is no provider at all, even with one other
// candidate, because that edge would contradict what the user stated.
//
// A repo that only documents the path in a specification gives way to one that
// registers it.
//
// The hint picks deterministically. An exact label match wins; failing that, a single
// substring match; anything else is ambiguous. Taking the first substring match in map
// order made one snapshot link the same call to different repos from run to run.
func pickProvider(m *routeindex.Matcher, client facts.Fact, matches []routeindex.RouteRef) (string, bool) {
	// providers maps each candidate repo to whether a program in it registers the
	// path, as opposed to a specification in it declaring the path.
	providers := map[string]bool{}
	implemented := false
	for _, ref := range matches {
		if ref.Repo == client.Repo {
			return client.Repo, true
		}
		providers[ref.Repo] = providers[ref.Repo] || !ref.Spec
		implemented = implemented || !ref.Spec
	}
	if len(providers) == 0 {
		return "", false
	}
	// A call that names its service picks it among every repository serving the path,
	// before a specification is set aside for code: a client generated from one
	// service's spec calls that service, whatever else registers the same path.
	if _, declared := declaredProvider(m, client); !declared && len(providers) > 1 {
		all := make([]string, 0, len(providers))
		for p := range providers {
			all = append(all, p)
		}
		sort.Strings(all)
		if p, ok := hintedProvider(serviceHint(client), all, true); ok {
			return p, false
		}
	}
	// A specification describes a server. When one repository registers the path and
	// another only documents it, they are not two candidates: the first serves the
	// call and the second is its description.
	if implemented {
		for p, registers := range providers {
			if !registers {
				delete(providers, p)
			}
		}
	}
	candidates := make([]string, 0, len(providers))
	for p := range providers {
		candidates = append(candidates, p)
	}
	sort.Strings(candidates)

	if repo, ok := declaredProvider(m, client); ok {
		want := facts.NormalizeRepoLabel(repo)
		for _, p := range candidates {
			if facts.NormalizeRepoLabel(p) == want {
				return p, len(candidates) == 1
			}
		}
		return "", false
	}
	if len(candidates) == 1 {
		return candidates[0], true
	}
	p, _ := hintedProvider(serviceHint(client), candidates, false)
	return p, false
}

// hintedProvider picks the one candidate a service hint names: by its whole label,
// else by a label containing the hint or contained in it, else as the only candidate
// sharing a word of the hint (messaging-internal names chat-messaging).
//
// strict leaves out the containment tier, whose loose match is only safe once the
// candidates have been narrowed to the repositories that implement the path.
func hintedProvider(raw string, candidates []string, strict bool) (string, bool) {
	hint := facts.NormalizeRepoLabel(raw)
	if hint == "" {
		return "", false // ambiguous, no hint
	}
	// A generic word names a repository only by being its whole name.
	loose := !genericHints[hint]
	var exact, partial, worded []string
	words := serviceWords(raw)
	for _, p := range candidates {
		switch label := facts.NormalizeRepoLabel(p); {
		case label == hint:
			exact = append(exact, p)
		case loose && !strict && (strings.Contains(label, hint) || strings.Contains(hint, label)):
			partial = append(partial, p)
		case loose:
			for w := range serviceWords(p) {
				if words[w] {
					worded = append(worded, p)
					break
				}
			}
		}
	}
	switch {
	case len(exact) == 1:
		return exact[0], true
	case len(exact) == 0 && len(partial) == 1:
		return partial[0], true
	case len(exact) == 0 && len(partial) == 0 && len(worded) == 1:
		return worded[0], true
	}
	return "", false
}

// declaredProvider returns the repository the config's service_aliases maps a
// configured client's service name to. Only a route read through a declared client
// qualifies: an alias maps the service name that client passes, and an env-derived or
// file-name hint on any other route is not that name.
func declaredProvider(m *routeindex.Matcher, client facts.Fact) (string, bool) {
	if client.PropString(facts.PropClientSpec) == "" {
		return "", false
	}
	return m.ServiceAlias(client.PropString("target_hint"))
}

// namedProvider is the repository a client route names outright: the repo its service
// name is aliased to, else its target_hint.
func namedProvider(m *routeindex.Matcher, client facts.Fact) string {
	if repo, ok := declaredProvider(m, client); ok {
		return repo
	}
	return client.PropString("target_hint")
}

// declaredMatches narrows a configured call's matches to the repository its service
// alias makes the provider, exactly as pickProvider chooses it for the edge. Without an
// alias, or when the alias names no repository among the matches, the matches are
// returned unchanged.
func declaredMatches(m *routeindex.Matcher, client facts.Fact, matches []routeindex.RouteRef) []routeindex.RouteRef {
	if _, ok := declaredProvider(m, client); !ok {
		return matches
	}
	provider, _ := pickProvider(m, client, matches)
	if provider == "" {
		return matches
	}
	var out []routeindex.RouteRef
	for _, ref := range matches {
		if ref.Repo == provider {
			out = append(out, ref)
		}
	}
	return out
}

// httpVia returns the via label for an HTTP edge derived from a client route:
// "grpc" for a gRPC call site, "http-client" for a hand-written HTTP client call
// site, "http" for an OpenAPI client spec (the default).
//
// The hand-written set is facts.HandWrittenClientSources, declared beside the
// RouteSource constants the extractors emit. It used to be a private copy here, which
// is precisely how it came to omit the two Java sources for as long as the Java
// HTTP-client extractor existed: nothing tied this reader to those writers.
func httpVia(client facts.Fact) string {
	if client.PropString(facts.PropFramework) == facts.FrameworkGRPC {
		return facts.ViaGRPC
	}
	if facts.HandWrittenClientSources[client.PropString(facts.PropSource)] {
		return facts.ViaHTTPClient
	}
	return facts.ViaHTTP
}

// matchConfidence classifies how trustworthy an HTTP route match is. It is
// "verified" only when the client called a provider's complete server path
// (not just a trailing fragment), the provider was the sole candidate (not
// disambiguated by a name hint), and the client path carried no inferred {}
// placeholder; otherwise "probable".
func matchConfidence(clientPath, np, provider string, matches []routeindex.RouteRef, unambiguous bool) string {
	if !unambiguous || strings.Contains(np, "{}") {
		return "probable"
	}
	for _, m := range matches {
		if m.Repo == provider && m.FullPath == clientPath {
			return "verified"
		}
	}
	return "probable"
}

func serviceHint(f facts.Fact) string {
	// target_hint (derived from a wrapper-client constant or base-URL env var) is
	// the most specific provider signal, so it is consulted first.
	if h := f.PropString("target_hint"); h != "" {
		return h
	}
	if api := f.PropString("api"); api != "" {
		return api
	}
	if spec := f.PropString("spec_file"); spec != "" {
		base := filepath.Base(spec)
		return strings.TrimSuffix(base, filepath.Ext(base))
	}
	return ""
}

// --- server-side inverse: routes no loaded client calls ---

// other repo loaded there are no clients for a route to be unused by.
//
// It returns two sets, and the second is not derivable from the first. Evaluated
// holds the routes this pass was able to reason about at all; unmatched holds the
// subset of those it found no caller for. Everything the pass declines — a UI
// route, a GraphQL operation, a route with no verb, a generic path like /health,
// and every route in a repo that serves no cross-repo client — is absent from
// BOTH, because "no caller found" and "never looked" are different verdicts and a
// caller that cannot tell them apart will publish the second as the first.
//
// unreached holds the matched routes every one of whose calls the client's extractor
// marked as code the application cannot run (facts.PropClientReachable false): an API
// method no page reaches. Such a route is called in the source and never in practice.
// It is a subset of the matched routes, reported beside them rather than instead.
func ServerRouteVerdicts(m *routeindex.Matcher, all []facts.Fact) (evaluated, unmatched, unreached map[string]bool) {
	v := ServerRouteVerdictsWithTraffic(m, all)
	return v.Evaluated, v.Unmatched, v.Unreached
}

// ClientTraffic is the strongest trigger among the client calls that match a server
// route: how the client runs the call (facts.ClientTriggerPoll, Mount or Action),
// whether on every page, a poll's stated interval, and the client function that makes
// that call.
type ClientTraffic struct {
	Trigger   string
	EveryPage bool
	PollMs    int
	Caller    string
}

// trafficRank orders triggers as the extractor does: poll, mount, action.
var trafficRank = map[string]int{facts.ClientTriggerPoll: 3, facts.ClientTriggerMount: 2, facts.ClientTriggerAction: 1}

// stronger reports whether a means more traffic than b: a stronger trigger, then on
// every page, then a stated, shorter interval, then the caller's name for a fixed order.
func (a ClientTraffic) stronger(b ClientTraffic) bool {
	if ra, rb := trafficRank[a.Trigger], trafficRank[b.Trigger]; ra != rb {
		return ra > rb
	}
	if a.EveryPage != b.EveryPage {
		return a.EveryPage
	}
	if a.PollMs != b.PollMs {
		if a.PollMs == 0 || b.PollMs == 0 {
			return b.PollMs == 0
		}
		return a.PollMs < b.PollMs
	}
	return a.Caller < b.Caller
}

// clientTraffic is how a client call is triggered, when the extractor said.
func clientTraffic(f facts.Fact) (ClientTraffic, bool) {
	t := f.PropString(facts.PropClientTrigger)
	if trafficRank[t] == 0 {
		return ClientTraffic{}, false
	}
	ms, _ := f.PropAny(facts.PropClientPollMs).(int)
	if fl, ok := f.PropAny(facts.PropClientPollMs).(float64); ok {
		ms = int(fl)
	}
	return ClientTraffic{
		Trigger:   t,
		EveryPage: f.PropAny(facts.PropClientEveryPage) == true,
		PollMs:    ms,
		Caller:    f.PropString(facts.PropCaller),
	}, true
}

// RouteVerdicts is ServerRouteVerdicts with the traffic each matched route receives.
type RouteVerdicts struct {
	Evaluated, Unmatched, Unreached map[string]bool
	// Unjudged holds the matched routes no matching call is known to run, while at
	// least one of them is a call whose client could not tell (facts.ReachUnjudged).
	// Such a route stays out of Unreached, since the call may well be sent, and this
	// says nobody could judge whether it is.
	Unjudged map[string]bool
	Traffic  map[string]ClientTraffic
}

// ServerRouteVerdictsWithTraffic is ServerRouteVerdicts, and for each matched server
// route the strongest trigger among the client calls that match it.
func ServerRouteVerdictsWithTraffic(m *routeindex.Matcher, all []facts.Fact) RouteVerdicts {
	if len(reposOf(all)) < 2 {
		return RouteVerdicts{}
	}

	// Index server routes by normalized path-suffix + method, exactly as linkHTTP
	// does, while recording every distinct server route identity so the un-hit
	// ones can be reported afterwards.
	server, identities := servableIndex(m, all, true)

	// Mark every server route any client resolves to (by suffix + method) as used,
	// and record which repos actually serve a cross-repo client (HTTP providers).
	//
	// Deliberately generous: when several repositories serve a path, every one of them
	// counts as called, because nothing says which one is, and flagging a route that is
	// in use is the unsafe direction for a verdict that may drive its removal. A service
	// alias is the exception. The config states which repository the call reaches, so
	// the others serving the same path were not called by it.
	matched, reached, known := map[string]bool{}, map[string]bool{}, map[string]bool{}
	traffic := map[string]ClientTraffic{}
	providerRepos := map[string]bool{}
	for _, f := range all {
		if f.Repo == "" {
			continue
		}
		reach := facts.ClientReach(f)
		runs := reach != facts.ReachNeverRuns
		tr, hasTraffic := clientTraffic(f)
		for _, ref := range routesCalledBy(m, server, f) {
			key := routeindex.RouteIdentityKey(ref.Repo, ref.Method, ref.Path)
			matched[key] = true
			if runs {
				reached[key] = true
			}
			if reach == facts.ReachRuns {
				known[key] = true
			}
			if hasTraffic && runs {
				if prev, ok := traffic[key]; !ok || tr.stronger(prev) {
					traffic[key] = tr
				}
			}
			if ref.Repo != f.Repo {
				providerRepos[ref.Repo] = true
			}
		}
	}

	// Only a repo that serves at least one cross-repo client is an HTTP provider
	// for which "unused by clients" is meaningful. A pure consumer or leaf repo (a
	// frontend's own page routes, a mobile app) has no clients among the loaded
	// repos, so flagging its routes would be vacuous noise — skip it, the same way
	// a single-repo snapshot is skipped, applied per repo.
	v := RouteVerdicts{Evaluated: map[string]bool{}, Unmatched: map[string]bool{}, Unreached: map[string]bool{}, Unjudged: map[string]bool{}, Traffic: map[string]ClientTraffic{}}
	for id := range identities {
		if !providerRepos[routeindex.RepoFromIdentity(id)] {
			continue
		}
		v.Evaluated[id] = true
		if matched[id] {
			if !reached[id] {
				v.Unreached[id] = true
			} else if !known[id] {
				// Reached only through calls nobody judged.
				v.Unjudged[id] = true
			}
			if t, ok := traffic[id]; ok {
				v.Traffic[id] = t
			}
			continue
		}
		v.Unmatched[id] = true
	}
	return v
}

// servableIndex indexes the server routes client calls are matched against, by
// normalized path suffix and verb, and records each indexed route's identity.
// requireRepo restricts it to repository-labelled routes, which the cross-repo verdicts
// need; an endpoint's callers in a single repository do not.
//
// Generic paths (/health, /status, /metrics) are left out: the matcher refuses to link
// these (a client call to one is dropped by the same routeindex.IsGenericPath filter in
// routesCalledBy), so there is no telling whether a client uses them, and infra or
// non-client callers commonly do. Excluding them keeps the unused verdict to routes that
// can actually be reasoned about, never flagging a generic endpoint that may be in use.
// This is a vocabulary test, not a segment count, so a named single-segment route
// (/activate) is indexed: it is linkable, and its verdict is therefore meaningful.
func servableIndex(m *routeindex.Matcher, all []facts.Fact, requireRepo bool) (map[string][]routeindex.RouteRef, map[string]bool) {
	server := map[string][]routeindex.RouteRef{}
	identities := map[string]bool{}
	for _, f := range all {
		if !m.IsServableRoute(f) || (requireRepo && f.Repo == "") {
			continue
		}
		method := routeindex.NormalizeMethod(f.PropString("method"))
		identities[routeindex.RouteIdentityKey(f.Repo, method, f.Name)] = true
		for _, p := range m.ServerPaths(f) {
			m.IndexServerRef(server, routeindex.RouteRef{Repo: f.Repo, Method: method, Path: f.Name, FullPath: p, Spec: routeindex.IsSpecRoute(f)})
		}
	}
	return server, identities
}

// routesCalledBy returns the server routes one client call reaches under the used-route
// rule: every route it matches, narrowed to the chosen provider only when a declared
// service alias names one (see declaredMatches). Nil for anything but a client route,
// and for a call with no usable verb or a generic path.
//
// The server-route verdicts and an endpoint's callers both read it, so "this route is
// used" and "this call is one of its callers" cannot disagree.
func routesCalledBy(m *routeindex.Matcher, server map[string][]routeindex.RouteRef, f facts.Fact) []routeindex.RouteRef {
	if f.Kind != facts.KindRoute || routeindex.RoleOf(f) != facts.RoleClient || routeindex.IsNonHTTPRoute(f) {
		return nil
	}
	method := routeindex.NormalizeMethod(f.PropString("method"))
	if method == "" {
		return nil
	}
	np := m.NormalizePath(f.Name)
	if m.IsGenericPath(np) {
		return nil
	}
	matches, _ := m.LookupClientMatches(server, routeindex.CanonicalLeadingSlash(np), method)
	matches = noLongerThanAbsolute(f, routeindex.CanonicalLeadingSlash(np), matches)
	// The thin-path rule resolveCall applies: one word after a base enola could not
	// read ("{}/details") reaches only a server path that says no more. Without it
	// here, a call the linker declined was still listed as a caller of every route
	// ending in a parameter and that word.
	if routeindex.SingleSegmentPath(np) {
		matches = atMostOneLiteral(matches)
	}
	return declaredMatches(m, f, matches)
}

// CallersOf returns the client call sites that call any of the given server routes,
// under exactly the rule the server-route verdicts mark a route used by: the linker's
// own matching (suffixes, format extensions, base-relative paths, verbs, parameter
// matching when the vocabulary turns it on), generous where several repositories serve
// a path, and narrowed by a declared service alias.
//
// Unlike the verdicts it answers in a single-repository snapshot too: a frontend and the
// backend it calls routinely share one repository, and who calls an endpoint is as much
// a question there.
func CallersOf(m *routeindex.Matcher, all []facts.Fact, servers []facts.Fact) []facts.Fact {
	want := map[string]bool{}
	for _, f := range servers {
		want[routeindex.RouteIdentityKey(f.Repo, routeindex.NormalizeMethod(f.PropString("method")), f.Name)] = true
	}
	if len(want) == 0 {
		return nil
	}
	index, _ := servableIndex(m, all, false)
	var out []facts.Fact
	for _, f := range all {
		for _, ref := range routesCalledBy(m, index, f) {
			if want[routeindex.RouteIdentityKey(ref.Repo, ref.Method, ref.Path)] {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// NewCallerFinder answers endpoint.Analyze's caller question with CallersOf
// over a snapshot's facts.
func NewCallerFinder(m *routeindex.Matcher, all []facts.Fact) endpoint.CallerFinder {
	return func(servers []facts.Fact) []facts.Fact { return CallersOf(m, all, servers) }
}

// StoreCallerFinder is NewCallerFinder over store under the vocabulary v, reading the
// facts only when asked: impact asks only when the change reaches an endpoint.
func StoreCallerFinder(store *facts.Store, v *vocab.Set) endpoint.CallerFinder {
	m := routeindex.New(v)
	return func(servers []facts.Fact) []facts.Fact { return CallersOf(m, store.All(), servers) }
}

// AnalyzeEndpoint is endpoint.Analyze with its callers found by this signal's own
// matching, under the given linking vocabulary, so a call the linker linked is a
// caller here too. The tool and the command both answer through it, which is what
// keeps them from composing the finder two ways.
func AnalyzeEndpoint(store *facts.Store, v *vocab.Set, query string, maxRoutes int) endpoint.Impact {
	m := routeindex.New(v)
	return endpoint.AnalyzeWith(store, query, maxRoutes, NewCallerFinder(m, store.All()), newEndpointReach(store), newCallsOf(m))
}

// newCallsOf names the followed routes one client call reaches, under the rule
// CallersOf finds callers by, so a caller's calls are the routes it was found for.
func newCallsOf(m *routeindex.Matcher) endpoint.CallsOf {
	return func(servers []facts.Fact) func(facts.Fact) []string {
		index, _ := servableIndex(m, servers, false)
		return func(client facts.Fact) []string {
			var out []string
			for _, ref := range routesCalledBy(m, index, client) {
				if r := ref.Method + " " + ref.Path; !slices.Contains(out, r) {
					out = append(out, r)
				}
			}
			return out
		}
	}
}

// newEndpointReach answers which endpoints of a calling service reach its call,
// with impact's endpoint search, built on the first question. A route both a spec
// and its generated wrapper serve is one endpoint, at the stronger precision.
func newEndpointReach(store *facts.Store) endpoint.EndpointReach {
	var find impact.EndpointFinder
	return func(repo string, symbols []string) []endpoint.CallerEndpoint {
		graph := store.Graph()
		if graph == nil {
			return nil
		}
		if find == nil {
			find = impact.NewEndpointFinder(store, graph)
		}
		var out []endpoint.CallerEndpoint
		at := map[string]int{}
		for _, e := range find(symbols) {
			if repo != "" && e.Repo != repo {
				continue
			}
			key := e.Method + " " + e.Path
			if i, ok := at[key]; ok {
				if out[i].Precision != impact.PrecisionCall && e.Precision == impact.PrecisionCall {
					out[i].Precision, out[i].Handler = e.Precision, e.Handler
				}
				continue
			}
			at[key] = len(out)
			out = append(out, endpoint.CallerEndpoint{Method: e.Method, Path: e.Path, Handler: e.Handler, Precision: e.Precision})
		}
		return out
	}
}

// The Reason* constants are the exhaustive set of values written to a client route's
// "unmatched_reason" prop by UnmatchedClientRouteKeys (surfaced via
// query_facts(kind=route, prop=unmatched_reason)). They are the string source of
// truth: the doc comments on UnmatchedClientRouteKeys and Engine.flagUnmatchedRoutes
// name them rather than restating the literals, so the value set cannot be described
// in two files and silently drift. Changing a value here changes emitted facts.
const (
	ReasonNoMethod = "no_method" // the call site carried no usable HTTP verb
	// ReasonDeclaredTarget marks a call that matched no server route but whose
	// repo declares exactly one http-client seam: attributed there by intent,
	// labeled as such, never resolved into an edge.
	ReasonDeclaredTarget = "attributed_by_intent"
	// ReasonOutsideSnapshot: the call's target hint names a service no loaded
	// repository is.
	ReasonOutsideSnapshot = "outside_snapshot"
	ReasonGenericPath     = "generic_path" // a sub-2-segment path the matcher deliberately skips
	// ReasonThinPath marks a call naming one word after a base enola could not read
	// ("{}/prepare") whose verb and word only servers saying more than that serve
	// ("/admin/v1/shops/requests/{id}/prepare"). One shared word is no evidence of one
	// endpoint, so it is declined, not a verb mismatch.
	ReasonThinPath       = "thin_path"
	ReasonMethodMismatch = "method_mismatch" // a server route serves this path suffix, but not this verb
	// ReasonAmbiguousProvider marks a call more than one loaded repository serves, with
	// nothing that chooses between them. Reporting it as a verb mismatch sent a reader
	// looking for a wrong verb the call does not have.
	ReasonAmbiguousProvider = "ambiguous_provider"
	// ReasonAliasNotServing marks a configured client call whose service name the config
	// aliases to a repository serving none of the matching routes. The alias is a
	// constraint, so the repositories that do serve it are not used instead.
	ReasonAliasNotServing = "alias_not_serving"
	ReasonPathUnknown     = "path_unknown" // no server route shares a >=2-segment suffix with this path
	// ReasonVersionMismatch marks a call whose path and verb a server does serve, but
	// only under another API version: the call says /v1, every route that fits says /v2.
	ReasonVersionMismatch = "version_mismatch"
)

// UnmatchedClientRouteKeys is UnmatchedClientCallReasons keyed by route identity (see
// routeindex.RouteIdentity), for a caller holding no call site. Two call sites of one
// identity can be unresolved for different reasons; the first in fact order is kept.
// Stamping a call site reads UnmatchedClientCallReasons instead: under one identity, a
// call whose hint names a service outside the snapshot labelled its twin with no hint
// outside_snapshot too, and coverage counted the twin as unresolved.
func UnmatchedClientRouteKeys(m *routeindex.Matcher, all []facts.Fact) map[string]string {
	calls := UnmatchedClientCallReasons(m, all)
	if calls == nil {
		return nil
	}
	out := map[string]string{}
	for _, f := range all {
		if reason, ok := calls[ClientCallKey(f)]; ok && f.Kind == facts.KindRoute {
			if _, seen := out[routeindex.RouteIdentity(f)]; !seen {
				out[routeindex.RouteIdentity(f)] = reason
			}
		}
	}
	return out
}

// UnmatchedClientCallReasons returns, per client call site (see ClientCallKey), every
// call the cross-repo HTTP linker could not resolve to a loaded server route,
// mapped to one of the Reason* constants: ReasonNoMethod, ReasonGenericPath,
// ReasonThinPath, ReasonAmbiguousProvider, ReasonAliasNotServing, ReasonDeclaredTarget,
// ReasonMethodMismatch (a server serves this path suffix, but not this verb),
// ReasonVersionMismatch (a server serves it, under another API version), or
// ReasonPathUnknown (no server shares a >=2-segment suffix with this path). It mirrors
// linkHTTP's exact resolution steps, so the set is precisely the client calls that
// fell into the unresolved coverage count — the queryable counterpart to the
// aggregate edge_coverage numbers. External calls (hardcoded third-party hosts) are
// expected non-matches and are omitted. Returns nil for single-repo snapshots.
func UnmatchedClientCallReasons(m *routeindex.Matcher, all []facts.Fact) map[string]string {
	if len(reposOf(all)) < 2 {
		return nil
	}
	server := m.IndexServerRoutes(all)
	serverSuffixes := m.IndexServerPathSuffixes(all)
	declaredTargets := soleDeclaredHTTPTargets(all)
	loaded := map[string]bool{}
	for r := range reposOf(all) {
		loaded[facts.NormalizeRepoLabel(r)] = true
		// As written too: a spec file name is compared with it word by word.
		loaded[strings.ToLower(r)] = true
	}
	unmatched := map[string]string{}
	for _, f := range all {
		if f.Kind != facts.KindRoute || f.Repo == "" || routeindex.RoleOf(f) != facts.RoleClient {
			continue
		}
		if routeindex.IsNonHTTPRoute(f) {
			continue // GraphQL operations are the graphql signal's domain and a hook
			// point is no HTTP call; an HTTP verb-and-path reason stamped on either
			// is noise, not triage
		}
		call := resolveCall(m, server, declaredTargets, f)
		switch call.bucket {
		case bucketResolved, bucketExternal:
			// Resolved, or a hardcoded external host: an expected non-match, not a
			// blind spot.
			continue
		}
		reason := call.reason
		if call.bucket == bucketUnresolved && servedNowhere(m, call, server, serverSuffixes) && hintOutsideSnapshot(m, f, loaded) {
			reason = ReasonOutsideSnapshot
		}
		if reason == "" {
			// No server route matched the call's verb. Distinguish "a server serves
			// this path but not this verb" from "no server serves this path at all",
			// so the residual is self-triaging.
			switch {
			case m.ServedAtAnotherVersion(server, call.clientPath, call.method):
				reason = ReasonVersionMismatch
			case m.ClientPathHasServer(serverSuffixes, call.clientPath):
				reason = ReasonMethodMismatch
			default:
				reason = ReasonPathUnknown
			}
		}
		unmatched[ClientCallKey(f)] = reason
	}
	return unmatched
}

// reposOf returns the number of distinct repo labels in a fact set. The unmatched
// passes are meaningless below two: with no other repo loaded there are no clients for
// a route to be unused by.
func reposOf(all []facts.Fact) map[string]bool {
	out := map[string]bool{}
	for _, f := range all {
		if f.Repo != "" {
			out[f.Repo] = true
		}
	}
	return out
}

// baseRelativeSingleSegment reports whether a client path was written without a
// leading slash and has one literal segment and no parameter.
func baseRelativeSingleSegment(raw, np string) bool {
	raw = strings.TrimSpace(raw)
	return raw != "" && !strings.HasPrefix(raw, "/") && !strings.Contains(raw, "://") &&
		!strings.Contains(np, "{}") && routeindex.SingleSegmentPath(np)
}

func lastSegment(np string) string {
	np = strings.TrimRight(np, "/")
	if i := strings.LastIndex(np, "/"); i >= 0 {
		return np[i+1:]
	}
	return np
}

// noLongerThanAbsolute keeps, for a call to a hardcoded external host, the matches
// whose full server path is no longer than the call's path. A URL naming its host
// states the whole path, so a server path that only ends in it (/oauth/token inside
// /api/auth/oauth/token) is another endpoint on another host. A longer CLIENT path
// still matches: a gateway in front of a loaded service adds a prefix, never removes
// one. Any other call keeps every match.
func noLongerThanAbsolute(f facts.Fact, clientPath string, refs []routeindex.RouteRef) []routeindex.RouteRef {
	if len(refs) == 0 || !routeindex.IsExternalClient(f) {
		return refs
	}
	segments := func(p string) int { return len(strings.FieldsFunc(p, func(r rune) bool { return r == '/' })) }
	limit := segments(clientPath)
	var out []routeindex.RouteRef
	for _, r := range refs {
		if segments(r.FullPath) <= limit {
			out = append(out, r)
		}
	}
	return out
}

// atMostOneLiteral keeps the matches whose full server path has at most one literal
// (non-parameter) segment.
func atMostOneLiteral(refs []routeindex.RouteRef) []routeindex.RouteRef {
	var out []routeindex.RouteRef
	for _, r := range refs {
		literals := 0
		for _, seg := range strings.Split(r.FullPath, "/") {
			if seg != "" && seg != "{}" && strings.Trim(seg, "0123456789") != "" {
				literals++
			}
		}
		if literals <= 1 {
			out = append(out, r)
		}
	}
	return out
}
