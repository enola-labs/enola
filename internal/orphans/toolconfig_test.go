package orphans

import "testing"

// What a tool's config file exports for the tool is an entry point: the tool takes it
// from a file it finds by name. Another export of the same file, which the tool does
// not read, is judged by its own references.
func TestToolConfigExportIsEntryPoint(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"..ViteConfig","file":"vite.config.ts","props":{"symbol_kind":"function","exported":true,"language":"typescript","tool_config":"vite"},"relations":[{"kind":"declares","target":"."}]}
{"kind":"symbol","name":"..helper","file":"vite.config.ts","props":{"symbol_kind":"function","exported":true,"language":"typescript"},"relations":[{"kind":"declares","target":"."}]}
{"kind":"symbol","name":"..SettingsConfig","file":"settings.config.ts","props":{"symbol_kind":"function","exported":true,"language":"typescript"},"relations":[{"kind":"declares","target":"."}]}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if _, ok := got["..ViteConfig"]; ok {
		t.Error("a tool's config export should not be reported")
	}
	for _, n := range []string{"..helper", "..SettingsConfig"} {
		if _, ok := got[n]; !ok {
			t.Errorf("%s should still be reported", n)
		}
	}
	in := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all", IncludeEntrypoints: true}))
	if _, ok := in["..ViteConfig"]; !ok {
		t.Error("include_entrypoints should report the config export")
	}
}
