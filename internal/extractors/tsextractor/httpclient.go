package tsextractor

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/litfold"
)

// httpClientCall matches a fetch()/makeRequest() call whose first argument is a
// string or template literal. Group 1 is the verb name; the URL literal is
// captured into one of groups 2-4 (double-quote, single-quote, or backtick — RE2
// has no backreferences). e.g. this.makeRequest<T>('/api/settings/feedback', { method: 'POST' })
//
//	fetch(`${API_BASE_URL}/api/user/current`, { method: 'GET' })
//
// The leading `(?:^|[^\w])` is a left word-boundary: it keeps member forms like
// `window.fetch(` / `this.makeRequest(` (preceded by `.`) while rejecting calls
// whose name merely ENDS in "fetch" — `router.prefetch(...)`, `query.refetch(...)`
// — which are navigation/cache primitives, not outbound HTTP.
// The optional type-argument group is bounded on "(" rather than ">", because a
// TypeScript type argument is routinely NESTED — fetch<ApiResponse<Foo>>(…) — and
// "<[^>]*>" stops at the inner ">", leaving the following "\s*\(" to meet a ">"
// and fail. RE2 has no recursion, so the empty alternative is no rescue: it then
// meets "<" and fails too, and the call is silently not a call. A type argument
// never contains "(", so "[^()]*" runs greedily to the last ">" before the call
// parenthesis and spans any nesting depth. Same reasoning at verbNamedCall and
// lowerVerbCall — all three shared the defect.
var httpClientCall = regexp.MustCompile("(?:^|[^\\w])(fetch|makeRequest)\\s*(?:<[^()]*>)?\\s*\\(\\s*(?:\"([^\"]*)\"|'([^']*)'|`([^`]*)`)")

// identArgCall matches a fetch()/makeRequest() call whose first argument is a
// bare identifier — the single-assignment derivation site. The literal it was
// assigned (if exactly once, per litfold) then flows through cleanTSPath
// exactly as an inline argument would.
var identArgCall = regexp.MustCompile(`(?:^|[^\w])(fetch|makeRequest)\s*(?:<[^()]*>)?\s*\(\s*([A-Za-z_$][\w$]*)\s*[,)]`)

// urlAssignDecl matches a const/let/var binding of a string or template
// literal to a name, feeding the single-assignment store. Broader than
// baseLiteralDecl (which requires a "/"-rooted literal): a full-URL template
// like `${config.HOST}/mcp` is exactly the value worth deriving, and
// cleanTSPath applies its own path discipline downstream.
var urlAssignDecl = regexp.MustCompile("(?:const|let|var)\\s+([A-Za-z_$][\\w$]*)\\s*(?::[\\w<>\\[\\].,| ]*)?=\\s*(?:\"([^\"]*)\"|'([^']*)'|`([^`]*)`)")

// bareAssign matches a line-anchored reassignment of a plain identifier —
// `url = '/b'` or `url = compute()` — recorded so the single-assignment rule
// can KILL the name (litfold: assigned twice folds nothing, whatever the
// values). The `[^=>]` after "=" keeps ==, =>, and >= comparisons out; member
// assignments (a.b = …) have a dot and never match the identifier form.
var bareAssign = regexp.MustCompile(`(?m)^\s*([A-Za-z_$][\w$]*)\s*=[^=>]`)

// lowerVerbTemplateCall admits the interpolation-headed template shape that
// lowerVerbCall deliberately excludes: the argument must be a template whose
// head is a single interpolation and whose tail is "/"-rooted (litfold's
// template-tail rule), so a collection lookup like map.get(key) can still
// never match. This is the base-URL half of the gap the lowerVerbCall comment
// records as GAP-TS-06.
var lowerVerbTemplateCall = regexp.MustCompile("\\.(get|post|put|delete|patch)\\s*(?:<[^()]*>)?\\s*\\(\\s*`(\\$\\{[^}]+\\}/[^`]*)`")

// httpClientMethod matches a `method: 'POST'` option within a call's options
// object.
var httpClientMethod = regexp.MustCompile(`method\s*:\s*['"]([A-Za-z]+)['"]`)

// verbNamedCall matches an openapi-fetch–style verb-named method call whose first
// positional argument is a string/template literal path, where the HTTP method is
// the (uppercase) method name itself, e.g.
//
//	API.getApi().GET('/api/v3/items/{id}', { params: … })
//	ApiV3.getApi().DELETE('/api/v3/widgets/{id}/follow')
//
// Only uppercase verbs are matched here: that is the generated-client convention,
// and it avoids colliding with ordinary lowercase methods like map.get()/
// cache.delete(). The lowercase idiom is handled separately by lowerVerbCall,
// which pays for admitting it with a stricter argument rule.
var verbNamedCall = regexp.MustCompile("\\.(GET|POST|PUT|DELETE|PATCH)\\s*(?:<[^()]*>)?\\s*\\(\\s*(?:\"([^\"]*)\"|'([^']*)'|`([^`]*)`)")

