package retrofit

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
)

// A Retrofit interface's relative paths ("products") are resolved against the base
// URL of the Retrofit instance that creates it: with
//
//	Retrofit.Builder().baseUrl("https://host/api/v1/").build().create(Api::class.java)
//	new Retrofit.Builder().baseUrl("https://host/api/v1/").build().create(Api.class);
//
// @GET("products") requests /api/v1/products. The base URL is written in another
// file than the interface, often in the module's build script, and the builder may
// be written in the other JVM language than the interface, so the join is a pass
// over every Kotlin and Java source after every file has been read. It applies only
// when the base path is certain: every builder that creates the interface yields
// one literal base path. Anything else leaves the paths as written.

// retrofitBuilder is one Retrofit builder chain that creates an interface.
type retrofitBuilder struct {
	file  string
	iface string // simple name of the interface created
	expr  string // the baseUrl argument as written; "" when the chain sets none
	// param is set when expr names a parameter of the enclosing function.
	param *retrofitParam
	// consts are the file's constants (`const val`, a final Java String), name to
	// expression.
	consts map[string]string
}

// retrofitParam is a function parameter a builder reads its base URL from.
type retrofitParam struct {
	fn    string
	name  string
	index int
	def   string // the default expression; "" when it has none
	// owner is how callers outside the declaring file name the function's
	// container: the object's name, the class of a companion object, "" for a
	// top-level function. member is set for a function of a class instance, whose
	// callers' receivers cannot be told from others'.
	owner  string
	member bool
}

var (
	retrofitBuilderStart = regexp.MustCompile(`\bRetrofit\s*\.\s*Builder\s*\(\s*\)`)
	builderAssignedTo    = regexp.MustCompile(`\b(?:val|var)\s+([A-Za-z_]\w*)\s*(?::\s*[\w.<>?]+\s*)?=\s*$`)
	javaAssignedTo       = regexp.MustCompile(`(?:^|[^=!<>])\b([A-Za-z_]\w*)\s*=\s*new\s+$`)
	classLiteralJava     = regexp.MustCompile(`^\s*([\w.]+)\s*::\s*class\s*\.\s*java\s*$`)
	javaClassLiteral     = regexp.MustCompile(`^\s*([\w.]+)\s*\.\s*class\s*$`)
	constValExpr         = regexp.MustCompile(`\bconst\s+val\s+([A-Za-z_]\w*)\s*(?::\s*String\s*)?=\s*([^\n]+)`)
	buildConfigRef       = regexp.MustCompile(`^(?:[\w]+\.)*BuildConfig\.([A-Za-z_]\w*)$`)
	dottedName           = regexp.MustCompile(`^[A-Za-z_][\w.]*$`)
	identifierOnly       = regexp.MustCompile(`^[A-Za-z_]\w*$`)
	funHeader            = regexp.MustCompile(`\bfun\s+(?:<[^>]*>\s*)?(?:[\w.]+\.)?([A-Za-z_]\w*)\s*\(`)
	funDeclTail          = regexp.MustCompile(`\bfun\s+(?:<[^>]*>\s*)?(?:[\w.]+\.)?$`)
	namedArg             = regexp.MustCompile(`^\s*([A-Za-z_]\w*)\s*=(?:[^=]|$)`)
	baseURLPath          = regexp.MustCompile(`^https?://([^/?#]+)(/[^?#]*)?`)
	buildConfigField     = regexp.MustCompile(`\bbuildConfigField\s*\(?\s*["']String["']\s*,\s*["']([A-Za-z_]\w*)["']\s*,\s*`)
)

// interfaceName is the start of an interface declaration.
var interfaceName = regexp.MustCompile(`\binterface\s+([A-Za-z_]\w*)`)

