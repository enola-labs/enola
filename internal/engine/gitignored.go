package engine

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/enola-labs/enola/internal/clilog"
)

// gitIgnorePattern is what the receipt names as the pattern a path matched when git,
// not an ignore glob, left it out.
const gitIgnorePattern = "(.gitignore)"

// gitIgnored is the set of untracked paths git ignores in the repository at repoPath,
// repository-relative and forward-slash. A directory git ignores whole is listed once,
// with a trailing slash, and the walk prunes it there.
//
// It asks git rather than reading .gitignore files: git also applies
// .git/info/exclude, core.excludesFile, nested .gitignore files and negations, and
// any reimplementation would disagree with it somewhere. Only UNTRACKED paths are
// listed: a tracked file a pattern matches is still versioned, and is still source.
//
// Outside a git repository, without git on PATH, or on any error, the set is empty
// and the snapshot is what it was before this existed. That is logged, never fatal.
type gitIgnored struct {
	dirs  map[string]bool // "a/b/" for an ignored directory
	files map[string]bool
}

func listGitIgnored(ctx context.Context, repoPath string) gitIgnored {
	g := gitIgnored{dirs: map[string]bool{}, files: map[string]bool{}}
	if !isGitWorkTree(repoPath) {
		return g
	}
	// A directory its enclosing repository ignores whole, such as a vendored checkout
	// under an ignored vendor/, is indexed because it was asked for. git cannot list
	// inside it (it fails, or answers "./"), and leaving all of it out would index
	// nothing; so nothing is left out, and nothing is logged on every snapshot.
	if ignoredByEnclosingRepo(repoPath) {
		return g
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// precomposeunicode off: on macOS git otherwise prints a decomposed (NFD) file name
	// composed, and the walk, which reads names as stored, would never match it.
	cmd := exec.CommandContext(ctx, "git", "-C", repoPath, "-c", "core.quotepath=off", "-c", "core.precomposeunicode=false",
		"ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		clilog.Warnf("[engine] could not ask git which paths it ignores in %s, so none are left out: %v %s",
			repoPath, err, strings.TrimSpace(stderr.String()))
		return g
	}
	for _, p := range bytes.Split(out, []byte{0}) {
		if len(p) == 0 {
			continue
		}
		s := string(p)
		if strings.HasSuffix(s, "/") {
			g.dirs[s] = true
		} else {
			g.files[s] = true
		}
	}
	return g
}

// match reports whether the walk should leave relPath out. relPath is the walk's
// forward-slash, repository-relative path, without a trailing slash.
func (g gitIgnored) match(relPath string, isDir bool) bool {
	if isDir {
		return g.dirs[relPath+"/"]
	}
	return g.files[relPath]
}

// isGitWorkTree reports whether repoPath is inside a git work tree. A subdirectory
// counts: git ls-files run there lists paths relative to it, under the enclosing
// repository's rules, which are the rules its files are versioned under.
func isGitWorkTree(repoPath string) bool {
	out, err := exec.Command("git", "-C", repoPath, "rev-parse", "--is-inside-work-tree").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// ignoredByEnclosingRepo reports whether repoPath is a subdirectory its repository's
// ignore rules leave out.
func ignoredByEnclosingRepo(repoPath string) bool {
	prefix, err := exec.Command("git", "-C", repoPath, "rev-parse", "--show-prefix").Output()
	if err != nil || strings.TrimSpace(string(prefix)) == "" {
		return false
	}
	return exec.Command("git", "-C", repoPath, "check-ignore", "-q", ".").Run() == nil
}