// lowerVerbCall matches the hand-written client idiom that verbNamedCall's
// uppercase-only rule deliberately excludes — axios.get('/path'), http.post('/path'),
// apiClient.put('/path') — which is the dominant shape in TypeScript codebases and
// contributed no route fact at all until now.
//
// The collision that motivated the uppercase-only rule (map.get("key"),
// cache.delete(id), searchParams.get("q"), headers.get("content-type")) is answered
// here by requiring the first argument to be a "/"-ROOTED literal. That is not a new
// heuristic: cleanTSPath already rejects every non-"/"-rooted path downstream, so
// admitting one here that it would drop anyway is the only case this widening adds.
// A collection key beginning with "/" is vanishingly rare; a request path not
// beginning with one is not a request path.
//
// Deliberately NOT matched here: a lowercase call whose argument is a template
// starting with an interpolation (axios.get(`${base}/x`)) — admitting it in THIS
// pattern would re-open the collision the "/"-rooted rule closes. Those calls are
// now handled by lowerVerbTemplateCall under litfold's template-tail rule, which
// resolves the base-URL half formerly recorded as GAP-TS-06.
var lowerVerbCall = regexp.MustCompile("\\.(get|post|put|delete|patch)\\s*(?:<[^()]*>)?\\s*\\(\\s*(?:\"(/[^\"]*)\"|'(/[^']*)'|`(/[^`]*)`)")

// lowerVerbAbsoluteCall is lowerVerbCall for an absolute http(s) URL:
// axios.get("https://api.example.com/v1/x"). The "/"-rooted rule keeps out
// map.get("key") and headers.get("content-type"); an "http://" or "https://"
// literal is no such key, so it is admitted on its scheme instead. tsClientURL
// then splits the host and marks the route external, as it does for fetch.
var lowerVerbAbsoluteCall = regexp.MustCompile("\\.(get|post|put|delete|patch)\\s*(?:<[^()]*>)?\\s*\\(\\s*(?:\"(https?://[^\"]*)\"|'(https?://[^']*)'|`(https?://[^`]*)`)")

// urlProperty matches a `url:` object property whose value is a string/template
// literal — the options-object client idiom, e.g.
//
//	request({ token, type: 'query', url: `/v2/messages/${id}.json` })
//	{ type: 'post', payload: {…}, url: '/v2/messages.json' }
var urlProperty = regexp.MustCompile("\\burl\\s*:\\s*(?:\"([^\"]*)\"|'([^']*)'|`([^`]*)`)")

// urlPropertyIdent matches a `url:` property whose value is a bare identifier
// — `url: url` in an options object — the single-assignment derivation applied
// at the options-object site. The identifier resolves through the same litfold
// store as pass 1b; an unresolvable name contributes nothing.
var urlPropertyIdent = regexp.MustCompile(`\burl\s*:\s*([A-Za-z_$][\w$]*)\s*[,}]`)

// requestVerbProperty extracts the verb of a request-options object from its
// `type:`/`method:` property. The value may be an HTTP verb or an action verb
// (query/post/put/delete); mapClientVerb reconciles both.
var requestVerbProperty = regexp.MustCompile(`\b(type|method)\s*:\s*['"]([A-Za-z]+)['"]`)

// requestPayloadKey marks an object literal as an HTTP request descriptor by a
// request-payload sibling key (not a verb). Requiring one of these — or a
// verb-valued `type:`/`method:`, checked separately — next to a `url:` keeps
// router links, config objects, and SEO metadata (a Next.js `openGraph: { url,
// type: 'website', siteName, … }` block, JSON-LD) from being mistaken for
// outbound calls: those carry a `type:` whose value is not an HTTP verb and none
// of these payload keys.
var requestPayloadKey = regexp.MustCompile(`\b(?:token|payload|pagination|signal|headers|body|query|params)\s*:`)

// tsInterpolation matches a template-literal interpolation, e.g. ${id}. It sees
// no nesting; cleanTSPath uses collapseInterpolations, which does.
var tsInterpolation = regexp.MustCompile(`\$\{[^}]*\}`)

// baseLiteralDecl binds an identifier to a "/"-rooted string literal: a const/let/
// var, a class field (with optional modifiers preceding the name), or a constructor
// default parameter. Group 1 is the identifier; groups 2-4 are the literal
// (single/double/backtick — the backtick form excludes "{" so a template base that
// carries its own ${…} is not treated as a static base). Only "/"-rooted values are
// matched, so an absolute (http…) or env-derived base is deliberately not captured.
var baseLiteralDecl = regexp.MustCompile("(\\w+)\\s*(?::[\\w<>\\[\\].,| ]*)?=\\s*(?:'(/[^']*)'|\"(/[^\"]*)\"|`(/[^`{]*)`)")

// fileBaseLiterals maps an identifier to the "/"-rooted base-path literal it is
// bound to in this file (e.g. basePath -> "/api/settings/pricing"), so a client call
// written as `${this.basePath}/calculate` can be reconstructed to its full path
// instead of collapsing to the single-segment suffix "/calculate". An identifier
// bound to two different literals in the same file is ambiguous and dropped, so the
// resolver never guesses.
func fileBaseLiterals(src []byte) map[string]string {
	out := map[string]string{}
	ambiguous := map[string]bool{}
	for _, m := range baseLiteralDecl.FindAllSubmatchIndex(src, -1) {
		id := string(src[m[2]:m[3]])
		lit := firstNonEmptyGroup(src, m, 2, 3, 4)
		if lit == "" || ambiguous[id] {
			continue
		}
		if prev, ok := out[id]; ok && prev != lit {
			delete(out, id) // conflicting bindings -> unresolvable
			ambiguous[id] = true
			continue
		}
		out[id] = lit
	}
	return out
}

// optionsObjectAfter returns the options-object literal that is the call's second
// argument — the slice from its "{" to the matching "}" — or nil when the call has
// no options, or passes them as a variable rather than a literal.
//
// The method must be read from THIS call's options and nothing else. Scanning a
// flat byte window forward instead lets a later call's `method:` bleed backwards,
// so a plain `fetch("/a/b")` sitting above a POST reports POST — a wrong verb on a
// real path, which then mis-resolves (or fails to resolve) in the cross-repo
// linker. Pass 3 already scopes its scan with enclosingObject for the same reason.
func optionsObjectAfter(src []byte, pos int) []byte {
	i := pos
	skipSpace := func() {
		for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
			i++
		}
	}
	skipSpace()
	if i >= len(src) || src[i] != ',' {
		return nil // single-argument call -> no options
	}
	i++
	skipSpace()
	if i >= len(src) || src[i] != '{' {
		return nil // options passed as a variable/expression -> no literal to read
	}
	open := i
	depth := 0
	for ; i < len(src) && i-open < objectScanCap; i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[open : i+1]
			}
		}
	}
	return nil
}

