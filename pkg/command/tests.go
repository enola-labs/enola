package command

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/impact"
	"github.com/enola-labs/enola/internal/testselect"
	"github.com/enola-labs/enola/pkg/check"
)

// Tests is `enola tests`: which tests a change has to run, from the graph.
func (r *Runner) Tests(ctx context.Context, args []string) {
	r.exit(r.runTests(ctx, args, os.Stdin, os.Stdout, os.Stderr))
}

func (r *Runner) runTests(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usageError := check.StatusUsageError.ExitCode()
	say := func(format string, args ...any) {
		_, _ = fmt.Fprintf(stderr, r.name()+" tests: "+format+"\n", args...)
	}
	fs := flag.NewFlagSet("tests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		diffPath = fs.String("diff", "", "a unified diff of the working tree's change, or - for stdin")
		baseRef  = fs.String("base", "", "the change since the current branch left this git ref (their merge-base), uncommitted work included")
		baseline = fs.Bool("baseline", false, "the change since the commit the pinned baseline was taken at, uncommitted work included")
		maxNodes = fs.Int("max-nodes", 0, "stop the walk after this many nodes and say so (0: no limit)")
		asJSON   = fs.Bool("json", false, "emit the selection as JSON")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr,
			"Usage: "+r.name()+" tests [--base <ref> | --baseline | --diff <file>] [flags] [repo_path]\n\n"+
				"Which tests a change has to run, ending with the go test commands. Every test\n"+
				"function whose references reach a changed symbol is selected, at any distance\n"+
				"and through interfaces, when its test binary links the change, and so is every\n"+
				"test of a package the change is in. What the graph cannot place widens the\n"+
				"selection and says why: lines outside any declaration widen to the packages\n"+
				"linking the file's package, and a changed file no rule recognises to the whole\n"+
				"suite. Only Go tests are selected for now.\n\n"+
				"The change is the working tree against its \"before\": with no flag, where the\n"+
				"current branch left the default branch (origin's HEAD, else main or master);\n"+
				"--base REF names another; --baseline the commit the pinned baseline was taken\n"+
				"at; --diff a unified diff that produced the working tree. Uncommitted and\n"+
				"untracked files count. The graph is of the working tree, and the files as they\n"+
				"were are rebuilt by applying the change in reverse, which names deleted and\n"+
				"renamed symbols.\n\n"+
				"Exit codes:\n"+
				"  0  the selection ran\n"+
				"  2  the command could not run\n\nFlags:\n")
		fs.PrintDefaults()
		r.writeHelpFooter(fs.Output(), args, "tests")
	}
	if err := fs.Parse(flagsFirst(fs, args)); err != nil {
		return usageError
	}
	given := 0
	for _, set := range []bool{*diffPath != "", *baseRef != "", *baseline} {
		if set {
			given++
		}
	}
	if given > 1 {
		say("--diff, --base and --baseline name the change three ways: give one")
		return usageError
	}
	if *maxNodes < 0 {
		say("--max-nodes %d is negative", *maxNodes)
		return usageError
	}
	rest := fs.Args()
	if len(rest) > 1 {
		say("expected at most one repository, got %d arguments", len(rest))
		return usageError
	}
	repoArg := ""
	if len(rest) == 1 {
		repoArg = rest[0]
	}
	tgt, _, ok := r.readOnlyTarget("", repoArg, say)
	if !ok {
		return usageError
	}
	if len(tgt.repoPaths) != 1 {
		say("selects tests in one repository at a time; %d were given", len(tgt.repoPaths))
		return usageError
	}
	say("%s", tgt.configNote)

	var diff []byte
	var err error
	switch {
	case *diffPath == "-":
		diff, err = io.ReadAll(stdin)
	case *diffPath != "":
		diff, err = os.ReadFile(*diffPath)
	case *baseline:
		var commit, note string
		if commit, note, err = testselect.BaselineCommit(engine.ResolveBaselineDir(tgt.engine.GraphDir(tgt.repoPaths), "pinned")); err == nil {
			say("the change since %s, where the pinned baseline was taken", short(commit))
			if note != "" {
				say("%s", note)
			}
			var text string
			text, err = testselect.ChangeSince(tgt.repoPaths[0], commit)
			diff = []byte(text)
		}
	default:
		var mb, ref string
		if mb, ref, err = testselect.MergeBase(tgt.repoPaths[0], *baseRef); err == nil {
			say("the change since %s, where this branch left %s", short(mb), ref)
			var text string
			text, err = testselect.ChangeSince(tgt.repoPaths[0], mb)
			diff = []byte(text)
		}
	}
	if err != nil {
		say("%v", err)
		return usageError
	}
	if err := r.loadGraph(ctx, tgt, "", say); err != nil {
		say("%v", err)
		return usageError
	}
	store := tgt.engine.Store()
	repoPath := tgt.repoPaths[0]

	label, err := engine.RepoLabel(repoPath)
	if err != nil {
		say("%v", err)
		return usageError
	}
	// test_selection names paths of one repository: it comes from that repository's own
	// mcp-arch.yaml, or from a config file named as the argument, never from the one in
	// the directory the command ran in.
	ts := tgt.engine.Config().TestSelection
	if repoArg == "" || isDirectory(repoArg) {
		if ts, err = config.RepoTestSelection(repoPath); err != nil {
			say("%v", err)
			return usageError
		}
	}
	var reads []testselect.Reads
	for _, r := range ts.Reads {
		reads = append(reads, testselect.Reads(r))
	}
	sel, notes, err := testselect.Run(ctx, store, testselect.Request{
		RepoPath:  repoPath,
		RepoLabel: label,
		Diff:      string(diff),
		Extract:   tgt.engine.ExtractFiles,
		Dispatch:  impact.InterfaceDispatch(store, store.Graph()),
		Ignore:    ts.Ignore,
		Reads:     reads,
		MaxNodes:  *maxNodes,
	})
	for _, n := range notes {
		say("%s", n)
	}
	if err != nil {
		say("%v", err)
		return usageError
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(sel); err != nil {
			say("encoding the selection: %v", err)
			return usageError
		}
		return 0
	}
	_, _ = io.WriteString(stdout, renderSelection(sel))
	return 0
}

