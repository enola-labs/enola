package touched

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	scratchPrefix = "enola-touched-"
	heartbeatName = ".enola-touched-alive"
	// staleAfter is how long a scratch directory's heartbeat may be silent before another
	// run removes it. A walk beats after every commit, and no commit takes this long.
	staleAfter = time.Hour
)

// beat marks the scratch directory as in use, now.
func beat(scratch string) {
	path := filepath.Join(scratch, heartbeatName)
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		_ = os.WriteFile(path, nil, 0o644)
	}
}

// removeStaleScratch removes the scratch directories walks left behind in tmp: a walk
// killed outright, or by a signal it does not handle, never runs its own cleanup, and
// its copy of the repository stays in the temp directory. A directory is left alone
// while its heartbeat is recent, so a walk running beside this one keeps its tree.
func removeStaleScratch(tmp string, now time.Time) {
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), scratchPrefix) {
			continue
		}
		dir := filepath.Join(tmp, e.Name())
		info, err := os.Stat(filepath.Join(dir, heartbeatName))
		if err != nil {
			// No heartbeat: a walk from before heartbeats, or one that has only just
			// created its directory. The directory's own time decides.
			if info, err = os.Stat(dir); err != nil {
				continue
			}
		}
		if now.Sub(info.ModTime()) > staleAfter {
			_ = os.RemoveAll(dir)
		}
	}
}
