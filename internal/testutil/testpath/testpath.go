// Package testpath gives tests absolute paths that are absolute on every platform.
//
// A test that writes "/work/shop" means an absolute path, but on Windows that path has no
// drive and filepath.IsAbs rejects it, so code that handles real Windows paths correctly
// still fails the test. Abs puts such a path on a drive there and leaves it alone
// elsewhere. Only test files import it.
package testpath

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// Abs returns the slash-separated absolute path p as this platform writes it: unchanged
// off Windows, and on drive C: with backslashes on Windows. A trailing slash is kept.
func Abs(p string) string {
	if runtime.GOOS != "windows" || !strings.HasPrefix(p, "/") {
		return p
	}
	return "C:" + filepath.FromSlash(p)
}

// SetHome makes dir the home directory for the rest of t, as os.UserHomeDir reads it on
// every platform: HOME on Unix and USERPROFILE on Windows.
func SetHome(t testing.TB, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

// SetTempDir makes dir the directory os.TempDir returns for the rest of t: TMPDIR on
// Unix, TMP and TEMP on Windows.
func SetTempDir(t testing.TB, dir string) {
	t.Helper()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
}

// ReplaceRoot replaces root in out with mark, in every form output carries it: as
// written, with symbolic links resolved, and escaped inside a JSON or Go string, where
// a Windows path doubles its backslashes.
func ReplaceRoot(out, root, mark string) string {
	forms := []string{root}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != root {
		forms = append([]string{resolved}, forms...)
	}
	// Windows names a temporary directory by its short name (RUNNER~1) and the
	// executable by its long one: both stand for the root.
	if long := longPath(root); long != root {
		forms = append([]string{long}, forms...)
	}
	for _, f := range forms {
		if strings.Contains(f, `\`) {
			out = strings.ReplaceAll(out, strings.ReplaceAll(f, `\`, `\\`), mark)
		}
		out = strings.ReplaceAll(out, f, mark)
	}
	return out
}

// SlashTails rewrites, on Windows, the path that follows each mark (such as "<TMP>")
// with slashes, so a golden recorded on Unix holds there too. Off Windows out is
// returned as it is.
func SlashTails(out string, marks ...string) string {
	return slashTails(runtime.GOOS, out, marks...)
}

func slashTails(goos, out string, marks ...string) string {
	if goos != "windows" {
		return out
	}
	for _, mark := range marks {
		re := regexp.MustCompile(regexp.QuoteMeta(mark) + "[^\\s\"'`,;:)\\]]*")
		out = re.ReplaceAllStringFunc(out, func(m string) string {
			tail := m[len(mark):]
			// Inside a JSON or Go string a separator is escaped as two backslashes and
			// a lone one starts an escape such as \n, which must stay.
			if strings.Contains(tail, `\\`) {
				return mark + strings.ReplaceAll(tail, `\\`, "/")
			}
			return mark + strings.ReplaceAll(tail, `\`, "/")
		})
	}
	return out
}

// JSON is p as a quoted JSON string, for a payload a test writes by hand: a Windows
// path's backslashes are escapes in JSON.
func JSON(p string) string {
	b, _ := json.Marshal(p)
	return string(b)
}

// UnixText rewrites, on Windows, what differs only by platform in output a golden pins:
// a relative path written with backslashes, and the system's wording of a missing
// file. Off Windows out is returned as it is.
func UnixText(out string) string {
	return unixText(runtime.GOOS, out)
}

var (
	winRelPath  = regexp.MustCompile(`(^|[\s(])(\.?[\w.-]+(?:\\[\w.-]+)+)`)
	winNotFound = regexp.MustCompile(`(?:GetFileAttributesEx|CreateFile) (\S+): The system cannot find the (?:file|path) specified\.`)
	winOpen     = regexp.MustCompile(`open (\S+): The system cannot find the (?:file|path) specified\.`)
)

func unixText(goos, out string) string {
	if goos != "windows" {
		return out
	}
	out = winNotFound.ReplaceAllString(out, "stat $1: no such file or directory")
	out = winOpen.ReplaceAllString(out, "open $1: no such file or directory")
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		// A quoted line is JSON or a Go string, where a backslash starts an escape
		// (-\u003e, \n) and a path's separators are doubled: SlashTails handles those.
		if strings.ContainsRune(l, '"') {
			continue
		}
		lines[i] = winRelPath.ReplaceAllStringFunc(l, func(m string) string {
			return strings.ReplaceAll(m, `\`, "/")
		})
	}
	return strings.Join(lines, "\n")
}
