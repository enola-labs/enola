package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/pkg/bootstrap"
)

// writeFile writes body to dir/name and returns the path.
func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// platformFixture lays out the two-repo HTTP client fixture beside a third folder whose
// cluster config names them as ../api and ../consumer, the way a separate platform
// repository holds the config for repositories it does not contain.
func platformFixture(t *testing.T) (config, api, consumer string) {
	t.Helper()
	parent := t.TempDir()
	src := filepath.Join("..", "engine", "testdata", "repos", "go_httpclient_multirepo")
	api = copyTree(t, filepath.Join(src, "api"), parent)
	consumer = copyTree(t, filepath.Join(src, "consumer"), parent)
	platform := filepath.Join(parent, "platform")
	if err := os.MkdirAll(platform, 0o755); err != nil {
		t.Fatal(err)
	}
	config = writeFile(t, platform, "cluster.yaml", "repos:\n  - ../api\n  - ../consumer\n")
	return config, api, consumer
}

// A cluster config file given as repo_path indexes the repositories it lists, as
// `--generate cluster.yaml` does, with the members resolved against the file's own
// directory. It used to be read as a directory and fail on <file>/enola-intent.yaml.
func TestGenerateSnapshot_ClusterConfigFileIndexesTheCluster(t *testing.T) {
	parent := folderOfFixtureRepos(t)
	config := writeFile(t, parent, "cluster.yaml", "repos:\n  - go_sample\n  - ts_sample\n")

	s := startInMemory(t)
	res := s.call(t, "generate_snapshot", map[string]any{"repo_path": config})
	if res.IsError {
		t.Fatalf("generate_snapshot(cluster.yaml) errored: %s", text(res))
	}
	out := text(res)
	for _, want := range []string{
		config + " lists 2 repositories (go_sample, ts_sample), indexed as a cluster",
		"Repositories (2): go_sample (" + filepath.Join(parent, "go_sample") + "), ts_sample (" + filepath.Join(parent, "ts_sample") + ")",
		"Repo labels: go_sample, ts_sample",
		"Multi-repo mode active",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("cluster answer omits %q; got:\n%s", want, out)
		}
	}
	fileCov := text(s.call(t, "coverage_report", map[string]any{}))

	// The folder holding the same config indexes the same cluster.
	folder := startInMemory(t)
	if res := folder.call(t, "generate_snapshot", map[string]any{"repo_path": parent}); res.IsError {
		t.Fatalf("generate_snapshot(folder) errored: %s", text(res))
	}
	if folderCov := text(folder.call(t, "coverage_report", map[string]any{})); folderCov != fileCov {
		t.Errorf("the config file and its folder indexed different clusters.\nfile:\n%s\nfolder:\n%s", fileCov, folderCov)
	}
}

// Members outside the config's folder (../api) resolve against the file, and the graph
// is the one repo_paths builds from the same repositories.
func TestGenerateSnapshot_ClusterConfigFileWithMembersOutsideItsFolder(t *testing.T) {
	config, api, consumer := platformFixture(t)

	s := startInMemory(t)
	res := s.call(t, "generate_snapshot", map[string]any{"repo_path": config})
	if res.IsError {
		t.Fatalf("generate_snapshot(platform/cluster.yaml) errored: %s", text(res))
	}
	if out := text(res); !strings.Contains(out, "Repositories (2): api ("+api+"), consumer ("+consumer+")") {
		t.Errorf("members were not resolved against the config's folder; got:\n%s", out)
	}
	got := crossRepoEdges(t, s)

	set := startInMemory(t)
	if res := set.call(t, "generate_snapshot", map[string]any{"repo_paths": []string{api, consumer}}); res.IsError {
		t.Fatalf("repo_paths: %s", text(res))
	}
	want := crossRepoEdges(t, set)
	if !strings.Contains(want, "consumer") {
		t.Fatalf("fixture produced no cross-repo edge from consumer; got:\n%s", want)
	}
	if got != want {
		t.Errorf("the config file linked differently from repo_paths.\nconfig:\n%s\nrepo_paths:\n%s", got, want)
	}
}

// append=true adds the config's repositories to what is loaded, as repo_paths with
// append=true does: the config is that list written down.
func TestGenerateSnapshot_ClusterConfigFileAppends(t *testing.T) {
	config, api, consumer := platformFixture(t)
	s := startInMemory(t)
	s.snapshot(t) // go_sample

	res := s.call(t, "generate_snapshot", map[string]any{"repo_path": config, "append": true})
	if res.IsError {
		t.Fatalf("append cluster.yaml: %s", text(res))
	}
	if !strings.Contains(text(res), "added to the repositories already loaded") {
		t.Errorf("append answer does not say it kept the store:\n%s", text(res))
	}
	cov := text(s.call(t, "coverage_report", map[string]any{}))
	for _, label := range []string{filepath.Base(s.repo), filepath.Base(api), filepath.Base(consumer)} {
		if !strings.Contains(cov, label) {
			t.Errorf("service %q missing after appending the config; coverage_report:\n%s", label, cov)
		}
	}
}

