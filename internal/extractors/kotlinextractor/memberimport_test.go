package kotlinextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A member imported by its own name (`import pkg.Headers.SYNC`) and then used bare
// is a use of the object that declares it, as `Headers.SYNC` written out is: as a
// call argument, an index and an annotation argument. An imported top-level
// constant names itself and no type.
func TestMemberImport_BareUseNamesTheObject(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/http/Headers.kt": `package app.http

object Headers {
  const val SYNC = "x-sync"
  const val USER = "x-user"
  const val TOKEN = "x-token"
}
`,
		"src/main/kotlin/app/http/Limits.kt": `package app.http

const val MAX_SIZE = 10
`,
		"src/main/kotlin/app/web/Api.kt": `package app.web

import app.http.Headers.SYNC
import app.http.Headers.USER
import app.http.Headers.TOKEN
import app.http.MAX_SIZE

class Api {
  fun read(req: Request) = req.getHeader(SYNC)
  fun index(h: Map<String, String>) = h[TOKEN]
  fun annotated(@Named(name = USER) user: String?) = user
  fun top(n: Int) = minOf(n, MAX_SIZE)
}
`,
	})
	const headers = "src/main/kotlin/app/http.Headers"
	for _, method := range []string{"read", "index", "annotated"} {
		got := symbolRelTargets(ff, "src/main/kotlin/app/web.Api."+method, facts.RelNames)
		if !slices.Contains(got, headers) {
			t.Errorf("Api.%s names %v, want %s", method, got, headers)
		}
	}
	if got := symbolRelTargets(ff, "src/main/kotlin/app/web.Api.top", facts.RelNames); !slices.Equal(got, []string{"src/main/kotlin/app/http.MAX_SIZE"}) {
		t.Errorf("Api.top names %v, want the constant alone", got)
	}
}
