package command

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/diff"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/pkg/history"
)

// Show is `enola show <rev>`: what one recorded revision did to the architecture.
//
// `enola log` says a revision added twelve facts; this says which twelve. It reconstructs
// the revision and the one before it from the stored history and runs the SAME comparator
// the live loop uses (diff.Compute), so a past change is described in exactly the words the
// change itself was described in at the time. Nothing here re-reads the repository — the
// commit it describes may be long gone from the working tree.
func (r *Runner) Show(args []string) {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "emit the delta as JSON")
	focus := fs.String("focus", "", "narrow the delta to entries referencing this module, file or symbol")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr,
			"Usage: "+r.name()+" show [flags] [<revision>] [repo_path|config_path]\n\n"+
				"Show what one recorded revision did to the architecture.\n\n"+
				"A revision is a snapshot id or its prefix, a git commit, HEAD~N, @<seq>, a ref\n"+
				"name, or `latest` (the default).\n\n"+
				"With two arguments the last is the repository. A single argument that is both\n"+
				"a recorded revision and a path is the revision: write the path as ./docs, or\n"+
				"add the repository (docs .) to say it is the revision.\n\nFlags:\n")
		fs.PrintDefaults()
		r.writeHelpFooter(fs.Output(), args, "show")
	}
	if err := fs.Parse(flagsFirst(fs, args)); err != nil {
		os.Exit(2)
	}

	rev, repoArg, err := splitRevAndRepo(fs.Args(), r.recordedHere)
	if err != nil {
		r.showFatal("%v", err)
	}
	entries, root := r.historyFor(repoArg)

	target, err := history.Resolve(entries, rev)
	if err != nil {
		r.showFatal("%v", err)
	}
	parent := parentOf(entries, target)

	current := r.reconstruct(root, target, "revision "+target.Short())

	header := fmt.Sprintf("revision %s · %s", target.Short(), shortDate(target.At))
	if dec := decorations(target); dec != "" {
		header += " · " + strings.TrimSpace(dec)
	}

	// The first recorded revision has nothing before it, and diffing it against nothing
	// describes the entire codebase as the work of whoever ran enola first — every finding
	// filed under "Regressions introduced", every module under "added". The numbers would
	// be arithmetically true and would answer a question nobody asked. Report what the
	// revision HELD instead, and say why.
	if parent == nil {
		r.emitInitial(header, target, current, *asJSON)
		return
	}

	before := r.reconstruct(root, *parent, "the revision before "+target.Short())
	d := diff.Compute(before, current)
	if *focus != "" {
		d = d.Focused(*focus)
	}
	r.emitDiff(header, d, *asJSON, "show")
}

// Diff is `enola diff <a>..<b>`: the architecture delta between any two recorded revisions.
//
// `show` answers "what did this one change?"; this answers "what happened between these
// two?", which is the question a week of work produces. Both reconstruct and then call the
// same comparator, so neither can disagree with the other or with the live diff_snapshot.
func (r *Runner) Diff(args []string) {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "emit the delta as JSON")
	focus := fs.String("focus", "", "narrow the delta to entries referencing this module, file or symbol")
	store := fs.String("store", "", "also resolve revisions from a shared history store (default: history.shared_dir)")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr,
			"Usage: "+r.name()+" diff [flags] <revA>..<revB> [repo_path|config_path]\n\n"+
				"Show the architecture delta between two recorded revisions.\n\n"+
				"Each side is a snapshot id or its prefix, a git commit, HEAD~N, @<seq>, a ref\n"+
				"name, or `latest`. An omitted side means the oldest (left) or newest (right).\n"+
				"With two arguments the last is the repository.\n\n"+
				"With a shared store (--store, or history.shared_dir) both sides resolve over\n"+
				"the union of the local history and the store, and the header names where\n"+
				"each side came from.\n\n"+
				"Flags:\n")
		fs.PrintDefaults()
		r.writeHelpFooter(fs.Output(), args, "diff")
	}
	if err := fs.Parse(flagsFirst(fs, args)); err != nil {
		os.Exit(2)
	}

	spec, repoArg, err := splitRangeAndRepo(fs.Args())
	if err != nil {
		r.diffFatal("%v", err)
	}
	if spec == "" {
		r.diffFatal("needs a revision range, e.g. `%s diff HEAD~5..HEAD`", r.name())
	}
	leftSel, rightSel, ok := strings.Cut(spec, "..")
	if !ok {
		r.diffFatal("%q is not a range — use <revA>..<revB> (either side may be empty)", spec)
	}

	local, root, sh := r.historyWithStore(repoArg, *store, r.diffFatal)
	repo, err := history.UnionRepo(local, sh, "")
	if err != nil {
		r.diffFatal("%v", err)
	}
	revs := history.BuildUnion(local, sh, repo)
	entries := history.UnionEntries(revs)
	if len(entries) == 0 {
		r.diffFatal("no revisions recorded")
	}
	if strings.TrimSpace(leftSel) == "" {
		leftSel = entries[0].ID
	}

	left, err := history.Resolve(entries, leftSel)
	if err != nil {
		r.diffFatal("left side: %v", err)
	}
	right, err := history.Resolve(entries, rightSel)
	if err != nil {
		r.diffFatal("right side: %v", err)
	}

	leftSnap, leftOrigin := r.reconstructUnion(root, sh, revs, left, "revision "+left.Short())
	rightSnap, rightOrigin := r.reconstructUnion(root, sh, revs, right, "revision "+right.Short())
	d := diff.Compute(leftSnap, rightSnap)
	if *focus != "" {
		d = d.Focused(*focus)
	}
	header := fmt.Sprintf("%s..%s · %s → %s",
		left.Short(), right.Short(), shortDate(left.At), shortDate(right.At))
	if sh != nil {
		header += fmt.Sprintf(" · left from %s, right from %s", leftOrigin, rightOrigin)
	}
	r.emitDiff(header, d, *asJSON, "diff")
}

