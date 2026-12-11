// Package dircache remembers directory listings of a tree that is extracted again and
// again while only a few of its files change: the scratch tree touched replays a
// repository's history into. An extractor that walks the whole repository on every
// call, to find its package manifests and config files, then reads each directory
// once per run rather than once per commit.
//
// Only listings are kept, never file contents: a config file that changed is read
// again. The owner of the tree says which directories changed (Invalidate), and a
// tree nobody registered is walked as filepath.WalkDir walks it.
package dircache

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/enola-labs/enola/internal/workspace"
)

// Cache holds the listings of one tree.
type Cache struct {
	mu       sync.Mutex
	lists    map[string]listing
	worktree map[string]bool
}

type listing struct {
	entries []fs.DirEntry
	err     error
}

var registry sync.Map // cleaned root -> *Cache

// Register starts caching the listings under root, until the returned function is
// called. Root must be a tree its owner alone changes, and tells the cache about.
func Register(root string) (*Cache, func()) {
	key := filepath.Clean(root)
	c := &Cache{lists: map[string]listing{}, worktree: map[string]bool{}}
	registry.Store(key, c)
	return c, func() { registry.CompareAndDelete(key, c) }
}

func lookup(root string) *Cache {
	if v, ok := registry.Load(filepath.Clean(root)); ok {
		return v.(*Cache)
	}
	return nil
}

// Invalidate forgets dir's listing, and whether it is a linked worktree. A file added
// or removed changes its own directory's listing; the caller passes every directory
// above a changed path, since a new file can bring new directories with it.
func (c *Cache) Invalidate(dir string) {
	dir = filepath.Clean(dir)
	c.mu.Lock()
	delete(c.lists, dir)
	delete(c.worktree, dir)
	c.mu.Unlock()
}

// InvalidatePath forgets the listing of every directory from root down to path's own.
func (c *Cache) InvalidatePath(root, rel string) {
	dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(rel)))
	root = filepath.Clean(root)
	for {
		c.Invalidate(dir)
		if dir == root || len(dir) <= len(root) {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func (c *Cache) readDir(dir string) ([]fs.DirEntry, error) {
	dir = filepath.Clean(dir)
	c.mu.Lock()
	l, ok := c.lists[dir]
	c.mu.Unlock()
	if ok {
		return l.entries, l.err
	}
	entries, err := os.ReadDir(dir)
	c.mu.Lock()
	c.lists[dir] = listing{entries, err}
	c.mu.Unlock()
	return entries, err
}

// ReadDir lists dir, a directory under root, as os.ReadDir does.
func ReadDir(root, dir string) ([]fs.DirEntry, error) {
	if c := lookup(root); c != nil {
		return c.readDir(dir)
	}
	return os.ReadDir(dir)
}

// IsLinkedWorktree is workspace.IsLinkedWorktree for dir, a directory under root.
func IsLinkedWorktree(root, dir string) bool {
	c := lookup(root)
	if c == nil {
		return workspace.IsLinkedWorktree(dir)
	}
	dir = filepath.Clean(dir)
	c.mu.Lock()
	v, ok := c.worktree[dir]
	c.mu.Unlock()
	if ok {
		return v
	}
	v = workspace.IsLinkedWorktree(dir)
	c.mu.Lock()
	c.worktree[dir] = v
	c.mu.Unlock()
	return v
}

// WalkDir walks root as filepath.WalkDir does, in the same order and with the same
// handling of fs.SkipDir and fs.SkipAll, reading listings through the cache when root
// has one.
func WalkDir(root string, fn fs.WalkDirFunc) error {
	c := lookup(root)
	if c == nil {
		return filepath.WalkDir(root, fn)
	}
	info, err := os.Lstat(root)
	if err != nil {
		err = fn(root, nil, err)
	} else {
		err = c.walk(root, fs.FileInfoToDirEntry(info), fn)
	}
	if err == filepath.SkipDir || err == filepath.SkipAll {
		return nil
	}
	return err
}

// walk is filepath's walkDir with the listing read through the cache.
func (c *Cache) walk(path string, d fs.DirEntry, fn fs.WalkDirFunc) error {
	if err := fn(path, d, nil); err != nil || !d.IsDir() {
		if err == filepath.SkipDir && d.IsDir() {
			err = nil
		}
		return err
	}
	dirs, err := c.readDir(path)
	if err != nil {
		err = fn(path, d, err)
		if err != nil {
			if err == filepath.SkipDir && d.IsDir() {
				err = nil
			}
			return err
		}
	}
	for _, d1 := range dirs {
		if err := c.walk(filepath.Join(path, d1.Name()), d1, fn); err != nil {
			if err == filepath.SkipDir {
				break
			}
			return err
		}
	}
	return nil
}
