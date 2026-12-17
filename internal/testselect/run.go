package testselect

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/locate"
)

// Extract extracts files, paths relative to root, from a scratch tree enola built, as
// repository repoLabel's.
type Extract func(ctx context.Context, root, repoLabel string, files []string) ([]facts.Fact, error)

// Request is one selection: the repository's working tree, the change that produced
// it, and what the caller brings that this package does not reach itself.
type Request struct {
	RepoPath  string
	RepoLabel string
	// Diff is the change; without one, Symbols are what changed.
	Diff    string
	Symbols []locate.Symbol
	// Extract rebuilds the facts of the changed files as they were.
	Extract Extract
	// Dispatch, Ignore, Reads and MaxNodes are Options'.
	Dispatch map[string][]string
	Ignore   []string
	Reads    []Reads
	MaxNodes int
}

// Run selects the tests req's change has to run, from store, the graph of the working
// tree. Notes say what the selection could not see and how it widened for it.
func Run(ctx context.Context, store *facts.Store, req Request) (Selection, []string, error) {
	var notes []string
	if req.Diff == "" {
		// Symbols named as changed are changed in their files, as a diff would say.
		ch := Change{Symbols: req.Symbols}
		seen := map[string]bool{}
		for _, sym := range req.Symbols {
			if !seen[sym.File] {
				seen[sym.File] = true
				ch.Files = append(ch.Files, File{Path: sym.File, Matched: true})
			}
		}
		sel := Select(store, ch, Options{MaxNodes: req.MaxNodes, Dispatch: req.Dispatch})
		_, modules := goTree(req.RepoPath)
		placeModules(&sel, req.RepoPath, modules, ch.Files)
		return sel, notes, nil
	}
	before, oldFiles, oldUnknown := filesBefore(ctx, req)
	if oldUnknown != "" {
		notes = append(notes, "the files as they were are unknown ("+oldUnknown+"); the changed packages widen to their importers")
	}
	declared := map[string]bool{}
	for f := range store.OfKind(facts.KindSymbol) {
		declared[f.Name] = true
	}
	change, err := FromDiff(req.Diff, locate.NewIndex(store.FactsRef()), before, func(n string) bool { return declared[n] })
	if err != nil {
		return Selection{}, notes, err
	}
	change.OldUnknown = oldUnknown
	readRepo := func(p string) ([]byte, bool) {
		b, err := os.ReadFile(filepath.Join(req.RepoPath, filepath.FromSlash(p)))
		return b, err == nil
	}
	scoped := TestFuncsChanged(req.Diff, readRepo, func(p string) ([]byte, bool) {
		b, ok := oldFiles[p]
		return b, ok
	})
	for i, f := range change.Files {
		if funcs, ok := scoped[f.Path]; ok {
			change.Files[i].TestFuncs, change.Files[i].TestScoped = funcs, true
		}
	}
	files, modules := goTree(req.RepoPath)
	sel := Select(store, change, Options{
		MaxNodes: req.MaxNodes,
		Dispatch: req.Dispatch,
		Ignore:   req.Ignore,
		Reads:    req.Reads,
		Namer:    NewNamer(files, readRepo),
	})
	placeModules(&sel, req.RepoPath, modules, change.Files)
	return sel, notes, nil
}

// placeModules records the Go module each selected package belongs to, and the modules
// a full run tests, then rebuilds the commands: the go command tests a module's
// packages only from inside it, and ./... at the root never reaches a nested module,
// with or without a go.work. A full run tests the modules the repository builds
// together, the root's and those its go.work uses, and every module the change
// touched; a nested module that is only an example or a fixture, independent of the
// root, is left out as the root's own ./... always left it out.
func placeModules(sel *Selection, repoPath string, modules []string, changed []File) {
	probed := map[string]string{}
	moduleOf := func(dir string) string {
		if mod := nearestGoMod(repoPath, filepath.FromSlash(dir), probed); mod != "" {
			return path.Dir(mod)
		}
		return ""
	}
	for i, p := range sel.Packages {
		if m := moduleOf(p.Dir); m != "." {
			sel.Packages[i].Module = m
		}
	}
	isModule := map[string]bool{}
	for _, m := range modules {
		isModule[m] = true
	}
	full := map[string]bool{}
	if isModule["."] {
		full["."] = true
	}
	for _, m := range workspaceModules(repoPath) {
		if isModule[m] {
			full[m] = true
		}
	}
	for _, f := range changed {
		if m := moduleOf(path.Dir(f.Path)); m != "" {
			full[m] = true
		}
	}
	sel.Modules = nil
	sel.NoCommand = ""
	if sel.Full && len(full) == 0 {
		// go test ./... at a root that is no module fails, or with a nested module
		// elsewhere tests nothing the change is in.
		sel.NoCommand = "no Go module holds this change, and enola selects only Go tests: run the repository's own test suite"
	}
	if len(full) != 1 || !full["."] {
		for m := range full {
			sel.Modules = append(sel.Modules, m)
		}
		sort.Strings(sel.Modules)
	}
	sel.Commands = append([]string{}, Commands(*sel)...)
}