// declaredInterfaces returns the simple names of the interfaces in a source that
// declare a Retrofit endpoint, by the rule each extractor reads routes by. An
// endpoint belongs to the innermost interface around it.
func declaredInterfaces(src string, java bool) []string {
	annotation := kotlinAnnotation
	if java {
		if !JavaUsesRetrofit([]byte(src)) {
			return nil
		}
		annotation = javaAnnotation
	}
	s := withoutComments(src)
	endpoints := annotation.FindAllStringIndex(s, -1)
	if len(endpoints) == 0 {
		return nil
	}
	type body struct {
		name      string
		open, end int
	}
	var bodies []body
	for _, m := range interfaceName.FindAllStringSubmatchIndex(s, -1) {
		open := strings.IndexByte(s[m[1]:], '{')
		if open < 0 {
			break
		}
		open += m[1]
		end := matchBalanced(s, open)
		if end < 0 {
			continue
		}
		// An interface without a body reaches the brace of what follows it: the
		// declaration nearest to a brace owns it.
		if n := len(bodies); n > 0 && bodies[n-1].open == open {
			bodies = bodies[:n-1]
		}
		bodies = append(bodies, body{s[m[2]:m[3]], open, end})
	}
	var out []string
	for _, at := range endpoints {
		name := ""
		for _, b := range bodies { // in source order: a nested one comes later
			if b.open < at[0] && at[0] < b.end {
				name = b.name
			}
		}
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// withoutComments blanks the comments of a Kotlin or Java source, keeping its
// strings and line breaks.
func withoutComments(s string) string {
	out := []byte(s)
	for i := 0; i < len(s); i++ {
		end := 0
		switch {
		case s[i] == '"' || s[i] == '\'':
			if j := skipString(s, i); j >= 0 {
				i = j - 1
			}
			continue
		case strings.HasPrefix(s[i:], "//"):
			if end = strings.IndexByte(s[i:], '\n'); end < 0 {
				end = len(s) - i
			}
		case strings.HasPrefix(s[i:], "/*"):
			if end = strings.Index(s[i+2:], "*/"); end < 0 {
				end = len(s) - i
			} else {
				end += 4
			}
		default:
			continue
		}
		for k := i; k < i+end; k++ {
			if out[k] != '\n' {
				out[k] = ' '
			}
		}
		i += end - 1
	}
	return string(out)
}

// scanRetrofitBuilders finds the Retrofit builder chains in a Kotlin or Java file and
// the interface each creates, directly (`.build().create(Api::class.java)`,
// `.create<Api>()`, `.create(Api.class)`) or through the property or variable the
// built instance is kept in (`retrofit.create(...)`).
func scanRetrofitBuilders(src []byte, java bool) []retrofitBuilder {
	s := string(src)
	if !strings.Contains(s, "Builder") || !strings.Contains(s, "Retrofit") {
		return nil
	}
	assigned := builderAssignedTo
	if java {
		assigned = javaAssignedTo
	}
	var out []retrofitBuilder
	var consts map[string]string
	for _, loc := range retrofitBuilderStart.FindAllStringIndex(s, -1) {
		calls, _ := parseChain(s, loc[1])
		expr := ""
		built := false
		var ifaces []string
		for _, c := range calls {
			switch c.name {
			case "baseUrl":
				expr = strings.TrimSpace(c.args)
			case "build":
				built = true
			case "create":
				if built {
					if iface := createdInterface(c); iface != "" {
						ifaces = append(ifaces, iface)
					}
				}
			}
		}
		if built && len(ifaces) == 0 {
			if m := assigned.FindStringSubmatch(s[max(0, loc[0]-200):loc[0]]); m != nil {
				ifaces = createsThrough(s, m[1])
			}
		}
		if len(ifaces) == 0 {
			continue
		}
		if consts == nil {
			if java {
				consts = javaConstExprsOf(s)
			} else {
				consts = fileConstExprs(s)
			}
		}
		var param *retrofitParam
		if identifierOnly.MatchString(expr) {
			if java {
				if javaParamNamed(s, loc[0], expr) {
					expr = "" // a parameter: its value is the caller's, not read
				}
			} else {
				param = enclosingParam(s, loc[0], expr)
			}
		}
		for _, iface := range ifaces {
			out = append(out, retrofitBuilder{iface: iface, expr: expr, param: param, consts: consts})
		}
	}
	return out
}

// chainCall is one call in a fluent chain: `.name<typeArgs>(args)`.
type chainCall struct {
	name, typeArgs, args string
}

// parseChain reads the calls chained onto the expression ending at i, across lines,
// comments and trailing lambdas, and returns them with the offset after the last.
func parseChain(s string, i int) ([]chainCall, int) {
	var out []chainCall
	for {
		j := skipSpaceComments(s, i)
		switch {
		case strings.HasPrefix(s[j:], "?."):
			j += 2
		case strings.HasPrefix(s[j:], "."):
			j++
		default:
			return out, i
		}
		c, end, ok := parseCallAt(s, skipSpaceComments(s, j))
		if !ok {
			return out, i
		}
		out = append(out, c)
		i = end
	}
}

// parseCallAt reads `name<T>(args) { lambda }` at i; the type arguments, the
// arguments and the lambda are each optional.
func parseCallAt(s string, i int) (chainCall, int, bool) {
	j := i
	for j < len(s) && (isIdentByte(s[j])) {
		j++
	}
	if j == i {
		return chainCall{}, i, false
	}
	c := chainCall{name: s[i:j]}
	k := skipSpaceComments(s, j)
	if k < len(s) && s[k] == '<' {
		end := strings.IndexByte(s[k:], '>')
		if end < 0 || strings.ContainsAny(s[k:k+end], "(){}\n") {
			return c, j, true
		}
		c.typeArgs = strings.TrimSpace(s[k+1 : k+end])
		j = k + end + 1
		k = skipSpaceComments(s, j)
	}
	if k < len(s) && s[k] == '(' {
		end := matchBalanced(s, k)
		if end < 0 {
			return c, j, true
		}
		c.args = s[k+1 : end-1]
		j = end
		k = skipSpaceComments(s, j)
	}
	if k < len(s) && s[k] == '{' {
		if end := matchBalanced(s, k); end >= 0 {
			j = end
		}
	}
	return c, j, true
}

// createdInterface names the interface a `create` call builds.
func createdInterface(c chainCall) string {
	name := ""
	if c.typeArgs != "" && strings.TrimSpace(c.args) == "" {
		name = c.typeArgs
	} else if m := classLiteralJava.FindStringSubmatch(c.args); m != nil {
		name = m[1]
	} else if m := javaClassLiteral.FindStringSubmatch(c.args); m != nil {
		name = m[1]
	}
	if !dottedName.MatchString(name) {
		return ""
	}
	return name[strings.LastIndexByte(name, '.')+1:]
}

// createsThrough returns the interfaces created from the Retrofit instance kept in
// the property name, anywhere in the file.
func createsThrough(s, name string) []string {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\s*\.\s*create\b`)
	var out []string
	for _, loc := range re.FindAllStringIndex(s, -1) {
		c, _, ok := parseCallAt(s, loc[1]-len("create"))
		if !ok {
			continue
		}
		if iface := createdInterface(c); iface != "" {
			out = append(out, iface)
		}
	}
	return out
}

// enclosingParam returns the parameter called name of the function whose body holds
// offset pos, or nil when the nearest function before pos does not hold it or has
// no such parameter.
func enclosingParam(s string, pos int, name string) *retrofitParam {
	locs := funHeader.FindAllStringSubmatchIndex(s[:pos], -1)
	if len(locs) == 0 {
		return nil
	}
	loc := locs[len(locs)-1]
	fn := s[loc[2]:loc[3]]
	open := loc[1] - 1
	closeAt := matchBalanced(s, open)
	if closeAt < 0 || closeAt > pos {
		return nil
	}
	// The body: a block must still be open at pos; an expression body is taken as
	// holding it.
	for k := closeAt; k < pos; k++ {
		if s[k] == '{' {
			if end := matchBalanced(s, k); end >= 0 && end < pos {
				return nil
			}
			break
		}
		if s[k] == '=' {
			break
		}
	}
	for i, p := range splitTopLevel(s[open+1 : closeAt-1]) {
		pn, def, ok := paramNameDefault(p)
		if ok && pn == name {
			owner, member := functionOwner(s, loc[0])
			return &retrofitParam{fn: fn, name: name, index: i, def: def, owner: owner, member: member}
		}
	}
	return nil
}

var containerHeader = regexp.MustCompile(`\b(companion\s+object|object|class|interface)\b\s*([A-Za-z_]\w*)?`)

// functionOwner returns the container a function declared at pos belongs to: the
// object's name, or for a companion object the enclosing class's; member is true
// for a class or interface member.
func functionOwner(s string, pos int) (owner string, member bool) {
	var chain []string // innermost last: "object:X", "companion:", "class:Y"
	for _, loc := range containerHeader.FindAllStringSubmatchIndex(s[:pos], -1) {
		open := strings.IndexByte(s[loc[1]:pos], '{')
		if open < 0 {
			continue
		}
		open += loc[1]
		if end := matchBalanced(s, open); end >= 0 && end < pos {
			continue // closed before the function
		}
		kind := strings.Fields(s[loc[2]:loc[3]])[0]
		name := ""
		if loc[4] >= 0 {
			name = s[loc[4]:loc[5]]
		}
		chain = append(chain, kind+":"+name)
	}
	if len(chain) == 0 {
		return "", false
	}
	kind, name, _ := strings.Cut(chain[len(chain)-1], ":")
	switch {
	case kind == "object":
		return name, false
	case kind == "companion" && name != "" && len(chain) == 1:
		return name, false
	case kind == "companion" && len(chain) >= 2:
		_, outer, _ := strings.Cut(chain[len(chain)-2], ":")
		return outer, false
	}
	return "", true
}

// paramNameDefault reads `@Ann val name: Type = default` into its name and default.
func paramNameDefault(p string) (name, def string, ok bool) {
	colon := strings.IndexByte(p, ':')
	if colon < 0 {
		return "", "", false
	}
	fields := strings.Fields(p[:colon])
	if len(fields) == 0 {
		return "", "", false
	}
	name = fields[len(fields)-1]
	rest := p[colon+1:]
	if eq := topLevelIndex(rest, '='); eq >= 0 {
		def = strings.TrimSpace(rest[eq+1:])
	}
	return name, def, identifierOnly.MatchString(name)
}

// fileConstExprs returns a file's `const val` declarations, name to expression.
func fileConstExprs(s string) map[string]string {
	out := map[string]string{}
	for _, m := range constValExpr.FindAllStringSubmatch(s, -1) {
		expr := m[2]
		if i := strings.Index(expr, "//"); i >= 0 && !strings.Contains(expr[:i], `"`) {
			expr = expr[:i]
		}
		out[m[1]] = strings.TrimSpace(expr)
	}
	return out
}

