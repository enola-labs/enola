package main

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// `enola mcp <repo>` is the same server as `enola <repo>`: it answers the handshake
// and its tools answer for the repository it was given.
func TestMCPSubcommand_Serves(t *testing.T) {
	bin := enolaBinary(t)
	home := t.TempDir()
	repoA := writeGovernedRepo(t, filepath.Join(t.TempDir(), "repo-a"), "repo-a-guards-alpha")
	generateSnapshotCLI(t, bin, home, t.TempDir(), repoA)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.Command(bin, "mcp", "--no-dashboard", repoA)
	cmd.Dir = t.TempDir()
	cmd.Env = sandboxEnv(home)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "enola-mcp-test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("client Connect: %v\nserver stderr:\n%s", err, stderr.String())
	}
	defer func() { _ = cs.Close() }()

	out := callTool(t, cs, "constraints_for", map[string]any{"target": "pkg/a/a.go"})
	if !strings.Contains(out, "repo-a-guards-alpha") {
		t.Errorf("enola mcp must serve the repository it was given; got:\n%s\nserver stderr:\n%s", out, stderr.String())
	}
}

// A bare `enola`, no arguments at all, started the way every MCP client starts it,
// with pipes and no terminal, still serves. The welcome screen is for a terminal only.
func TestBareEnola_OverPipes_Serves(t *testing.T) {
	bin := enolaBinary(t)
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.Command(bin)
	cmd.Dir = t.TempDir()
	cmd.Env = sandboxEnv(home)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "enola-bare-test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("a bare enola over pipes must answer the MCP handshake: %v\nserver stderr:\n%s", err, stderr.String())
	}
	defer func() { _ = cs.Close() }()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools.Tools) == 0 {
		t.Fatal("a bare enola over pipes served no tools")
	}
}

func TestCheckMCPArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{nil, true},
		{[]string{"/some/repo"}, true},
		{[]string{"--no-dashboard", "cluster.yaml"}, true},
		{[]string{"--generate"}, false},
		{[]string{"/some/repo", "--explain"}, false},
	} {
		err := checkMCPArgs("enola", tc.args)
		if (err == nil) != tc.ok {
			t.Errorf("checkMCPArgs(%q) = %v, want ok=%v", tc.args, err, tc.ok)
		}
	}
}
