package server_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/pkg/bootstrap"
)

// twoRepos lays out two copies of go_sample in one root, api and web, each with a
// symbol only it declares.
func twoRepos(t *testing.T) (root, api, web string) {
	t.Helper()
	root = t.TempDir()
	src := filepath.Join("..", "engine", "testdata", "repos", "go_sample")
	api = filepath.Join(root, "api")
	web = filepath.Join(root, "web")
	for _, dst := range []string{api, web} {
		if err := os.Rename(copyTree(t, src, t.TempDir()), dst); err != nil {
			t.Fatal(err)
		}
	}
	addSymbol(t, api, "OnlyInAPI")
	addSymbol(t, web, "OnlyInWeb")
	return root, api, web
}

// A session's graph is unloaded; another session then rebuilds the same repository
// changed, which rewrites its artifacts. The first session must not be served that
// snapshot as its own graph: its call is refused, and generate_snapshot gives it a
// graph of the tree as it is now.
func TestServePool_UnloadedGraphIsNotReloadedFromAnotherSnapshot(t *testing.T) {
	root, api, _ := twoRepos(t)
	s := startServedAt(t, bootstrap.ServeOptions{MemoryBudget: 1}, root, api) // every graph is over it
	a, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	a.generate(t, api)
	addSymbol(t, api, "AddedLater")
	b.generate(t, api)

	res := a.call(t, "query_facts", map[string]any{"name": "AddedLater", "kind": "symbol", "output_mode": "summary"})
	if !res.IsError {
		t.Fatalf("the session was answered from another session's snapshot of api:\n%s", text(res))
	}
	if !strings.Contains(text(res), "another snapshot") || !strings.Contains(text(res), "generate_snapshot") {
		t.Errorf("the refusal does not say why or what to do:\n%s", text(res))
	}

	a.generate(t, api)
	if !a.has(t, "AddedLater") {
		t.Error("after generate_snapshot the session does not see the tree as it is")
	}
}

// A session's graph of one repository is unloaded; another session indexes that
// repository linked with a second one. The cluster's graph is written to its own
// directory, so the repository's own artifacts still hold the first session's graph,
// and its next call is answered from it.
func TestServePool_ClusterLeavesAMembersGraphItsOwn(t *testing.T) {
	root, api, web := twoRepos(t)
	s := startServedAt(t, bootstrap.ServeOptions{MemoryBudget: 1}, root, api) // every graph is over it
	a, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	a.generate(t, api)
	if res := b.call(t, "generate_snapshot", map[string]any{"repo_paths": []string{api, web}}); res.IsError {
		t.Fatal(text(res))
	}
	if a.has(t, "OnlyInWeb") {
		t.Error("the session that indexed api alone was answered from the api+web graph")
	}
	if !a.has(t, "OnlyInAPI") {
		t.Error("the session that indexed api alone lost its graph")
	}
}

// A session keeps the snapshot it built after another session rebuilds the same
// repository changed: two graphs, one only that session holds. The budget counts that
// one too and unloads it, where it used to be invisible to the pool and held forever.
func TestServePool_BudgetCountsGraphsOnlySessionsHold(t *testing.T) {
	for _, tc := range []struct {
		budget   int64
		wantHeld int
	}{{0, 2}, {1, 0}} {
		s := startServed(t, bootstrap.ServeOptions{MemoryBudget: tc.budget})
		a, err := s.connect(t, testToken)
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.connect(t, testToken)
		if err != nil {
			t.Fatal(err)
		}
		a.generate(t, s.repo)
		addSymbol(t, s.repo, "Changed")
		b.generate(t, s.repo)
		if st := s.pool.Stats(); st.Held != tc.wantHeld {
			t.Errorf("budget %d: %d graphs held, want %d: %+v", tc.budget, st.Held, tc.wantHeld, st)
		}
	}
}

// A graph reused after a commit that changed no file is current for the new HEAD. That
// is still so after the budget unloads it and it is read back from artifacts that
// record the commit it was built at, and each session keeps its own baseline.
func TestServePool_UnloadKeepsTheReuseBaseline(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	const unloaded = "reloaded from disk"
	for _, tc := range []struct {
		name string
		// edit changes api while its graph is unloaded.
		edit func(t *testing.T, api string)
		want string
	}{
		{"Unchanged", func(*testing.T, string) {}, ""},
		{"UncommittedEdit", func(t *testing.T, api string) { addSymbol(t, api, "Later") }, "uncommitted changes"},
		{"Commit", advanceHead, "commit moved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, api, web := startOneGraphBudget(t)
			a, b, c := connectTo(t, s), connectTo(t, s), connectTo(t, s)
			a.generate(t, api)
			c.generate(t, api)
			advanceHead(t, api)
			if out := a.generate(t, api); !strings.Contains(out, "Reused the graph") {
				t.Fatalf("expected graph reuse: %s", out)
			}
			b.generate(t, web)
			if st := s.pool.Stats(); st.Evictions != 1 {
				t.Fatalf("api was not unloaded: %+v", st)
			}
			tc.edit(t, api)

			// No query of a's since the reuse: a cached notice would hide the reload's.
			got := a.freshness(t)
			if !strings.Contains(got, unloaded) {
				t.Fatalf("api was not reloaded: %q", got)
			}
			if stale := strings.Contains(got, "may be stale"); stale != (tc.want != "") || !strings.Contains(got, tc.want) {
				t.Errorf("notice after the reload = %q, want %q", got, tc.want)
			}
			// c never verified the new HEAD, so a's baseline must not reach it.
			if got := c.freshness(t); !strings.Contains(got, "another session holds") || !strings.Contains(got, "commit moved") {
				t.Errorf("the other session's notice = %q, want its copy and commit moved", got)
			}
		})
	}
}

// The same, for the session handed the copy another session has already reloaded.
func TestServePool_SharedReloadKeepsTheReuseBaseline(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	s, api, web := startOneGraphBudget(t)
	a, b, c := connectTo(t, s), connectTo(t, s), connectTo(t, s)
	a.generate(t, api)
	c.generate(t, api)
	advanceHead(t, api)
	a.generate(t, api)
	b.generate(t, web)

	if got := c.freshness(t); !strings.Contains(got, "reloaded from disk") || !strings.Contains(got, "commit moved") {
		t.Errorf("the reloading session's notice = %q, want commit moved", got)
	}
	if got := a.freshness(t); !strings.Contains(got, "another session holds") || strings.Contains(got, "may be stale") {
		t.Errorf("the reusing session's notice = %q, want its copy and nothing stale", got)
	}
}

// startOneGraphBudget serves two git repositories, api and web, under a budget that
// holds either graph and not both.
func startOneGraphBudget(t *testing.T) (s *served, api, web string) {
	t.Helper()
	root, api, web := twoRepos(t)
	initServedRepo(t, api)
	initServedRepo(t, web)
	sized := startServedAt(t, bootstrap.ServeOptions{}, root, api)
	// A session each: a second repository in one session is appended to the first.
	connectTo(t, sized).generate(t, api)
	connectTo(t, sized).generate(t, web)
	both := sized.pool.Stats().ResidentBytes
	return startServedAt(t, bootstrap.ServeOptions{MemoryBudget: both - 1}, root, api), api, web
}

func connectTo(t *testing.T, s *served) *session {
	t.Helper()
	sess, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

// freshness is the notice a query answers with, "" when there is none.
func (s *session) freshness(t *testing.T) string {
	t.Helper()
	notice, _ := s.locateAlpha(t).Meta["enola/freshness"].(string)
	return notice
}