// baseURLResolver resolves builders' base URLs over the repository.
type baseURLResolver struct {
	repoPath string
	files    []string // the repository's non-test Kotlin and Java sources
	sources  map[string]string
	consts   map[string][]string // const name -> expressions, over every Kotlin file
}

// JoinBaseURLs prefixes the relative Retrofit paths in all, an extractor's facts, of
// every interface whose base path is certain with it. The builders are read from
// every non-test Kotlin and Java source in files, whichever language the extractor
// reads, since an interface in one is often created by a builder in the other.
func JoinBaseURLs(repoPath string, files []string, all []facts.Fact) {
	hasRoutes := false
	for i := range all {
		if iface, _ := retrofitInterfaceOf(&all[i]); iface != "" {
			hasRoutes = true
			break
		}
	}
	if !hasRoutes {
		return
	}
	r := &baseURLResolver{repoPath: repoPath}
	for _, f := range files {
		l := strings.ToLower(f)
		if (strings.HasSuffix(l, ".kt") || strings.HasSuffix(l, ".java")) && !jvmsrc.IsTestSource(f) && !facts.IsTestPath(f) {
			r.files = append(r.files, f)
		}
	}
	var builders []retrofitBuilder
	for _, f := range r.files {
		data, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(f)))
		if err != nil {
			continue
		}
		bs := scanRetrofitBuilders(data, isJavaFile(f))
		for i := range bs {
			bs[i].file = f
		}
		builders = append(builders, bs...)
	}
	if len(builders) == 0 {
		return
	}
	// Every builder of an interface must agree on one base path, and on the host for
	// the host to be known.
	base := map[string]baseURL{}
	failed := map[string]bool{}
	for _, b := range builders {
		u, ok := r.builderBaseURL(b)
		prev, seen := base[b.iface]
		switch {
		case !ok:
			failed[b.iface] = true
		case seen && prev.path != u.path:
			failed[b.iface] = true
		case seen && prev.host != u.host:
			base[b.iface] = baseURL{path: u.path}
		default:
			base[b.iface] = u
		}
	}
	// An interface is named by its simple name; two interfaces of that name are not
	// told apart.
	owners := map[string]map[string]bool{}
	own := func(iface, qual string) {
		if owners[iface] == nil {
			owners[iface] = map[string]bool{}
		}
		owners[iface][qual] = true
	}
	read := map[string]bool{} // files whose interfaces the facts name
	for i := range all {
		if iface, qual := retrofitInterfaceOf(&all[i]); iface != "" {
			own(iface, qual)
			read[all[i].File] = true
		}
	}
	// The facts are one language's. The other language's interfaces are read from
	// their sources, or a Java and a Kotlin interface of one name would each pass
	// for the only one.
	for _, f := range r.files {
		if read[f] {
			continue
		}
		for _, iface := range declaredInterfaces(r.source(f), isJavaFile(f)) {
			own(iface, f)
		}
	}
	for i := range all {
		f := &all[i]
		iface, _ := retrofitInterfaceOf(f)
		u := base[iface]
		if iface == "" || failed[iface] || u.path == "" || len(owners[iface]) != 1 {
			continue
		}
		if ext, _ := f.Props["external"].(bool); ext {
			continue // a full URL names its own host
		}
		// The base URL's host is the host of every call that does not name its own,
		// a path with a leading slash included: tagged as a full URL in the
		// annotation is, so a call no loaded service serves is filed as external.
		// The linker still matches it to a loaded service that serves the path.
		if u.host != "" && f.Name != "" && !strings.HasPrefix(f.Name, "$") && !strings.Contains(f.Name, "://") {
			f.Props["external"] = true
			f.Props["host"] = u.host
		}
		if u.path != "/" && relativeClientPath(f.Name) {
			f.Name = u.path + f.Name
		}
	}
}

