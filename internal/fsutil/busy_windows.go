//go:build windows

package fsutil

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/windows"
)

// isBusy reports whether err is Windows refusing a file another handle holds. It says so
// in two ways: access denied, and a sharing violation, which fs.ErrPermission does not match.
func isBusy(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
