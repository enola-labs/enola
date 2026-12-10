package testselect

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testFileBefore = `package a

import "testing"

var shared = 1

func helper() int { return shared }

func TestOne(t *testing.T) {
	if helper() != 1 {
		t.Fatal("one")
	}
}

func TestTwo(t *testing.T) {
	_ = 2
}

func TestMain(m *testing.M) { m.Run() }
`

// diffOf runs diff(1) between two versions of a_test.go.
func diffOf(t *testing.T, before, after string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"a": before, "b": after} {
		if err := os.MkdirAll(filepath.Join(dir, name, "a"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "a", "a_test.go"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("diff", "-u", "a/a/a_test.go", "b/a/a_test.go")
	cmd.Dir = dir
	out, _ := cmd.Output()
	return string(out)
}

func scopeOf(t *testing.T, after string) ([]string, bool) {
	t.Helper()
	diff := diffOf(t, testFileBefore, after) // a/a/a_test.go and b/a/a_test.go name a/a_test.go
	got := TestFuncsChanged(diff,
		func(string) ([]byte, bool) { return []byte(after), true },
		func(string) ([]byte, bool) { return []byte(testFileBefore), true })
	names, ok := got["a/a_test.go"]
	return names, ok
}

func TestTestFuncsChanged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(string) string
		want  []string
		scope bool
	}{
		{"inside one test", func(s string) string { return strings.Replace(s, "_ = 2", "_ = 3", 1) }, []string{"TestTwo"}, true},
		{"inside two tests", func(s string) string {
			return strings.Replace(strings.Replace(s, "_ = 2", "_ = 3", 1), `t.Fatal("one")`, `t.Fatal("uno")`, 1)
		}, []string{"TestOne", "TestTwo"}, true},
		{"a test removed", func(s string) string {
			return strings.Replace(s, "func TestTwo(t *testing.T) {\n\t_ = 2\n}\n", "", 1)
		}, []string{"TestTwo"}, true},
		{"a comment outside tests", func(s string) string { return strings.Replace(s, "var shared", "// shared state\nvar shared", 1) }, nil, true},
		{"a helper", func(s string) string { return strings.Replace(s, "return shared", "return shared + 0", 1) }, nil, false},
		{"a package variable", func(s string) string { return strings.Replace(s, "shared = 1", "shared = 2", 1) }, nil, false},
		{"TestMain", func(s string) string { return strings.Replace(s, "m.Run()", "_ = m.Run()", 1) }, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := scopeOf(t, tc.edit(testFileBefore))
			if ok != tc.scope || (ok && !slices.Equal(got, tc.want)) {
				t.Errorf("got %v scoped=%v, want %v scoped=%v", got, ok, tc.want, tc.scope)
			}
		})
	}
}

func TestIsTestFunc(t *testing.T) {
	for name, want := range map[string]bool{
		"Test": true, "TestX": true, "Test_x": true, "Testify": false, "TestMain": false,
		"BenchmarkX": true, "FuzzX": true, "Example": true, "ExampleT_M": true, "helper": false,
	} {
		if got := isTestFunc(name); got != want {
			t.Errorf("isTestFunc(%q) = %v", name, got)
		}
	}
}