// baseURL is what a builder's base URL fixes: its path ("/api/v1/", or "/" for a
// host alone) and its host, "" when the values it may take disagree on one.
type baseURL struct {
	path, host string
}

// retrofitInterfaceOf returns the simple and qualified name of the interface a
// Retrofit client route is declared in, from the method the route was attributed to.
func retrofitInterfaceOf(f *facts.Fact) (string, string) {
	if f.Kind != facts.KindRoute || f.Props[facts.PropSource] != facts.RouteSourceRetrofit || f.Props[facts.PropRole] != facts.RoleClient {
		return "", ""
	}
	caller, _ := f.Props[facts.PropCaller].(string)
	dir := path.Dir(f.File)
	if !strings.HasPrefix(caller, dir+".") {
		return "", ""
	}
	rest := strings.TrimPrefix(caller, dir+".")
	i := strings.LastIndexByte(rest, '.')
	if i < 0 {
		return "", ""
	}
	qual := dir + "." + rest[:i]
	return rest[strings.LastIndexByte(rest[:i], '.')+1 : i], qual
}

// relativeClientPath reports whether Retrofit resolves the annotation path against
// the base URL's path: no leading slash, no scheme, no dot segment, and not a
// template the extractor could not read (which may itself be a URL). A leading
// path parameter ("{id}/details") is relative: Retrofit encodes its value, so it
// cannot replace the base path.
func relativeClientPath(p string) bool {
	return p != "" && !strings.HasPrefix(p, "/") && !strings.Contains(p, "://") &&
		!strings.HasPrefix(p, ".") && !strings.HasPrefix(p, "$")
}

