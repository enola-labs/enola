package touched

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A scratch directory a walk left behind is removed by the next walk once its
// heartbeat is old; one whose walk is still beating is left alone, and so is
// anything else in the temp directory.
func TestRemoveStaleScratch(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now()
	mk := func(name string, beatAt time.Time, heartbeat bool) string {
		dir := filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Join(dir, "repo"), 0o755); err != nil {
			t.Fatal(err)
		}
		target := dir
		if heartbeat {
			target = filepath.Join(dir, heartbeatName)
			if err := os.WriteFile(target, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(target, beatAt, beatAt); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	stale := mk(scratchPrefix+"1", now.Add(-2*time.Hour), true)
	live := mk(scratchPrefix+"2", now.Add(-time.Minute), true)
	oldNoBeat := mk(scratchPrefix+"3", now.Add(-48*time.Hour), false)
	other := mk("something-else", now.Add(-48*time.Hour), false)

	removeStaleScratch(tmp, now)
	for dir, want := range map[string]bool{stale: false, live: true, oldNoBeat: false, other: true} {
		if _, err := os.Stat(dir); (err == nil) != want {
			t.Errorf("%s exists %v, want %v", filepath.Base(dir), err == nil, want)
		}
	}
}

// An interrupt stops a commit's files being written rather than waiting for all of them.
func TestWriteBlobsStopsWhenCancelled(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) []byte {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oid := string(git("hash-object", "-w", "a.txt"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := writeBlobs(ctx, repo, t.TempDir(), []change{{mode: "100644", oid: oid[:40], path: "a.txt"}}, false)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("writeBlobs with a cancelled context returned %v", err)
	}
}
