//go:build !windows

package fsutil

// isBusy is always false: elsewhere an open file can be replaced and read.
func isBusy(error) bool { return false }