// builderBaseURL returns a builder's base URL, and false when its path cannot be
// read with certainty.
func (r *baseURLResolver) builderBaseURL(b retrofitBuilder) (baseURL, bool) {
	if b.param != nil {
		if b.param.def == "" || !r.defaultAlwaysUsed(b.param, b.file) {
			return baseURL{}, false
		}
		return r.baseURLOf(b.param.def, b, 0)
	}
	return r.baseURLOf(b.expr, b, 0)
}

// baseURLOf resolves an expression to the base URL it holds. A build config field
// set to several values resolves only when they share one path, and keeps a host
// only when they share that too; so does a constant name declared several times.
func (r *baseURLResolver) baseURLOf(expr string, b retrofitBuilder, depth int) (baseURL, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" || depth > 4 {
		return baseURL{}, false
	}
	if lit, ok := plainStringLiteral(expr); ok {
		return urlBase(lit)
	}
	if m := buildConfigRef.FindStringSubmatch(expr); m != nil {
		values, ok := r.buildConfigValues(b.file, m[1])
		if !ok || len(values) == 0 {
			return baseURL{}, false
		}
		var us []baseURL
		for _, v := range values {
			u, ok := urlBase(v)
			if !ok {
				return baseURL{}, false
			}
			us = append(us, u)
		}
		return agree(us)
	}
	if !dottedName.MatchString(expr) {
		return baseURL{}, false
	}
	name := expr[strings.LastIndexByte(expr, '.')+1:]
	if e, ok := b.consts[name]; ok && !strings.Contains(expr, ".") {
		return r.baseURLOf(e, b, depth+1)
	}
	exprs := r.constExprs()[name]
	if len(exprs) == 0 {
		return baseURL{}, false
	}
	var us []baseURL
	for _, e := range exprs {
		u, ok := r.baseURLOf(e, b, depth+1)
		if !ok {
			return baseURL{}, false
		}
		us = append(us, u)
	}
	return agree(us)
}

