package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func servedSnapshot(t *testing.T, age time.Duration) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Repo = writeRestorable(t, "snapshot", time.Now().Add(-age))
	eng, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RestoreFromDir(cfg.Repo, nil, "r"); err != nil {
		t.Fatal(err)
	}
	roots, err := NewRoots([]string{cfg.Repo})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServed(eng, cfg, ServeConfig{Roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func callFreshness(t *testing.T, s *Server, tool string, result *mcp.CallToolResult, handlerErr error) {
	t.Helper()
	handler := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return result, handlerErr
	}
	req := &mcp.ServerRequest[*mcp.CallToolParamsRaw]{Params: &mcp.CallToolParamsRaw{Name: tool}}
	got, err := s.freshnessMiddleware(handler)(t.Context(), "tools/call", req)
	if got != result || err != handlerErr {
		t.Fatalf("middleware replaced the handler result or error: got (%v, %v), want (%v, %v)", got, err, result, handlerErr)
	}
}

func TestFreshnessMiddleware_ServedJSON(t *testing.T) {
	s := servedSnapshot(t, 48*time.Hour)
	result, _, err := jsonResult(map[string]any{"facts": []string{"m"}, "total": 1})
	if err != nil {
		t.Fatal(err)
	}
	want := text(result)
	callFreshness(t, s, "query_facts", result, nil)
	checkFreshnessJSON(t, result, want)
	if banner, _ := result.Meta["enola/freshness"].(string); !strings.Contains(banner, "Snapshot may be stale") {
		t.Fatalf("missing stale warning in result metadata: %v", result.Meta)
	}
}

func checkFreshnessJSON(t *testing.T, result *mcp.CallToolResult, want string) {
	t.Helper()
	if len(result.Content) != 1 {
		t.Fatalf("want one JSON block, got %d: %q", len(result.Content), text(result))
	}
	if got := text(result); got != want || !json.Valid([]byte(got)) {
		t.Fatalf("want unchanged JSON %q, got %q", want, got)
	}
}

func TestFreshnessMiddleware_NoticesAndMetadata(t *testing.T) {
	s := servedSnapshot(t, 48*time.Hour)
	s.AddNotice("First notice")
	s.AddNotice("Second notice")
	banner := s.freshnessBanner()
	const payload = " \n\t[ {\"name\": \"m\"} ]\r\n"
	for _, want := range []string{"⚠️ First notice\nSecond notice\n" + banner, banner} {
		result := textResult(payload)
		result.Meta = mcp.Meta{"other/key": "keep"}
		callFreshness(t, s, "query_facts", result, nil)
		checkFreshnessJSON(t, result, payload)
		if result.Meta["other/key"] != "keep" || result.Meta["enola/freshness"] != want {
			t.Fatalf("want existing metadata and warning %q, got %v", want, result.Meta)
		}
	}
}

func TestFreshnessMiddleware_FreshSnapshot(t *testing.T) {
	s := servedSnapshot(t, 0)
	s.AddNotice("One notice")
	result := textResult("{}")
	callFreshness(t, s, "query_facts", result, nil)
	checkFreshnessJSON(t, result, "{}")
	if got := result.Meta["enola/freshness"]; got != "⚠️ One notice" {
		t.Fatalf("unexpected notice: %v", got)
	}

	result = textResult("{}")
	callFreshness(t, s, "query_facts", result, nil)
	checkFreshnessJSON(t, result, "{}")
	if result.Meta != nil {
		t.Fatalf("fresh response gained metadata: %v", result.Meta)
	}
}

func TestFreshnessMiddleware_PrependsWarning(t *testing.T) {
	s := servedSnapshot(t, 48*time.Hour)
	stdio := &Server{eng: s.eng}
	for _, tc := range []struct {
		name   string
		server *Server
		blocks []string
	}{
		{"human", s, []string{"Found one module"}},
		{"embedded", s, []string{"Filters applied: kind=module\n\n[]"}},
		{"truncated", s, []string{`{"facts":[`}},
		{"trailing text", s, []string{"[] ... truncated"}},
		{"string", s, []string{`"hello"`}},
		{"number", s, []string{"42"}},
		{"boolean", s, []string{"true"}},
		{"null", s, []string{"null"}},
		{"multiple blocks", s, []string{"{}", "[]"}},
		{"stdio", stdio, []string{`{"facts":[]}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := &mcp.CallToolResult{}
			for _, block := range tc.blocks {
				result.Content = append(result.Content, &mcp.TextContent{Text: block})
			}
			tc.server.AddNotice("Notice")
			callFreshness(t, tc.server, "query_facts", result, nil)
			want := append([]string{"⚠️ Notice\n" + tc.server.freshnessBanner() + "\n\n"}, tc.blocks...)
			if result.Meta != nil || len(result.Content) != len(want) {
				t.Fatalf("want prepended warning and no metadata, got %+v", result)
			}
			for i, block := range want {
				if got, ok := result.Content[i].(*mcp.TextContent); !ok || got.Text != block {
					t.Errorf("block %d: got %v, want %q", i, result.Content[i], block)
				}
			}
		})
	}
}

func TestFreshnessMiddleware_SkipsErrorsAndSuppressedTools(t *testing.T) {
	s := servedSnapshot(t, 48*time.Hour)
	for _, tc := range []struct {
		name, tool string
		isError    bool
		err        error
	}{
		{"tool error", "query_facts", true, nil},
		{"handler error", "query_facts", false, context.Canceled},
		{"generate_snapshot", "generate_snapshot", false, nil},
		{"set_baseline", "set_baseline", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.AddNotice("Pending")
			result := textResult("{}")
			result.IsError = tc.isError
			callFreshness(t, s, tc.tool, result, tc.err)
			checkFreshnessJSON(t, result, "{}")
			if result.Meta != nil || result.IsError != tc.isError {
				t.Fatalf("unexpected result: %+v", result)
			}
			if got := s.takeNotices(); got != "Pending" {
				t.Fatalf("want notice still queued, got %q", got)
			}
		})
	}
}

func TestFreshnessMiddleware_QueryFactsOverTheWire(t *testing.T) {
	s := servedSnapshot(t, 48*time.Hour)
	ctx := t.Context()
	serverT, clientT := mcp.NewInMemoryTransports()
	if _, err := s.mcp.Connect(ctx, serverT, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "enola-test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	// A positive limit requests the JSON object, without the legacy filters prefix.
	result, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "query_facts",
		Arguments: map[string]any{"kind": "module", "output_mode": "full", "limit": 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("want one successful query_facts block, got %d: %q", len(result.Content), text(result))
	}
	var response queryResponse
	if err := json.Unmarshal([]byte(text(result)), &response); err != nil {
		t.Fatal(err)
	}
	if response.Total != 1 || response.Limit != 10 {
		t.Fatalf("unexpected query_facts response: %s", text(result))
	}
	if got := result.Meta["enola/freshness"]; got != s.freshnessBanner() {
		t.Fatalf("missing stale warning over MCP: %v", result.Meta)
	}
}
