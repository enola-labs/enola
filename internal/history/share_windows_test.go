//go:build windows

package history

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	pkghistory "github.com/enola-labs/enola/pkg/history"
)

// A push that is replacing the format marker makes another push's read of it fail with a
// sharing violation. Holding the marker open without sharing produces that on every run.
func TestShare_PushWaitsForAMarkerAnotherHandleHolds(t *testing.T) {
	root, store := t.TempDir(), t.TempDir()
	appendShareRevision(t, root, "aaaa0001", "c1", "2026-08-01T10:00:00Z", []string{factLine("A", 1)})
	mustPush(t, root, store, "machine-a")
	marker := filepath.Join(store, pkghistory.ShareFormatFileName)

	hold := func(d time.Duration) (released <-chan error) {
		t.Helper()
		name, err := windows.UTF16PtrFromString(marker)
		if err != nil {
			t.Fatal(err)
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile(marker); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			_ = windows.CloseHandle(h)
			t.Fatalf("reading a held marker: err=%v, want a sharing violation", err)
		}
		done := make(chan error, 1)
		go func() {
			time.Sleep(d)
			done <- windows.CloseHandle(h)
		}()
		return done
	}

	released := hold(200 * time.Millisecond)
	_, err := pkghistory.OpenShare(store)
	if closeErr := <-released; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Errorf("opening the store while its marker is held: %v", err)
	}

	released = hold(200 * time.Millisecond)
	_, err = Push(root, store, PushOptions{Source: "machine-b"})
	if closeErr := <-released; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Errorf("pushing while the marker is held: %v", err)
	}
}
