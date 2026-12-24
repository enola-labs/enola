// Package retrofit reads Retrofit service interfaces and the builders that create
// them, for the Kotlin and Java extractors alike. An interface method annotated
// @GET("path") (or another verb) is an outbound HTTP call; the builder that creates
// the interface supplies the base URL its relative paths resolve against
// (base.go). The rules are one set for both languages: each extractor reads the
// annotation's argument in its own syntax and hands the path here.
package retrofit

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// verbs are the Retrofit HTTP method annotations that take a path.
const verbs = `GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS`

// Endpoint is one verb annotation: its 1-based line, the verb and the path as the
// language's reader resolved it.
type Endpoint struct {
	Line   int
	Method string
	Path   string
}

// kotlinAnnotation matches a Retrofit HTTP method annotation on an interface
// method, capturing the verb and the path string literal, e.g.
//
//	@GET("/api/settings/entitlements/users/{userID}/active")
//	@POST("auth/login")
//	@GET(value = "topics")
//
// The `value =` form is the same annotation written with its argument named, which
// Kotlin allows for any single-argument annotation and which real Android codebases
// use — Google's own reference app writes every endpoint that way. Matching only the
// positional form yielded ZERO client routes for such a repository, and a Retrofit
// interface with no routes produces no mobile-to-backend edges at all, silently: the
// "which screens break if I change this endpoint" question just returns nothing.
// Found by adding a real Android application to the benchmark corpus.
var kotlinAnnotation = regexp.MustCompile(`@(` + verbs + `)\s*\(\s*(?:value\s*=\s*)?"([^"]*)"`)

// KotlinEndpoints reads the verb annotations of a Kotlin source, line by line.
// subst replaces the template references to the file's string constants.
func KotlinEndpoints(src []byte, subst func(string) string) []Endpoint {
	var out []Endpoint
	for i, line := range strings.Split(string(src), "\n") {
		m := kotlinAnnotation.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		out = append(out, Endpoint{Line: i + 1, Method: m[1], Path: subst(m[2])})
	}
	return out
}

// javaAnnotation matches a verb annotation in Java and captures its argument list,
// which is a constant expression: a literal, a constant, or a concatenation of them.
var javaAnnotation = regexp.MustCompile(`@(?:retrofit2?\.http\.)?(` + verbs + `)\s*\(([^()]*)\)`)

// javaRetrofitImport is an import of Retrofit's annotations, one by one or on demand,
// in Retrofit 2 (`retrofit2.http`) or 1 (`retrofit.http`), or a use of one by its
// qualified name. Without one an @GET("...") is another library's annotation.
var javaRetrofitImport = regexp.MustCompile(`\bretrofit2?\.http\.`)

// JavaUsesRetrofit reports whether a Java source can name Retrofit's annotations.
func JavaUsesRetrofit(src []byte) bool {
	return javaRetrofitImport.Match(src)
}

// JavaEndpoints reads the verb annotations in text, a Java method's modifiers that
// start on line. consts are the file's String constants (JavaStringConsts).
func JavaEndpoints(text string, line int, consts map[string]string) []Endpoint {
	var out []Endpoint
	for _, m := range javaAnnotation.FindAllStringSubmatchIndex(text, -1) {
		p, ok := javaPath(text[m[4]:m[5]], consts)
		if !ok {
			continue
		}
		out = append(out, Endpoint{
			Line:   line + strings.Count(text[:m[0]], "\n"),
			Method: text[m[2]:m[3]],
			Path:   p,
		})
	}
	return out
}

var (
	javaValueArg   = regexp.MustCompile(`^value\s*=\s*`)
	javaConstName  = regexp.MustCompile(`^[A-Za-z_][\w.]*$`)
	javaConstDecl  = regexp.MustCompile(`\bString\s+([A-Za-z_]\w*)\s*=\s*"([^"\\]*)"\s*;`)
	javaConstExprs = regexp.MustCompile(`\bfinal\s+(?:static\s+)?String\s+([A-Za-z_]\w*)\s*=\s*([^;\n]+);`)
)

