package command

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// impactRepo writes a repository where main and b.Beta both call a.Alpha.
func impactRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	for path, body := range map[string]string{
		"go.mod":     "module example.com/impact\n\ngo 1.21\n",
		"main.go":    "package main\n\nimport (\n\t\"example.com/impact/pkg/a\"\n\t\"example.com/impact/pkg/b\"\n)\n\nfunc main() {\n\ta.Alpha()\n\tb.Beta()\n}\n",
		"pkg/a/a.go": "package a\n\nfunc Alpha() {}\n",
		"pkg/b/b.go": "package b\n\nimport \"example.com/impact/pkg/a\"\n\nfunc Beta() {\n\ta.Alpha()\n}\n",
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

func runImpactIn(t *testing.T, repo string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	restore := chdir(t, t.TempDir())
	defer restore()
	var out, errOut bytes.Buffer
	code = testRunner().runImpact(context.Background(), append(args, repo), &out, &errOut)
	return out.String(), errOut.String(), code
}

type impactDoc struct {
	Resolution *struct {
		Matched    string            `json:"matched"`
		Candidates []json.RawMessage `json:"candidates"`
	} `json:"resolution"`
	ByDepth map[string][]struct {
		Name  string `json:"name"`
		File  string `json:"file"`
		Line  int    `json:"line"`
		Depth int    `json:"depth"`
	} `json:"by_depth"`
	TotalDependents int `json:"total_dependents"`
	Stats           struct {
		Truncated bool `json:"truncated"`
	} `json:"stats"`
}

func decodeImpact(t *testing.T, stdout string) impactDoc {
	t.Helper()
	var doc impactDoc
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("stdout must be one JSON document and nothing else: %v\n%s", err, stdout)
	}
	return doc
}

func TestImpact_JSONLocatesEveryDependent(t *testing.T) {
	stdout, _, code := runImpactIn(t, impactRepo(t), "--json", "pkg/a.Alpha")
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	doc := decodeImpact(t, stdout)
	if doc.TotalDependents != 2 {
		t.Errorf("total_dependents = %d, want 2 (main and Beta both call Alpha)", doc.TotalDependents)
	}
	where := map[string]string{}
	for _, n := range doc.ByDepth["1"] {
		if n.Depth != 1 || n.Line == 0 {
			t.Errorf("dependent %q: depth %d line %d, want depth 1 and a line", n.Name, n.Depth, n.Line)
		}
		where[n.Name] = n.File
	}
	if where["example.com/impact/pkg/b.Beta"] != "pkg/b/b.go" {
		t.Errorf("Beta should be a depth-1 dependent in pkg/b/b.go; got %v", where)
	}
	if len(where) != 2 {
		t.Errorf("depth 1 = %v, want main and Beta", where)
	}
}

func TestImpact_SummaryCountsAndListLocates(t *testing.T) {
	repo := impactRepo(t)

	stdout, _, code := runImpactIn(t, repo, "pkg/a.Alpha")
	if code != 0 {
		t.Fatalf("summary exit = %d, want 0", code)
	}
	for _, want := range []string{"2 total dependents", "by kind:", "by depth:", "modules with the most dependents:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("summary should contain %q; got:\n%s", want, stdout)
		}
	}

	stdout, _, code = runImpactIn(t, repo, "--list", "--include-forward", "pkg/b.Beta")
	if code != 0 {
		t.Fatalf("list exit = %d, want 0", code)
	}
	if !strings.Contains(stdout, "depth 1 (1):\n  example.com/impact.main (symbol)  main.go:") {
		t.Errorf("--list should name Beta's caller with its file and line; got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "what the target depends on:") || !strings.Contains(stdout, "example.com/impact/pkg/a.Alpha (symbol)  pkg/a/a.go:") {
		t.Errorf("--include-forward should list what Beta depends on; got:\n%s", stdout)
	}
}

func TestImpact_NodeCapKeepsTheTotalExact(t *testing.T) {
	// The cap counts the target, so 2 leaves room for one dependent.
	stdout, _, code := runImpactIn(t, impactRepo(t), "--json", "--max-nodes", "2", "pkg/a.Alpha")
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	doc := decodeImpact(t, stdout)
	listed := 0
	for _, nodes := range doc.ByDepth {
		listed += len(nodes)
	}
	if listed != 1 || doc.TotalDependents != 2 || !doc.Stats.Truncated {
		t.Errorf("listed %d, total %d, truncated %v; want 1 listed of an exact 2, flagged truncated",
			listed, doc.TotalDependents, doc.Stats.Truncated)
	}
}