// objectScanCap bounds how far on each side of a `url:` property to scan for the
// braces of its enclosing object literal, so a pathological input cannot make the
// scan run over a whole file.
const objectScanCap = 4096

// extractHTTPClientFacts emits a client-route fact for every hand-written HTTP
// call to the backend, recognizing three shapes: (1) positional fetch()/
// makeRequest() calls, (2) verb-named generated-client calls (.GET(/.POST(/…), and
// (3) options-object clients carrying a `url:` property with a `type:`/`method:`
// verb. Paths are kept as written (with the /api or /v2 prefix and any .json
// suffix); the cross-repo linker's normalization reconciles prefixes and format
// suffixes.
func extractHTTPClientFacts(src []byte, relFile string) []facts.Fact {
	out, _ := extractHTTPClientFactsCounted(src, relFile)
	return out
}

// A refused host leaves no fact behind, so this count is the only trace that the
// pass saw the call.
const clientHostInterpolated = "host-interpolated"

type clientHosts struct {
	kept, interpolated int
}

func (c *clientHosts) merge(o clientHosts) {
	c.kept += o.kept
	c.interpolated += o.interpolated
}

func extractHTTPClientFactsCounted(src []byte, relFile string) ([]facts.Fact, clientHosts) {
	return extractHTTPClientFactsWith(src, relFile, nil)
}

