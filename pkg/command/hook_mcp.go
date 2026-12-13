package command

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// mcpState is whether a Claude Code session in a directory has an enola MCP server to
// call. The hooks need it because they tell the agent where enola's answers are: a
// session told to load MCP tools that were disabled spends a call finding nothing, and
// one never told about the CLI falls back to text search, which is what the hooks exist
// to prevent. `enola install` writes the hooks and never registers the server, so a
// session with hooks and no server is an ordinary configuration, not a corner case.
type mcpState int

const (
	// mcpUnknown: Claude Code's configuration could not be read. The note covers both.
	mcpUnknown mcpState = iota
	// mcpOn: an enola server is configured for the directory and not disabled.
	mcpOn
	// mcpOff: none is configured, or every one is disabled for the directory.
	mcpOff
)

// claudeProject is the part of a ~/.claude.json project entry this reads.
type claudeProject struct {
	MCPServers         map[string]mcpServer `json:"mcpServers"`
	DisabledMCPServers []string             `json:"disabledMcpServers"`
	// Older Claude Code kept the .mcp.json approvals here rather than in settings.
	EnabledMCPJSONServers  []string `json:"enabledMcpjsonServers"`
	DisabledMCPJSONServers []string `json:"disabledMcpjsonServers"`
}

type mcpServer struct {
	Command string `json:"command"`
}

// claudeSettings is the part of a settings.json this reads.
type claudeSettings struct {
	EnabledPlugins             map[string]any `json:"enabledPlugins"`
	EnableAllProjectMCPServers bool           `json:"enableAllProjectMcpServers"`
	EnabledMCPJSONServers      []string       `json:"enabledMcpjsonServers"`
	DisabledMCPJSONServers     []string       `json:"disabledMcpjsonServers"`
}

// enolaMCPState reads Claude Code's configuration for a session in cwd: the user's and
// the project's servers in ~/.claude.json, the project's .mcp.json and its approvals, and
// the enola plugin. `/mcp disable` records a disabled server in the project's
// disabledMcpServers, which is how a user turns enola off for one directory.
//
// It is a best effort over files whose format Claude Code does not document, so it says
// "unknown" rather than guess when the main file cannot be read. A server passed on the
// command line (--mcp-config) is invisible here; the off note says what to do if enola's
// tools turn out to be listed after all.
func enolaMCPState(cwd, home string) mcpState {
	if cwd == "" || home == "" {
		return mcpUnknown
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		return mcpUnknown
	}
	var cfg struct {
		MCPServers map[string]mcpServer     `json:"mcpServers"`
		Projects   map[string]claudeProject `json:"projects"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return mcpUnknown
	}

	// Claude Code keys a project by the directory the session started in; a session in a
	// subdirectory of one is that project's.
	projDir, proj := cwd, claudeProject{}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if p, ok := cfg.Projects[dir]; ok {
			projDir, proj = dir, p
			break
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	settings := readClaudeSettings(
		filepath.Join(home, ".claude", "settings.json"),
		filepath.Join(projDir, ".claude", "settings.json"),
		filepath.Join(projDir, ".claude", "settings.local.json"),
	)

	enabled := false
	consider := func(name string, on bool) {
		if on && !slices.Contains(proj.DisabledMCPServers, name) {
			enabled = true
		}
	}
	for name, s := range cfg.MCPServers {
		if isEnolaServer(name, s) {
			consider(name, true)
		}
	}
	for name, s := range proj.MCPServers {
		if isEnolaServer(name, s) {
			consider(name, true)
		}
	}
	for name, s := range projectMCPJSON(cwd, projDir) {
		if !isEnolaServer(name, s) {
			continue
		}
		approved := settings.EnableAllProjectMCPServers ||
			slices.Contains(settings.EnabledMCPJSONServers, name) || slices.Contains(proj.EnabledMCPJSONServers, name)
		denied := slices.Contains(settings.DisabledMCPJSONServers, name) || slices.Contains(proj.DisabledMCPJSONServers, name)
		consider(name, approved && !denied)
	}
	for key, v := range settings.EnabledPlugins {
		if on, _ := v.(bool); strings.HasPrefix(key, "enola@") {
			consider("plugin:enola:enola", on)
		}
	}

	if enabled {
		return mcpOn
	}
	// Every enola server is disabled, or nothing names enola at all. A server given on
	// the command line is the one case that gets wrong, and the off note covers it.
	return mcpOff
}

// isEnolaServer reports whether an MCP server is enola: named so, or running the enola
// binary under another name.
func isEnolaServer(name string, s mcpServer) bool {
	if name == "enola" {
		return true
	}
	base := strings.TrimSuffix(filepath.Base(s.Command), ".exe")
	return base == "enola"
}

// projectMCPJSON returns the servers of the .mcp.json files from cwd up to the project
// directory. A nearer file's server wins over a farther one's of the same name.
func projectMCPJSON(cwd, projDir string) map[string]mcpServer {
	out := map[string]mcpServer{}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		var f struct {
			MCPServers map[string]mcpServer `json:"mcpServers"`
		}
		if raw, err := os.ReadFile(filepath.Join(dir, ".mcp.json")); err == nil && json.Unmarshal(raw, &f) == nil {
			for name, s := range f.MCPServers {
				if _, ok := out[name]; !ok {
					out[name] = s
				}
			}
		}
		if dir == projDir || filepath.Dir(dir) == dir || !strings.HasPrefix(cwd, projDir) {
			break
		}
	}
	return out
}

// readClaudeSettings merges the settings files in order, a later file's values winning,
// as Claude Code's own precedence has the project's local settings last.
func readClaudeSettings(paths ...string) claudeSettings {
	var out claudeSettings
	out.EnabledPlugins = map[string]any{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var s claudeSettings
		if json.Unmarshal(raw, &s) != nil {
			continue
		}
		for k, v := range s.EnabledPlugins {
			out.EnabledPlugins[k] = v
		}
		out.EnableAllProjectMCPServers = out.EnableAllProjectMCPServers || s.EnableAllProjectMCPServers
		out.EnabledMCPJSONServers = append(out.EnabledMCPJSONServers, s.EnabledMCPJSONServers...)
		out.DisabledMCPJSONServers = append(out.DisabledMCPJSONServers, s.DisabledMCPJSONServers...)
	}
	return out
}
