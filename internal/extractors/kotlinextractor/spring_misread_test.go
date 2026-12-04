package kotlinextractor

import (
	"slices"
	"strings"
	"testing"
)

// A controller the grammar misreads is still a controller. Two shapes: the whole
// class read as an annotated expression and recovered (the fragment below is cut
// down from one that did this, and is not valid Kotlin), and the class annotations
// split off ahead of a class the grammar kept, with the last one's arguments read
// as an expression of their own.
func TestSpringRoutes_MisreadControllers(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/rec/Folders.kt": `package app.rec

import org.springframework.web.bind.annotation.PostMapping
import org.springframework.web.bind.annotation.RequestMapping
import org.springframework.web.bind.annotation.RestController
@RestController
@RequestMapping("api/v1/folders", produces = [MediaType.APPLICATION_JSON_VALUE])
@PreAuthorize("hasRole('ADMIN')")
@Tag(name = ApiDocsSettingsBase.TagNames.FOLDERS)
class FolderController {
  @PostMapping
  @Operation(
  )
  fun list(
  ): FolderListingResult =
    if (request.path.isEmpty()) {
      FolderListingResult(
      val path = fs.getPath(request.path)
      try {
          Files.list(directory).use { dirStream ->
          }
        FolderListingResult(
          parent = (path.parent ?: "").toString(),
          directories = directories,
          files = files,
        )
      } catch (e: Exception) {
        throw ResponseStatusException(HttpStatus.BAD_REQUEST, "no such folder here")
      }
    }
}

data class FolderRequestParams(
  val path: String = "",
  val showFiles: Boolean = false,
)
`,
		"src/main/kotlin/app/web/Files.kt": `package app.web

import org.springframework.web.bind.annotation.PostMapping
import org.springframework.web.bind.annotation.RequestMapping
import org.springframework.web.bind.annotation.RestController

@RestController
@RequestMapping("api/files")
class Files {
  @PostMapping
  fun list(path: String): Int =
    if (path.isEmpty()) {
      0
    } else {
      1
    }
}

data class Req(val path: String = "")
`,
	})
	for suffix, path := range map[string]string{
		"app/rec.FolderController.list": "/api/v1/folders",
		"app/web.Files.list":            "/api/files",
	} {
		var got []string
		for _, r := range kotlinRoutes(ff) {
			if strings.HasSuffix(r.handler, suffix) {
				got = append(got, r.method+" "+r.path)
			}
		}
		if !slices.Equal(got, []string{"POST " + path}) {
			t.Errorf("%s routes = %v, want POST %s", suffix, got, path)
		}
	}
	for _, suffix := range []string{"app/rec.FolderController", "app/web.Files"} {
		if f := kotlinSymbol(ff, suffix); f == nil || f.PropString("component") != "controller" {
			t.Errorf("%s: want component controller", suffix)
		}
	}
}