// agree returns the base URL several candidates share: false when their paths
// differ, the host left out when their hosts do.
func agree(us []baseURL) (baseURL, bool) {
	out := us[0]
	for _, u := range us[1:] {
		if u.path != out.path {
			return baseURL{}, false
		}
		if u.host != out.host {
			out.host = ""
		}
	}
	return out, true
}

// urlBase returns the path of a base URL, "/" for a host alone, and its host.
// Retrofit rejects a base URL whose path does not end in a slash, so one does not
// resolve.
func urlBase(u string) (baseURL, bool) {
	m := baseURLPath.FindStringSubmatch(strings.TrimSpace(u))
	if m == nil {
		return baseURL{}, false
	}
	host := m[1]
	if strings.ContainsAny(host, "$\\{}") {
		host = ""
	}
	p := m[2]
	if p == "" || p == "/" {
		return baseURL{path: "/", host: host}, true
	}
	if !strings.HasSuffix(p, "/") || strings.ContainsAny(p, "$\\") {
		return baseURL{}, false
	}
	return baseURL{path: p, host: host}, true
}

// plainStringLiteral returns the content of a Kotlin string literal with no
// template and no escape.
func plainStringLiteral(expr string) (string, bool) {
	if len(expr) < 2 || expr[0] != '"' || expr[len(expr)-1] != '"' {
		return "", false
	}
	body := expr[1 : len(expr)-1]
	if strings.ContainsAny(body, "\"$\\") {
		return "", false
	}
	return body, true
}

// defaultAlwaysUsed reports whether the default of a parameter is what the function
// always receives: it has callers in the repository's sources, and none of them
// passes the argument, by position or by name. With no visible caller the function
// is called by something the code does not show (a DI framework, reflection),
// which passes every argument, so the default proves nothing. A function reference
// may be called with any arguments.
func (r *baseURLResolver) defaultAlwaysUsed(p *retrofitParam, declFile string) bool {
	if p.member {
		return false // an instance method: other types' methods of that name look the same
	}
	fn := regexp.QuoteMeta(p.fn)
	// A caller elsewhere names the object (`ApiFactory.create(`); one in the declaring
	// file, or of a top-level function, may call it bare (`create(`). A call on any
	// other receiver (`retrofit.create(`) is another function.
	qualified := regexp.MustCompile(`::\s*` + fn + `\b|(?:^|[^.\w])(?:` + regexp.QuoteMeta(p.owner) + `\s*\.\s*)` + fn + `\s*(?:<[^()<>]*>)?\s*\(`)
	bare := regexp.MustCompile(`::\s*` + fn + `\b|(?:^|[^.\w\s]|[^.\w]\s+)` + fn + `\s*(?:<[^()<>]*>)?\s*\(`)
	calls := 0
	for _, f := range r.files {
		s := r.source(f)
		if !strings.Contains(s, p.fn) {
			continue
		}
		res := []*regexp.Regexp{bare}
		if p.owner != "" {
			res = []*regexp.Regexp{qualified}
			if f == declFile {
				res = append(res, bare)
			}
		}
		for _, re := range res {
			for _, loc := range re.FindAllStringIndex(s, -1) {
				if strings.Contains(s[loc[0]:loc[1]], "::") {
					return false // a reference may be called with any arguments
				}
				open := loc[1] - 1
				name := loc[0] + strings.Index(s[loc[0]:loc[1]], p.fn)
				if funDeclTail.MatchString(s[max(0, name-200):name]) {
					continue // the declaration
				}
				end := matchBalanced(s, open)
				if end < 0 {
					return false
				}
				calls++
				positional := 0
				for _, a := range splitTopLevel(s[open+1 : end-1]) {
					if m := namedArg.FindStringSubmatch(a); m != nil {
						if m[1] == p.name {
							return false
						}
						continue
					}
					positional++
				}
				if positional > p.index {
					return false
				}
			}
		}
	}
	return calls > 0
}

