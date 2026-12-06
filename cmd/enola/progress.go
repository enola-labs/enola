package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/engine"
)

// withStatus returns ctx under which the snapshot's progress keeps the status
// line of a quiet run current: which repository is being extracted and how far,
// how many of a cluster's are done, then which stage the run is in. A run that
// is not quiet gets ctx unchanged, and its log says all of this already.
func withStatus(ctx context.Context, repoPaths []string) context.Context {
	if !clilog.Active() {
		return ctx
	}
	t := &statusTracker{total: len(repoPaths), repos: map[string]engine.Progress{}}
	return engine.WithProgress(ctx, t.report)
}

// statusTracker turns progress reports, which arrive from every repository a
// cluster extracts at once, into one line.
type statusTracker struct {
	mu    sync.Mutex
	total int
	repos map[string]engine.Progress // the latest report of each repository
}

func (t *statusTracker) report(p engine.Progress) {
	t.mu.Lock()
	t.repos[p.Repo] = p
	line := t.line(p)
	t.mu.Unlock()
	clilog.Update("%s", line)
}

// line describes the run as of the report p, the latest.
func (t *statusTracker) line(p engine.Progress) string {
	what := progressDetail(p)
	if t.total < 2 {
		return what
	}
	extracted := 0
	for _, r := range t.repos {
		if r.Stage != "" || (r.Found > 0 && r.Extracted >= r.Found) {
			extracted++
		}
	}
	if extracted > t.total {
		extracted = t.total
	}
	if afterExtraction(p) && p.Stages > 1 {
		// The last turn: its stages run over the whole union, not one repository,
		// and only once every repository is in it. Extracted ahead of its turn, the
		// last repository is only extracted.
		if extracted < t.total {
			what = "extracted"
		} else {
			return fmt.Sprintf("%d/%d extracted · cluster: %s", extracted, t.total, what)
		}
	}
	return fmt.Sprintf("%d/%d extracted · %s: %s", extracted, t.total, filepath.Base(p.Repo), what)
}

// progressDetail says what one repository is doing. A report names the stage
// that FINISHED, so the line names the one after it.
func progressDetail(p engine.Progress) string {
	if !afterExtraction(p) {
		return fmt.Sprintf("extracting %d/%d files", p.Extracted, p.Found)
	}
	if p.Stages <= 1 {
		// A cluster's turn before the last stops after extraction; the last links.
		return "extracted"
	}
	switch p.Stage {
	case "", "providers":
		return "linking"
	case "linking":
		return "running explainers"
	case "explainers":
		return "rendering"
	default:
		return "writing"
	}
}

func afterExtraction(p engine.Progress) bool {
	return p.Stage != "" || p.Extracted >= p.Found
}
