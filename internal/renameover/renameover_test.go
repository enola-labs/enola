package renameover

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// failing returns a rename that fails with err the first n times, then succeeds,
// and the count of calls it took.
func failing(n int, err error) (func(string, string) error, *int) {
	calls := 0
	return func(string, string) error {
		calls++
		if calls <= n {
			return &os.LinkError{Op: "rename", Err: err}
		}
		return nil
	}, &calls
}

// On Windows a rename over a file another handle holds open fails with a permission
// error until the handle closes: it is retried, and the rename lands.
func TestRenameWith_RetriesAPermissionErrorOnWindows(t *testing.T) {
	rn, calls := failing(3, fs.ErrPermission)
	if err := renameWith(rn, true, "a", "b", time.Second); err != nil {
		t.Fatalf("a permission error that clears was not retried: %v", err)
	}
	if *calls != 4 {
		t.Errorf("rename called %d times, want 4", *calls)
	}
}

// A permission error that never clears is returned once the wait runs out.
func TestRenameWith_GivesUpAfterTheWait(t *testing.T) {
	rn, _ := failing(1<<30, fs.ErrPermission)
	start := time.Now()
	err := renameWith(rn, true, "a", "b", 50*time.Millisecond)
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("want the permission error back, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("retried far past the wait: %s", time.Since(start))
	}
}

// Any other error, and every error off Windows, is returned at once.
func TestRenameWith_DoesNotRetryOtherErrors(t *testing.T) {
	rn, calls := failing(1, syscall.ENOENT)
	if err := renameWith(rn, true, "a", "b", time.Second); err == nil || *calls != 1 {
		t.Errorf("a missing file was retried: err %v, %d calls", err, *calls)
	}
	rn, calls = failing(1, fs.ErrPermission)
	if err := renameWith(rn, false, "a", "b", time.Second); err == nil || *calls != 1 {
		t.Errorf("a permission error off Windows was retried: err %v, %d calls", err, *calls)
	}
}

// Rename replaces the destination.
func TestRename_ReplacesTheDestination(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
	if err := os.WriteFile(from, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(to); err != nil || string(b) != "new" {
		t.Errorf("destination holds %q, %v", b, err)
	}
}
