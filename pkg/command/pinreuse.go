package command

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/enola-labs/enola/internal/diff"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/intent"
	"github.com/enola-labs/enola/pkg/bootstrap"
)

// snapshotIsCurrent reports whether the graph's on-disk snapshot describes every
// member's working tree under this build and config, so a pin can freeze what is
// already there. It reads metas, never the facts: the decision is a few hashes per
// member, not a reload of the union. A cluster's members are read from its own
// directory (members.json over the cluster's meta), one repository from its own
// output dir. Any doubt, including a member with no snapshot or a meta without file
// hashes, answers no. The provider set is not compared here: CurrentMeta describes a
// run that has not happened, so it cannot say which providers will run, and an equal
// config hash already proves the same providers are configured.
func snapshotIsCurrent(eng *bootstrap.Engine, repoPaths []string) (string, string) {
	newest := ""
	union := ""
	graphDir := eng.GraphDir(repoPaths)
	if gone := membersDropped(graphDir, repoPaths); gone != "" {
		return "", gone
	}
	for _, repoPath := range repoPaths {
		name := filepath.Base(repoPath)
		var meta *facts.SnapshotMeta
		var err error
		if len(repoPaths) > 1 {
			meta, err = engine.ReadMemberMeta(graphDir, repoPath)
		} else {
			meta, err = readSnapshotMeta(graphDir)
		}
		if err != nil {
			return "", name + " holds no snapshot"
		}
		current := eng.CurrentMeta(repoPath)
		if current == nil {
			return "", name + " could not be described"
		}
		if meta.ConfigHash != current.ConfigHash {
			return "", name + "'s snapshot was written under another config"
		}
		if kinds := metaBlockingKinds(*meta, *current); len(kinds) > 0 {
			return "", name + "'s snapshot is not comparable with this build: " + string(kinds[0])
		}
		drift, err := eng.DriftFromMeta(repoPath, *meta)
		if err != nil {
			return "", name + ": " + err.Error()
		}
		if drift.Unknown {
			return "", name + "'s snapshot carries no file hashes"
		}
		if drift.Count() > 0 {
			return "", name + " moved since its snapshot: " + drift.Summary(3)
		}
		if union == "" {
			union = meta.SnapshotID
		} else if meta.SnapshotID != union {
			return "", name + " holds a different union than the first member (a fan-out that did not finish)"
		}
		if meta.GeneratedAt > newest {
			newest = meta.GeneratedAt
		}
	}
	if newest == "" {
		return "", "no members"
	}
	return newest, ""
}

// membersDropped names the members the snapshot in dir measured that repoPaths does
// not, as the gate would decline them (union_membership), or "" when there are none.
// A configured cluster directory outlives its member list, so a config that dropped a
// member finds the union that measured it there, while every member it still names
// matches its tree. The per-member checks cannot see a member they were never asked
// about; members.json can.
func membersDropped(dir string, repoPaths []string) string {
	c := membershipComparability(dir, repoPaths)
	if c.Comparable {
		return ""
	}
	return fmt.Sprintf("the snapshot in %s is not comparable with this config: %s (%s)",
		dir, diff.WarnUnionMembership, strings.Join(c.Warnings, "; "))
}

// membershipComparability is the union arm for the snapshot in dir against
// repoPaths, read from its members.json. A directory without one is a single
// repository's and compares clean.
func membershipComparability(dir string, repoPaths []string) diff.Comparability {
	members, err := engine.ReadMembersMeta(dir)
	if err != nil {
		return diff.CompareMembership(nil, nil)
	}
	label := func(path string) string {
		if m, ok := members[path]; ok && m.RepoLabel != "" {
			return m.RepoLabel
		}
		return filepath.Base(path)
	}
	var base, cur []string
	for path := range members {
		base = append(base, label(path))
	}
	for _, p := range repoPaths {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		cur = append(cur, label(p))
	}
	return diff.CompareMembership(base, cur)
}

