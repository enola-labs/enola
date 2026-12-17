//go:build windows

package testpath

import "golang.org/x/sys/windows"

// longPath is p with every 8.3 short name (RUNNER~1) spelled out, as os.Executable and
// the system write it, or p when it cannot be.
func longPath(p string) string {
	in, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return p
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(in, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return p
	}
	return windows.UTF16ToString(buf[:n])
}