// extractHTTPClientFactsWith is extractHTTPClientFactsCounted for a file whose axios
// instances are known: instances maps each name the file calls one by to the base
// its requests go under (see axiosbase.go).
func extractHTTPClientFactsWith(src []byte, relFile string, instances map[string]axiosBase) ([]facts.Fact, clientHosts) {
	dir := factpath.Dir(relFile)
	api := tsAPIHint(relFile)
	fileFactoryHint := factoryHint(src)
	inMockDir, mocks := testDoublePath(relFile), mswHandlers(src)
	var bases map[string]string
	lits := &urlLiterals{src: src}
	var folds *litfold.Assignments
	resolveFold := func(name string) (string, bool) {
		if folds == nil {
			folds = fileAssignments(src)
		}
		return folds.Resolve(name)
	}

	var out []facts.Fact
	var hosts clientHosts
	seen := map[string]bool{}
	refusedAt := map[string]bool{}
	var addBased func(rawPath, method, framework string, off int, derived, instanceBase string)
	// add appends a client-route fact, de-duplicating on method+path+line so the
	// passes below cannot double-emit the same call site. A non-empty derived
	// names the litfold derivation form that produced the raw path, so a reader
	// can tell a derived literal from an inline one.
	add := func(rawPath, method, framework string, off int, derived string) {
		addBased(rawPath, method, framework, off, derived, "")
	}
	addBased = func(rawPath, method, framework string, off int, derived, instanceBase string) {
		if bases == nil {
			bases = fileBaseLiterals(src)
		}
		path, host, ok, refused := tsClientURL(rawPath, bases)
		if (host != "" || refused) && tsCommentLineAt(src, off) {
			return
		}
		line := 1 + bytes.Count(src[:off], []byte("\n"))
		if refused {
			if key := rawPath + "\x00" + strconv.Itoa(line); !refusedAt[key] {
				refusedAt[key] = true
				hosts.interpolated++
			}
			return
		}
		if !ok {
			return
		}
		key := method + "\x00" + host + "\x00" + path + "\x00" + strconv.Itoa(line)
		if seen[key] {
			return
		}
		seen[key] = true
		props := map[string]any{
			facts.PropRole:   facts.RoleClient,
			"method":         method,
			"framework":      framework,
			"language":       "typescript",
			facts.PropSource: facts.RouteSourceTSHTTPClient,
			"api":            api,
		}
		// A route declared in a mock server describes what the tests pretend the
		// backend does, not what any backend serves. The repository already keeps
		// that line — test files are excluded from normal indexing and emit
		// reference-only facts so explainers keying off routes are unaffected —
		// and a mock is the same claim in a directory the exclusion does not
		// cover. Tagged rather than dropped: 192 of one monolith's 298 client
		// route facts are Mirage, and a population nobody counts is the failure
		// this estate keeps finding.
		if inMockDir || (len(mocks) > 0 && mocks[identifierEndingAt(src, off)]) {
			props["test_double"] = true
		}
		if derived != "" {
			props["derived"] = derived
		}
		if instanceBase != "" {
			props["instance_base"] = instanceBase
		}
		if h, from := tsBaseHint(rawPath); h != "" {
			props["target_hint"] = h
			if from != "" {
				props[facts.PropTargetHintFrom] = from
			}
		} else if fileFactoryHint != "" {
			props["target_hint"] = fileFactoryHint
		}
		if host != "" {
			props["external"] = true
			props["host"] = host
			hosts.kept++
		}
		out = append(out, facts.Fact{
			Kind:      facts.KindRoute,
			Name:      path,
			File:      relFile,
			Line:      line,
			Props:     props,
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: dir}},
		})
	}

	// Pass 1 — positional fetch()/makeRequest(), method from a nearby `method:`.
	// Group 1 is the verb, so the URL literal is in groups 2-4 and the reported
	// offset is the verb start (m[2]) — not m[0], which now includes the leading
	// word-boundary char and would mis-count the line when that char is a newline.
	hasFetch := containsAny(src, fetchNames)
	for _, m := range findAllSubmatchIndexIf(hasFetch, httpClientCall, src) {
		raw, end := lits.at(m, 2, 3, 4)
		method := "GET"
		if opts := optionsObjectAfter(src, end); opts != nil {
			if mm := httpClientMethod.FindSubmatch(opts); mm != nil {
				method = strings.ToUpper(string(mm[1]))
			}
		}
		add(raw, method, "fetch", m[2], "")
	}

	// Pass 1b — positional fetch()/makeRequest() whose argument is a bare
	// identifier assigned a literal exactly once in this file (litfold's
	// single-assignment rule). The resolved literal flows through cleanTSPath
	// exactly as an inline argument would, so `const url = ` + "`${config.HOST}/mcp`" + `;
	// fetch(url)` models identically to the inline form.
	for _, m := range findAllSubmatchIndexIf(hasFetch, identArgCall, src) {
		raw, ok := resolveFold(string(src[m[4]:m[5]]))
		if !ok {
			continue
		}
		method := "GET"
		if opts := optionsObjectAfter(src, m[5]); opts != nil {
			if mm := httpClientMethod.FindSubmatch(opts); mm != nil {
				method = strings.ToUpper(string(mm[1]))
			}
		}
		add(raw, method, "fetch", m[2], "single-assignment")
	}

	// Pass 2 — verb-named generated-client calls; the method is the call name.
	for _, m := range verbNamedCall.FindAllSubmatchIndex(src, -1) {
		method := strings.ToUpper(string(src[m[2]:m[3]]))
		raw, _ := lits.at(m, 2, 3, 4)
		add(raw, method, "openapi-fetch", m[0], "")
	}

	// Pass 2b — lowercase verb-named calls (axios.get('/x'), http.post('/x')). The
	// method is the call name, as in pass 2; the "/"-rooted argument requirement
	// lives in the pattern (see lowerVerbCall) rather than here, so a collection
	// lookup never reaches add() in the first place.
	//
	// A receiver bound to an app or router in this file is a route REGISTRATION, not
	// an outbound call — `router.get('/x')` and `axios.get('/x')` are the same text.
	// extractServerRouteFacts owns those, so skip them here or the call site would be
	// emitted twice, once in each direction. Only known server receivers are skipped:
	// an unknown one stays a client call, exactly as before this pass existed.
	var serverRecv map[string]serverBinding
	var registrar func(string) bool
	isServer := func(recv string) bool {
		if serverRecv == nil {
			serverRecv = serverBindings(src)
			registrar = serverFileRegistrar(src)
		}
		return isServerReceiver(serverRecv, recv) || registrar(recv)
	}
	// The verb-call shape is axios's, and every hand-rolled or typed fetch wrapper's
	// too (`client.get('/x')`): it is labelled axios only where axios is in use.
	axios := importsAxios(src)
	verbFramework := func(recv string) string {
		if recv == "axios" || axios {
			return "axios"
		}
		return verbClientFramework
	}
	for _, m := range lowerVerbCall.FindAllSubmatchIndex(src, -1) {
		recv := identifierEndingAt(src, m[0])
		if isServer(recv) {
			continue
		}
		method := strings.ToUpper(string(src[m[2]:m[3]]))
		raw, _ := lits.at(m, 2, 3, 4)
		if base, ok := instanceReceiver(src, m[0], instances); ok {
			if ownsASegment(raw) {
				addBased(base.request(raw), method, "axios", m[0], "", base.path)
			}
			continue
		}
		add(raw, method, verbFramework(recv), m[0], "")
	}

	// Pass 2b' — lowercase verb calls with an absolute URL. The host is the
	// evidence, so the receiver needs none; a server receiver still registers
	// rather than calls. axios ignores an instance's baseURL for an absolute
	// URL, so an instance call is read as written, with no instance_base.
	for _, m := range lowerVerbAbsoluteCall.FindAllSubmatchIndex(src, -1) {
		recv := identifierEndingAt(src, m[0])
		if isServer(recv) {
			continue
		}
		method := strings.ToUpper(string(src[m[2]:m[3]]))
		raw, _ := lits.at(m, 2, 3, 4)
		framework := verbFramework(recv)
		if _, ok := instanceReceiver(src, m[0], instances); ok {
			framework = "axios"
		}
		add(raw, method, framework, m[0], "")
	}

	// Pass 2c — lowercase verb calls whose argument is an interpolation-headed
	// template with a "/"-rooted literal tail (litfold's template-tail rule).
	// cleanTSPath resolves or strips the base; the tail is the path.
	for _, m := range lowerVerbTemplateCall.FindAllSubmatchIndex(src, -1) {
		if isServer(identifierEndingAt(src, m[0])) {
			continue
		}
		raw, _ := lits.at(m, 2)
		if !litfold.TemplateTailPath(raw) {
			continue
		}
		method := strings.ToUpper(string(src[m[2]:m[3]]))
		add(raw, method, verbFramework(identifierEndingAt(src, m[0])), m[0], "template-tail")
	}

	// Pass 2d — a lowercase verb call on a client this file builds, with a path
	// relative to the client's base URL: `gateway.post(\`orders/v1/carts/${id}\`)` on
	// `const gateway = new GatewayClient()`. Pass 2b's "/"-rooted rule is what keeps
	// map.get("a/b") out; here the receiver is the evidence instead, so only a call
	// on a name bound to a client constructor or factory is read, and the path is
	// rooted at the base it is relative to.
	//
	// An axios instance with a base is the same evidence: its paths are relative to
	// the base whether or not they start with a slash, so one segment is enough.
	if clients := builtClients(src); len(clients) > 0 || len(instances) > 0 {
		for _, m := range relativeVerbCall.FindAllSubmatchIndex(src, -1) {
			recv := identifierEndingAt(src, m[0])
			if base, ok := instanceReceiver(src, m[0], instances); ok {
				raw, _ := lits.at(m, 2, 3, 4)
				if instanceRelativePath(raw) && ownsASegment(raw) {
					method := strings.ToUpper(string(src[m[2]:m[3]]))
					addBased(base.request(raw), method, "axios", m[0], "", base.path)
				}
				continue
			}
			if !clients[recv] {
				continue
			}
			raw, _ := lits.at(m, 2, 3, 4)
			if !relativeRequestPath(raw) {
				continue
			}
			method := strings.ToUpper(string(src[m[2]:m[3]]))
			add("/"+raw, method, verbFramework(recv), m[0], "")
		}
	}

	// Pass 3 — options-object clients: a `url:` property inside an object literal
	// that also carries a request-descriptor key, with the verb from a sibling
	// `type:`/`method:` (default GET). The scan is scoped to the enclosing object so
	// a neighbouring object's verb cannot bleed in.
	hasURL := bytes.Contains(src, urlWord)
	for _, m := range findAllSubmatchIndexIf(hasURL, urlProperty, src) {
		raw, end := lits.at(m, 1, 2, 3)
		window := enclosingObject(src, m[0], end)
		if window == nil {
			continue // no enclosing object literal
		}
		// The object is an outbound request only if it carries a real HTTP verb
		// (type:/method: whose value maps to a verb) or a request-payload key. An
		// object whose only descriptor signal is a non-verb type: — SEO openGraph
		// { url, type: 'website' }, JSON-LD — is metadata, not a call.
		method := "GET"
		haveVerb := false
		if vm := requestVerbProperty.FindSubmatch(window); vm != nil {
			if v := mapRequestVerb(string(vm[1]), string(vm[2])); v != "" {
				method = v
				haveVerb = true
			}
		}
		if !haveVerb && !requestPayloadKey.Match(window) {
			continue // a plain link / config / SEO-metadata object
		}
		if !haveVerb && isAbsoluteURL(raw) {
			continue
		}
		add(raw, method, "request-options", m[0], "")
	}

	// Pass 3b — a `url:` property whose value is a bare identifier, resolved
	// through the single-assignment store; the enclosing-object discipline is
	// pass 3's, unchanged.
	for _, m := range findAllSubmatchIndexIf(hasURL, urlPropertyIdent, src) {
		raw, ok := resolveFold(string(src[m[2]:m[3]]))
		if !ok {
			continue
		}
		window := enclosingObject(src, m[0], m[1])
		if window == nil {
			continue
		}
		// A verb-less options object states no method: the protocol library
		// picks one at runtime, so the client route carries facts.MethodAny and
		// the matcher pairs it with whichever verb serves the path (fetch's
		// GET default does NOT apply — that default is fetch's spec, not this
		// library's).
		method := facts.MethodAny
		haveVerb := false
		if vm := requestVerbProperty.FindSubmatch(window); vm != nil {
			if v := mapRequestVerb(string(vm[1]), string(vm[2])); v != "" {
				method = v
				haveVerb = true
			}
		}
		if !haveVerb && !requestPayloadKey.Match(window) {
			continue
		}
		if !haveVerb && isAbsoluteURL(raw) {
			continue
		}
		add(raw, method, "request-options", m[0], "single-assignment")
	}

	return out, hosts
}

