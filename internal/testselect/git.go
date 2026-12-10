package testselect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// ChangeSince is the change from commit to the working tree as one unified diff:
// tracked files as `git diff` gives them, committed or not, and each untracked file
// (not ignored) as added.
func ChangeSince(repo, commit string) (string, error) {
	var b strings.Builder
	out, err := gitRaw(repo, "diff", "--no-renames", "--no-ext-diff", "--no-color", commit)
	if err != nil {
		return "", fmt.Errorf("git diff %s: %w", short(commit), err)
	}
	b.Write(out)
	untracked, err := gitRaw(repo, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", fmt.Errorf("listing untracked files: %w", err)
	}
	for _, p := range bytes.Split(untracked, []byte{0}) {
		if len(p) == 0 {
			continue
		}
		// --no-index exits 1 when the files differ, which an added file always does.
		cmd := exec.Command("git", "-C", repo, "diff", "--no-index", "--no-color", "--", "/dev/null", string(p))
		out, err := cmd.Output()
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
			return "", fmt.Errorf("diffing untracked %s: %w", p, err)
		}
		b.Write(out)
	}
	return b.String(), nil
}

// gitRaw runs git in repo and returns its output untrimmed: a diff's last newline
// belongs to it.
func gitRaw(repo string, args ...string) ([]byte, error) {
	return exec.Command("git", append([]string{"-C", repo}, args...)...).Output()
}

// MergeBase is the commit the current branch left ref at, or, with ref empty,
// the default branch: origin's HEAD, else main, else master.
func MergeBase(repo, ref string) (string, string, error) {
	if _, err := gitOut(repo, "rev-parse", "--git-dir"); err != nil {
		return "", "", fmt.Errorf("%s is not a git repository: pass the change as a diff", repo)
	}
	if ref == "" {
		if head, err := gitOut(repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil && head != "" {
			ref = head
		} else {
			for _, name := range []string{"main", "master"} {
				if _, err := gitOut(repo, "rev-parse", "--verify", "--quiet", name+"^{commit}"); err == nil {
					ref = name
					break
				}
			}
		}
		if ref == "" {
			return "", "", fmt.Errorf("no default branch found (origin/HEAD, main or master): name the base ref")
		}
	}
	if _, err := gitOut(repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return "", "", fmt.Errorf("%s: no such commit or ref in %s", ref, repo)
	}
	mb, err := gitOut(repo, "merge-base", "HEAD", ref)
	if err != nil {
		return "", "", fmt.Errorf("HEAD and %s share no history", ref)
	}
	return mb, ref, nil
}

// BaselineCommit is the commit the pinned baseline was taken at, and a note when
// its tree had uncommitted changes then: they count as part of this change, which
// selects more, never less. baselineDir is where the pinned baseline's artifacts are.
func BaselineCommit(baselineDir string) (string, string, error) {
	raw, err := os.ReadFile(filepath.Join(baselineDir, "receipt.json"))
	if err != nil {
		return "", "", fmt.Errorf("no baseline pinned in %s: pin one, or name the change another way", baselineDir)
	}
	var rc facts.Receipt
	if err := json.Unmarshal(raw, &rc); err != nil {
		return "", "", fmt.Errorf("reading the baseline's receipt: %w", err)
	}
	if rc.Git == nil || rc.Git.Commit == "" {
		return "", "", fmt.Errorf("the pinned baseline records no git commit: pass the change as a diff")
	}
	note := ""
	if rc.Git.Dirty {
		note = "the baseline was pinned over uncommitted changes, which count as part of this change"
	}
	return rc.Git.Commit, note, nil
}

// gitOut runs git in repo and returns its trimmed output.
func gitOut(repo string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

func short(sha string) string {
	if len(sha) > 9 {
		return sha[:9]
	}
	return sha
}
