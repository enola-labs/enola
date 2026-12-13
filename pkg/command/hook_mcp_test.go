package command

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnolaMCPState(t *testing.T) {
	write := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		// claudeJSON is ~/.claude.json with PROJ standing for the project directory;
		// empty means the file does not exist.
		claudeJSON, mcpJSON, projSettings, userSettings string
		sub                                             bool // the session runs in a subdirectory
		want                                            mcpState
	}{
		{name: "no claude config", want: mcpUnknown},
		{name: "unparsable", claudeJSON: "{", want: mcpUnknown},
		{name: "nothing names enola", claudeJSON: `{"projects":{"PROJ":{"mcpServers":{"other":{"command":"x"}}}}}`, want: mcpOff},
		{name: "local server", claudeJSON: `{"projects":{"PROJ":{"mcpServers":{"enola":{"command":"enola"}}}}}`, want: mcpOn},
		{name: "local server, session in a subdirectory", sub: true, claudeJSON: `{"projects":{"PROJ":{"mcpServers":{"enola":{"command":"enola"}}}}}`, want: mcpOn},
		{name: "/mcp disable", claudeJSON: `{"projects":{"PROJ":{"mcpServers":{"enola":{"command":"enola"}},"disabledMcpServers":["stitch","enola"]}}}`, want: mcpOff},
		{name: "user server under another name", claudeJSON: `{"mcpServers":{"arch":{"command":"/opt/bin/enola","args":["mcp"]}},"projects":{}}`, want: mcpOn},
		{name: "user server disabled here", claudeJSON: `{"mcpServers":{"arch":{"command":"/opt/bin/enola"}},"projects":{"PROJ":{"disabledMcpServers":["arch"]}}}`, want: mcpOff},
		{name: "plugin", claudeJSON: `{"projects":{}}`, userSettings: `{"enabledPlugins":{"enola@enola":true}}`, want: mcpOn},
		{name: "plugin turned off", claudeJSON: `{"projects":{}}`, userSettings: `{"enabledPlugins":{"enola@enola":false}}`, want: mcpOff},
		{name: "plugin server disabled", claudeJSON: `{"projects":{"PROJ":{"disabledMcpServers":["plugin:enola:enola"]}}}`, userSettings: `{"enabledPlugins":{"enola@enola":true}}`, want: mcpOff},
		{name: ".mcp.json not approved", claudeJSON: `{"projects":{}}`, mcpJSON: `{"mcpServers":{"enola":{"command":"enola"}}}`, want: mcpOff},
		{name: ".mcp.json approved", claudeJSON: `{"projects":{}}`, mcpJSON: `{"mcpServers":{"enola":{"command":"enola"}}}`, projSettings: `{"enabledMcpjsonServers":["enola"]}`, want: mcpOn},
		{name: ".mcp.json all approved but this one denied", claudeJSON: `{"projects":{}}`, mcpJSON: `{"mcpServers":{"enola":{"command":"enola"}}}`, projSettings: `{"enableAllProjectMcpServers":true,"disabledMcpjsonServers":["enola"]}`, want: mcpOff},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, proj := t.TempDir(), t.TempDir()
			if c.claudeJSON != "" {
				b, _ := json.Marshal(proj)
				write(t, filepath.Join(home, ".claude.json"), strings.ReplaceAll(c.claudeJSON, `"PROJ"`, string(b)))
			}
			if c.mcpJSON != "" {
				write(t, filepath.Join(proj, ".mcp.json"), c.mcpJSON)
			}
			if c.projSettings != "" {
				write(t, filepath.Join(proj, ".claude", "settings.local.json"), c.projSettings)
			}
			if c.userSettings != "" {
				write(t, filepath.Join(home, ".claude", "settings.json"), c.userSettings)
			}
			cwd := proj
			if c.sub {
				cwd = filepath.Join(proj, "pkg", "a")
			}
			if got := enolaMCPState(cwd, home); got != c.want {
				t.Errorf("state = %d, want %d", got, c.want)
			}
		})
	}
}