func (r *Runner) reconstructUnion(root string, sh *history.Share, revs []history.UnionRevision, e history.Entry, what string) (*facts.Snapshot, string) {
	if sh == nil {
		return r.reconstruct(root, e, what), "local"
	}
	for _, u := range revs {
		if u.Entry.ID != e.ID || u.Entry.Seq != e.Seq {
			continue
		}
		if u.Local && u.Entry.Blob != nil {
			snap, err := history.Load(root, u.Entry)
			if err == nil {
				return snap, "local"
			}
			if !errors.Is(err, history.ErrThinned) {
				r.diffFatal("reconstructing %s: %v", what, err)
			}
		}
		if u.Record != nil {
			snap, err := sh.LoadSnapshot(*u.Record)
			if err != nil {
				r.diffFatal("reconstructing %s from the shared store: %v", what, err)
			}
			return snap, "store:" + u.Record.Source
		}
	}
	return r.reconstruct(root, e, what), "local"
}

// historyFor resolves the positional repo argument to the recorded entries and their root,
// failing with the same guidance `log` gives when there is nothing to read.
func (r *Runner) historyFor(repoArg string) ([]history.Entry, string) {
	repoPath, root, cfg := r.historyRootOf("show", repoArg)
	entries, err := history.ReadRecorded(root)
	if err != nil {
		if r.reportEmptyHistory(err, repoPath, root, cfg) {
			os.Exit(0)
		}
		r.showFatal("%v", err)
	}
	// Timeline order, not write order: parentOf means "the revision before this one" and a
	// backfill appends old revisions after new ones.
	return history.SortedByTime(entries), root
}

// reconstruct loads a revision's stored contents, translating the one expected failure —
// contents dropped by retention — into an explanation rather than an error, since the
// revision is still in the timeline and its contents are re-derivable.
func (r *Runner) reconstruct(root string, e history.Entry, what string) *facts.Snapshot {
	snap, err := history.Load(root, e)
	if err != nil {
		if errors.Is(err, history.ErrThinned) {
			at := e.Commit()
			if at == "" {
				at = "the tree it was taken over"
			}
			r.showFatal("%s is no longer stored in full — only its summary line survives.\n"+
				"Older revisions keep their header and drop their contents; re-snapshot %s to replay it.",
				what, at)
		}
		r.showFatal("reconstructing %s: %v", what, err)
	}
	return snap
}

// parentOf returns the revision recorded immediately before e, or nil when e is the first.
//
// Position in the log, not git ancestry: the log is what was OBSERVED, and consecutive
// entries are the pair whose delta was actually measured. Using git ancestry here would
// pair revisions enola never compared and report a delta nobody's change produced.
func parentOf(entries []history.Entry, e history.Entry) *history.Entry {
	for i, cand := range entries {
		if cand.ID == e.ID && cand.Seq == e.Seq {
			if i == 0 {
				return nil
			}
			return &entries[i-1]
		}
	}
	return nil
}

// splitRevAndRepo separates the positionals of `show` into a revision selector and a
// repository or config path, either of which may be absent.
//
// With two, the last is the repository, whatever else is on disk: a folder that shares
// its name with the revision must not turn the question into one about the latest. The
// other order is read only when the last names no path and the first does.
//
// With one, an existing path is the repository unless recorded reports a revision of
// that name; a name written as a path (`./docs`) is always one.
func splitRevAndRepo(args []string, recorded func(string) bool) (rev, repo string, err error) {
	switch len(args) {
	case 0:
		return "", "", nil
	case 1:
		a := args[0]
		switch {
		case writtenAsPath(a):
			if !pathExists(a) {
				return "", "", fmt.Errorf("no such directory or config file: %s", a)
			}
			return "", a, nil
		case pathExists(a) && !recorded(a):
			return "", a, nil
		}
		return a, "", nil
	case 2:
		return splitPair(args[0], args[1])
	}
	return "", "", fmt.Errorf("takes a revision and a repository, got %d arguments: %s", len(args), strings.Join(args, " "))
}