func (r *baseURLResolver) source(f string) string {
	if r.sources == nil {
		r.sources = map[string]string{}
	}
	if s, ok := r.sources[f]; ok {
		return s
	}
	data, err := os.ReadFile(filepath.Join(r.repoPath, filepath.FromSlash(f)))
	if err != nil {
		data = nil
	}
	r.sources[f] = string(data)
	return string(data)
}

// constExprs indexes the `const val` declarations of every Kotlin source, and the
// final String declarations of every Java source, by name.
func (r *baseURLResolver) constExprs() map[string][]string {
	if r.consts != nil {
		return r.consts
	}
	r.consts = map[string][]string{}
	for _, f := range r.files {
		java := isJavaFile(f)
		key := "const"
		if java {
			key = "final"
		}
		s := r.source(f)
		if !strings.Contains(s, key) {
			continue
		}
		decls := fileConstExprs(s)
		if java {
			decls = javaConstExprsOf(s)
		}
		for name, e := range decls {
			r.consts[name] = append(r.consts[name], e)
		}
	}
	return r.consts
}

func isJavaFile(f string) bool { return strings.HasSuffix(strings.ToLower(f), ".java") }

// javaMethodHeader matches the end of a Java method or constructor header: the name,
// its parameter list, an optional throws clause and the opening brace.
var javaMethodHeader = regexp.MustCompile(`\b([A-Za-z_]\w*)\s*\(([^()]*)\)\s*(?:throws\s+[\w.,\s]+)?\{`)

// javaParamNamed reports whether name is a parameter of the Java method whose body
// holds offset pos.
func javaParamNamed(s string, pos int, name string) bool {
	locs := javaMethodHeader.FindAllStringSubmatchIndex(s[:pos], -1)
	for i := len(locs) - 1; i >= 0; i-- {
		loc := locs[i]
		if end := matchBalanced(s, loc[1]-1); end >= 0 && end < pos {
			continue // a body closed before pos
		}
		for _, p := range splitTopLevel(s[loc[4]:loc[5]]) {
			if f := strings.Fields(p); len(f) > 0 && f[len(f)-1] == name {
				return true
			}
		}
		return false
	}
	return false
}

