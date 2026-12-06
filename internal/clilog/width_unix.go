//go:build unix

package clilog

import (
	"os"

	"golang.org/x/sys/unix"
)

func fileWidth(f *os.File) int {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0
	}
	return int(ws.Col)
}