// A repo_path that names nothing, a file that is not a cluster config, or a config with
// no repos: is refused with the forms that work, and none of them touches the store.
func TestGenerateSnapshot_RepoPathThatIsNoRepositoryIsRefused(t *testing.T) {
	config, api, _ := platformFixture(t)
	dir := filepath.Dir(config)
	plain := writeFile(t, dir, "plain.yaml", "ignore:\n  - \"**/*.md\"\n")
	empty := writeFile(t, dir, "empty.yaml", "repos: []\n")
	source := filepath.Join(api, "server.go")

	s := startInMemory(t)
	s.snapshot(t)
	before := text(s.call(t, "coverage_report", map[string]any{}))

	for name, tc := range map[string]struct {
		args map[string]any
		want []string
	}{
		"missing path":    {map[string]any{"repo_path": filepath.Join(dir, "missing.yaml")}, []string{"does not exist", "repo_paths"}},
		"config no repos": {map[string]any{"repo_path": plain}, []string{"no repos:", "repo_paths", "folder"}},
		"empty repos":     {map[string]any{"repo_path": empty}, []string{"no repos:", "repo_paths"}},
		"source file":     {map[string]any{"repo_path": source}, []string{"is a file", "repo_paths"}},
		"with no_cluster": {map[string]any{"repo_path": config, "no_cluster": true}, []string{"no_cluster"}},
	} {
		res := s.call(t, "generate_snapshot", tc.args)
		out := text(res)
		if !res.IsError {
			t.Errorf("%s: want an error; got:\n%s", name, out)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: error lacks %q:\n%s", name, w, out)
			}
		}
		if strings.Contains(out, "enola-intent.yaml") {
			t.Errorf("%s: error still reads the file as a directory:\n%s", name, out)
		}
	}
	if after := text(s.call(t, "coverage_report", map[string]any{})); after != before {
		t.Errorf("a refused call changed the store:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// A served instance reads a cluster config file inside its roots, and the engine's guard
// still refuses a member it lists outside them, as it does for the folder form.
func TestServe_ClusterConfigFileMemberOutsideRootsIsRefused(t *testing.T) {
	s := startServed(t, bootstrap.ServeOptions{})
	sess, err := s.connect(t, testToken)
	if err != nil {
		t.Fatal(err)
	}
	inside := copyTree(t, filepath.Join("..", "engine", "testdata", "repos", "go_sample"), s.root)
	outside := copyTree(t, filepath.Join("..", "engine", "testdata", "repos", "ts_sample"), t.TempDir())
	config := writeFile(t, s.root, "cluster.yaml", "repos:\n  - "+inside+"\n  - "+outside+"\n")
	res := sess.call(t, "generate_snapshot", map[string]any{"repo_path": config})
	if !res.IsError || !strings.Contains(text(res), "outside the directories this server serves") {
		t.Errorf("a cluster config member outside the roots was indexed (IsError=%v):\n%s", res.IsError, text(res))
	}
}

// A cluster config beside a folder of repositories that lists no repositories (no repos:
// key, or repos: []) is refused rather than read as a valid cluster and made to fall back
// to the working directory — the bug that indexed the cwd and wrote .enola/ there.
func TestGenerateSnapshot_ClusterConfigWithNoReposIsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"no repos key": "cluster_jobs: 2\n",
		"empty repos":  "repos: []\n",
	} {
		t.Run(name, func(t *testing.T) {
			parent := folderOfFixtureRepos(t)
			config := writeFile(t, parent, "cluster.yaml", body)

			s := startInMemory(t)
			s.snapshot(t)
			before := text(s.call(t, "coverage_report", map[string]any{}))

			res := s.call(t, "generate_snapshot", map[string]any{"repo_path": parent})
			out := text(res)
			if !res.IsError {
				t.Fatalf("generate_snapshot(folder with %s cluster.yaml) must error; got:\n%s", name, out)
			}
			for _, want := range []string{config, "lists no repositories", "repos:", "--no-cluster"} {
				if !strings.Contains(out, want) {
					t.Errorf("error lacks %q:\n%s", want, out)
				}
			}
			if after := text(s.call(t, "coverage_report", map[string]any{})); after != before {
				t.Errorf("a refused call changed the store:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}