// workspaceModules are the module directories the go.work at the repository root
// uses, cleaned and repository-relative; none without one.
func workspaceModules(repoPath string) []string {
	b, err := os.ReadFile(filepath.Join(repoPath, "go.work"))
	if err != nil {
		return nil
	}
	var out []string
	add := func(s string) {
		s = strings.Trim(strings.TrimSpace(s), "\"`")
		if s == "" || filepath.IsAbs(s) {
			return
		}
		// On Windows /abs/path is not absolute, but it is rooted outside the repository all
		// the same.
		if c := path.Clean(filepath.ToSlash(s)); c != ".." && !strings.HasPrefix(c, "../") && !path.IsAbs(c) {
			out = append(out, c)
		}
	}
	block := false
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		switch {
		case block && line == ")":
			block = false
		case block:
			add(line)
		case line == "use (":
			block = true
		case strings.HasPrefix(line, "use "):
			add(strings.TrimPrefix(line, "use "))
		}
	}
	return out
}

// filesBefore indexes the symbols of the files the diff changed, as they were before
// it. It rebuilds them by applying the diff in reverse to the working tree, writes them
// into a scratch tree with the go.mod each one belongs to, and extracts only those. The
// old versions come back too, keyed by repository-relative path; on failure, the empty
// index and a reason.
func filesBefore(ctx context.Context, req Request) (*locate.Index, map[string][]byte, string) {
	old, err := OldVersions(req.Diff, func(p string) ([]byte, bool) {
		b, err := os.ReadFile(filepath.Join(req.RepoPath, filepath.FromSlash(p)))
		return b, err == nil
	})
	if err != nil {
		return nil, nil, err.Error()
	}
	if len(old) == 0 {
		return locate.NewIndex(nil), old, ""
	}
	tmp, err := os.MkdirTemp("", "enola-tests-before-")
	if err != nil {
		return nil, old, err.Error()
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
			return nil, old, err.Error()
		}
		if mod := nearestGoMod(req.RepoPath, filepath.Dir(rel), probed); mod != "" {
			if _, changed := old[mod]; !changed {
				mods[mod] = true
			}
		}
	}
	for mod := range mods {
		b, err := os.ReadFile(filepath.Join(req.RepoPath, filepath.FromSlash(mod)))
		if err != nil {
			return nil, old, err.Error()
		}
		if err := write(mod, b); err != nil {
			return nil, old, err.Error()
		}
	}
	ff, err := req.Extract(ctx, tmp, req.RepoLabel, files)
	if err != nil {
		return nil, old, err.Error()
	}
	return locate.NewIndex(ff), old, ""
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

// goTree lists the repository's Go files and the directories of its Go modules (those
// holding a go.mod, "." for the root), repository-relative and sorted, from the tree
// rather than the graph: a test file that calls nothing of the repository's has no
// test_ref and may still read a file, and the configuration may ignore a package.
// Directories the go command skips (testdata, vendor, dot and underscore names) are
// skipped too.
func goTree(repoPath string) (files, modules []string) {
	var out []string
	_ = filepath.WalkDir(repoPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != repoPath && (name == "testdata" || name == "vendor" || name == "node_modules" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(repoPath, p)
		if err != nil {
			return nil
		}
		switch {
		case strings.HasSuffix(name, ".go"):
			out = append(out, filepath.ToSlash(rel))
		case name == "go.mod":
			modules = append(modules, filepath.ToSlash(filepath.Dir(rel)))
		}
		return nil
	})
	sort.Strings(out)
	sort.Strings(modules)
	return out, modules
}
