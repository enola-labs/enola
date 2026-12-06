package command

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/enola-labs/enola/pkg/bootstrap"
)

// factsFlagHelp is the --facts flag's help, the same on every command that takes it.
const factsFlagHelp = "answer from a stored snapshot instead of the working tree: an output directory holding facts.jsonl, or the file itself"

// storedSnapshotDir is the output directory a --facts argument names: the directory
// itself, or the one holding the facts.jsonl it names.
func storedSnapshotDir(arg string) (string, error) {
	info, err := os.Stat(arg)
	if err != nil {
		return "", fmt.Errorf("--facts %s: %w", arg, err)
	}
	if info.IsDir() {
		if _, err := os.Stat(filepath.Join(arg, "facts.jsonl")); err != nil {
			return "", fmt.Errorf("--facts %s holds no facts.jsonl", arg)
		}
		return arg, nil
	}
	if filepath.Base(arg) != "facts.jsonl" {
		return "", fmt.Errorf("--facts takes an output directory or its facts.jsonl, not %s", arg)
	}
	return filepath.Dir(arg), nil
}

// storedTarget is the engine a --facts command answers with: configured as any command
// is, from the working directory's config, and pointed at no repository.
func (r *Runner) storedTarget() target {
	eng, cfg, err := r.newEngine(bootstrap.Options{ConfigPath: "mcp-arch.yaml"})
	if err != nil {
		r.checkFatal("failed to create engine: %v", err)
	}
	note := "built-in default config"
	if cfg.SourcePath != "" {
		note = "config " + cfg.SourcePath
	}
	return target{engine: eng, configNote: note}
}

// readOnlyTarget is the target a read-only command answers about: a stored snapshot
// when factsArg names one, which takes no repository, and repoArg's otherwise. It
// returns the snapshot's directory, empty for the working tree, and false when the
// arguments cannot be used, having said why.
func (r *Runner) readOnlyTarget(factsArg, repoArg string, say func(string, ...any)) (target, string, bool) {
	if factsArg == "" {
		return r.resolveTarget(repoArg), "", true
	}
	if repoArg != "" {
		say("--facts names the snapshot to answer from; it takes no repository")
		return target{}, "", false
	}
	dir, err := storedSnapshotDir(factsArg)
	if err != nil {
		say("%v", err)
		return target{}, "", false
	}
	return r.storedTarget(), dir, true
}

// loadGraph gives a read-only command its graph. From a stored snapshot when factsDir
// names one; otherwise the snapshot on disk when it matches the working tree, and a
// snapshot taken for this run when it does not. Nothing is written either way.
func (r *Runner) loadGraph(ctx context.Context, tgt target, factsDir string, say func(string, ...any)) error {
	tgt.engine.SetPersistCache(false)
	if factsDir != "" {
		if err := bootstrap.RestoreStoredSnapshot(tgt.engine, factsDir); err != nil {
			return err
		}
		say("answering from the snapshot in %s", factsDir)
		return nil
	}
	// Reuse the snapshot on disk only when it matches the tree, the test `baseline pin` trusts.
	generatedAt, stale := snapshotIsCurrent(tgt.engine, tgt.repoPaths)
	if stale == "" {
		if err := bootstrap.RestoreSnapshot(tgt.engine, tgt.repoPaths); err != nil {
			stale = "the snapshot on disk could not be read: " + err.Error()
		}
	}
	if stale == "" {
		say("reading the snapshot written %s, which matches the working tree", generatedAt)
		return nil
	}
	say("taking a snapshot for this run, %s", stale)
	return snapshotting(ctx, "Snapshotting", tgt.repoPaths, func(ctx context.Context) error {
		_, err := tgt.engine.GenerateCluster(ctx, tgt.repoPaths, false)
		return err
	})
}
