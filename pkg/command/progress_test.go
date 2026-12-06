package command

import (
	"testing"

	"github.com/enola-labs/enola/internal/engine"
)

func TestStatusLineSingleRepository(t *testing.T) {
	tr := &statusTracker{total: 1, repos: map[string]engine.Progress{}}
	for _, c := range []struct {
		p    engine.Progress
		want string
	}{
		{engine.Progress{Repo: "/r/augur", Found: 650, Stages: 4}, "extracting 0/650 files"},
		{engine.Progress{Repo: "/r/augur", Extractor: "go", Extracted: 412, Found: 650, Stages: 4}, "extracting 412/650 files"},
		{engine.Progress{Repo: "/r/augur", Extracted: 650, Found: 650, Stages: 4}, "linking"},
		{engine.Progress{Repo: "/r/augur", Stage: "linking", Extracted: 650, Found: 650, Done: 2, Stages: 4}, "running explainers"},
		{engine.Progress{Repo: "/r/augur", Stage: "explainers", Extracted: 650, Found: 650, Done: 3, Stages: 4}, "rendering"},
	} {
		tr.repos[c.p.Repo] = c.p
		if got := tr.line(c.p); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.p, got, c.want)
		}
	}
}

func TestStatusLineCluster(t *testing.T) {
	tr := &statusTracker{total: 3, repos: map[string]engine.Progress{}}
	step := func(p engine.Progress, want string) {
		t.Helper()
		tr.repos[p.Repo] = p
		if got := tr.line(p); got != want {
			t.Errorf("%+v: got %q, want %q", p, got, want)
		}
	}
	step(engine.Progress{Repo: "/r/a", Found: 10, Stages: 1}, "0/3 extracted · a: extracting 0/10 files")
	// The last repository, extracted ahead of its turn: not linking yet.
	step(engine.Progress{Repo: "/r/c", Extracted: 5, Found: 5, Stages: 4}, "1/3 extracted · c: extracted")
	step(engine.Progress{Repo: "/r/a", Stage: "providers", Extracted: 10, Found: 10, Done: 1, Stages: 1}, "2/3 extracted · a: extracted")
	step(engine.Progress{Repo: "/r/b", Extracted: 7, Found: 7, Stages: 1}, "3/3 extracted · b: extracted")
	step(engine.Progress{Repo: "/r/c", Stage: "linking", Extracted: 5, Found: 5, Done: 2, Stages: 4}, "3/3 extracted · cluster: running explainers")
}