// Mirrors rubyextractor.rubyClientURL, as cleanTSPath and cleanRubyPath mirror
// each other: an absolute URL keeps its host as written, the rule the Go, Scala,
// Swift and Kotlin extractors already follow.
func tsClientURL(raw string, bases map[string]string) (path, host string, ok, hostRefused bool) {
	host, rest, absolute := splitAbsoluteURL(raw)
	if !absolute {
		path, ok = cleanTSPath(raw, bases)
		return path, "", ok, false
	}
	if host == "" {
		return "", "", false, false
	}
	if strings.Contains(host, "${") || strings.Contains(host, "#{") {
		return "", "", false, true
	}
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" || rest == "/" {
		return "/", host, true, false
	}
	path, ok = cleanTSPath(rest, nil)
	return path, host, ok, false
}

// An object carrying a url: and a payload key but no verb is how data looks as often
// as how a request looks: measured on the corpus, the one such object holding an
// absolute URL was test data, a review comment's link beside its body. A relative
// path from it was always read; a third-party host is read only when a verb says
// the object is a request.
func isAbsoluteURL(raw string) bool {
	_, _, absolute := splitAbsoluteURL(raw)
	return absolute
}

// A commented-out call names a host nobody calls; see rubyCommentLine.
func tsCommentLineAt(src []byte, off int) bool {
	start := bytes.LastIndexByte(src[:off], '\n') + 1
	end := bytes.IndexByte(src[off:], '\n')
	if end < 0 {
		end = len(src) - off
	}
	text := bytes.TrimSpace(src[start : off+end])
	return bytes.HasPrefix(text, []byte("//")) || bytes.HasPrefix(text, []byte("/*")) || bytes.HasPrefix(text, []byte("*"))
}