// The footer says how many dependents the breakdown covers, which is what was kept
// under the cap, beside the exact total.
func TestImpact_SummaryFooterCountsWhatIsShown(t *testing.T) {
	stdout, _, code := runImpactIn(t, impactRepo(t), "--max-nodes", "2", "pkg/a.Alpha")
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if want := "cover the 1 dependents --max-nodes allowed; the total of 2 is exact."; !strings.Contains(stdout, want) {
		t.Errorf("summary should end with %q; got:\n%s", want, stdout)
	}
}

// An empty list that exits 0 would tell a script the change is safe.
func TestImpact_UnresolvedTargetIsNotAnEmptyAnswer(t *testing.T) {
	repo := impactRepo(t)

	stdout, stderr, code := runImpactIn(t, repo, "--json", "a")
	if code != 2 {
		t.Errorf("ambiguous target: exit = %d, want 2", code)
	}
	doc := decodeImpact(t, stdout)
	if doc.Resolution == nil || doc.Resolution.Matched != "" || len(doc.Resolution.Candidates) == 0 {
		t.Errorf("the document must still carry the candidates to choose from; got:\n%s", stdout)
	}
	if len(doc.ByDepth) != 0 {
		t.Errorf("nothing was traversed, so nothing may be listed; got %v", doc.ByDepth)
	}
	if !strings.Contains(stderr, "nothing was traversed") {
		t.Errorf("stderr must say why; got:\n%s", stderr)
	}

	// A miss is still one JSON document: a script reading stdout could not tell an
	// empty stdout from a crash.
	stdout, stderr, code = runImpactIn(t, repo, "--json", "NoSuchSymbolAnywhere")
	if code != 2 {
		t.Errorf("unmatched target: exit = %d, want 2", code)
	}
	var miss struct {
		Resolution struct {
			Query      string            `json:"query"`
			Candidates []json.RawMessage `json:"candidates"`
		} `json:"resolution"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(stdout), &miss); err != nil || miss.Resolution.Query != "NoSuchSymbolAnywhere" ||
		miss.Resolution.Candidates == nil || !strings.Contains(miss.Error, "no facts matching") {
		t.Errorf("unmatched target: stdout must be a JSON document naming the miss; got %v\n%s", err, stdout)
	}
	if !strings.Contains(stderr, "no facts matching") {
		t.Errorf("stderr must name the miss; got:\n%s", stderr)
	}
}

// A caller added since the snapshot must not be missing from the answer.
func TestImpact_ReadsACurrentSnapshotAndNeverAStaleOne(t *testing.T) {
	repo := impactRepo(t)
	func() {
		restore := chdir(t, t.TempDir())
		defer restore()
		tgt := testRunner().resolveTarget(repo)
		if _, err := tgt.engine.GenerateSnapshot(context.Background(), tgt.repoPaths[0], false); err != nil {
			t.Fatal(err)
		}
		if err := tgt.engine.WriteArtifacts(tgt.repoPaths[0]); err != nil {
			t.Fatal(err)
		}
	}()

	stdout, stderr, code := runImpactIn(t, repo, "--json", "pkg/a.Alpha")
	if code != 0 || !strings.Contains(stderr, "reading the snapshot written") {
		t.Fatalf("a snapshot matching the tree should be read, not regenerated; exit %d, stderr:\n%s", code, stderr)
	}
	if doc := decodeImpact(t, stdout); doc.TotalDependents != 2 {
		t.Errorf("total_dependents from the snapshot = %d, want 2", doc.TotalDependents)
	}

	gamma := "package b\n\nimport \"example.com/impact/pkg/a\"\n\nfunc Gamma() {\n\ta.Alpha()\n}\n"
	if err := os.WriteFile(filepath.Join(repo, "pkg/b/gamma.go"), []byte(gamma), 0o644); err != nil {
		t.Fatal(err)
	}
	// A snapshot without insights is not what a regenerate would produce.
	if err := os.Remove(filepath.Join(repo, ".enola", "insights.json")); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = runImpactIn(t, repo, "--json", "pkg/a.Alpha")
	if code != 0 || !strings.Contains(stderr, "taking a snapshot for this run") {
		t.Fatalf("a snapshot without insights must be regenerated, and say so; exit %d, stderr:\n%s", code, stderr)
	}

	stdout, stderr, code = runImpactIn(t, repo, "--json", "pkg/a.Alpha")
	if code != 0 || strings.Contains(stderr, "reading the snapshot written") {
		t.Fatalf("a tree that moved must be regenerated; exit %d, stderr:\n%s", code, stderr)
	}
	if doc := decodeImpact(t, stdout); doc.TotalDependents != 3 {
		t.Errorf("total_dependents after adding a caller = %d, want 3 (the stale snapshot says 2)", doc.TotalDependents)
	}
}

// Each of these would otherwise answer something other than what was asked.
func TestImpact_UsageErrors(t *testing.T) {
	repo := impactRepo(t)
	for name, args := range map[string][]string{
		"no target":                   nil,
		"--json with --list":          {"--json", "--list", "x"},
		"flag after the target":       {"pkg/a.Alpha", repo, "--json"},
		"unquoted scoped target":      {"kind:symbol", "Alpha", repo},
		"--max-depth out of range":    {"--max-depth", "50", "x"},
		"--max-nodes out of range":    {"--max-nodes", "0", "x"},
		"--max-depth zero, not unset": {"--max-depth", "0", "x"},
	} {
		var out, errOut bytes.Buffer
		if code := testRunner().runImpact(context.Background(), args, &out, &errOut); code != 2 {
			t.Errorf("%s: exit = %d, want 2", name, code)
		}
		if out.Len() != 0 {
			t.Errorf("%s: a usage error writes nothing to stdout; got %q", name, out.String())
		}
	}
}

// A config is any file that exists, whatever its extension, as for every other command.
func TestImpact_LastArgumentIsAConfigWithoutAYAMLExtension(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "enola.conf")
	if err := os.WriteFile(cfg, []byte("repo: '"+filepath.ToSlash(impactRepo(t))+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		targets []string
		want    int
	}{
		{[]string{"pkg/a.Alpha"}, 2},
		{[]string{"pkg/a.Alpha", "pkg/b.Beta"}, 2},
	} {
		stdout, stderr, code := runImpactIn(t, cfg, append([]string{"--json"}, tc.targets...)...)
		if code != 0 {
			t.Fatalf("%v: exit = %d, stderr:\n%s", tc.targets, code, stderr)
		}
		if doc := decodeImpact(t, stdout); doc.TotalDependents != tc.want {
			t.Errorf("%v: total_dependents = %d, want %d", tc.targets, doc.TotalDependents, tc.want)
		}
	}
}

// A review starts from a diff, which names files. A file is answered from the
// symbols it declares, and the report says that is what it did.
func TestImpact_FilePathReportsItsSymbols(t *testing.T) {
	stdout, _, code := runImpactIn(t, impactRepo(t), "--list", "pkg/a/a.go")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stdout:\n%s", code, stdout)
	}
	for _, want := range []string{"pkg/a/a.go is a file, not a node; this is the impact of the", "example.com/impact/pkg/b.Beta (symbol)  pkg/b/b.go:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("--list on a file should contain %q; got:\n%s", want, stdout)
		}
	}
}

// A package target is seeded with its own symbols, and the walk resolves no single
// node: the summary used to dereference that missing resolution and panic. It now
// says what was walked and lists the importing packages first, at every depth the
// import chain reaches, whatever --max-depth bounds the symbol walk to.
func TestImpact_PackageListsItsImporters(t *testing.T) {
	repo := impactRepo(t)
	for _, mode := range [][]string{nil, {"--list"}, {"--max-depth", "1"}} {
		stdout, stderr, code := runImpactIn(t, repo, append(mode, "pkg/a")...)
		if code != 0 {
			t.Fatalf("%v: exit = %d, want 0; stderr:\n%s", mode, code, stderr)
		}
		for _, want := range []string{"pkg/a is a package; its 1 own symbols", "dependent packages (2; 2 direct):", "pkg/b"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("%v: impact on a package should contain %q; got:\n%s", mode, want, stdout)
			}
		}
	}
}

// Two files declaring one name are one node; both text forms say whose dependents these
// are, for an exact target and a guessed one, and the JSON lists the declarations.
func TestImpactTextSaysThatANameIsShared(t *testing.T) {
	repo := t.TempDir()
	for path, body := range map[string]string{
		"package.json": "{\"name\": \"x\"}\n",
		"src/a.js":     "export function helper() { return 1 }\n",
		"src/a.ts":     "export function helper() { return 2 }\nexport function go() { return helper() }\n",
	} {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const note = "2 declarations share this name (function src/a.js:1, function src/a.ts:1); the graph holds them as one node, so the dependents below are those of all of them.\n"
	for _, args := range [][]string{{"src.helper"}, {"--list", "src.helper"}, {"--list", "file:src/a.ts helper"}} {
		out, errOut, code := runImpactIn(t, repo, args...)
		if code != 0 || strings.Count(out, note) != 1 {
			t.Errorf("%q: exit %d, stdout:\n%s\nstderr:\n%s", args, code, out, errOut)
		}
	}
	if out, _, _ := runImpactIn(t, repo, "src.go"); strings.Contains(out, "declarations share") {
		t.Errorf("a name with one declaration is said to be shared:\n%s", out)
	}
	out, _, _ := runImpactIn(t, repo, "--json", "src.helper")
	var doc struct {
		Declarations []json.RawMessage `json:"target_declarations"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Declarations) != 2 || strings.Contains(out, "share this name") {
		t.Errorf("json (%v): %s", err, out)
	}
}

