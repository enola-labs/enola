//go:build !unix

package clilog

import "os"

// fileWidth is unknown here; terminalWidth falls back to $COLUMNS.
func fileWidth(*os.File) int { return 0 }
