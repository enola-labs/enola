//go:build !windows

package testpath

// longPath is p: only Windows has short names.
func longPath(p string) string { return p }