// restoreFreshSnapshot loads the graph's on-disk snapshot in place of the one the
// caller was about to generate, and returns when it was written. Unless a generate
// would arrive at that snapshot it says why not, and the caller generates as before:
//
//   - It is current, as snapshotIsCurrent has it for a pin.
//   - Its repository is clean, at the commit the snapshot recorded, and was clean when
//     the snapshot was taken. The hashes cover the files the walk indexes, and a
//     generate reads more than those: a test file the ignore list keeps out of the
//     index is still read for what it references, and no hash says it changed. With
//     nothing modified or untracked on either side, every file git tracks is the
//     commit's, which is the rule shouldAutoPin already skips a pin on. The commit
//     matters besides: what is graded against the snapshot asks git which files
//     changed between the two sides' commits.
//   - It was taken at this path. A checkout that was moved, or is reached by another
//     spelling of its path, still holds the snapshot of where it was, and a generate
//     records where it is: the verdict names the repository by that.
//   - It was not written before the baseline it is about to be compared with
//     (baselineAt, empty when there is none), a pair the diff declines as inverted
//     and a snapshot taken for the run never forms.
//   - The declaration it compiled is the one the repository declares now. A generate
//     reads that from the working tree whether or not git tracks it.
//
// The declaration is compared with what the restore loaded, so a snapshot refused for
// it stays loaded until the caller's generate replaces it.
//
// A directory git does not hold, a config that walks what git ignores or runs
// providers, and a cluster are generated as before: nothing here vouches for all they
// read.
func restoreFreshSnapshot(eng *bootstrap.Engine, repoPaths []string, baselineAt string) (string, string) {
	if len(repoPaths) != 1 {
		return "", "a cluster is snapshotted for each run"
	}
	cfg := eng.Config()
	if !cfg.GitignoreEnabled() || len(cfg.Providers) > 0 {
		return "", "this config reads what neither a hash nor a commit vouches for"
	}
	repoPath := repoPaths[0]
	name := filepath.Base(repoPath)
	if _, stale := snapshotIsCurrent(eng, repoPaths); stale != "" {
		return "", stale
	}
	meta, err := readSnapshotMeta(eng.GraphDir(repoPaths))
	if err != nil {
		return "", name + " holds no snapshot"
	}
	now := engine.GitState(repoPath, cfg.Output.Dir)
	if meta.Git == nil || now == nil {
		return "", name + " is not in git, which is what vouches for the files no hash covers"
	}
	if *meta.Git != *now {
		return "", name + " is in another git state than its snapshot recorded"
	}
	if now.Dirty {
		return "", name + " has uncommitted changes, and no hash covers every file a generate reads"
	}
	if abs, err := filepath.Abs(repoPath); err != nil || meta.RepoPath != abs {
		return "", name + "'s snapshot was taken at another path"
	}
	if writtenBefore(meta.GeneratedAt, baselineAt) {
		return "", name + "'s snapshot was written before the baseline"
	}
	if err := bootstrap.RestoreSnapshot(eng, repoPaths); err != nil {
		return "", "the snapshot on disk could not be read: " + err.Error()
	}
	if moved := declarationMoved(eng, repoPath, meta.RepoLabel); moved != "" {
		return "", name + " " + moved
	}
	return meta.GeneratedAt, ""
}

// writtenBefore reports whether the snapshot written at snapshotAt predates the
// baseline written at baselineAt. Like the diff's own inverted-pair arm, it answers no
// when either time is missing or unparseable, and for the same second.
func writtenBefore(snapshotAt, baselineAt string) bool {
	snapshot, err := time.Parse(time.RFC3339, snapshotAt)
	if err != nil {
		return false
	}
	baseline, err := time.Parse(time.RFC3339, baselineAt)
	if err != nil {
		return false
	}
	return snapshot.Before(baseline)
}

// declarationMoved says how the declaration the restored graph compiled differs from
// the one repoPath declares now, or "" when it does not. Both are compared as the
// intent facts a declaration compiles to, which is all the explainers read of one,
// so a comment or a reordered key is no difference and a rule that moved is.
func declarationMoved(eng *bootstrap.Engine, repoPath, label string) string {
	if label == "" {
		label = filepath.Base(repoPath)
	}
	fromFile, err := intent.LoadRepoFile(repoPath)
	if err != nil {
		return "declares something this build cannot read: " + err.Error()
	}
	declared, err := factPrints(intent.CompileFacts(intent.Resolve(fromFile, eng.Config().Intent[label])))
	if err != nil {
		return "declares something that cannot be compared: " + err.Error()
	}
	var held []facts.Fact
	for f := range eng.Store().OfKind(facts.KindIntent) {
		// A page's intent facts are extracted from a walked file, which the hashes
		// already cover. A declaration's cite the file that declared them.
		if file := f.IdentityFile(); file == intent.RepoFileName || path.Dir(file) == intent.ConstraintsDirName {
			held = append(held, f)
		}
	}
	compiled, err := factPrints(held)
	if err != nil {
		return "holds a declaration that cannot be compared: " + err.Error()
	}
	if !slices.Equal(declared, compiled) {
		return "declares something else than its snapshot compiled"
	}
	return ""
}

// factPrints is each fact as one comparable string, sorted. Props go through JSON,
// so a fact read back from facts.jsonl prints as the fact it was compiled from.
func factPrints(ff []facts.Fact) ([]string, error) {
	out := make([]string, 0, len(ff))
	for _, f := range ff {
		props, err := json.Marshal(f.Props)
		if err != nil {
			return nil, err
		}
		out = append(out, f.Name+"\x00"+f.IdentityFile()+"\x00"+string(props))
	}
	sort.Strings(out)
	return out, nil
}

func readSnapshotMeta(dir string) (*facts.SnapshotMeta, error) {
	if _, err := os.Stat(filepath.Join(dir, "facts.jsonl")); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "snapshot.meta.json"))
	if err != nil {
		return nil, err
	}
	var meta facts.SnapshotMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}
