// Package renameover renames a file over another, the way every writer that publishes
// a file through a temporary one has to on Windows.
//
// Windows refuses to replace a file another handle holds open, or that another rename
// is replacing at that moment, with a permission error (Go opens files without
// FILE_SHARE_DELETE). A reader or a concurrent writer holds it only for a moment, so
// there the rename is retried for a short while. Elsewhere a rename over a file is
// atomic and is tried once.
package renameover

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"time"
)

// Wait bounds how long Rename retries a file another handle holds open.
const Wait = 2 * time.Second

// Rename renames from over to, retrying a permission error on Windows for up to Wait.
func Rename(from, to string) error {
	return renameWith(os.Rename, runtime.GOOS == "windows", from, to, Wait)
}

// renameWith is Rename with the rename, whether to retry, and the wait given, so the
// retry can be tested on a host where the error never happens.
func renameWith(rename func(string, string) error, retry bool, from, to string, wait time.Duration) error {
	err := rename(from, to)
	if err == nil || !retry || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	deadline := time.Now().Add(wait)
	for pause := 5 * time.Millisecond; time.Now().Before(deadline); pause = min(2*pause, 100*time.Millisecond) {
		time.Sleep(pause)
		if err = rename(from, to); err == nil || !errors.Is(err, fs.ErrPermission) {
			return err
		}
	}
	return err
}
