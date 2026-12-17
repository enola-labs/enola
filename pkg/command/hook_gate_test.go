package command

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/testutil/testpath"
)

func TestIsSearch(t *testing.T) {
	for _, c := range []struct {
		tool, cmd string
		want      bool
	}{
		{"Grep", "", true},
		{"Glob", "", true},
		{"Read", "", false},
		{"Bash", `grep -rn "Foo" internal`, true},
		{"Bash", `cd repo && rg -l Foo | head`, true},
		{"Bash", `git grep -n Foo`, true},
		{"Bash", `find . -name '*.go'`, true},
		{"Bash", `go test ./...`, false},
		{"Bash", `git status`, false},
		{"Bash", `cat main.go`, false},
		// A grep over the files it names, or over piped input, reads; it does not search.
		{"Bash", `grep -n "func (engine \*Engine) \(ServeHTTP\|Use\)\|abortIndex" gin.go routergroup.go context.go`, false},
		{"Bash", `grep -n "fn \|lifo" scheduler/multi_thread/worker.rs | head -150`, false},
		{"Bash", `sed -n 1,120p task/mod.rs | grep -v "^$" | head -120; grep -n "const\|fn " task/state.rs | head -60`, false},
		{"Bash", `grep -nA 3 -e Foo -e Bar a.go b.go`, false},
		{"Bash", `rg -n Foo main.go`, false},
		{"Bash", `git log --oneline | rg fix`, false},
		// A tree: recursion, a directory, or nothing named (rg, ag and ack walk the cwd).
		{"Bash", `ls packages/a packages/b | head; grep -n "renderScene\|throttle" -r packages/excalidraw --include=*.ts -l`, true},
		{"Bash", `grep -n "getResponse" -A 40 -r okhttp/src | head -60`, true},
		{"Bash", `grep -n Foo internal`, true},
		{"Bash", `grep -n Foo .`, true},
		{"Bash", `grep -n Foo src/*.go`, true},
		{"Bash", `rg Foo`, true},
		{"Bash", `ag -l Foo`, true},
		{"Bash", `find . -name "RealCall.kt" -print | grep -v test`, true},
		{"Bash", `echo "a; grep -r Foo ." && go vet`, false},
	} {
		in := map[string]any{"command": c.cmd}
		if got := isSearch(c.tool, in); got != c.want {
			t.Errorf("isSearch(%s, %q) = %v, want %v", c.tool, c.cmd, got, c.want)
		}
	}
}

