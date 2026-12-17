package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/impact"
	"github.com/enola-labs/enola/internal/locate"
	"github.com/enola-labs/enola/internal/testselect"
)

type selectTestsArgs struct {
	Diff     string   `json:"diff,omitempty"`
	Base     string   `json:"base,omitempty" jsonschema:"git ref"`
	Baseline bool     `json:"baseline,omitempty"`
	Symbols  []string `json:"symbols,omitempty"`
	Output   string   `json:"output_mode,omitempty" jsonschema:"summary|compact|full"`
}

// registerSelectTestsTool registers select_tests: which tests a change has to run. The
// default change is the session's own, since the pinned baseline: an agent pins one as
// it starts.
func (s *Server) registerSelectTestsTool() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "select_tests",
		Description: "Go tests a change must run, as go test commands, and why. Change: since pinned baseline (default), base, diff or symbols.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args selectTestsArgs) (*mcp.CallToolResult, any, error) {
		given := 0
		for _, set := range []bool{args.Diff != "", args.Base != "", args.Baseline, len(args.Symbols) > 0} {
			if set {
				given++
			}
		}
		if given > 1 {
			return errorResult("give one of diff, base, baseline or symbols"), nil, nil
		}
		store := s.eng.Store()
		if store.Count() == 0 {
			return errorResult("No facts available. Run generate_snapshot first."), nil, nil
		}
		members := s.graphMembers()
		if len(members) != 1 {
			return errorResult(fmt.Sprintf("select_tests works on one repository; %d are loaded", len(members))), nil, nil
		}
		repo := members[0]
		extract := s.eng.ExtractFiles
		if s.roots != nil {
			if err := s.roots.Confine(repo); err != nil {
				return errorResult(err.Error()), nil, nil
			}
			// The tree of the files as they were is enola's own, in the temp directory.
			extract = s.eng.ExtractScratchFiles
		}
		label, err := engine.RepoLabel(repo)
		if err != nil {
			return errorResult(err.Error()), nil, nil
		}

		// The server's config is for the directory it started in; test_selection names
		// paths of one repository, so it comes from the selected one's own config.
		ts, err := config.RepoTestSelection(repo)
		if err != nil {
			return errorResult(err.Error()), nil, nil
		}
		var notes []string
		r := testselect.Request{
			RepoPath:  repo,
			RepoLabel: label,
			Extract:   extract,
			Dispatch:  impact.InterfaceDispatch(store, store.Graph()),
			Ignore:    ts.Ignore,
		}
		for _, rd := range ts.Reads {
			r.Reads = append(r.Reads, testselect.Reads(rd))
		}
		switch {
		case args.Diff != "":
			r.Diff = args.Diff
		case len(args.Symbols) > 0:
			ix := locate.NewIndex(store.FactsRef())
			for _, n := range ix.Names(args.Symbols) {
				if len(n.Symbols) == 0 {
					notes = append(notes, "no symbol is named "+n.Name)
				}
				for _, sym := range n.Symbols {
					r.Symbols = append(r.Symbols, sym.Symbol)
				}
			}
		case args.Base != "":
			mb, ref, err := testselect.MergeBase(repo, args.Base)
			if err != nil {
				return errorResult(err.Error()), nil, nil
			}
			notes = append(notes, "the change since "+shortSHA(mb)+", where this branch left "+ref)
			if r.Diff, err = testselect.ChangeSince(repo, mb); err != nil {
				return errorResult(err.Error()), nil, nil
			}
		default:
			commit, note, err := testselect.BaselineCommit(s.resolveBaselineDir(members, "pinned"))
			if err != nil {
				return errorResult(err.Error()), nil, nil
			}
			notes = append(notes, "the change since "+shortSHA(commit)+", where the pinned baseline was taken")
			if note != "" {
				notes = append(notes, note)
			}
			if r.Diff, err = testselect.ChangeSince(repo, commit); err != nil {
				return errorResult(err.Error()), nil, nil
			}
		}
		sel, more, err := testselect.Run(ctx, store, r)
		notes = append(notes, more...)
		if err != nil {
			return errorResult(err.Error()), nil, nil
		}
		// Named symbols that resolved to none are a lookup that found nothing, not
		// an empty change; their notes say which.
		if len(args.Symbols) > 0 {
			sel.Empty = false
		}
		switch args.Output {
		case "full":
			return jsonResult(struct {
				testselect.Selection
				Notes []string `json:"notes,omitempty"`
			}{sel, notes})
		case "compact":
			return textResult(renderSelectTests(sel, notes, true)), nil, nil
		}
		return textResult(renderSelectTests(sel, notes, false)), nil, nil
	})
}

// renderSelectTests is the selection as an agent acts on it: the commands first, then
// why each package runs, then what widened it. compact adds each package's nearest
// test files and the path to the change.
func renderSelectTests(sel testselect.Selection, notes []string, compact bool) string {
	var b strings.Builder
	switch {
	case sel.Full && sel.NoCommand != "":
		b.WriteString("Run the whole suite. There is no command for it: " + sel.NoCommand + ".\n")
	case sel.Full:
		b.WriteString("Run the whole suite: " + strings.Join(testselect.Commands(sel), "; ") + "\n")
	case sel.Empty:
		b.WriteString("Nothing changed, so no test has to run.\n")
	case len(sel.Packages) == 0:
		b.WriteString("No test reaches this change.\n")
	default:
		fmt.Fprintf(&b, "%d test package(s).\n\n", len(sel.Packages))
		for _, c := range testselect.Commands(sel) {
			fmt.Fprintf(&b, "    %s\n", c)
		}
		b.WriteString("\n")
		for _, p := range sel.Packages {
			why := p.Reason
			if !p.Whole {
				why = fmt.Sprintf("%d test file(s) reach the change", len(p.Tests))
			}
			fmt.Fprintf(&b, "- %s: %s\n", p.Dir, why)
			if !compact {
				continue
			}
			for i, t := range p.Tests {
				if i == 3 {
					fmt.Fprintf(&b, "  - and %d more\n", len(p.Tests)-3)
					break
				}
				fmt.Fprintf(&b, "  - %s: %s\n", t.File, strings.Join(t.Why, " <- "))
			}
		}
	}
	if lines := testselect.CoverageText(sel.Coverage, compact, 10); len(lines) > 0 {
		b.WriteString("\nHow near the change is tested:\n")
		for _, l := range lines {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	if len(sel.Widened) > 0 {
		b.WriteString("\nWidened:\n")
		for _, w := range sel.Widened {
			fmt.Fprintf(&b, "- %s: %s\n", w.Scope, w.Reason)
		}
	}
	if sel.Truncated {
		b.WriteString("\nThe walk stopped at max_nodes: tests beyond it are missing.\n")
	}
	for _, n := range notes {
		fmt.Fprintf(&b, "\nNote: %s\n", n)
	}
	return b.String()
}