func renderSelection(sel testselect.Selection) string {
	var b strings.Builder
	switch {
	case sel.Full && sel.NoCommand != "":
		b.WriteString("Run the whole suite. There is no command for it: " + sel.NoCommand + ".\n")
	case sel.Full:
		b.WriteString("Run the whole suite.\n\n")
		for _, c := range testselect.Commands(sel) {
			fmt.Fprintf(&b, "  %s\n", c)
		}
	case sel.Empty:
		b.WriteString("Nothing changed, so no test has to run.\n")
	case len(sel.Packages) == 0:
		b.WriteString("No test reaches this change.\n")
	default:
		fmt.Fprintf(&b, "Run %d test package(s), nearest first:\n\n", len(sel.Packages))
		for _, p := range sel.Packages {
			if p.Whole {
				fmt.Fprintf(&b, "  %s, all tests: %s\n", p.Dir, p.Reason)
			} else {
				fmt.Fprintf(&b, "  %s\n", p.Dir)
			}
			// The nearest files, with why; --json has every one.
			const files, funcs = 5, 5
			for i, t := range p.Tests {
				if i == files {
					fmt.Fprintf(&b, "    and %d more test files\n", len(p.Tests)-files)
					break
				}
				only := ""
				if len(t.Funcs) > 0 && !p.Whole {
					names := t.Funcs
					more := ""
					if len(names) > funcs {
						names, more = names[:funcs], fmt.Sprintf(" and %d more", len(t.Funcs)-funcs)
					}
					only = " (" + strings.Join(names, ", ") + more + ")"
				}
				fmt.Fprintf(&b, "    %s%s\n", t.File, only)
				if why := whyLine(t); why != "" {
					fmt.Fprintf(&b, "      %s\n", why)
				}
			}
		}
		b.WriteString("\nCommands:\n\n")
		for _, c := range testselect.Commands(sel) {
			fmt.Fprintf(&b, "  %s\n", c)
		}
	}
	if lines := testselect.CoverageText(sel.Coverage, true, 15); len(lines) > 0 {
		b.WriteString("\nHow near the change is tested:\n")
		for _, l := range lines {
			fmt.Fprintf(&b, "  %s\n", l)
		}
	}
	if len(sel.Widened) > 0 {
		b.WriteString("\nWidened:\n")
		for _, w := range sel.Widened {
			fmt.Fprintf(&b, "  %s: %s\n", w.Scope, w.Reason)
		}
	}
	if sel.Truncated {
		b.WriteString("\nThe walk stopped at --max-nodes: tests beyond it are missing.\n")
	}
	return b.String()
}

// whyLine says how a test reaches the change: the changed symbol at the end of its
// path and how far it is.
func whyLine(t testselect.Test) string {
	if len(t.Why) == 0 {
		return ""
	}
	last := t.Why[len(t.Why)-1]
	if len(t.Why) == 1 {
		return last
	}
	via := ""
	if t.ThroughInterface {
		via = ", through an interface"
	}
	if t.Depth <= 1 {
		return "calls " + last + via
	}
	return fmt.Sprintf("reaches %s in %d steps%s", last, t.Depth, via)
}