// splitAbsoluteURL cuts an http(s) URL into its host and the rest. The host ends
// at the first slash or query, so an interpolation that runs past the authority
// stays in the host and is refused rather than read as a path.
func splitAbsoluteURL(raw string) (host, rest string, absolute bool) {
	p := strings.TrimSpace(raw)
	for _, scheme := range []string{"https://", "http://"} {
		after, found := strings.CutPrefix(p, scheme)
		if !found {
			continue
		}
		end := strings.IndexAny(after, "/?")
		if end < 0 {
			end = len(after)
		}
		host = after[:end]
		if at := strings.LastIndexByte(host, '@'); at >= 0 {
			host = host[at+1:]
		}
		return host, after[end:], true
	}
	return "", p, false
}

// enclosingObject returns the bytes of the object literal that immediately
// encloses the [s,e) range (a `url:` property), by brace-matching outward from
// either side while skipping the [s,e) value itself. Returns nil when the braces
// are not found within objectScanCap bytes on a side. Nested braces (a `{ zip }`
// sibling value, a `${…}` interpolation) are balanced by depth counting.
func enclosingObject(src []byte, s, e int) []byte {
	open := -1
	depth := 0
left:
	for i := s - 1; i >= 0 && s-1-i < objectScanCap; i-- {
		switch src[i] {
		case '}':
			depth++
		case '{':
			if depth == 0 {
				open = i
				break left
			}
			depth--
		}
	}
	if open < 0 {
		return nil
	}
	shut := -1
	depth = 0
right:
	for i := e; i < len(src) && i-e < objectScanCap; i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			if depth == 0 {
				shut = i
				break right
			}
			depth--
		}
	}
	if shut < 0 {
		return nil
	}
	return src[open : shut+1]
}

// A method property names an HTTP method, while type: query is an action
// shorthand used by some request descriptors for GET.
func mapRequestVerb(property, token string) string {
	if property == "method" && strings.EqualFold(token, "QUERY") {
		return "QUERY"
	}
	return mapClientVerb(token)
}

// mapClientVerb maps a request-descriptor verb token to an HTTP method. Standard
// HTTP verbs pass through; the action-style token "query" maps to GET (a read).
// Returns "" for an unrecognized token so the caller can fall back to GET.
func mapClientVerb(tok string) string {
	switch strings.ToUpper(strings.TrimSpace(tok)) {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return strings.ToUpper(strings.TrimSpace(tok))
	case "QUERY":
		return "GET"
	}
	return ""
}

// firstNonEmptyGroup returns the text of the first matched capture group among
// the given group indices (FindAllSubmatchIndex layout).
// A group index beyond the match layout is skipped rather than read: the
// layout's length depends on the regex, and a caller drifting out of sync with
// its pattern must degrade to a non-match, not a panic mid-extraction.
func firstNonEmptyGroup(src []byte, m []int, groups ...int) string {
	for _, g := range groups {
		if 2*g+1 >= len(m) {
			continue
		}
		s, e := m[2*g], m[2*g+1]
		if s >= 0 && e > s {
			return string(src[s:e])
		}
	}
	return ""
}

// urlLiterals reads the URL literal a client pattern matched. The patterns spell
// a template literal as `([^`]*)`, which ends at the first backtick; RE2 cannot
// balance, so the query-string idiom `/x${qs ? `?${qs}` : ""}` is captured as
// `/x${qs ? `. A matched template is therefore re-read whole with templateBody,
// the scanner the GraphQL pass already uses for the same limit.
type urlLiterals struct {
	src  []byte
	text string // src as a string, made on the first template only
}

// at returns the literal of the first matched group and the offset just past
// it. Only the template group can differ from the match: an unterminated
// template yields "" (a missing edge beats a wrong one).
func (l *urlLiterals) at(m []int, groups ...int) (string, int) {
	for _, g := range groups {
		if 2*g+1 >= len(m) {
			continue
		}
		s, e := m[2*g], m[2*g+1]
		if s < 0 || e <= s {
			continue
		}
		if s == 0 || l.src[s-1] != '`' {
			return string(l.src[s:e]), m[1]
		}
		if l.text == "" {
			l.text = string(l.src)
		}
		body, end := templateBody(l.text, s-1)
		return body, end
	}
	return "", m[1]
}

// collapseInterpolations replaces every balanced ${…}, nested templates and
// braces included, with {}. ok is false when one never closes.
func collapseInterpolations(p string) (string, bool) {
	if !strings.Contains(p, "${") {
		return p, true
	}
	var b strings.Builder
	for i := 0; i < len(p); {
		if p[i] == '$' && i+1 < len(p) && p[i+1] == '{' {
			end, closed := interpolationEnd(p, i+2)
			if !closed {
				return "", false
			}
			b.WriteString("{}")
			i = end
			continue
		}
		b.WriteByte(p[i])
		i++
	}
	return b.String(), true
}

