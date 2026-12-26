// Package fsutil provides small filesystem helpers shared across packages.
package fsutil

import (
	"os"
	"time"
)

// busyWait bounds how long RenameOver and ReadFile retry a file another handle holds.
const busyWait = 2 * time.Second

// RenameOver renames from over to. Windows refuses to replace a file another handle
// holds open, as a restore reading the published graph does; a reader holds it only
// while it reads, so the rename is retried for a moment there.
func RenameOver(from, to string) error {
	return retryBusy(func() error { return os.Rename(from, to) }, isBusy, busyWait)
}

// ReadFile reads path. Windows refuses to open a file a concurrent RenameOver is
// replacing, so the read is retried for a moment there.
func ReadFile(path string) ([]byte, error) {
	var data []byte
	err := retryBusy(func() (err error) {
		data, err = os.ReadFile(path)
		return err
	}, isBusy, busyWait)
	return data, err
}

// retryBusy runs op until it succeeds, fails with an error busy does not accept, or
// has been retried for wait. It returns the last error.
func retryBusy(op func() error, busy func(error) bool, wait time.Duration) error {
	err := op()
	if err == nil || !busy(err) {
		return err
	}
	deadline := time.Now().Add(wait)
	for pause := 5 * time.Millisecond; time.Now().Before(deadline); pause = min(2*pause, 100*time.Millisecond) {
		time.Sleep(pause)
		if err = op(); err == nil || !busy(err) {
			return err
		}
	}
	return err
}