// A snapshot that cannot be read is still one JSON document on stdout with --json.
func TestImpact_JSONWhenTheGraphCannotBeLoaded(t *testing.T) {
	var out, errOut bytes.Buffer
	code := testRunner().runImpact(context.Background(), []string{"--json", "--facts", filepath.Join(t.TempDir(), "missing"), "Alpha"}, &out, &errOut)
	if code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	var doc struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.Error == "" {
		t.Errorf("stdout must be a JSON document with the error; got %v\n%s\nstderr: %s", err, out.String(), errOut.String())
	}
}

// --at answers from a recorded revision: a symbol removed since still has the
// dependents it had then.
func TestImpact_AtAnswersARecordedRevision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := impactRepo(t)
	record := func() {
		t.Helper()
		restore := chdir(t, t.TempDir())
		defer restore()
		tgt := testRunner().resolveTarget(repo)
		if _, err := tgt.engine.GenerateSnapshot(context.Background(), tgt.repoPaths[0], false); err != nil {
			t.Fatal(err)
		}
		if err := tgt.engine.WriteArtifacts(tgt.repoPaths[0]); err != nil {
			t.Fatal(err)
		}
	}

	if _, stderr, code := runImpactIn(t, repo, "--at", "HEAD", "pkg/a.Alpha"); code != 2 || !strings.Contains(stderr, "--at needs a recorded history") {
		t.Fatalf("no history: exit %d, stderr:\n%s", code, stderr)
	}
	record()
	for path, body := range map[string]string{"pkg/a/a.go": "package a\n\nfunc Gamma() {}\n", "pkg/b/b.go": "package b\n\nfunc Beta() {}\n"} {
		if err := os.WriteFile(filepath.Join(repo, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	record()

	if _, stderr, code := runImpactIn(t, repo, "pkg/a.Alpha"); code != 2 {
		t.Fatalf("the working tree no longer has Alpha: exit %d, stderr:\n%s", code, stderr)
	}
	stdout, stderr, code := runImpactIn(t, repo, "--json", "--at", "HEAD~1", "pkg/a.Alpha")
	if code != 0 {
		t.Fatalf("exit = %d, stderr:\n%s", code, stderr)
	}
	if doc := decodeImpact(t, stdout); doc.TotalDependents != 2 {
		t.Fatalf("total_dependents = %d, want 2:\n%s", doc.TotalDependents, stdout)
	}
	if !strings.Contains(stdout, `"revision"`) {
		t.Errorf("the JSON must say which revision answered:\n%s", stdout)
	}
	if !strings.Contains(stderr, "answering against revision") {
		t.Errorf("stderr must say which revision answered:\n%s", stderr)
	}
}

func TestImpact_AtTakesNoStoredSnapshot(t *testing.T) {
	_, stderr, code := runImpactIn(t, impactRepo(t), "--at", "HEAD", "--facts", t.TempDir(), "Alpha")
	if code != 2 || !strings.Contains(stderr, "it takes no --at") {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr)
	}
}
