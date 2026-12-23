package kotlinextractor

import (
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/retrofit"
	"github.com/enola-labs/enola/internal/facts"
)

// ioDirectAnnotations are method-level annotations that mark a function as a direct
// network / DB I/O operation: Retrofit HTTP endpoints and Room DAO operations. A
// method carrying one performs a real round-trip, so a per-iteration call to it is a
// genuine N+1 — the annotation is a precise I/O identity, unlike a keyword guess.
var ioDirectAnnotations = map[string]bool{
	// Retrofit / HTTP
	"GET": true, "POST": true, "PUT": true, "DELETE": true,
	"PATCH": true, "HEAD": true, "OPTIONS": true, "HTTP": true,
	// Room DAO operations (@RawQuery/@Transaction run SQL too)
	"Query": true, "Insert": true, "Update": true, "Upsert": true,
	"RawQuery": true,
}

// kotlinIODirectFromAnnotations reports whether a method's annotation simple-names
// include a Retrofit endpoint or Room DAO operation. `@Delete` is matched here too:
// on a DAO method it is a SQL delete. (The names come from annotationNames, which
// yields simple names, so this cannot collide with a same-named type.)
func kotlinIODirectFromAnnotations(annotations []string) bool {
	for _, a := range annotations {
		if ioDirectAnnotations[a] || a == "Delete" {
			return true
		}
	}
	return false
}

// extractRetrofitFacts emits a client-route fact for every Retrofit endpoint
// annotation in a Kotlin source file, by the rules the Java extractor shares
// (internal/extractors/retrofit). These represent outbound HTTP calls the app makes,
// so the cross-repo linker can match them (by method + path suffix) to the backend
// route that serves them. Path prefixes are inconsistent across services (some
// "/api/...", some base-relative) — suffix matching reconciles that, so we emit the
// path as written. The caller is named by the call-site pass (caller.go).
func extractRetrofitFacts(src []byte, relFile string) []facts.Fact {
	consts := fileStringConsts(src)
	var out []facts.Fact
	for _, ep := range retrofit.KotlinEndpoints(src, func(p string) string { return substituteConsts(p, consts) }) {
		if f, ok := retrofit.RouteFact(ep, relFile, "kotlin", ""); ok {
			out = append(out, f)
		}
	}
	return out
}

// stringConst matches a Kotlin string constant with a plain literal value:
// `const val ROUTE_PREFIX = "orders/api/v2"`, top level or in a companion.
var stringConst = regexp.MustCompile(`\bconst\s+val\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*String\s*)?=\s*"([^"$\\]*)"`)

// stringTemplateRef matches a template reference in a string literal: `${NAME}`
// or `$NAME`.
var stringTemplateRef = regexp.MustCompile(`\$\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// fileStringConsts returns the string constants a file declares. A Retrofit
// interface commonly keeps the service prefix in its companion and writes
// "${ROUTE_PREFIX}/read" in every annotation.
func fileStringConsts(src []byte) map[string]string {
	ms := stringConst.FindAllSubmatch(src, -1)
	if len(ms) == 0 {
		return nil
	}
	out := make(map[string]string, len(ms))
	for _, m := range ms {
		out[string(m[1])] = string(m[2])
	}
	return out
}

// substituteConsts replaces the template references to a file's string constants
// in a path. A reference to anything else is left as written.
func substituteConsts(path string, consts map[string]string) string {
	if len(consts) == 0 || !strings.Contains(path, "$") {
		return path
	}
	return stringTemplateRef.ReplaceAllStringFunc(path, func(ref string) string {
		m := stringTemplateRef.FindStringSubmatch(ref)
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if v, ok := consts[name]; ok {
			return v
		}
		return ref
	})
}
