package kotlinextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func symbolRelTargets(ff []facts.Fact, suffix, kind string) []string {
	var out []string
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && strings.HasSuffix(f.Name, suffix) {
			for _, r := range f.Relations {
				if r.Kind == kind {
					out = append(out, r.Target)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func hasSuffixIn(list []string, suffix string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.HasSuffix(s, suffix) })
}

// A type a star import brings into scope is used where a signature names it, as
// one imported by its own name is.
func TestStarImport_SignatureTypesResolve(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/com/example/models/Requests.kt": `package com.example.models

data class ContainerUpdateRequest(val name: String)
data class Reply(val ok: Boolean)
`,
		"src/main/kotlin/com/example/web/Api.kt": `package com.example.web

import com.example.models.*

class Api {
    fun update(r: ContainerUpdateRequest): Reply = Reply(true)
}
`,
	})
	names := symbolRelTargets(ff, "Api.update", facts.RelNames)
	if !slices.Contains(names, "src/main/kotlin/com/example/models.ContainerUpdateRequest") {
		t.Errorf("update names %v, want the star-imported ContainerUpdateRequest", names)
	}
	used := append(names, symbolRelTargets(ff, "Api.update", facts.RelInstantiates)...)
	if !slices.Contains(used, "src/main/kotlin/com/example/models.Reply") {
		t.Errorf("update names/instantiates %v, want the star-imported Reply", used)
	}
}

// The file's own package wins over a star import: Kotlin resolves a simple name
// there first.
func TestStarImport_OwnPackageWins(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/com/example/models/Requests.kt": `package com.example.models

data class Request(val name: String)
`,
		"src/main/kotlin/com/example/web/Request.kt": `package com.example.web

data class Request(val id: Int)
`,
		"src/main/kotlin/com/example/web/Api.kt": `package com.example.web

import com.example.models.*

class Api {
    fun update(r: Request) {}
    fun make() = Request(1)
}
`,
	})
	names := symbolRelTargets(ff, "Api.update", facts.RelNames)
	if !slices.Contains(names, "src/main/kotlin/com/example/web.Request") || hasSuffixIn(names, "models.Request") {
		t.Errorf("update names %v, want only the own package's Request", names)
	}
	made := symbolRelTargets(ff, "Api.make", facts.RelInstantiates)
	if !slices.Contains(made, "src/main/kotlin/com/example/web.Request") || hasSuffixIn(made, "models.Request") {
		t.Errorf("make instantiates %v, want only the own package's Request", made)
	}
}

// A private class used only inside its own file is used by the declarations that
// name it there.
func TestFilePrivateClass_UsedInItsOwnFile(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/com/example/web/Api.kt": `package com.example.web

private data class Page(val n: Int)

class Api {
    fun first(p: Page): Int = p.n
}
`,
	})
	if names := symbolRelTargets(ff, "Api.first", facts.RelNames); !slices.Contains(names, "src/main/kotlin/com/example/web.Page") {
		t.Errorf("first names %v, want the file's private Page", names)
	}
}
