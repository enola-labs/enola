package command

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enola-labs/enola/internal/testutil/testpath"

	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/providerspec"
	"github.com/enola-labs/enola/pkg/bootstrap"
)

func writeGoRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	for path, body := range map[string]string{
		"go.mod":     "module testmod\n\ngo 1.21\n",
		"pkg/a/a.go": "package a\n\nfunc A() {}\n",
		"pkg/b/b.go": "package b\n\nimport \"testmod/pkg/a\"\n\nfunc B() { a.A() }\n",
	} {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

// A pin right after a generate freezes the snapshot on disk; a pin after a file moved
// does not get to, and neither does a pin over a dir that never held a snapshot.
func TestSnapshotIsCurrent_OnlyWhenEveryMemberMatchesItsTree(t *testing.T) {
	repoA, repoB := writeGoRepo(t), writeGoRepo(t)
	cfgPath := filepath.Join(t.TempDir(), "mcp-arch.yaml")
	if err := os.WriteFile(cfgPath, []byte("repo: "+repoA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	eng, _, err := bootstrap.NewEngine(bootstrap.Options{ConfigPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	repos := []string{repoA, repoB}

	if _, stale := snapshotIsCurrent(eng, repos); stale == "" {
		t.Fatal("a dir with no snapshot read as current")
	}

	if _, err := eng.GenerateCluster(context.Background(), repos, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteGraph(); err != nil {
		t.Fatal(err)
	}
	if _, stale := snapshotIsCurrent(eng, repos); stale != "" {
		t.Fatalf("a snapshot just written for an unchanged tree did not read as current: %s", stale)
	}

	// A member the cluster's directory does not describe has no snapshot there.
	membersPath := filepath.Join(eng.GraphDir(repos), engine.MembersMetaFile)
	raw, err := os.ReadFile(membersPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(membersPath, []byte(strings.ReplaceAll(string(raw), jsonBody(repoB), jsonBody(repoB+"-elsewhere"))), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stale := snapshotIsCurrent(eng, repos); stale == "" {
		t.Fatal("a member missing from the cluster's directory still read as current")
	}
	if err := os.WriteFile(membersPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(repoB, "pkg", "a", "a.go"), []byte("package a\n\nfunc A() {}\n\nfunc A2() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stale := snapshotIsCurrent(eng, repos); stale == "" {
		t.Fatal("a moved file in one member still read as current")
	}
}

// A cluster directory set in the config outlives the member list. When the config
// drops a member, the directory still holds the union that measured it, and the
// members the config still names all match their trees. Reusing it would pin a
// baseline the gate then refuses on union_membership.
func TestSnapshotIsCurrent_RefusesASnapshotHoldingAMemberTheConfigDropped(t *testing.T) {
	repoA, repoB, repoC := writeGoRepo(t), writeGoRepo(t), writeGoRepo(t)
	clusterDir := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "mcp-arch.yaml")
	cfg := "repos: [" + repoA + ", " + repoB + ", " + repoC + "]\noutput:\n  cluster_dir: " + clusterDir + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	eng, _, err := bootstrap.NewEngine(bootstrap.Options{ConfigPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	all := []string{repoA, repoB, repoC}
	if _, err := eng.GenerateCluster(context.Background(), all, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteGraph(); err != nil {
		t.Fatal(err)
	}
	kept := []string{repoA, repoB}
	if eng.GraphDir(kept) != eng.GraphDir(all) {
		t.Fatalf("the two member sets must share the configured directory, or this test proves nothing: %s vs %s",
			eng.GraphDir(kept), eng.GraphDir(all))
	}
	if _, stale := snapshotIsCurrent(eng, all); stale != "" {
		t.Fatalf("the full member set must still read as current: %s", stale)
	}
	_, stale := snapshotIsCurrent(eng, kept)
	if stale == "" {
		t.Fatal("a snapshot holding a member the config no longer names read as current")
	}
	if !strings.Contains(stale, "union_membership") || !strings.Contains(stale, filepath.Base(repoC)) {
		t.Errorf("stale = %q, want it to name union_membership and the dropped member", stale)
	}
}

// jsonBody is p as it is written inside a JSON string, without the quotes.
func jsonBody(p string) string { return strings.Trim(testpath.JSON(p), `"`) }

// engineFor is a new engine under the config at cfgPath, holding nothing: what a
// command starts with.
func engineFor(t *testing.T, cfgPath string) *bootstrap.Engine {
	t.Helper()
	eng, _, err := bootstrap.NewEngine(bootstrap.Options{ConfigPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// writeSnapshot generates repo's snapshot under the config at cfgPath and writes it,
// as `enola --generate` does, and returns how many facts it holds.
func writeSnapshot(t *testing.T, cfgPath, repo string) int {
	t.Helper()
	eng := engineFor(t, cfgPath)
	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteGraph(); err != nil {
		t.Fatal(err)
	}
	return eng.Store().Count()
}

func configFor(t *testing.T, body string) string {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "mcp-arch.yaml")
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

// commitAll commits everything in repo, starting the repository when there is none.
// git ignores enola's own output from the first commit on, so the tree it leaves is
// clean.
func commitAll(t *testing.T, repo, message string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		gitIn(t, repo, "init", "-q", "-b", "main")
		exclude := filepath.Join(repo, ".git", "info", "exclude")
		if err := os.WriteFile(exclude, []byte(".enola/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", message)
}

// The snapshot on disk stands in for a generate only while it is the one a generate
// would arrive at, and never for one older than the baseline it would be graded
// against.
func TestRestoreFreshSnapshot_OnlyWhenAGenerateWouldArriveAtIt(t *testing.T) {
	repo := writeGoRepo(t)
	commitAll(t, repo, "base")
	cfgPath := configFor(t, "repo: "+repo+"\n")
	repos := []string{repo}

	if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), repos, ""); stale == "" {
		t.Fatal("a repository with no snapshot was restored")
	}

	written := writeSnapshot(t, cfgPath, repo)
	eng := engineFor(t, cfgPath)
	at, stale := restoreFreshSnapshot(eng, repos, "")
	if stale != "" {
		t.Fatalf("a snapshot just written for an unchanged tree was not restored: %s", stale)
	}
	if got := eng.Store().Count(); got != written {
		t.Errorf("restored %d facts, the snapshot was written with %d", got, written)
	}
	if snap := eng.Snapshot(); snap == nil || snap.Meta.GeneratedAt != at {
		t.Errorf("the engine does not hold the snapshot written %s", at)
	}

	// The diff declines a current side that predates its baseline. The same second is
	// not earlier, and a baseline that records no time is compared without one.
	writtenAt, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatalf("the snapshot's time %q: %v", at, err)
	}
	later := writtenAt.Add(time.Second).UTC().Format(time.RFC3339)
	if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), repos, later); !strings.Contains(stale, "before the baseline") {
		t.Errorf("a snapshot older than its baseline was restored, or refused for another reason: %q", stale)
	}
	for _, baselineAt := range []string{at, writtenAt.Add(-time.Hour).UTC().Format(time.RFC3339), "not a time"} {
		if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), repos, baselineAt); stale != "" {
			t.Errorf("against a baseline written %q the snapshot was not restored: %s", baselineAt, stale)
		}
	}

	// Under another config the same clean tree at the same commit would generate
	// another snapshot. Only snapshotIsCurrent says so.
	other := configFor(t, "repo: "+repo+"\nexplainers: [cycles]\n")
	if _, stale := restoreFreshSnapshot(engineFor(t, other), repos, ""); !strings.Contains(stale, "another config") {
		t.Errorf("a snapshot written under another config was restored, or refused for another reason: %q", stale)
	}

	if err := os.WriteFile(filepath.Join(repo, "pkg", "a", "a.go"), []byte("package a\n\nfunc A() {}\n\nfunc A2() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	moved := engineFor(t, cfgPath)
	if _, stale := restoreFreshSnapshot(moved, repos, ""); stale == "" {
		t.Fatal("a snapshot of a tree that has moved was restored")
	}
	if moved.Store().Count() != 0 {
		t.Error("a refused snapshot was loaded all the same")
	}
}

// A cluster is generated as before, its own snapshot being current or not.
func TestRestoreFreshSnapshot_LeavesAClusterToBeGenerated(t *testing.T) {
	repos := []string{writeGoRepo(t), writeGoRepo(t)}
	for _, repo := range repos {
		commitAll(t, repo, "base")
	}
	cfgPath := configFor(t, "repo: "+repos[0]+"\n")
	eng := engineFor(t, cfgPath)
	if _, err := eng.GenerateCluster(context.Background(), repos, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteGraph(); err != nil {
		t.Fatal(err)
	}
	if _, stale := snapshotIsCurrent(engineFor(t, cfgPath), repos); stale != "" {
		t.Fatalf("the cluster's snapshot is not current, so refusing it proves nothing: %s", stale)
	}
	restored := engineFor(t, cfgPath)
	if _, stale := restoreFreshSnapshot(restored, repos, ""); stale == "" {
		t.Error("a cluster was restored: only one repository is")
	}
	if restored.Store().Count() != 0 {
		t.Error("the refused cluster was loaded all the same")
	}
}

// backdateSnapshot rewrites when the snapshot in dir says it was written to an hour
// earlier. The hashes, the config and the build it records stay as they are, so it is
// still current: only older.
func backdateSnapshot(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "snapshot.meta.json")
	meta, err := readSnapshotMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339, meta.GeneratedAt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	earlier := strings.Replace(string(raw), meta.GeneratedAt, at.Add(-time.Hour).UTC().Format(time.RFC3339), 1)
	if earlier == string(raw) {
		t.Fatalf("%s does not hold the time it was read with", path)
	}
	if err := os.WriteFile(path, []byte(earlier), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A generate reads files no hash covers: a test file the ignore list keeps out of the
// index is read for what it references. Only a tree that is clean at the snapshot's
// commit, and was clean when the snapshot was taken, is known to hold the same ones.
func TestRestoreFreshSnapshot_OnlyOnACleanTreeAtTheSnapshotsCommit(t *testing.T) {
	const calls = "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { A() }\n"
	const skips = "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Skip() }\n"
	repo := writeGoRepo(t)
	writeFiles(t, repo, map[string]string{"pkg/a/a_test.go": calls})
	commitAll(t, repo, "base")
	cfgPath := configFor(t, "repo: "+repo+"\n")
	repos := []string{repo}

	restored := func(why string) {
		t.Helper()
		if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), repos, ""); stale != "" {
			t.Fatalf("%s: the snapshot was not restored: %s", why, stale)
		}
	}
	refused := func(why, reason string) {
		t.Helper()
		if _, stale := snapshotIsCurrent(engineFor(t, cfgPath), repos); stale != "" {
			t.Fatalf("%s: a hash moved, so this case proves nothing: %s", why, stale)
		}
		if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), repos, ""); !strings.Contains(stale, reason) {
			t.Errorf("%s: the snapshot was restored, or refused for another reason: %q", why, stale)
		}
	}

	writeSnapshot(t, cfgPath, repo)
	restored("a clean tree at the snapshot's commit")

	// The test stops calling what it tested. No hash moves: the file is not indexed.
	writeFiles(t, repo, map[string]string{"pkg/a/a_test.go": skips})
	refused("a test file edited since a snapshot of the clean tree", "git state")

	// The snapshot of that dirty tree, and nothing changed since. Another edit to the
	// test file would look exactly like this.
	writeSnapshot(t, cfgPath, repo)
	refused("a dirty tree, as dirty as when it was snapshotted", "uncommitted changes")

	// The edit is taken back: clean at the same commit, with a snapshot of the edit.
	writeFiles(t, repo, map[string]string{"pkg/a/a_test.go": calls})
	refused("a clean tree whose snapshot was taken dirty", "git state")

	writeSnapshot(t, cfgPath, repo)
	restored("the clean tree, snapshotted again")
	commitAll(t, repo, "nothing")
	refused("the same files one commit on", "git state")
}

// What neither a hash nor a commit vouches for is generated as before: a directory
// that is not in git, a config that walks what git ignores, a config with providers.
func TestRestoreFreshSnapshot_LeavesWhatNothingVouchesFor(t *testing.T) {
	loose := writeGoRepo(t)
	cfgPath := configFor(t, "repo: "+loose+"\n")
	writeSnapshot(t, cfgPath, loose)
	if _, stale := snapshotIsCurrent(engineFor(t, cfgPath), []string{loose}); stale != "" {
		t.Fatalf("the snapshot is not current, so refusing it proves nothing: %s", stale)
	}
	if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), []string{loose}, ""); !strings.Contains(stale, "not in git") {
		t.Errorf("a directory outside git was restored, or refused for another reason: %q", stale)
	}

	repo := writeGoRepo(t)
	commitAll(t, repo, "base")
	walksIgnored := configFor(t, "repo: "+repo+"\nrespect_gitignore: false\n")
	writeSnapshot(t, walksIgnored, repo)
	if _, stale := snapshotIsCurrent(engineFor(t, walksIgnored), []string{repo}); stale != "" {
		t.Fatalf("the snapshot is not current, so refusing it proves nothing: %s", stale)
	}
	if _, stale := restoreFreshSnapshot(engineFor(t, walksIgnored), []string{repo}, ""); !strings.Contains(stale, "vouches for") {
		t.Errorf("under a config that walks what git ignores the snapshot was restored, or refused for another reason: %q", stale)
	}

	withProvider := engineFor(t, configFor(t, "repo: "+repo+"\n"))
	withProvider.Config().Providers = append(withProvider.Config().Providers, providerspec.Spec{Name: "types", Command: []string{"provide"}})
	if _, stale := restoreFreshSnapshot(withProvider, []string{repo}, ""); !strings.Contains(stale, "vouches for") {
		t.Errorf("under a config with a provider the snapshot was restored, or refused for another reason: %q", stale)
	}
}

// A checkout that moves takes its snapshot along, and the snapshot still says where it
// was taken. A generate would record the new path, and the verdict names the
// repository by it. The remote is what keeps the two paths comparable at all: without
// one snapshotIsCurrent already answers different_repo.
func TestRestoreFreshSnapshot_RefusesASnapshotTakenAtAnotherPath(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "shop")
	writeFiles(t, repo, map[string]string{
		"go.mod":     "module testmod\n\ngo 1.21\n",
		"pkg/a/a.go": "package a\n\nfunc A() {}\n",
	})
	commitAll(t, repo, "base")
	gitIn(t, repo, "remote", "add", "origin", "https://example.com/acme/shop.git")
	writeSnapshot(t, configFor(t, "repo: "+repo+"\n"), repo)
	if _, stale := restoreFreshSnapshot(engineFor(t, configFor(t, "repo: "+repo+"\n")), []string{repo}, ""); stale != "" {
		t.Fatalf("the snapshot was not restored where it was taken: %s", stale)
	}

	moved := filepath.Join(parent, "store")
	if err := os.Rename(repo, moved); err != nil {
		t.Fatal(err)
	}
	cfgPath := configFor(t, "repo: "+moved+"\n")
	if _, stale := snapshotIsCurrent(engineFor(t, cfgPath), []string{moved}); stale != "" {
		t.Fatalf("the moved checkout's snapshot is not current, so refusing it proves nothing: %s", stale)
	}
	if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), []string{moved}, ""); !strings.Contains(stale, "another path") {
		t.Errorf("a snapshot taken at another path was restored, or refused for another reason: %q", stale)
	}
}

// git does not vouch for a declaration it ignores, and a generate reads one from the
// working tree all the same. The snapshot's compiled declaration is compared with the
// one the tree declares now.
func TestRestoreFreshSnapshot_RefusesAnotherDeclaration(t *testing.T) {
	const declared = "layers:\n  - {name: web, paths: [\"web/**\"]}\n  - {name: storage, paths: [\"storage/**\"]}\n"
	repo := t.TempDir()
	writeFiles(t, repo, map[string]string{
		"go.mod":       "module example.com/shop\n\ngo 1.22\n",
		"web/w.go":     "package web\n\nimport \"example.com/shop/storage\"\n\nfunc Serve() int { return storage.Read() }\n",
		"storage/s.go": "package storage\n\nfunc Read() int { return 1 }\n",
		".gitignore":   "enola-intent.yaml\nenola/\n",
	})
	commitAll(t, repo, "base")
	writeFiles(t, repo, map[string]string{"enola-intent.yaml": declared})
	cfgPath := configFor(t, "repo: "+repo+"\n")
	repos := []string{repo}
	writeSnapshot(t, cfgPath, repo)

	restored := func(why string) {
		t.Helper()
		if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), repos, ""); stale != "" {
			t.Errorf("%s: the snapshot was not restored: %s", why, stale)
		}
	}
	refused := func(why string) {
		t.Helper()
		if _, stale := snapshotIsCurrent(engineFor(t, cfgPath), repos); stale != "" {
			t.Fatalf("%s: a hash moved, so this case proves nothing about the declaration: %s", why, stale)
		}
		if _, stale := restoreFreshSnapshot(engineFor(t, cfgPath), repos, ""); !strings.Contains(stale, "declares") {
			t.Errorf("%s: the snapshot was restored, or refused for another reason: %q", why, stale)
		}
	}

	restored("the declaration the snapshot compiled")
	writeFiles(t, repo, map[string]string{"enola-intent.yaml": "# the same layers, said with a comment\n" + declared})
	restored("a comment, which compiles to the same declaration")

	writeFiles(t, repo, map[string]string{"enola-intent.yaml": "layers:\n  - {name: storage, paths: [\"storage/**\"]}\n  - {name: web, paths: [\"web/**\"]}\n"})
	refused("two layers swapped")

	if err := os.Remove(filepath.Join(repo, "enola-intent.yaml")); err != nil {
		t.Fatal(err)
	}
	refused("the declaration deleted")

	writeFiles(t, repo, map[string]string{
		"enola-intent.yaml":            declared,
		"enola/constraints/extra.yaml": "components:\n  - name: web\n    match: [\"web/**\"]\n",
	})
	refused("a constraints file added")

	writeFiles(t, repo, map[string]string{"enola/constraints/extra.yaml": "components: [\n"})
	refused("a declaration that does not parse")
}
