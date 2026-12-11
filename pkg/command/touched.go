package command

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/touched"
	"github.com/enola-labs/enola/pkg/check"
)

// Touched is `enola touched`: which symbols a run of commits changed, and which of them
// changed most often. It extracts only the files each commit changed, so a long history
// costs what its commits changed and not a full snapshot per commit.
func (r *Runner) Touched(ctx context.Context, args []string) {
	r.exit(r.runTouched(ctx, args, os.Stdout, os.Stderr))
}

func (r *Runner) runTouched(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usageError := check.StatusUsageError.ExitCode()
	say := func(format string, args ...any) {
		_, _ = fmt.Fprintf(stderr, r.name()+" touched: "+format+"\n", args...)
	}

	fs := flag.NewFlagSet("touched", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		rev         = fs.String("rev", "HEAD", "the history to walk")
		since       = fs.String("since", "", "only commits after this date, as git log --since reads it")
		until       = fs.String("until", "", "only commits before this date, as git log --until reads it")
		subject     = fs.String("subject", "", "only commits whose subject matches this regular expression, for example (?i)^fix\\b")
		exclude     = fs.String("exclude", "", "drop the commits --subject kept whose subject matches this regexp")
		firstParent = fs.Bool("first-parent", false, "walk only the first-parent line, not the branches merged into it")
		maxSymbols  = fs.Int("max-symbols", 0, "leave a commit changing more callables than this out of the ranking (0 keeps every commit)")
		grain       = fs.String("grain", "member", "member credits the innermost symbol, declaration credits a function in a returned object to the function returning it")
		maxCommits  = fs.Int("max-commits", touched.DefaultMaxCommits, "walk only the newest this many commits (0 for all); with --since or --until and no --max-commits, every commit in the range is walked")
		top         = fs.Int("top", 30, "how many ranked callables to report (0 for all)")
		asJSON      = fs.Bool("json", false, "emit the result as JSON, with every selected commit")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr,
			"Usage: "+r.name()+" touched [flags] [repo_path|config_path]\n\n"+
				"Which symbols a run of commits changed, and which callables changed most often.\n"+
				"Merges are skipped. With no --since or --until the newest "+strconv.Itoa(touched.DefaultMaxCommits)+" commits are walked;\n"+
				"a date range, or --max-commits=0, walks further. Each commit's new side\n"+
				"is mapped to symbols as locate --diff maps a diff, against the tree of that\n"+
				"commit. Nothing is written to the repository and no snapshot is taken.\n\n"+
				"Exit codes:\n"+
				"  0  the walk ran\n"+
				"  2  the command could not run\n\nFlags:\n")
		fs.PrintDefaults()
		r.writeHelpFooter(fs.Output(), args, "touched")
	}
	if err := fs.Parse(args); err != nil {
		return usageError
	}
	positional := fs.Args()
	if len(positional) > 1 || *maxSymbols < 0 || *maxCommits < 0 || *top < 0 || (*grain != "member" && *grain != "declaration") {
		fs.Usage()
		return usageError
	}
	repoArg := ""
	if len(positional) == 1 {
		repoArg = positional[0]
	}
	opts := touched.Options{Rev: *rev, Since: *since, Until: *until, FirstParent: *firstParent, MaxSymbols: *maxSymbols, Declarations: *grain == "declaration",
		MaxCommits: touchedMaxCommits(fs, *maxCommits, *since, *until)}
	if *subject != "" {
		re, err := regexp.Compile(*subject)
		if err != nil {
			say("--subject: %v", err)
			return usageError
		}
		opts.Subject = re
	}

	if *exclude != "" {
		re, err := regexp.Compile(*exclude)
		if err != nil {
			say("--exclude: %v", err)
			return usageError
		}
		opts.Exclude = re
	}

	tgt := r.resolveTarget(repoArg)
	say("%s", tgt.configNote)
	if len(tgt.repoPaths) != 1 {
		say("walks one repository, and this target names %d", len(tgt.repoPaths))
		return usageError
	}
	repoPath := tgt.repoPaths[0]
	if !isGitRepo(repoPath) {
		say("%s is not a git repository, so there is no history to walk", repoPath)
		return usageError
	}
	label, err := engine.RepoLabel(repoPath)
	if err != nil {
		say("%v", err)
		return usageError
	}
	opts.Ignored = tgt.engine.IgnoredFiles
	opts.Progress = touchedProgress(stderr, r.name(), time.Now)
	res, err := touched.Run(ctx, repoPath, opts, func(ctx context.Context, root string, files []string) ([]facts.Fact, error) {
		return tgt.engine.ExtractFiles(ctx, root, label, files)
	})
	if err != nil {
		say("%v", err)
		return usageError
	}
	if res.Limited {
		say("%s", touchedLimitNote(res, opts.Subject != nil || opts.Exclude != nil))
	}
	if *top > 0 && len(res.Ranking) > *top {
		res.Ranking = res.Ranking[:*top]
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			say("encoding the result: %v", err)
			return usageError
		}
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "%d commit(s), %d in the ranking, %d symbol(s) changed.\n", len(res.Commits), res.RankedCommits, res.Symbols)
	if res.FilesIgnored > 0 {
		_, _ = fmt.Fprintf(stdout, "%d changed file(s) left out by the ignore settings, as a snapshot leaves them out: they show no symbols.\n", res.FilesIgnored)
	}
	_, _ = fmt.Fprintln(stdout)
	for _, e := range res.Ranking {
		_, _ = fmt.Fprintf(stdout, "%5d  %s  %s\n", e.Count, e.Name, e.File)
	}
	return 0
}

// touchedMaxCommits is the walk's limit: the flag when it was given, otherwise the
// default when no date range was, and none for a date range the user chose.
func touchedMaxCommits(fs *flag.FlagSet, value int, since, until string) int {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "max-commits" })
	if given || (since == "" && until == "") {
		return value
	}
	return 0
}

// touchedLimitNote says the walk stopped at its limit, and how to go further.
func touchedLimitNote(res *touched.Result, filtered bool) string {
	what := "the ranking covers"
	if filtered && len(res.Commits) == 0 {
		what = "no commit matched among"
	}
	return fmt.Sprintf("%s only the newest %d commits, and the history goes further back. "+
		"--since (for example --since=2.years) or --max-commits=0 walks further, and takes longer.", what, res.MaxCommits)
}

// touchedProgress reports the walk on stderr every few seconds, so a long one is
// visibly running and says how far it has to go.
func touchedProgress(w io.Writer, name string, now func() time.Time) func(done, total int) {
	last := now()
	return func(done, total int) {
		if t := now(); t.Sub(last) >= 3*time.Second || (done == total && t.Sub(last) >= time.Second) {
			last = t
			_, _ = fmt.Fprintf(w, "%s touched: %d/%d commits\n", name, done, total)
		}
	}
}
