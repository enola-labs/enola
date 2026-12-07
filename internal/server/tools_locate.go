package server

import (
	"context"
	"fmt"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/locate"
)

type locateArgs struct {
	Locations []string       `json:"locations,omitempty" jsonschema:"file:line or file:a-b"`
	Diff      string         `json:"diff,omitempty" jsonschema:"unified diff"`
	Side      string         `json:"side,omitempty" jsonschema:"snapshot side: new (default) or old"`
	Stamps    []locate.Stamp `json:"stamps,omitempty"`
	Names     []string       `json:"names,omitempty"`
}

// stampResult is a check without the stamp, which the caller sent and a session would pay for
// again on each later turn. I is the stamp's position in the call.
type stampResult struct {
	I          int             `json:"i"`
	Status     string          `json:"status"`
	Symbol     *locate.Symbol  `json:"symbol,omitempty"`
	Cited      string          `json:"cited,omitempty"`
	Change     string          `json:"change,omitempty"`
	Candidates []locate.Symbol `json:"candidates,omitempty"`
}

// maxLocateInputs caps the locations and the stamps one call may carry.
const maxLocateInputs = 500

// registerLocateTool registers locate, the conversion between places in source and fact
// ids. It is the call an integration makes to key what it remembers about code on
// something that survives the code moving.
func (s *Server) registerLocateTool() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "locate",
		Description: "file:line, diff or names to symbols: id, body_hash, cited_hash. Stamps: current|rewritten|moved|present|gone|ambiguous; cited intact/changed.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args locateArgs) (*mcp.CallToolResult, any, error) {
		if len(args.Locations) == 0 && args.Diff == "" && len(args.Stamps) == 0 && len(args.Names) == 0 {
			return errorResult("locate needs locations, a diff, stamps or names"), nil, nil
		}
		if len(args.Locations) > maxLocateInputs || len(args.Stamps) > maxLocateInputs || len(args.Names) > maxLocateInputs {
			return errorResult(fmt.Sprintf("at most %d locations, %d stamps and %d names per call", maxLocateInputs, maxLocateInputs, maxLocateInputs)), nil, nil
		}
		store := s.eng.Store()
		if store.Count() == 0 {
			return errorResult("No facts available. Run generate_snapshot first."), nil, nil
		}
		// FactsRef: NewIndex copies the few fields it keeps and neither retains nor
		// mutates the slice.
		ix := locate.NewIndex(store.FactsRef())
		ix.SetSource(func(repo, file string) ([]byte, bool) {
			content, err := os.ReadFile(s.eng.ResolveFactFile(&facts.Fact{Repo: repo, File: file}))
			return content, err == nil
		})

		var out struct {
			Locations []locate.LocationResult `json:"locations,omitempty"`
			Diff      *locate.DiffResult      `json:"diff,omitempty"`
			Stamps    []stampResult           `json:"stamps,omitempty"`
			Names     []locate.NameResult     `json:"names,omitempty"`
		}
		if len(args.Locations) > 0 {
			out.Locations = ix.Locations(args.Locations)
		}
		if args.Diff != "" {
			d, err := ix.Diff(args.Diff, args.Side)
			if err != nil {
				return errorResult(err.Error()), nil, nil
			}
			out.Diff = &d
		}
		if len(args.Stamps) > 0 {
			for i, c := range ix.Check(args.Stamps) {
				out.Stamps = append(out.Stamps, stampResult{I: i, Status: c.Status, Symbol: c.Symbol, Cited: c.Cited, Change: c.Change, Candidates: c.Candidates})
			}
		}
		if len(args.Names) > 0 {
			out.Names = ix.Names(args.Names)
		}
		return jsonResult(out)
	})
}