// cleanTSPath turns a fetch/makeRequest URL literal into a matchable route path,
// or returns ok=false when it is not a backend path (fully dynamic, external,
// or empty). It strips a leading ${...} base-URL token, drops the query string,
// and collapses interpolations to the {} placeholder.
// tsBaseHint derives a provider hint from an interpolated base the resolver
// could not fold — the trailing identifier of the interpolation, lowered, with
// URL/host/base suffixes stripped: `${config.ACME_HOST}/mcp` hints
// "acme". The hint is a literal the source states (an env/config name
// that names the host), and it is what disambiguates a short path served by
// more than one loaded repo.
//
// An identifier carrying NO base-URL suffix yields nothing, exactly as the Ruby
// side's stripURLVarSuffix does: `${base}`, `${url}` and `${getRootUrl()}` name
// no provider, and a hint that names no provider steers the matcher toward a
// wrong edge — worse than no edge at all. A token that is not a plain
// identifier (a call, a quoted lookup) is not a name either.
//
// from says whether the identifier names a service (see facts.PropTargetHintFrom): an
// environment lookup (`process.env.X`, `import.meta.env.X`) or a SCREAMING_CASE
// constant (`HUBSTAFF_AUTH_URL`, `config.ACME_HOST`) does. A camelCase variable
// (`baseUrl`, `defaultRemoteURL`) or a field of the calling class
// (`this.FAVORITE_URL = `${API_PREFIX}/favorite“) is a name the code chose, often for
// the resource it calls, and from is empty.
func tsBaseHint(raw string) (hint, from string) {
	p := strings.TrimSpace(raw)
	if !strings.HasPrefix(p, "${") {
		return "", ""
	}
	i := strings.IndexByte(p, '}')
	if i < 0 {
		return "", ""
	}
	full := strings.TrimSpace(p[2:i])
	token := full
	if dot := strings.LastIndexByte(token, '.'); dot >= 0 {
		token = token[dot+1:]
	}
	ident := strings.TrimSpace(token)
	token = strings.ToLower(ident)
	if !tsPlainIdentifier(token) {
		return "", ""
	}
	for _, suf := range []string{"_host_url", "_base_url", "_api_url", "_host", "_url", "_base", "host", "url"} {
		if t, ok := strings.CutSuffix(token, suf); ok && t != "" {
			return strings.Trim(strings.ReplaceAll(t, "_", ""), "-"), tsHintSource(full, ident)
		}
	}
	return "", ""
}

// tsHintSource classifies the base expression a hint was read from (see tsBaseHint).
func tsHintSource(full, ident string) string {
	switch {
	case strings.HasPrefix(full, "process.env.") || strings.HasPrefix(full, "import.meta.env."):
		return facts.HintFromEnv
	case strings.HasPrefix(full, "this."):
		return ""
	case ident == strings.ToUpper(ident):
		return facts.HintFromConstant
	}
	return ""
}

// tsPlainIdentifier reports whether a token is a bare identifier — letters,
// digits and underscores. `getrooturl()` and `env('baseurl')` are not.
func tsPlainIdentifier(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func cleanTSPath(raw string, bases map[string]string) (string, bool) {
	p := strings.TrimSpace(raw)
	// A leading ${...} token is the base URL. Prefer to RESOLVE it against a
	// file-local "/"-rooted literal (e.g. ${this.basePath} -> "/api/settings/pricing")
	// so the full path is reconstructed and can match its server route; fall back to
	// stripping it when the base is not a known literal (an injected/env/absolute
	// base we cannot know statically).
	if strings.HasPrefix(p, "${") {
		if end, closed := interpolationEnd(p, 2); closed {
			token := p[2 : end-1] // inside ${...}
			rest := p[end:]
			if dot := strings.LastIndexByte(token, '.'); dot >= 0 {
				token = token[dot+1:] // this.basePath -> basePath
			}
			if base, ok := bases[strings.TrimSpace(token)]; ok {
				p = base + rest
			} else {
				p = rest
			}
		}
	}
	// A remaining absolute URL points at a third-party API, not our backend.
	if strings.HasPrefix(p, "http") {
		return "", false
	}
	// Collapse interpolations before looking for the query string: a `?` inside
	// one is a ternary, and cutting there left `${a` in the name. A literal whose
	// interpolation never closes is a fragment of source, not a path.
	p, ok := collapseInterpolations(p)
	if !ok {
		return "", false
	}
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	p = strings.TrimSpace(p)
	// Strip a query-string placeholder fused to the final segment. A `${queryParams}`
	// / `${queryString}` appended to a path collapses (above) to a `{}` glued to the
	// segment tail, e.g. ".../role-distribution{}" or "/overview{}" — the real `?`
	// lives inside the variable so the query strip never saw it. A genuine path
	// param is always its own "/{}" segment, never fused to text, so a trailing
	// "<text>{}" is a query string: drop it. "/files/{}" and "/items/{}.json" are
	// untouched (own-segment param / non-{}-suffixed tail).
	if strings.HasSuffix(p, "{}") && !strings.HasSuffix(p, "/{}") {
		p = strings.TrimSuffix(p, "{}")
	}
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return "", false
	}
	// A backend path is rooted at "/". Requiring a leading slash drops non-path
	// string literals that reach here — a lone ",", a fragment of an analysis
	// script's own source (fitness-functions.js scanning for "fetch(") — which
	// otherwise pass the concrete-segment check below and become phantom routes.
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	// Require at least one concrete (non-placeholder) segment so a fully dynamic
	// URL (e.g. just "${endpoint}") is skipped.
	for _, seg := range strings.Split(p, "/") {
		if seg != "" && seg != "{}" {
			return p, true
		}
	}
	return "", false
}

// relativeVerbCall is lowerVerbCall with an argument that does not start with "/",
// "$" or "." (an absolute URL fails relativeRequestPath on its colon-slash-slash).
var relativeVerbCall = regexp.MustCompile("\\.(get|post|put|delete|patch)\\s*(?:<[^()]*>)?\\s*\\(\\s*(?:\"([A-Za-z0-9][^\"]*)\"|'([A-Za-z0-9][^']*)'|`([A-Za-z0-9][^`]*)`)")

// clientBinding matches a name bound to a client built in the file: by a
// constructor (`new GatewayClient()`) or a factory (`createOrdersClient()`).
var clientBinding = regexp.MustCompile(`(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=;]+)?=\s*(?:await\s+)?(?:new\s+[A-Z][\w$]*Client|(?:get|create|make)[A-Z][\w$]*Client)\s*[(<]`)

