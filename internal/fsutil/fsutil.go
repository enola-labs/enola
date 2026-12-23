// Package fsutil provides small filesystem helpers shared across packages.
package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"time"
)

// renameOverWait bounds how long RenameOver retries a file another handle holds open.
const renameOverWait = 2 * time.Second

// RenameOver renames from over to. Windows refuses to replace a file another handle
// holds open, as a restore reading the published graph does, with a permission error;
// a reader holds it only while it reads, so the rename is retried for a moment there.
func RenameOver(from, to string) error {
	err := os.Rename(from, to)
	if err == nil || runtime.GOOS != "windows" || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	deadline := time.Now().Add(renameOverWait)
	for pause := 5 * time.Millisecond; time.Now().Before(deadline); pause = min(2*pause, 100*time.Millisecond) {
		time.Sleep(pause)
		if err = os.Rename(from, to); err == nil || !errors.Is(err, fs.ErrPermission) {
			return err
		}
	}
	return err
}