// splitRangeAndRepo is splitRevAndRepo for `diff`, whose revision argument is a range.
// `..` is both a range (oldest to newest) and a directory, and is read as the range.
func splitRangeAndRepo(args []string) (spec, repo string, err error) {
	if len(args) == 1 {
		a := args[0]
		if pathExists(a) && a != ".." && (writtenAsPath(a) || !strings.Contains(a, "..")) {
			return "", a, nil
		}
		return a, "", nil
	}
	return splitRevAndRepo(args, func(string) bool { return false })
}

func splitPair(first, last string) (rev, repo string, err error) {
	switch {
	case pathExists(last):
		return first, last, nil
	case pathExists(first) && !writtenAsPath(last):
		return last, first, nil
	}
	return "", "", fmt.Errorf("no such directory or config file: %s", last)
}

func pathExists(a string) bool { return isDirectory(a) || fileExists(a) }

// writtenAsPath reports a name that can only be meant as a path.
func writtenAsPath(a string) bool {
	return a == "." || a == ".." || filepath.IsAbs(a) ||
		strings.HasPrefix(a, "./") || strings.HasPrefix(a, "../") ||
		strings.HasPrefix(a, `.\`) || strings.HasPrefix(a, `..\`)
}

// recordedHere reports whether the history of the working directory resolves rev.
func (r *Runner) recordedHere(rev string) bool {
	_, root, _ := r.historyRootOf("show", "")
	entries, err := history.ReadRecorded(root)
	if err != nil {
		return false
	}
	_, err = history.Resolve(history.SortedByTime(entries), rev)
	return err == nil
}

// emitInitial reports what the first recorded revision held, rather than pretending its
// whole graph was introduced by it.
func (r *Runner) emitInitial(header string, e history.Entry, snap *facts.Snapshot, asJSON bool) {
	byKind := map[string]int{}
	for _, f := range snap.Facts {
		byKind[f.Kind]++
	}

	if asJSON {
		out, err := json.MarshalIndent(map[string]any{
			"revision":       e.ID,
			"at":             e.At,
			"initial":        true,
			"facts":          len(snap.Facts),
			"facts_by_kind":  byKind,
			"findings":       len(snap.Insights),
			"receipt":        snap.Meta.Receipt(),
			"no_predecessor": "this is the first recorded revision, so there is no delta",
		}, "", "  ")
		if err != nil {
			r.showFatal("failed to encode the revision: %v", err)
		}
		fmt.Println(string(out))
		return
	}

	fmt.Printf("# %s\n\n", header)
	fmt.Println("This is the FIRST recorded revision, so there is nothing before it to compare")
	fmt.Println("against. What follows is what the graph held at this point, not what changed.")
	fmt.Println()
	fmt.Printf("  facts     %d\n", len(snap.Facts))
	for _, kind := range sortedKeys(byKind) {
		fmt.Printf("    %-12s %d\n", kind, byKind[kind])
	}
	fmt.Printf("  findings  %d\n", len(snap.Insights))
	if snap.Meta.EnolaVersion != "" {
		fmt.Printf("  built by  enola %s · extractors %s\n",
			snap.Meta.EnolaVersion, strings.Join(snap.Meta.Extractors, ", "))
	}
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// emitDiff renders a computed delta the same way for both commands.
//
// RenderCompact rather than RenderSummary: someone who asked about one specific past
// revision has already narrowed the question, and the answer they want is which symbols and
// edges moved — the headline tally is what `log` already gave them.
func (r *Runner) emitDiff(header string, d *diff.SnapshotDiff, asJSON bool, cmd string) {
	if asJSON {
		out, err := json.MarshalIndent(d, "", "  ")
		if err != nil {
			r.cmdFatal(cmd, "failed to encode the delta: %v", err)
		}
		fmt.Println(string(out))
		return
	}
	fmt.Printf("# %s\n\n", header)
	if d.Empty() {
		fmt.Println("No architectural change.")
	} else {
		fmt.Print(d.RenderCompact())
	}
	// Not in RenderCompact, which diff_snapshot and check share: a rewritten body is
	// not a structural change, and those two report structure.
	if n := len(d.FactsRewritten); n > 0 {
		fmt.Printf("\n%s rewritten without an architectural change (code or comment); --json lists them.\n", plural(n, "fact"))
	}
}

func (r *Runner) showFatal(format string, args ...any) { r.cmdFatal("show", format, args...) }
func (r *Runner) diffFatal(format string, args ...any) { r.cmdFatal("diff", format, args...) }
