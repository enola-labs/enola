package command

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/impact"
	"github.com/enola-labs/enola/internal/locate"
	"github.com/enola-labs/enola/internal/testselect"
	"github.com/enola-labs/enola/pkg/bootstrap"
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
		maxNodes = fs.Int("max-nodes", 0, "stop the walk after this many nodes and say so (0: no limit)")
		asJSON   = fs.Bool("json", false, "emit the selection as JSON")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr,
			"Usage: "+r.name()+" tests --diff <file> [flags] [repo_path]\n\n"+
				"Which tests a change has to run. Every test whose references reach a changed\n"+
				"symbol is selected, at any distance and through interfaces, and so is every\n"+
				"test of a package the change is in. What the graph cannot place widens the\n"+
				"selection and says why: lines outside any declaration widen to the packages\n"+
				"importing the file's package, and a changed file no rule recognises to the\n"+
				"whole suite. Only Go tests are selected for now.\n\n"+
				"The diff is read as the change that produced the working tree: the graph is of\n"+
				"the tree with the change, and the files as they were are rebuilt by applying\n"+
				"the diff in reverse, which names deleted and renamed symbols.\n\n"+
				"Exit codes:\n"+
				"  0  the selection ran\n"+
				"  2  the command could not run\n\nFlags:\n")
		fs.PrintDefaults()
		r.writeHelpFooter(fs.Output(), args, "tests")
	}
	if err := fs.Parse(flagsFirst(fs, args)); err != nil {
		return usageError
	}
	if *diffPath == "" {
		fs.Usage()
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
	var diff []byte
	var err error
	if *diffPath == "-" {
		diff, err = io.ReadAll(stdin)
	} else {
		diff, err = os.ReadFile(*diffPath)
	}
	if err != nil {
		say("reading the diff: %v", err)
		return usageError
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
	if err := r.loadGraph(ctx, tgt, "", say); err != nil {
		say("%v", err)
		return usageError
	}
	store := tgt.engine.Store()
	repoPath := tgt.repoPaths[0]

	before, oldUnknown := r.testsBefore(ctx, tgt.engine, repoPath, string(diff))
	if oldUnknown != "" {
		say("the files as they were are unknown (%s); the changed packages widen to their importers", oldUnknown)
	}
	declared := map[string]bool{}
	for f := range store.OfKind(facts.KindSymbol) {
		declared[f.Name] = true
	}
	change, err := testselect.FromDiff(string(diff), locate.NewIndex(store.FactsRef()), before, func(n string) bool { return declared[n] })
	if err != nil {
		say("%v", err)
		return usageError
	}
	change.OldUnknown = oldUnknown
	sel := testselect.Select(store, change, testselect.Options{
		MaxNodes: *maxNodes,
		Dispatch: impact.InterfaceDispatch(store, store.Graph()),
	})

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

// testsBefore indexes the symbols of the files the diff changed, as they were before it.
// It rebuilds them by applying the diff in reverse to the working tree, writes them into a
// scratch tree with the go.mod each one belongs to, and extracts only those. The empty
// index and a reason come back when that cannot be done.
func (r *Runner) testsBefore(ctx context.Context, eng *bootstrap.Engine, repoPath, diff string) (*locate.Index, string) {
	old, err := testselect.OldVersions(diff, func(p string) ([]byte, bool) {
		b, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(p)))
		return b, err == nil
	})
	if err != nil {
		return nil, err.Error()
	}
	if len(old) == 0 {
		return locate.NewIndex(nil), ""
	}
	tmp, err := os.MkdirTemp("", "enola-tests-before-")
	if err != nil {
		return nil, err.Error()
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	write := func(rel string, content []byte) error {
		dst := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, content, 0o644)
	}
	files := make([]string, 0, len(old))
	for rel := range old {
		files = append(files, rel)
	}
	sort.Strings(files)
	// A Go file is named by its module's path, so the go.mod it belongs to goes along.
	// Each directory is asked once, however many changed files sit under it, and each
	// go.mod is copied once.
	mods, probed := map[string]bool{}, map[string]string{}
	for _, rel := range files {
		if err := write(rel, old[rel]); err != nil {
			return nil, err.Error()
		}
		if mod := nearestGoMod(repoPath, filepath.Dir(rel), probed); mod != "" {
			if _, changed := old[mod]; !changed {
				mods[mod] = true
			}
		}
	}
	for mod := range mods {
		b, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(mod)))
		if err != nil {
			return nil, err.Error()
		}
		if err := write(mod, b); err != nil {
			return nil, err.Error()
		}
	}
	label, err := engine.RepoLabel(repoPath)
	if err != nil {
		return nil, err.Error()
	}
	ff, err := eng.ExtractFiles(ctx, tmp, label, files)
	if err != nil {
		return nil, err.Error()
	}
	return locate.NewIndex(ff), ""
}

// nearestGoMod is the go.mod governing dir, repository-relative with forward slashes, or
// "" when there is none. probed remembers each directory's answer across calls.
func nearestGoMod(repoPath, dir string, probed map[string]string) string {
	if mod, ok := probed[dir]; ok {
		return mod
	}
	mod := filepath.ToSlash(filepath.Join(dir, "go.mod"))
	if _, err := os.Stat(filepath.Join(repoPath, filepath.FromSlash(mod))); err != nil {
		mod = ""
		if parent := filepath.Dir(dir); parent != dir {
			mod = nearestGoMod(repoPath, parent, probed)
		}
	}
	probed[dir] = mod
	return mod
}

func renderSelection(sel testselect.Selection) string {
	var b strings.Builder
	switch {
	case sel.Full:
		b.WriteString("Run the whole suite.\n")
	case len(sel.Packages) == 0:
		b.WriteString("No test reaches this change.\n")
	default:
		fmt.Fprintf(&b, "Run %d test package(s), nearest first:\n\n", len(sel.Packages))
		for _, p := range sel.Packages {
			if p.Whole {
				fmt.Fprintf(&b, "  %s (all tests: %s)\n", p.Dir, p.Reason)
			} else {
				fmt.Fprintf(&b, "  %s\n", p.Dir)
			}
			for _, t := range p.Tests {
				via := ""
				if t.ThroughInterface {
					via = ", through an interface"
				}
				fmt.Fprintf(&b, "    %s  depth %d%s\n", t.File, t.Depth, via)
			}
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
