package kotlinextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A bare call to a function imported from a `uniffi.` package, which UniFFI
// generates at build time, is recorded by its imported name; a call to another
// library's imported function is not.
func TestUniFFIImportedCallIsRecordedByItsName(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/media/Tags.kt": `package app.media

import uniffi.compose_app.readAudioMetadata
import kotlinx.coroutines.runBlocking

fun readTags(path: String) = runBlocking { readAudioMetadata(path) }
`,
	})
	for _, f := range ff {
		if f.Name == "src/main/kotlin/app/media.readTags" {
			if got := f.PropStrings(facts.PropUniFFICalls); !slices.Equal(got, []string{"uniffi.compose_app.readAudioMetadata"}) {
				t.Fatalf("uniffi_calls = %v", got)
			}
			return
		}
	}
	t.Fatal("no readTags fact")
}
