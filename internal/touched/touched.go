// Package touched answers which symbols a run of commits changed, without a snapshot per
// commit: it keeps one scratch tree in step with the history and extracts only the files
// each commit changed.
//
// It reads the repository and writes nothing into it.
package touched

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/enola-labs/enola/internal/dircache"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/locate"
)

// Extract returns the facts for a few files of the tree at root.
type Extract func(ctx context.Context, root string, files []string) ([]facts.Fact, error)

// Options selects the commits and what counts towards the ranking.
type Options struct {
	Rev   string // the history to walk; HEAD when empty
	Since string // git's --since
	Until string // git's --until
	// MaxCommits walks only the newest this many commits of Rev, before Subject and
	// Exclude choose among them. 0 walks every commit. Callers default it to
	// DefaultMaxCommits when no Since is given: a repository with sixteen thousand
	// commits did not finish in fifteen minutes.
	MaxCommits int
	// Progress, when set, is called after each commit with how many are done.
	Progress func(done, total int)
	// Subject keeps the commits whose subject matches it.
	Subject *regexp.Regexp
	// FirstParent walks only the first-parent line, the history of a repository that squashes
	// as it reads to a person. Otherwise every commit reachable from Rev is walked, since a
	// repository that merges keeps most of its commits on the branches it merged.
	FirstParent bool
	// Exclude drops the commits Subject kept whose subject matches it.
	Exclude *regexp.Regexp
	// MaxSymbols leaves out of the ranking a commit changing more callables than this: a
	// sweep across a hundred functions says little about any of them. 0 keeps every commit.
	MaxSymbols int
	// Declarations credits a symbol that is part of a declaration to the declaration.
	Declarations bool
	// NoSymlinks leaves symbolic links out of the scratch tree, so nothing read from it
	// can resolve to a path outside it. A caller confined to some directories sets it:
	// the scratch tree lives in the temp directory, where its own confinement would
	// refuse it, and a link committed to the repository could point anywhere.
	NoSymlinks bool
	// Ignored is which of a commit's files, relative to the tree, the extraction leaves
	// out by the ignore settings. They are counted, so a commit that changed only such
	// files says why it has no symbols. Nil counts none.
	Ignored func(tree string, files []string) ([]string, error)
}

