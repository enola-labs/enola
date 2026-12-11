package server

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type recoverArgs struct {
	Fail bool `json:"fail"`
}

func TestRecoverMiddleware_APanickingToolFailsAndTheSessionGoesOn(t *testing.T) {
	ctx := context.Background()
	srv := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "fragile"}, func(ctx context.Context, req *mcp.CallToolRequest, args recoverArgs) (*mcp.CallToolResult, any, error) {
		if args.Fail {
			panic("boom")
		}
		return textResult("fine"), nil, nil
	})
	srv.AddReceivingMiddleware(recoverMiddleware)
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "fragile", Arguments: map[string]any{"fail": true}})
	if err != nil {
		t.Fatalf("a panicking tool must answer as a failed call, got a protocol error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "internal error in fragile and did not answer: boom") {
		t.Fatalf("want an error result naming the tool, got %+v", res)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "fragile", Arguments: map[string]any{"fail": false}})
	if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "fine" {
		t.Fatalf("the session must go on after a panic: %+v, %v", res, err)
	}
}