// builtClients returns the names the file binds to a client it builds.
func builtClients(src []byte) map[string]bool {
	if !bytes.Contains(src, []byte("Client")) {
		return nil
	}
	var out map[string]bool
	for _, m := range clientBinding.FindAllSubmatch(src, -1) {
		if out == nil {
			out = map[string]bool{}
		}
		out[string(m[1])] = true
	}
	return out
}

// mimeTypeHeads are the first segments of a media type, which is shaped like a
// relative path and is not one.
var mimeTypeHeads = map[string]bool{"application": true, "image": true, "text": true, "audio": true, "video": true, "multipart": true, "font": true, "model": true, "message": true}

// relativeRequestPath reports whether a string with no leading slash is a request
// path relative to a client's base URL: two or more segments, the first a literal
// word, of path characters only (an interpolation or a query string aside), and
// not a media type. A fragment of source or prose has a space, a quote, a
// parenthesis or a comma, and a single word is as likely a key or a name as a path.
func relativeRequestPath(raw string) bool {
	return relativePathShape(raw, 2)
}

// instanceRelativePath is relativeRequestPath for a call on an axios instance with a
// base: the receiver settles that the argument is a path, so one segment is one.
func instanceRelativePath(raw string) bool {
	return relativePathShape(raw, 1)
}

// relativePathShape is the shape test of relativeRequestPath with the fewest segments
// a path may have.
func relativePathShape(raw string, minSegments int) bool {
	p, ok := collapseInterpolations(raw)
	if !ok {
		return false
	}
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	segs := strings.Split(p, "/")
	if len(segs) < minSegments || mimeTypeHeads[segs[0]] {
		return false
	}
	head := segs[0]
	if head == "" || head == "{}" || head[0] == '.' || strings.Contains(p, "//") {
		return false // "//" is a scheme's or an empty segment
	}
	for _, r := range p {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("/-_.{}~:@", r):
		default:
			return false
		}
	}
	return true
}

// tsAPIHint returns the source file's base name without extension (e.g.
// "feedback"), used as the cross-repo linker's disambiguation hint.
func tsAPIHint(relFile string) string {
	base := filepath.Base(relFile)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// testDoublePath reports whether a file declares a mock server rather than a
// client. Mirage is Ember's convention and lives in a directory named for it;
// nothing here guesses from file contents. A mock outside such a directory is known by
// what it calls (see mswHandlers).
func testDoublePath(relFile string) bool {
	for _, segment := range strings.Split(filepath.ToSlash(relFile), "/") {
		if segment == "__mocks__" {
			return true
		}
		// A package is named for it too: crates-io-msw.
		for _, word := range strings.Split(segment, "-") {
			if word == "mirage" || word == "msw" {
				return true
			}
		}
	}
	return false
}

// mswImport matches the names a file takes from Mock Service Worker: an import, a
// dynamic import or a require.
var mswImport = regexp.MustCompile(`import\s*\{([^}]*)\}\s*from\s*['"]msw['"]|(?:const|let|var)\s*\{([^}]*)\}\s*=\s*(?:await\s+import|require)\s*\(\s*['"]msw['"]\s*\)`)

// mswHandlers is the local names of the objects MSW declares mock handlers on:
// `http.get(url, resolver)`, and `rest.get` before version 2. The call answers a
// request instead of sending one.
func mswHandlers(src []byte) map[string]bool {
	if !bytes.Contains(src, []byte("msw")) {
		return nil
	}
	var out map[string]bool
	for _, m := range mswImport.FindAllSubmatch(src, -1) {
		for _, spec := range strings.Split(string(m[1])+string(m[2]), ",") {
			names := strings.Fields(strings.ReplaceAll(spec, ":", " as "))
			if len(names) == 0 || (names[0] != "http" && names[0] != "rest") {
				continue
			}
			if out == nil {
				out = map[string]bool{}
			}
			out[names[len(names)-1]] = true
		}
	}
	return out
}

// clientFactoryRe matches a client taken from a factory named for its service:
// `const client = getBillingClient()`, `= await createLedgerApiClient(...)`.
var clientFactoryRe = regexp.MustCompile(`(?:const|let|var)\s+\w+\s*=\s*(?:await\s+)?(?:get|create|make|new)([A-Z][A-Za-z0-9]*?)(?:Http|HTTP|Rest|REST|Api|API)*Client\s*\(`)

// genericClientNames name how a client is built, not which service it calls.
var genericClientNames = map[string]bool{
	"default": true, "base": true, "shared": true, "common": true, "internal": true,
	"external": true, "app": true, "main": true, "public": true, "private": true, "auth": true,
}

// factoryHint names the service a file's requests go to when it takes its client from
// exactly one factory named for a service. A file using two such clients says nothing
// about which call goes where, so it gives none.
func factoryHint(src []byte) string {
	names := map[string]bool{}
	for _, m := range clientFactoryRe.FindAllSubmatch(src, -1) {
		name := strings.ToLower(string(m[1]))
		if genericClientNames[name] {
			return "" // a generic client: which service it calls is not in its name
		}
		names[name] = true
	}
	if len(names) != 1 {
		return ""
	}
	for n := range names {
		if len(n) >= 3 {
			return n
		}
	}
	return ""
}

// verbClientFramework labels a verb-named call (`client.get('/x')`) on a client that is
// not axios: a typed fetch wrapper, a generated client's instance, an in-house class.
const verbClientFramework = "http-client"

// importsAxios reports a file that imports or requires axios.
func importsAxios(src []byte) bool {
	for _, s := range []string{`from 'axios'`, `from "axios"`, `require('axios')`, `require("axios")`} {
		if bytes.Contains(src, []byte(s)) {
			return true
		}
	}
	return false
}
