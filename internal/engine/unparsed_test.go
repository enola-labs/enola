package engine_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/testutil/testpath"
	"github.com/enola-labs/enola/pkg/bootstrap"
)

func readUnparsed(t *testing.T, dir string) map[string]facts.UnparsedFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "unparsed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]facts.UnparsedFile{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		var u facts.UnparsedFile
		if err := json.Unmarshal(sc.Bytes(), &u); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out[u.File] = u
	}
	return out
}

func unparsedRepo(t *testing.T) (string, *bootstrap.Engine) {
	t.Helper()
	home := t.TempDir()
	testpath.SetHome(t, home)
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "app.py"), "def ok():\n    return 1\n")
	// Ruby is the extractor that reports a file its parser read only in part.
	writeFile(t, filepath.Join(repo, "broken.rb"), "class Kept\n  def run\n  end\nend\n\ndef (\n")
	writeFile(t, filepath.Join(repo, "notes.rb"), "# commentary only\n")
	writeFile(t, filepath.Join(repo, "logo.bin"), "\x00\x01\n")
	writeFile(t, filepath.Join(repo, "trace.log"), "noise\n")
	cfg := config.Default()
	cfg.Ignore = append(cfg.Ignore, "*.log")
	eng, err := bootstrap.NewEngineFromConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return repo, eng
}

// unparsed.jsonl names each file the census counts as not parsed whole, with its
// bucket and cause, and the receipt vouches for it like every other artifact.
func TestUnparsed_NamesEveryFileNotParsedWhole(t *testing.T) {
	repo, eng := unparsedRepo(t)
	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatal(err)
	}
	dir := eng.GraphDir([]string{repo})
	got := readUnparsed(t, dir)

	if u := got["notes.rb"]; u.Bucket != facts.UnparsedSkipped || u.Cause == "" {
		t.Errorf("notes.rb = %+v, want skipped with a cause", u)
	}
	if u := got["logo.bin"]; u.Bucket != facts.UnparsedExcludedByKind || u.Kind != ".bin" {
		t.Errorf("logo.bin = %+v, want excluded_by_kind .bin", u)
	}
	if u := got["broken.rb"]; u.Bucket != facts.UnparsedPartial || u.Cause == "" {
		t.Errorf("broken.rb = %+v, want partial with the parse error", u)
	}
	for _, f := range []string{"app.py", "trace.log"} {
		if u, ok := got[f]; ok {
			t.Errorf("%s listed as %+v: parsed files and ignored files are not listed", f, u)
		}
	}

	rcpt := eng.Snapshot().Meta
	census := rcpt.Census
	if want := census.SkippedWithCause + census.ExcludedByKind + 1; len(got) != want {
		t.Errorf("%d lines, want %d: every skipped and excluded file plus the partial one", len(got), want)
	}
	meta, err := os.ReadFile(filepath.Join(dir, "snapshot.meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		OutputHashes map[string]string `json:"output_hashes"`
	}
	if err := json.Unmarshal(meta, &m); err != nil {
		t.Fatal(err)
	}
	if m.OutputHashes["unparsed.jsonl"] == "" {
		t.Error("output_hashes does not vouch for unparsed.jsonl")
	}
}

// A graph restored without the lists is written without the file, and an earlier
// write's file is removed: a list that is not the graph's would read as "every other
// file was parsed".
func TestUnparsed_NotWrittenFromARestoreWithoutLists(t *testing.T) {
	repo, eng := unparsedRepo(t)
	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatal(err)
	}
	dir := eng.GraphDir([]string{repo})

	_, restored := unparsedRepo(t)
	if err := bootstrap.RestoreSnapshot(restored, []string{repo}); err != nil {
		t.Fatal(err)
	}
	if err := restored.WriteArtifacts(repo); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "unparsed.jsonl")); !os.IsNotExist(err) {
		t.Errorf("unparsed.jsonl survived a write that had no lists: %v", err)
	}

	// Restored with the lists, as a refresh restores, it is written back whole.
	if _, err := eng.GenerateSnapshot(context.Background(), repo, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.WriteArtifacts(repo); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "unparsed.jsonl"))
	_, again := unparsedRepo(t)
	again.SetRestoreDocTexts(true)
	if err := bootstrap.RestoreSnapshot(again, []string{repo}); err != nil {
		t.Fatal(err)
	}
	if err := again.WriteArtifacts(repo); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "unparsed.jsonl"))
	if err != nil || len(before) == 0 || !bytes.Equal(before, after) {
		t.Errorf("restored with its lists, the file changed (err %v):\n%s\n---\n%s", err, before, after)
	}
}
