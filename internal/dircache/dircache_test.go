package dircache

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func tree(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// visits records a walk, skipping what the callback is told to skip.
func visits(t *testing.T, walk func(string, fs.WalkDirFunc) error, root string) []string {
	t.Helper()
	var out []string
	err := walk(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, filepath.ToSlash(rel))
		switch d.Name() {
		case "skipme":
			return filepath.SkipDir
		case "stop.txt":
			return filepath.SkipAll
		case "after.txt":
			// SkipDir on a file skips the rest of its directory.
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A registered tree is walked exactly as filepath.WalkDir walks it, skips included.
func TestWalkDirMatchesFilepath(t *testing.T) {
	root := tree(t, "a/x.ts", "a/after.txt", "a/z.ts", "b/skipme/y.ts", "b/c.ts", "c/stop.txt", "d/never.ts", "e.ts")
	want := visits(t, filepath.WalkDir, root)
	_, done := Register(root)
	defer done()
	if got := visits(t, WalkDir, root); !slices.Equal(got, want) {
		t.Errorf("cached walk %v, want %v", got, want)
	}
	// And again, from the cache.
	if got := visits(t, WalkDir, root); !slices.Equal(got, want) {
		t.Errorf("second cached walk %v, want %v", got, want)
	}
}

// A listing stays as it was until its owner says the directory changed; then the
// directory, and every one above the changed path, is read again.
func TestInvalidatePathRereadsTheChangedDirectories(t *testing.T) {
	root := tree(t, "pkg/a.ts")
	c, done := Register(root)
	defer done()
	before := visits(t, WalkDir, root)
	if err := os.MkdirAll(filepath.Join(root, "pkg", "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "new", "b.ts"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := visits(t, WalkDir, root); !slices.Equal(got, before) {
		t.Errorf("the cache was not used: %v, want %v", got, before)
	}
	c.InvalidatePath(root, "pkg/new/b.ts")
	want := []string{".", "pkg", "pkg/a.ts", "pkg/new", "pkg/new/b.ts"}
	if got := visits(t, WalkDir, root); !slices.Equal(got, want) {
		t.Errorf("after invalidating: %v, want %v", got, want)
	}
}

// A tree nobody registered, or one whose owner is done with it, is read from disk.
func TestUnregisteredTreeIsReadFromDisk(t *testing.T) {
	root := tree(t, "a.ts")
	_, done := Register(root)
	_ = visits(t, WalkDir, root)
	done()
	if err := os.WriteFile(filepath.Join(root, "b.ts"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := visits(t, WalkDir, root); !slices.Contains(got, "b.ts") {
		t.Errorf("an unregistered tree was read from a cache: %v", got)
	}
}