// javaPath evaluates an annotation argument: string literals and constants joined
// by `+`. A constant of the file is replaced by its value; any other is kept as the
// template `${Name}`, which is how a Kotlin path keeps a constant it could not read,
// so the base URL join and the linker treat the two alike.
func javaPath(arg string, consts map[string]string) (string, bool) {
	arg = javaValueArg.ReplaceAllString(strings.TrimSpace(arg), "")
	if arg == "" {
		return "", false
	}
	var b strings.Builder
	for _, part := range splitConcat(arg) {
		part = strings.TrimSpace(part)
		switch {
		case len(part) >= 2 && part[0] == '"' && part[len(part)-1] == '"':
			body := part[1 : len(part)-1]
			if strings.ContainsAny(body, `"\`) {
				return "", false
			}
			b.WriteString(body)
		case javaConstName.MatchString(part):
			if v, ok := consts[part]; ok {
				b.WriteString(v)
			} else {
				b.WriteString("${" + part + "}")
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// splitConcat splits a Java expression at the `+` operators outside string literals.
func splitConcat(s string) []string {
	var out []string
	start, inStr := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && inStr:
			i++
		case c == '"':
			inStr = !inStr
		case c == '+' && !inStr:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// JavaStringConsts returns the String constants with a plain literal value a Java
// file declares, by simple name. An annotation argument can only name a constant
// variable, so every String declared with a literal is a candidate; a name declared
// twice with different values is left out.
func JavaStringConsts(src []byte) map[string]string {
	out := map[string]string{}
	dup := map[string]bool{}
	for _, m := range javaConstDecl.FindAllSubmatch(src, -1) {
		name, v := string(m[1]), string(m[2])
		if old, ok := out[name]; ok && old != v {
			dup[name] = true
		}
		out[name] = v
	}
	for name := range dup {
		delete(out, name)
	}
	return out
}

// javaConstExprsOf returns a Java file's final String declarations (a `static final`
// constant, or a final local), name to expression. A variable that is not final may
// be assigned again, so its initializer is not its value.
func javaConstExprsOf(s string) map[string]string {
	out := map[string]string{}
	for _, m := range javaConstExprs.FindAllStringSubmatch(s, -1) {
		out[m[1]] = strings.TrimSpace(m[2])
	}
	return out
}

// absoluteClientURL matches an absolute http(s) URL in a Retrofit annotation,
// capturing the host and the remaining path. A full URL targets a fixed external
// host, so the call is tagged external (bucketed out of internal coverage) rather
// than matched against a backend route — mirroring the Swift extractor's external
// handling.
var absoluteClientURL = regexp.MustCompile(`^https?://([^/?#]+)(/[^?#]*)?`)

// RouteFact returns the client route an endpoint declares in relFile, written in
// language, with caller the method that declares it ("" to leave it to the
// extractor's call-site pass). It is false for an empty path.
func RouteFact(ep Endpoint, relFile, language, caller string) (facts.Fact, bool) {
	path := cleanClientPath(ep.Path)
	if path == "" {
		return facts.Fact{}, false
	}
	props := map[string]any{
		facts.PropRole:   facts.RoleClient,
		"method":         strings.ToUpper(ep.Method),
		"framework":      "retrofit",
		"language":       language,
		facts.PropSource: facts.RouteSourceRetrofit,
		"api":            apiHint(relFile),
	}
	if caller != "" {
		props[facts.PropCaller] = caller
	}
	// A full http(s):// URL targets a fixed external host: tag it external + host
	// and reduce the Name to the base-relative path so it reads consistently.
	if hm := absoluteClientURL.FindStringSubmatch(path); hm != nil {
		props["external"] = true
		props["host"] = hm[1]
		if rest := strings.Trim(hm[2], "/"); rest != "" {
			path = rest
		} else {
			path = hm[1]
		}
	}
	return facts.Fact{
		Kind:      facts.KindRoute,
		Name:      path,
		File:      relFile,
		Line:      ep.Line,
		Props:     props,
		Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: factpath.Dir(relFile)}},
	}, true
}

// cleanClientPath strips a query string from a client route path and trims
// surrounding whitespace. Path parameters are left as written; the linker's
// normalizePath collapses {x}/:x/<x> forms.
func cleanClientPath(p string) string {
	p = strings.TrimSpace(p)
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	return p
}

// apiHint returns the source file's base name without extension (e.g.
// "EntitlementApiService"), used as the cross-repo linker's provider
// disambiguation hint.
func apiHint(relFile string) string {
	base := filepath.Base(relFile)
	return strings.TrimSuffix(base, filepath.Ext(base))
}
