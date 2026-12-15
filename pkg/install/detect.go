package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// HooksInstalled reports whether an earlier install in o's scope wrote enola's hooks:
// an entry enola owns in Claude Code's settings.json or Codex's hooks.json, Pi's
// extension with its hooks switched on, or opencode's plugin.
//
// `enola install` reads it so a re-run without --hooks keeps what the first run set up.
// Without it, the plain re-run an upgrade asks for rewrote the instructions without the
// hooks note and switched Pi's hooks off, while the Claude Code entries stayed behind
// and were never updated again.
func HooksInstalled(o Options) bool {
	if jsonHasEnolaHook(filepath.Join(claudeDir(o), "settings.json")) ||
		jsonHasEnolaHook(filepath.Join(codexDir(o), "hooks.json")) {
		return true
	}
	root, _ := piRoot(o)
	if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(PiExtensionFile))); err == nil &&
		strings.Contains(string(data), PiHooksMarker) {
		return true
	}
	if _, err := os.Stat(filepath.Join(opencodeDir(o), "plugin", "enola.js")); err == nil {
		return true
	}
	return false
}

// jsonHasEnolaHook reports whether the hooks object of the JSON file at path holds an
// entry enola owns. It walks whatever is under "hooks" rather than one shape, so it
// keeps working for both harnesses and for a shape an older enola wrote.
func jsonHasEnolaHook(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var doc struct {
		Hooks any `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return false
	}
	var walk func(any) bool
	walk = func(n any) bool {
		switch t := n.(type) {
		case map[string]any:
			if isEnolaEntry(t) {
				return true
			}
			for _, c := range t {
				if walk(c) {
					return true
				}
			}
		case []any:
			for _, c := range t {
				if walk(c) {
					return true
				}
			}
		}
		return false
	}
	return walk(doc.Hooks)
}

// InstalledHookCommands returns the binaries enola's own entries in o's scope invoke, as
// written: the Claude Code and Codex hook commands without their `hook <sub>` suffix,
// Pi's extension and opencode's MCP registration. Nil when none is there. The installer
// reads it to keep a bare `enola` a team committed, instead of replacing it with one
// user's absolute path.
func InstalledHookCommands(o Options) []string {
	var out []string
	add := func(cmd string) {
		cmd = strings.TrimSpace(cmd)
		if cmd != "" && !slices.Contains(out, cmd) {
			out = append(out, cmd)
		}
	}
	for _, path := range []string{filepath.Join(claudeDir(o), "settings.json"), filepath.Join(codexDir(o), "hooks.json")} {
		for _, cmd := range jsonEnolaHookCommands(path) {
			if bin, _, ok := strings.Cut(cmd, " hook "); ok {
				add(bin)
			}
		}
	}
	root, _ := piRoot(o)
	if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(PiExtensionFile))); err == nil {
		if m := piCommandLine.FindSubmatch(data); m != nil {
			var cmd string
			if json.Unmarshal(m[1], &cmd) == nil {
				add(cmd)
			}
		}
	}
	if path, skip := opencodeConfigPath(o); skip == "" {
		if e := opencodeExistingServer(path, opencodeServerName(o)); e != nil && opencodeOwnsServer(e, opencodeServerName(o)) {
			add(opencodeServerCommand(e))
		}
	}
	return out
}

// piCommandLine is the line piExtensionSource fills in with the JSON-quoted binary.
var piCommandLine = regexp.MustCompile(`(?m)^const ENOLA = (".*")$`)

// jsonEnolaHookCommands returns the command of every entry enola owns under the hooks
// object of the JSON file at path, walked like jsonHasEnolaHook.
func jsonEnolaHookCommands(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Hooks any `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(n any) {
		switch t := n.(type) {
		case map[string]any:
			if isEnolaEntry(t) {
				if cmd, ok := t["command"].(string); ok {
					out = append(out, cmd)
				}
				return
			}
			for _, c := range t {
				walk(c)
			}
		case []any:
			for _, c := range t {
				walk(c)
			}
		}
	}
	walk(doc.Hooks)
	return out
}

// InstalledTargets returns the targets that have something enola wrote in o's scope, in
// TargetNames order. Each is asked through its own uninstall, as a dry run, so this
// agrees with what `enola uninstall` would remove. A file the uninstall would update
// counts as much as one it would remove: enola's block in the user's own AGENTS.md is
// left as an update, and an uninstall reports one only when it found enola's content.
// The shared .agents/skills directory is left out: it belongs to no one target, and
// counting it would make every target that reads it look installed.
func InstalledTargets(o Options) ([]string, error) {
	o.DryRun = true
	var out []string
	for _, name := range TargetNames {
		rs, err := runTarget(name, o, true)
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			if r.Action == ActionRemoved || r.Action == ActionUpdated {
				out = append(out, name)
				break
			}
		}
	}
	return out, nil
}

// Drift is what a plain `enola install` would change in o's scope, as a dry run: the
// files that differ from what this binary writes, are missing, or were retired. It
// covers only the targets already installed there, with the hooks when an earlier
// install wrote them, so a narrowed install is not reported as behind for the targets
// it left out. Nil, with installed false, when nothing of enola's is in this scope.
//
// o.HookCommand should be what `enola install` would write: the running binary, or a
// bare "enola" the command package keeps because PATH resolves it to that binary. A hook
// or extension that invokes anything else is drift too, since `enola install` would
// rewrite it.
func Drift(o Options) (changed []Result, installed bool, err error) {
	targets, err := InstalledTargets(o)
	if err != nil || len(targets) == 0 {
		return nil, false, err
	}
	o.Targets, o.DryRun = targets, true
	o.Hooks = o.Hooks || HooksInstalled(o)
	rs, err := run(o, false)
	if err != nil {
		return nil, true, err
	}
	for _, r := range rs {
		switch r.Action {
		case ActionCreated, ActionUpdated, ActionRemoved:
			changed = append(changed, r)
		}
	}
	return changed, true, nil
}
