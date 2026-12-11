package engine

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/config"
)

// gitRepoFixture writes files under a new git repository and commits the ones in
// tracked; the rest stay untracked. Global and system git config are kept out, so
// a developer's own excludes file cannot change the answer.
func gitRepoFixture(t *testing.T, files map[string]string, tracked ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	root := t.TempDir()
	writeTree(t, root, files)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	// -f: a tracked file may be one a pattern matches, which is the point of one case.
	git(append([]string{"add", "-f"}, tracked...)...)
	git("commit", "-q", "-m", "init")
	return root
}

func walkWith(t *testing.T, root string, cfg *config.Config) ([]string, walkSkips) {
	t.Helper()
	eng, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	files, _, _, skips, err := eng.walkRepo(context.Background(), root)
	if err != nil {
		t.Fatalf("walkRepo: %v", err)
	}
	for i := range files {
		files[i] = filepath.ToSlash(files[i])
	}
	slices.Sort(files)
	return files, skips
}

// A gitignored data folder was indexed: enola read no .gitignore, so the only way to
// keep it out was an ignore glob, and writing one dropped every built-in glob (see
// config.mergeIgnore). Git's answer is used now, for directories and single files,
// while a tracked file stays in even where a pattern matches it.
func TestWalkRepo_LeavesOutWhatGitIgnores(t *testing.T) {
	root := gitRepoFixture(t, map[string]string{
		".gitignore":          "data/\n*.local.ts\nkept.ts\n",
		"src/app.ts":          "export const a = 1\n",
		"src/env.local.ts":    "export const b = 2\n",
		"src/kept.ts":         "export const c = 3\n",
		"data/seed/users.ts":  "export const d = 4\n",
		"data/seed/orders.ts": "export const e = 5\n",
	}, ".gitignore", "src/app.ts", "src/kept.ts")

	files, skips := walkWith(t, root, config.Default())

	want := []string{".gitignore", "src/app.ts", "src/kept.ts"}
	if !slices.Equal(files, want) {
		t.Errorf("files = %v, want %v (data/ and src/env.local.ts are gitignored; src/kept.ts is tracked)", files, want)
	}
	// The receipt names what git left out, and data/ once, as a directory: its files
	// are never visited.
	for _, want := range []string{"data/ (glob: " + gitIgnorePattern + ")", "src/env.local.ts (glob: " + gitIgnorePattern + ")"} {
		if !slices.Contains(skips.sample, want) {
			t.Errorf("skip sample %v lacks %q", skips.sample, want)
		}
	}
	for _, s := range skips.sample {
		if s == "data/seed/ (glob: "+gitIgnorePattern+")" || s == "data/seed/users.ts (glob: "+gitIgnorePattern+")" {
			t.Errorf("%q recorded: data/ should have been pruned whole", s)
		}
	}
}

func TestWalkRepo_RespectGitignoreOff(t *testing.T) {
	root := gitRepoFixture(t, map[string]string{
		".gitignore":         "data/\n",
		"src/app.ts":         "export const a = 1\n",
		"data/seed/users.ts": "export const d = 4\n",
	}, ".gitignore", "src/app.ts")

	cfg := config.Default()
	off := false
	cfg.RespectGitignore = &off
	files, _ := walkWith(t, root, cfg)

	if !slices.Contains(files, "data/seed/users.ts") {
		t.Errorf("files = %v: with respect_gitignore false the gitignored folder is indexed", files)
	}
}

// Outside a git repository nothing changes: there is no git answer to apply.
func TestWalkRepo_NoGitRepositoryLeavesWalkAlone(t *testing.T) {
	files, _, _ := walkFixture(t, config.Default().Ignore, map[string]string{
		".gitignore":         "data/\n",
		"src/app.ts":         "export const a = 1\n",
		"data/seed/users.ts": "export const d = 4\n",
	})
	if !slices.Contains(files, filepath.FromSlash("data/seed/users.ts")) {
		t.Errorf("files = %v: a .gitignore outside a git repository is not read", files)
	}
}

