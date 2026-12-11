package testselect

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The rebuilt old version must equal the file diff(1) started from, for edits at the
// top, middle and end, pure insertions and deletions, and a missing final newline.
func TestOldVersionsInvertsDiff(t *testing.T) {
	if _, err := exec.LookPath("diff"); err != nil {
		t.Skip("diff(1) not available")
	}
	cases := []struct{ name, old, new string }{
		{"middle", "a\nb\nc\nd\ne\n", "a\nb\nX\nd\ne\n"},
		{"insert at top", "a\nb\n", "new\na\nb\n"},
		{"insert at end", "a\nb\n", "a\nb\nnew\n"},
		{"pure insertion inside", "func f() {\n\treturn\n}\n", "func f() {\n\tif x() {\n\t\treturn\n\t}\n\treturn\n}\n"},
		{"delete lines", "a\nb\nc\nd\n", "a\nd\n"},
		{"delete everything but one", "a\nb\nc\n", "b\n"},
		{"no final newline old", "a\nb", "a\nc\n"},
		{"no final newline new", "a\nb\n", "a\nc"},
		{"two hunks", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n", "1\nX\n3\n4\n5\n6\n7\n8\n9\n10\nY\n12\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			oldPath, newPath := filepath.Join(dir, "old"), filepath.Join(dir, "new")
			if err := os.WriteFile(oldPath, []byte(c.old), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(newPath, []byte(c.new), 0o644); err != nil {
				t.Fatal(err)
			}
			out, _ := exec.Command("diff", "-u", "--label", "a/f.go", "--label", "b/f.go", oldPath, newPath).Output()
			got, err := OldVersions(string(out), func(p string) ([]byte, bool) {
				if p != "f.go" {
					return nil, false
				}
				return []byte(c.new), true
			})
			if err != nil {
				t.Fatalf("OldVersions: %v\n%s", err, out)
			}
			if string(got["f.go"]) != c.old {
				t.Fatalf("rebuilt %q, want %q\n%s", got["f.go"], c.old, out)
			}
		})
	}
}

func TestOldVersionsAddedAndDeletedFiles(t *testing.T) {
	diff := "--- /dev/null\n+++ b/added.go\n@@ -0,0 +1,2 @@\n+package x\n+func A() {}\n" +
		"--- a/gone.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-package x\n-func B() {}\n"
	got, err := OldVersions(diff, func(string) ([]byte, bool) { return nil, false })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["added.go"]; ok {
		t.Error("an added file has no old version")
	}
	if string(got["gone.go"]) != "package x\nfunc B() {}\n" {
		t.Errorf("deleted file rebuilt as %q", got["gone.go"])
	}
}

func TestOldVersionsRefusesADiffOfAnotherTree(t *testing.T) {
	diff := "--- a/f.go\n+++ b/f.go\n@@ -1,2 +1,2 @@\n a\n-b\n+c\n"
	_, err := OldVersions(diff, func(string) ([]byte, bool) { return []byte("a\nzzz\n"), true })
	if err == nil {
		t.Fatal("a diff whose new side is not the working tree must be refused")
	}
}

func TestFileLocalLine(t *testing.T) {
	for line, want := range map[string]bool{
		"package svc":                     true,
		"import \"fmt\"":                  true,
		"import (":                        true,
		"\t\"strings\"":                   true,
		"\tfx \"github.com/x/fx\" // why": true,
		")":                               true,
		"\t_ \"github.com/x/driver\"":     false, // init runs in every binary linking this
		"import _ \"embed\"":              false,
		"\t. \"github.com/x/dsl\"":        false,
		"var x = 1":                       false,
		"//go:build linux":                false,
		"\"just a string\",":              false,
	} {
		if got := fileLocalLine(line); got != want {
			t.Errorf("fileLocalLine(%q) = %v, want %v", line, got, want)
		}
	}
}