// runHookWith feeds payload to a hook function on stdin and returns its stdout.
func runHookWith(t *testing.T, fn func(), payload string) string {
	t.Helper()
	in, err := os.CreateTemp(t.TempDir(), "payload")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }() // Windows cannot remove the temp dir past an open file
	if _, err := in.WriteString(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	savedIn, savedOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, w
	fn()
	os.Stdin, os.Stdout = savedIn, savedOut
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// The gate refuses a session's first two searches with a pointer to enola, lets the
// third through, and stops refusing altogether once an enola tool has been used.
func TestPreToolGate(t *testing.T) {
	testpath.SetTempDir(t, t.TempDir())
	testpath.SetHome(t, t.TempDir())
	r := &Runner{}
	search := `{"session_id":"s1","tool_name":"Grep","tool_input":{"pattern":"Foo"}}`

	for i, wantDeny := range []bool{true, true, false} {
		out := runHookWith(t, r.runPreToolHook, search)
		denied := strings.Contains(out, `"permissionDecision":"deny"`)
		if denied != wantDeny {
			t.Fatalf("search %d: denied=%v, want %v (output %q)", i+1, denied, wantDeny, out)
		}
		if denied {
			var got struct {
				HookSpecificOutput struct {
					HookEventName            string `json:"hookEventName"`
					PermissionDecisionReason string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil || got.HookSpecificOutput.HookEventName != "PreToolUse" ||
				!strings.Contains(got.HookSpecificOutput.PermissionDecisionReason, "select:mcp__enola__") {
				t.Errorf("search %d: refusal should name the tools to load: %q (%v)", i+1, out, err)
			}
		}
	}

	// A fresh session that uses enola before searching is never refused.
	runHookWith(t, r.runPostToolHook, `{"session_id":"s2","tool_name":"mcp__enola__impact_analysis"}`)
	if out := runHookWith(t, r.runPreToolHook, `{"session_id":"s2","tool_name":"Glob","tool_input":{}}`); out != "" {
		t.Errorf("a session that used enola should not be gated: %q", out)
	}
	// Something that is not a search is never refused.
	if out := runHookWith(t, r.runPreToolHook, `{"session_id":"s3","tool_name":"Bash","tool_input":{"command":"go test ./..."}}`); out != "" {
		t.Errorf("a build command is not a search: %q", out)
	}
}

func TestSessionStartNote(t *testing.T) {
	for _, c := range []struct {
		state     mcpState
		want, not []string
	}{
		{mcpOn, []string{"ToolSearch", "enola is connected"}, []string{"enola impact"}},
		{mcpOff, []string{"MCP server is off", "enola impact --list", "enola flows --show", ".enola/insights.json"}, []string{"enola is connected", "select:mcp__enola__"}},
		{mcpUnknown, []string{"select:mcp__enola__", "If enola's tools are not available", "enola impact --list"}, nil},
	} {
		out := runHookWith(t, func() { writeSessionStartNote(c.state, "") }, "")
		var got struct {
			HookSpecificOutput struct {
				HookEventName     string `json:"hookEventName"`
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || got.HookSpecificOutput.HookEventName != "SessionStart" {
			t.Fatalf("state %d: session start note = %q (%v)", c.state, out, err)
		}
		note := got.HookSpecificOutput.AdditionalContext
		for _, w := range c.want {
			if !strings.Contains(note, w) {
				t.Errorf("state %d: note lacks %q: %s", c.state, w, note)
			}
		}
		for _, w := range c.not {
			if strings.Contains(note, w) {
				t.Errorf("state %d: note should not say %q: %s", c.state, w, note)
			}
		}
	}
}

// Without the MCP server a session uses enola through the CLI, and that ends the
// refusals as a tool call does. Setting enola up is not using it.
func TestPreToolGateCountsCLIUse(t *testing.T) {
	testpath.SetTempDir(t, t.TempDir())
	testpath.SetHome(t, t.TempDir())
	r := &Runner{}
	grep := func(s string) string {
		return runHookWith(t, r.runPreToolHook, `{"session_id":"`+s+`","tool_name":"Grep","tool_input":{"pattern":"Foo"}}`)
	}
	bash := func(s, cmd string) string {
		b, _ := json.Marshal(map[string]any{"session_id": s, "tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
		return runHookWith(t, r.runPreToolHook, string(b))
	}
	for i, cmd := range []string{
		"enola impact --list 'kind:symbol Foo' .",
		"cd repo && ENOLA_X=1 enola flows --through Foo",
		`jq -r '.[] | select(.source=="cycles") | .title' .enola/insights.json`,
		"/usr/local/bin/enola --explain --summary",
	} {
		s := fmt.Sprintf("cli%d", i)
		if out := bash(s, cmd); out != "" {
			t.Errorf("%q: running enola is never refused: %q", cmd, out)
		}
		if out := grep(s); out != "" {
			t.Errorf("%q should count as using enola, but the next search was refused: %q", cmd, out)
		}
	}
	for i, cmd := range []string{"enola install --hooks", "enola doctor", "echo enola"} {
		s := fmt.Sprintf("setup%d", i)
		bash(s, cmd)
		if out := grep(s); !strings.Contains(out, `"deny"`) {
			t.Errorf("%q is not a question to enola, yet the next search went through", cmd)
		}
	}
}

func TestGateReasonByMCPState(t *testing.T) {
	off := gateReason(1, mcpOff)
	if strings.Contains(off, "select:mcp__enola__") || !strings.Contains(off, "enola impact --list") {
		t.Errorf("with the server off the refusal must name the CLI, not tools to load: %s", off)
	}
	if on := gateReason(1, mcpOn); !strings.Contains(on, "select:mcp__enola__") || strings.Contains(on, "enola impact") {
		t.Errorf("with the server on the refusal names the tools: %s", on)
	}
	if u := gateReason(0, mcpUnknown); !strings.Contains(u, "select:mcp__enola__") || !strings.Contains(u, "enola impact --list") {
		t.Errorf("unknown names both: %s", u)
	}
}
