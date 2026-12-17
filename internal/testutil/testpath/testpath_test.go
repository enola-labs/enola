package testpath

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAbs_IsAbsoluteOnThisPlatform(t *testing.T) {
	for _, p := range []string{"/work/shop", "/work/shop/a.go", "/"} {
		if got := Abs(p); !filepath.IsAbs(got) {
			t.Errorf("Abs(%q) = %q, which is not absolute on %s", p, got, runtime.GOOS)
		}
	}
	if got := Abs("pkg/a"); got != "pkg/a" {
		t.Errorf("a relative path must stay as it is, got %q", got)
	}
}

func TestSetHome_IsWhatUserHomeDirReads(t *testing.T) {
	dir := t.TempDir()
	SetHome(t, dir)
	if got, err := os.UserHomeDir(); err != nil || got != dir {
		t.Errorf("os.UserHomeDir() = %q, %v; want %q", got, err, dir)
	}
}

func TestSetTempDir_IsWhatTempDirReturns(t *testing.T) {
	dir := t.TempDir()
	SetTempDir(t, dir)
	if got := os.TempDir(); got != dir {
		t.Errorf("os.TempDir() = %q, want %q", got, dir)
	}
}

func TestSlashTails_RewritesWindowsPathsOnly(t *testing.T) {
	for _, tc := range []struct{ goos, in, want string }{
		{"windows", `No baseline pinned (<TMP>\go_sample\.enola\baseline does not hold one).`,
			`No baseline pinned (<TMP>/go_sample/.enola/baseline does not hold one).`},
		{"windows", `{"path":"<TMP>\\go_sample\\a.go\n"}`, `{"path":"<TMP>/go_sample/a.go\n"}`},
		{"windows", `<TMP>\a.go:12: here`, `<TMP>/a.go:12: here`},
		{"linux", `{"path":"<TMP>/a.go\n"}`, `{"path":"<TMP>/a.go\n"}`},
	} {
		if got := slashTails(tc.goos, tc.in, "<TMP>"); got != tc.want {
			t.Errorf("slashTails(%s, %q) = %q, want %q", tc.goos, tc.in, got, tc.want)
		}
	}
}

func TestReplaceRoot_MatchesTheEscapedForm(t *testing.T) {
	root := `C:\Users\me\tmp`
	in := `plain ` + root + `\a, json "C:\\Users\\me\\tmp\\a"`
	if got, want := ReplaceRoot(in, root, "<TMP>"), `plain <TMP>\a, json "<TMP>\\a"`; got != want {
		t.Errorf("ReplaceRoot = %q, want %q", got, want)
	}
}

func TestUnixText_RewritesWindowsWordingOnly(t *testing.T) {
	for _, tc := range []struct{ goos, in, want string }{
		{"windows", `  created   .claude\rules\enola.md`, `  created   .claude/rules/enola.md`},
		{"windows", `.agents\skills     for Codex`, `.agents/skills     for Codex`},
		{"windows", `(no snapshot: GetFileAttributesEx <TMP>/.enola/facts.jsonl: The system cannot find the path specified.)`,
			`(no snapshot: stat <TMP>/.enola/facts.jsonl: no such file or directory)`},
		{"windows", `{"msg":"a\nb"}`, `{"msg":"a\nb"}`},
		{"windows", `  "name": "pkg/a -\u003e pkg/b x\ny",`, `  "name": "pkg/a -\u003e pkg/b x\ny",`},
		{"linux", `.claude\rules`, `.claude\rules`},
	} {
		if got := unixText(tc.goos, tc.in); got != tc.want {
			t.Errorf("unixText(%s, %q) = %q, want %q", tc.goos, tc.in, got, tc.want)
		}
	}
}
