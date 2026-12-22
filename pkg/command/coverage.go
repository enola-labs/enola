package command

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/enola-labs/enola/internal/clientspec"
	"github.com/enola-labs/enola/pkg/coverage"
)

// runCoverage is `enola coverage`: which cross-repo edges enola resolved, and which it
// did not.
//
// It exists because the report was previously reachable only through an MCP tool call —
// so an agent could ask, and the person deciding whether to trust enola's cross-repo
// linking could not. Cross-repo resolution is the claim hardest to verify from outside,
// and the only convincing way to settle it is to let someone run it against code they
// already know.
//
// A report, not a gate: it exits 0 whenever it ran. `enola check` owns the meaning of a
// non-zero exit — "your change did something" — and blurring that here would cost more
// than a threshold flag is worth.
func (r *Runner) Coverage(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("coverage", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		service    = fs.String("repo", "", "report on one service instead of all of them")
		unresolved = fs.Bool("unresolved", false, "list only services with unresolved outbound call sites, and name each call site")
		asJSON     = fs.Bool("json", false, "emit the report as JSON")
	)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr,
			"Usage: "+r.name()+" coverage [flags] [repo_path|config_path]\n\n"+
				"Report which cross-repo edges enola resolved and which it could not, per service.\n"+
				"Tells a genuinely isolated service apart from one whose outbound edges enola simply\n"+
				"failed to follow — a distinction the graph alone cannot express.\n\n"+
				"Needs two or more repositories in one graph; point it at a config with `repos:`.\n\n"+
				"Flags:\n")
		fs.PrintDefaults()
		r.writeHelpFooter(fs.Output(), args, "coverage")
	}
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}

	var arg string
	if rest := fs.Args(); len(rest) > 0 {
		arg = rest[0]
	}
	tgt := r.resolveTarget(arg)
	fmt.Fprintf(os.Stderr, r.name()+" coverage: %s\n", tgt.configNote)

	// Read-only, like `check` and `--explain`: reporting on a graph must not rewrite it.
	tgt.engine.SetPersistCache(false)
	if err := snapshotting(ctx, "Snapshotting", tgt.repoPaths, func(ctx context.Context) error {
		for i, repoPath := range tgt.repoPaths {
			if _, err := tgt.engine.GenerateSnapshot(ctx, repoPath, i > 0); err != nil {
				return fmt.Errorf("snapshot generation failed for %s: %w", repoPath, err)
			}
		}
		return nil
	}); err != nil {
		r.coverageFatal("%v", err)
	}

	report := coverage.Build(tgt.engine.Store(), *service)
	if *service != "" && len(report) == 0 {
		r.coverageFatal("no service named %q in this graph", *service)
	}
	full := report
	if *unresolved {
		report = onlyUnresolved(report)
		report.AttachUnresolvedSites(tgt.engine.Store())
	}

	if *asJSON {
		out, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			r.coverageFatal("failed to encode report: %v", err)
		}
		fmt.Println(string(out))
		return
	}
	if *unresolved {
		fmt.Print(unresolvedText(full, report))
	} else {
		fmt.Print(report.RenderText())
	}
	// What each declared in-house client found. Shown with the full report only: a view
	// narrowed to one service or to its misses is asking about that, not about config.
	if *service == "" && !*unresolved {
		fmt.Print(coverage.RenderClientsText(coverage.BuildClients(tgt.engine.Store())))
		if notice := clientspec.UnsupportedNotice(tgt.engine.Config().Clients); notice != "" {
			fmt.Print("\n" + notice)
		}
	}
}

func (r *Runner) coverageFatal(format string, args ...any) { r.cmdFatal("coverage", format, args...) }

// onlyUnresolved narrows the report to services with unresolved call sites — the
// failure-hunting view, for someone working through blind spots rather than surveying.
//
// A narrowed report from services that exist is empty, not nil, so --json prints []
// there and null only for a graph with no services at all.
func onlyUnresolved(r coverage.Report) coverage.Report {
	if len(r) == 0 {
		return r
	}
	out := coverage.Report{}
	for _, s := range r {
		if s.UnresolvedTotal > 0 {
			out = append(out, s)
		}
	}
	return out
}

// unresolvedText is the --unresolved view. RenderText reads an empty report as a graph
// with no services and tells the reader to index a cluster, which is wrong when the
// narrowing emptied it: the services are there and none has an unresolved call. So
// emptiness is decided on the full report, and a narrowed one that came out empty
// says plainly that every call resolved.
func unresolvedText(full, narrowed coverage.Report) string {
	if len(full) == 0 || len(narrowed) > 0 {
		return narrowed.RenderText() + narrowed.RenderUnresolvedSites()
	}
	detected, resolved, outside := 0, 0, 0
	for _, s := range full {
		detected += s.Detected()
		resolved += s.Resolved()
		outside += s.OutsideTotal
	}
	scope := fmt.Sprintf("across %d services", len(full))
	if len(full) == 1 {
		scope = "of " + full[0].Service
	}
	switch {
	case detected == 0:
		return fmt.Sprintf("No outbound call sites detected %s, so none is unresolved.\n", scope)
	case outside > 0:
		// A call naming a service the snapshot does not hold is not unresolved, and
		// it did not resolve either: say so rather than call every call resolved.
		return fmt.Sprintf("No unresolved outbound call sites %s. %d call site(s) name a service that is not loaded; "+
			"`enola coverage` lists them.\n", scope, outside)
	case resolved < detected:
		// External and declared calls are expected, not open, and not resolved either.
		return fmt.Sprintf("No unresolved outbound call sites %s: %d resolved to a loaded service, %d external or declared.\n",
			scope, resolved, detected-resolved)
	}
	return fmt.Sprintf("Every detected outbound call site %s resolved to a loaded service (%d call site(s)).\n", scope, detected)
}