// A gitignored file is not offered to detection: an untracked local project file says
// nothing about what the repository is written in.
func TestWalkRepo_GitignoredFileIsNotADetectionMarker(t *testing.T) {
	root := gitRepoFixture(t, map[string]string{
		".gitignore":      "*.csproj\n",
		"src/app.ts":      "export const a = 1\n",
		"local.csproj":    "<Project/>\n",
		"tracked.csproj2": "x\n",
	}, ".gitignore", "src/app.ts", "tracked.csproj2")
	eng, err := New(config.Default())
	if err != nil {
		t.Fatal(err)
	}
	_, _, allNames, _, err := eng.walkRepo(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(allNames, "local.csproj") {
		t.Errorf("a gitignored file was offered to detection: %v", allNames)
	}
	if !slices.Contains(allNames, "tracked.csproj2") {
		t.Errorf("a tracked file is missing from detection: %v", allNames)
	}
}

// A directory its enclosing repository ignores whole is indexed as asked, with nothing
// left out and no warning: git cannot list inside it.
func TestWalkRepo_DirectoryTheEnclosingRepoIgnores(t *testing.T) {
	root := gitRepoFixture(t, map[string]string{
		".gitignore":          "vendor/\n",
		"vendor/lib/a.ts":     "export const a = 1\n",
		"vendor/lib/b.ts":     "export const b = 1\n",
		"vendor/lib/.keep":    "",
		"src/app.ts":          "export const c = 1\n",
		"vendor/lib/sub/c.ts": "export const d = 1\n",
	}, ".gitignore", "src/app.ts")
	lib := filepath.Join(root, "vendor", "lib")
	if !ignoredByEnclosingRepo(lib) {
		t.Fatal("vendor/lib is not reported as ignored by its enclosing repository")
	}
	files, skips := walkWith(t, lib, config.Default())
	if want := []string{".keep", "a.ts", "b.ts", "sub/c.ts"}; !slices.Equal(files, want) || skips.count != 0 {
		t.Errorf("files %v, %d skipped; want %v and none skipped", files, skips.count, want)
	}
	if ignoredByEnclosingRepo(root) || ignoredByEnclosingRepo(filepath.Join(root, "src")) {
		t.Error("the repository root or a tracked directory was reported as ignored")
	}
}

// On macOS a decomposed (NFD) file name is printed composed by git unless told not to,
// and the walk, reading names as stored, then never matched it.
func TestWalkRepo_LeavesOutAGitignoredDecomposedName(t *testing.T) {
	nfd := "ü.ts" // ü, decomposed
	root := gitRepoFixture(t, map[string]string{
		".gitignore": "local/\n*.gen.ts\n" + nfd + "\n",
		"src/app.ts": "export const a = 1\n",
		"src/" + nfd: "export const b = 1\n",
	}, ".gitignore", "src/app.ts")
	files, _ := walkWith(t, root, config.Default())
	for _, f := range files {
		if strings.HasSuffix(f, ".ts") && f != "src/app.ts" {
			t.Errorf("the gitignored %q was indexed: %v", f, files)
		}
	}
}

// Only the repository's own .gitignore files count. .git/info/exclude and the user's
// core.excludesFile differ from machine to machine, and honouring them indexed
// different files from the same commit on two machines.
func TestWalkRepo_IgnoresPerMachineExcludes(t *testing.T) {
	root := gitRepoFixture(t, map[string]string{
		".gitignore":      "*.log\n",
		"src/app.ts":      "export const a = 1\n",
		"src/local.ts":    "export const b = 1\n",
		"src/mine.ts":     "export const c = 1\n",
		"scratch/note.ts": "export const d = 1\n",
		"src/out.log":     "x\n",
	}, ".gitignore", "src/app.ts")
	writeTree(t, root, map[string]string{".git/info/exclude": "src/local.ts\n"})
	global := filepath.Join(t.TempDir(), "excludes")
	writeTree(t, filepath.Dir(global), map[string]string{"excludes": "mine.ts\nscratch/\n"})
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	writeTree(t, filepath.Dir(cfg), map[string]string{"gitconfig": "[core]\n\texcludesFile = " + global + "\n"})
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)

	files, _ := walkWith(t, root, config.Default())
	for _, want := range []string{"scratch/note.ts", "src/local.ts", "src/mine.ts"} {
		if !slices.Contains(files, want) {
			t.Errorf("%s, left out only by a per-machine exclude, is missing: %v", want, files)
		}
	}
	if slices.Contains(files, "src/out.log") {
		t.Errorf("src/out.log, which .gitignore names, was indexed: %v", files)
	}
	scratch := filepath.Join(root, "scratch")
	if ignoredByEnclosingRepo(scratch) {
		t.Error("a directory only the global excludes file names was reported as ignored by the repository")
	}
}