// Commit is one commit and the symbols it changed, on its new side.
type Commit struct {
	SHA     string `json:"sha"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
	// Ranked says the commit counts towards the ranking.
	Ranked  bool                `json:"ranked"`
	Files   []string            `json:"files,omitempty"`
	Symbols []locate.DiffSymbol `json:"symbols,omitempty"`
	// Outside counts changed lines in files with symbols that no symbol holds.
	Outside int `json:"outside,omitempty"`
	// FilesIgnored counts its files the ignore settings left out of the extraction.
	FilesIgnored int `json:"files_ignored,omitempty"`
}

// Ranked is one callable and the ranked commits that changed it.
type Ranked struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	SymbolKind string `json:"symbol_kind"`
	File       string `json:"file"`
	// MovedFrom lists the other paths its commits saw it at.
	MovedFrom []string `json:"moved_from,omitempty"`
	Count     int      `json:"count"`
	Commits   []string `json:"commits,omitempty"`
}

// DefaultMaxCommits is how many of the newest commits a walk with no date range reads.
const DefaultMaxCommits = 500

// Result is the walk, oldest commit first.
type Result struct {
	Commits []Commit `json:"commits"`
	// Limited says the walk stopped at MaxCommits and Rev's history goes further back.
	Limited bool `json:"limited,omitempty"`
	// MaxCommits is the limit the walk ran with, 0 for none.
	MaxCommits int `json:"max_commits,omitempty"`
	// RankedCommits counts the commits the ranking is over.
	RankedCommits int `json:"ranked_commits"`
	// Symbols counts the ranking's rows, before anything limits how many are returned.
	Symbols int `json:"symbols"`
	// FilesIgnored counts the selected commits' files the ignore settings left out.
	FilesIgnored int      `json:"files_ignored"`
	Ranking      []Ranked `json:"ranking,omitempty"`
}

func callable(kind string) bool {
	return kind == facts.SymbolFunc || kind == facts.SymbolMethod || kind == facts.SymbolGetter
}

// Run walks the selected commits, oldest first.
func Run(ctx context.Context, repo string, o Options, extract Extract) (*Result, error) {
	commits, window, err := selectCommits(ctx, repo, o)
	if err != nil {
		return nil, err
	}
	res := &Result{Commits: commits, Limited: window.limited, MaxCommits: o.MaxCommits}
	if len(commits) == 0 {
		// The schema promises an array: an empty walk encodes as [], not null.
		res.Commits = []Commit{}
		return res, nil
	}

	removeStaleScratch(os.TempDir(), time.Now())
	scratch, err := os.MkdirTemp("", scratchPrefix)
	if err != nil {
		return nil, fmt.Errorf("creating a scratch directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	beat(scratch)
	// Named after the repository, as a snapshot's tree is: an extractor can read the
	// directory's name, and a temp name would differ on every run.
	tree := filepath.Join(scratch, filepath.Base(repo))
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return nil, fmt.Errorf("creating the scratch tree: %w", err)
	}
	// Extractors that walk the whole tree on each call to find its manifests and
	// configs read each directory once per run instead of once per commit: on a
	// TypeScript monorepo those walks were nine tenths of the time.
	listings, unregister := dircache.Register(tree)
	defer unregister()

	at := ""
	for i := range res.Commits {
		c := &res.Commits[i]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		changed, err := syncTree(ctx, repo, tree, at, c.SHA, o.NoSymlinks)
		if err != nil {
			return nil, fmt.Errorf("commit %s: %w", c.SHA, err)
		}
		for _, p := range changed {
			listings.InvalidatePath(tree, p)
		}
		at = c.SHA
		if err := attribute(ctx, repo, tree, c, o, extract); err != nil {
			return nil, fmt.Errorf("commit %s: %w", c.SHA, err)
		}
		res.FilesIgnored += c.FilesIgnored
		beat(scratch)
		if o.Progress != nil {
			o.Progress(i+1, len(res.Commits))
		}
	}
	moves, err := followMoves(ctx, repo, o, window.earliest, res.Commits)
	if err != nil {
		return nil, err
	}
	rank(res, moves)
	return res, nil
}

func attribute(ctx context.Context, repo, tree string, c *Commit, o Options, extract Extract) error {
	names, err := git(ctx, repo, "diff-tree", "--root", "--no-commit-id", "--no-renames", "--name-only", "-r", "-z", c.SHA)
	if err != nil {
		return err
	}
	for _, p := range bytes.Split(names, []byte{0}) {
		if len(p) > 0 {
			c.Files = append(c.Files, string(p))
		}
	}
	sort.Strings(c.Files)
	if o.Ignored != nil {
		left, err := o.Ignored(tree, c.Files)
		if err != nil {
			return err
		}
		c.FilesIgnored = len(left)
	}
	ff, err := extract(ctx, tree, c.Files)
	if err != nil {
		return err
	}
	text, err := git(ctx, repo, "-c", "core.quotepath=off", "diff-tree", "--root", "-p", "-U0", "--no-renames",
		"--no-commit-id", "--no-color", "--no-ext-diff", "--no-textconv", c.SHA)
	if err != nil {
		return err
	}
	d, err := locate.NewIndex(ff).Diff(string(text), locate.SideNew)
	if err != nil {
		return err
	}
	var declaration map[string]locate.Symbol
	if o.Declarations {
		declaration = declarations(ff)
	}
	callables := map[string]bool{}
	for _, f := range d.Files {
		// The index holds only this commit's files, so a path with no symbols can only
		// resolve to another file by its suffix, and that is not the same file.
		if f.File != f.Path {
			continue
		}
		c.Outside += f.Outside
		first := len(c.Symbols)
		for _, s := range f.Symbols {
			if parent, ok := declaration[s.MemberOf+"\x00"+s.File]; ok {
				s.Symbol = parent
			}
			merged := false
			for i := first; i < len(c.Symbols); i++ {
				if c.Symbols[i].ID == s.ID && c.Symbols[i].Line == s.Line {
					c.Symbols[i].Lines += s.Lines
					merged = true
					break
				}
			}
			if !merged {
				c.Symbols = append(c.Symbols, s)
			}
			if callable(s.SymbolKind) {
				callables[s.ID] = true
			}
		}
	}
	c.Ranked = len(callables) > 0 && (o.MaxSymbols == 0 || len(callables) <= o.MaxSymbols)
	return nil
}

// declarations indexes the symbols other symbols can be part of, by name and file.
func declarations(ff []facts.Fact) map[string]locate.Symbol {
	parents := map[string]bool{}
	for i := range ff {
		if p := ff[i].PropString(facts.PropMemberOf); p != "" {
			parents[p+"\x00"+ff[i].File] = true
		}
	}
	out := map[string]locate.Symbol{}
	for _, file := range locate.NewIndex(ff).Symbols() {
		if key := file.Name + "\x00" + file.File; parents[key] {
			out[key] = file
		}
	}
	return out
}

// localName drops the directory a symbol's name starts with, which a move changes.
func localName(name string) string {
	// A file at the root has an empty directory, and its names start with dots.
	last := strings.TrimLeft(name[strings.LastIndexByte(name, '/')+1:], ".")
	if i := strings.IndexByte(last, '.'); i >= 0 {
		return last[i+1:]
	}
	return last
}

// followMoves says where the rest of the history takes each path a selected commit changed:
// commit, then path, then the path it ends up at. Only paths that move are listed. It reads
// every commit in the range, since a move is rarely in a commit the selection keeps.
//
// after, when set, is the earliest commit date of a limited walk: a move before every
// commit the walk read cannot apply to any of them, and reading the whole history for
// moves cost what the limit saved.
func followMoves(ctx context.Context, repo string, o Options, after string, commits []Commit) (map[string]map[string]string, error) {
	rev := o.Rev
	if rev == "" {
		rev = "HEAD"
	}
	var limit []string
	if o.Since != "" {
		limit = append(limit, "--since="+o.Since)
	}
	if o.Until != "" {
		limit = append(limit, "--until="+o.Until)
	}
	if after != "" {
		limit = append(limit, "--since="+after)
	}
	order, moved := []string{"rev-list", "--topo-order"}, []string{"log", "--topo-order"}
	if o.FirstParent {
		order = append(order, "--first-parent")
		// A merge's diff against its first parent holds the moves its branch made.
		moved = append(moved, "--first-parent", "-m")
	} else {
		moved = append(moved, "--no-merges")
	}
	line, err := git(ctx, repo, append(append(order, limit...), rev, "--")...)
	if err != nil {
		return nil, err
	}
	// The similarity and the limit are spelled out so that a user's git config cannot change the answer.
	raw, err := git(ctx, repo, append(append(append(moved, "-M50%", "-l0", "--diff-filter=R", "--name-status", "-z", "--format=%H"), limit...), rev, "--")...)
	if err != nil {
		return nil, err
	}
	renames, err := parseRenames(raw)
	if err != nil {
		return nil, err
	}
	selected := map[string]*Commit{}
	for i := range commits {
		selected[commits[i].SHA] = &commits[i]
	}
	out := map[string]map[string]string{}
	final := map[string]string{}
	// Newest first. A commit's own moves are already on its new side, so they apply only to
	// older commits, and an older file that had a path a move later took is another file.
	// Branches are read as this one line: a commit on one branch that a move on another has
	// not reached in this order keeps its own row, which splits a function rather than
	// merging two.
	for _, sha := range strings.Fields(string(line)) {
		if c, ok := selected[sha]; ok {
			for _, s := range c.Symbols {
				if to, ok := final[s.File]; ok {
					if out[sha] == nil {
						out[sha] = map[string]string{}
					}
					out[sha][s.File] = to
				}
			}
		}
		rs := renames[sha]
		ends := make([]string, len(rs))
		for i, r := range rs {
			ends[i] = r.to
			if to, ok := final[r.to]; ok {
				ends[i] = to
			}
			delete(final, r.to)
		}
		for i, r := range rs {
			final[r.from] = ends[i]
		}
	}
	return out, nil
}

type rename struct{ from, to string }

// parseRenames reads `git log --format=%H --name-status -z --diff-filter=R`: a commit name,
// then a status, the old path and the new path per rename.
func parseRenames(raw []byte) (map[string][]rename, error) {
	out := map[string][]rename{}
	sha := ""
	fields := bytes.Split(raw, []byte{0})
	for i := 0; i < len(fields); i++ {
		f := strings.TrimSpace(string(fields[i]))
		switch {
		case f == "":
		case f[0] == 'R':
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("unexpected end of renames after %q", f)
			}
			out[sha] = append(out[sha], rename{from: string(fields[i+1]), to: string(fields[i+2])})
			i += 2
		default:
			sha = f
		}
	}
	return out, nil
}

func rank(res *Result, moves map[string]map[string]string) {
	byKey := map[string]*Ranked{}
	for _, c := range res.Commits {
		if !c.Ranked {
			continue
		}
		res.RankedCommits++
		seen := map[string]bool{}
		for _, s := range c.Symbols {
			if !callable(s.SymbolKind) {
				continue
			}
			file := s.File
			if to, ok := moves[c.SHA][s.File]; ok {
				file = to
			}
			key := file + "\x00" + localName(s.Name)
			if seen[key] {
				continue
			}
			seen[key] = true
			r, ok := byKey[key]
			if !ok {
				r = &Ranked{File: file}
				byKey[key] = r
			}
			// Oldest first, so these end as the latest commit saw them.
			r.ID, r.Name, r.SymbolKind = s.ID, s.Name, s.SymbolKind
			if s.File != file && !slices.Contains(r.MovedFrom, s.File) {
				r.MovedFrom = append(r.MovedFrom, s.File)
			}
			r.Count++
			r.Commits = append(r.Commits, c.SHA)
		}
	}
	for _, r := range byKey {
		res.Ranking = append(res.Ranking, *r)
	}
	res.Symbols = len(res.Ranking)
	sort.Slice(res.Ranking, func(i, j int) bool {
		a, b := res.Ranking[i], res.Ranking[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.File < b.File
	})
}

// window is what selectCommits read: whether Rev's history went past MaxCommits, and the
// earliest commit date among the commits read, when it did.
type window struct {
	limited  bool
	earliest string
}

func selectCommits(ctx context.Context, repo string, o Options) ([]Commit, window, error) {
	rev := o.Rev
	if rev == "" {
		rev = "HEAD"
	}
	args := []string{"log", "--no-merges", "--topo-order", "--format=%H%x00%cI%x00%s"}
	if o.FirstParent {
		args = append(args, "--first-parent")
	}
	if o.Since != "" {
		args = append(args, "--since="+o.Since)
	}
	if o.Until != "" {
		args = append(args, "--until="+o.Until)
	}
	if o.MaxCommits > 0 {
		// One more than the limit, to tell a history of exactly MaxCommits from a longer one.
		args = append(args, "--max-count="+strconv.Itoa(o.MaxCommits+1))
	}
	out, err := git(ctx, repo, append(args, rev, "--")...)
	if err != nil {
		return nil, window{}, err
	}
	var w window
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if o.MaxCommits > 0 && len(lines) > o.MaxCommits {
		lines, w.limited = lines[:o.MaxCommits], true
	}
	var commits []Commit
	var earliest time.Time
	for _, line := range lines {
		p := strings.SplitN(line, "\x00", 3)
		if len(p) != 3 {
			continue
		}
		if t, err := time.Parse(time.RFC3339, p[1]); err == nil && (earliest.IsZero() || t.Before(earliest)) {
			earliest = t
		}
		if (o.Subject == nil || o.Subject.MatchString(p[2])) && (o.Exclude == nil || !o.Exclude.MatchString(p[2])) {
			commits = append(commits, Commit{SHA: p[0], Date: p[1], Subject: p[2]})
		}
	}
	for i, j := 0, len(commits)-1; i < j; i, j = i+1, j-1 {
		commits[i], commits[j] = commits[j], commits[i]
	}
	if w.limited && !earliest.IsZero() {
		w.earliest = earliest.Format(time.RFC3339)
	}
	return commits, w, nil
}

// syncTree brings the tree at dir from commit `from` to commit `to`. The first call unpacks
// the whole tree; later ones write only what changed between the two, and return the
// paths they wrote or removed.
func syncTree(ctx context.Context, repo, dir, from, to string, noLinks bool) ([]string, error) {
	if from == "" {
		archive := exec.CommandContext(ctx, "git", "-C", repo, "archive", "--format=tar", to)
		extract := exec.CommandContext(ctx, "tar", "-x", "-C", dir)
		pipe, err := archive.StdoutPipe()
		if err != nil {
			return nil, err
		}
		extract.Stdin = pipe
		if err := extract.Start(); err != nil {
			return nil, fmt.Errorf("extracting the tree: %w", err)
		}
		if err := archive.Run(); err != nil {
			_ = extract.Wait()
			return nil, fmt.Errorf("reading the tree: %w", err)
		}
		if err := extract.Wait(); err != nil {
			return nil, err
		}
		if noLinks {
			return nil, removeSymlinks(dir)
		}
		return nil, nil
	}

	raw, err := git(ctx, repo, "diff", "--raw", "-z", "--no-abbrev", "--no-renames", from, to)
	if err != nil {
		return nil, err
	}
	changes, err := parseRaw(raw)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(changes))
	for i, c := range changes {
		paths[i] = c.path
	}
	// Removals first: a file can be replaced by a directory of the same name.
	var writes []change
	for _, c := range changes {
		if c.oid == zeroOID {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(c.path))); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			continue
		}
		if c.mode != modeSubmodule {
			writes = append(writes, c)
		}
	}
	return paths, writeBlobs(ctx, repo, dir, writes, noLinks)
}

// removeSymlinks deletes every symbolic link under dir.
func removeSymlinks(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return os.Remove(path)
		}
		return nil
	})
}

const (
	zeroOID       = "0000000000000000000000000000000000000000"
	modeSubmodule = "160000"
	modeSymlink   = "120000"
)

type change struct{ mode, oid, path string }

// parseRaw reads `git diff --raw -z --no-abbrev --no-renames`: a metadata field and a path
// per change. A removal has the null object name on its new side.
func parseRaw(raw []byte) ([]change, error) {
	fields := bytes.Split(raw, []byte{0})
	var out []change
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(string(fields[i]))
		if len(meta) != 5 {
			return nil, fmt.Errorf("unexpected diff line %q", fields[i])
		}
		oid := meta[3]
		if strings.Trim(oid, "0") == "" {
			oid = zeroOID
		}
		out = append(out, change{mode: meta[1], oid: oid, path: string(fields[i+1])})
	}
	return out, nil
}

// writeBlobs writes the changes' contents through one `git cat-file --batch`.
func writeBlobs(ctx context.Context, repo, dir string, changes []change, noLinks bool) error {
	if len(changes) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "cat-file", "--batch")
	var input strings.Builder
	for _, c := range changes {
		input.WriteString(c.oid + "\n")
	}
	cmd.Stdin = strings.NewReader(input.String())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	r := bufio.NewReaderSize(stdout, 1<<16)
	for _, c := range changes {
		// A commit can change tens of thousands of files, and an interrupt should not
		// wait for all of them to be written.
		if err := ctx.Err(); err != nil {
			_ = cmd.Wait()
			return err
		}
		content, err := readBlob(r)
		if err != nil {
			_ = cmd.Wait()
			return fmt.Errorf("reading %s: %w", c.path, err)
		}
		if err := writeEntry(dir, c, content, noLinks); err != nil {
			_ = cmd.Wait()
			return err
		}
	}
	return cmd.Wait()
}

func readBlob(r *bufio.Reader) ([]byte, error) {
	header, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(header)
	if len(f) != 3 {
		return nil, fmt.Errorf("unexpected object header %q", strings.TrimSpace(header))
	}
	size, err := strconv.Atoi(f[2])
	if err != nil {
		return nil, err
	}
	content := make([]byte, size+1) // the trailing newline cat-file adds
	if _, err := io.ReadFull(r, content); err != nil {
		return nil, err
	}
	return content[:size], nil
}

func writeEntry(dir string, c change, content []byte, noLinks bool) error {
	path := filepath.Join(dir, filepath.FromSlash(c.path))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// A directory or a symlink may stand where this file now goes.
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	if c.mode == modeSymlink {
		if noLinks {
			return nil
		}
		return os.Symlink(string(content), path)
	}
	return os.WriteFile(path, content, 0o644)
}

func git(ctx context.Context, repo string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
