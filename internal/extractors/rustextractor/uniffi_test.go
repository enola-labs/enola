package rustextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A free function exported with #[uniffi::export] carries the name UniFFI's Kotlin
// binding gives it, under the crate's library name; a method, and a function
// without the attribute, carry none.
func TestUniFFIExportCarriesItsBindingName(t *testing.T) {
	ff := extractRustRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"compose-app\"\n\n[lib]\nname = \"compose_app_ffi\"\n",
		"src/lib.rs": `uniffi::setup_scaffolding!();

#[uniffi::export]
pub fn read_audio_metadata(path: String) -> u32 { 1 }

pub fn plain() {}

pub struct Client;

#[uniffi::export]
impl Client {
    pub fn connect(&self) {}
}
`,
	})
	for name, want := range map[string]any{
		"src.read_audio_metadata": "uniffi.compose_app_ffi.readAudioMetadata",
		"src.plain":               nil,
		"src.Client.connect":      nil,
	} {
		f, ok := findFact(ff, name)
		if !ok {
			t.Fatalf("no fact %s", name)
		}
		if got := f.PropAny(facts.PropUniFFIName); got != want {
			t.Errorf("%s uniffi_name = %v, want %v", name, got, want)
		}
	}
}