// buildConfigValues returns every value the build script of the module holding file
// gives the String build config field, in defaultConfig, build types and flavors
// alike. A value that is not a plain literal makes the field unreadable.
func (r *baseURLResolver) buildConfigValues(file, field string) ([]string, bool) {
	build := moduleBuildFile(r.repoPath, file)
	if build == "" {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(r.repoPath, filepath.FromSlash(build)))
	if err != nil {
		return nil, false
	}
	s := string(data)
	var out []string
	for _, loc := range buildConfigField.FindAllStringSubmatchIndex(s, -1) {
		if s[loc[2]:loc[3]] != field {
			continue
		}
		v, ok := buildConfigLiteral(s[loc[1]:])
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
	return out, true
}

// buildConfigLiteral reads the value argument of a String buildConfigField: a
// Kotlin or Groovy string holding a quoted Java literal, `"\"https://h/\""` or
// `'"https://h/"'`, and nothing after it in the argument.
func buildConfigLiteral(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	q := s[0]
	if q != '"' && q != '\'' {
		return "", false
	}
	var b strings.Builder
	i := 1
	for ; i < len(s) && s[i] != q; i++ {
		if s[i] == '\n' || s[i] == '$' {
			return "", false
		}
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	if i >= len(s) {
		return "", false
	}
	rest := strings.TrimLeft(s[i+1:], " \t")
	if rest != "" && rest[0] != ')' && rest[0] != '\n' && rest[0] != '\r' && rest[0] != '}' && rest[0] != ';' {
		return "", false // concatenated or computed
	}
	v := b.String()
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' || strings.Contains(v[1:len(v)-1], `"`) {
		return "", false
	}
	return v[1 : len(v)-1], true
}

// moduleBuildFile returns the build script of the Gradle module holding file: the
// nearest build.gradle.kts or build.gradle in its directory or above.
func moduleBuildFile(repoPath, file string) string {
	dir := path.Dir(file)
	for {
		for _, name := range []string{"build.gradle.kts", "build.gradle"} {
			rel := path.Join(dir, name)
			if _, err := os.Stat(filepath.Join(repoPath, filepath.FromSlash(rel))); err == nil {
				return rel
			}
		}
		if dir == "." || dir == "/" || dir == "" {
			return ""
		}
		dir = path.Dir(dir)
	}
}

// IsBuildScript reports whether a file is a Gradle build script, which a base URL
// read from a BuildConfig field depends on.
func IsBuildScript(rel string) bool {
	base := path.Base(rel)
	return base == "build.gradle" || base == "build.gradle.kts"
}

// --- small scanners over Kotlin text ---

func isIdentByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// skipSpaceComments returns the offset of the first byte at or after i that is not
// whitespace or inside a comment.
func skipSpaceComments(s string, i int) int {
	for i < len(s) {
		switch {
		case s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r':
			i++
		case strings.HasPrefix(s[i:], "//"):
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return len(s)
			}
			i += nl + 1
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return len(s)
			}
			i += end + 4
		default:
			return i
		}
	}
	return i
}

// matchBalanced returns the offset after the bracket closing the one at open,
// skipping strings, characters and comments, or -1.
func matchBalanced(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch c := s[i]; {
		case c == '(' || c == '{' || c == '[':
			depth++
		case c == ')' || c == '}' || c == ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		case strings.HasPrefix(s[i:], `"""`):
			end := strings.Index(s[i+3:], `"""`)
			if end < 0 {
				return -1
			}
			i += end + 5
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(s) && s[j] != c && s[j] != '\n' {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			i = j
		case strings.HasPrefix(s[i:], "//"):
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return -1
			}
			i += nl
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += end + 3
		}
	}
	return -1
}

// splitTopLevel splits an argument or parameter list at its top-level commas,
// dropping an empty last element (a trailing comma).
func splitTopLevel(s string) []string {
	out := splitTopLevelOn(s, ',')
	if n := len(out); n > 0 && strings.TrimSpace(out[n-1]) == "" {
		out = out[:n-1]
	}
	return out
}

func splitTopLevelOn(s string, sep byte) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '(', '{', '[', '"', '\'':
			var end int
			if c == '"' || c == '\'' {
				end = skipString(s, i)
			} else {
				end = matchBalanced(s, i)
			}
			if end < 0 {
				return append(out, s[start:])
			}
			i = end - 1
		case '<':
			// A type argument list: `Map<String, Int>`.
			if end := strings.IndexByte(s[i:], '>'); end > 0 && !strings.ContainsAny(s[i:i+end], "()=") {
				i += end
			}
		case sep:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// topLevelIndex returns the offset of the first top-level sep in s, or -1.
func topLevelIndex(s string, sep byte) int {
	parts := splitTopLevelOn(s, sep)
	if len(parts) < 2 {
		return -1
	}
	return len(parts[0])
}

// skipString returns the offset after the string or character literal at i, or -1.
func skipString(s string, i int) int {
	q := s[i]
	if q == '"' && strings.HasPrefix(s[i:], `"""`) {
		end := strings.Index(s[i+3:], `"""`)
		if end < 0 {
			return -1
		}
		return i + 3 + end + 3
	}
	for j := i + 1; j < len(s); j++ {
		if s[j] == '\\' {
			j++
			continue
		}
		if s[j] == q {
			return j + 1
		}
	}
	return -1
}
