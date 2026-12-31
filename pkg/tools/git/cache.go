package git

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// cache holds fetched trees, one directory each, and deletes the least
// recently used ones to stay within budget.
type cache struct {
	dir    string
	budget int64
	clock  atomic.Int64

	// mu is held for reading while a tree is read, so that a tree is never
	// deleted under a call.
	mu    sync.RWMutex
	trees map[string]*cached
	total int64
}

type cached struct {
	bytes int64
	used  atomic.Int64
}

// newCache makes an empty cache below dir, on a volume of limit bytes. The
// kubelet evicts a pod whose volume passes its limit, so the budget is less.
func newCache(dir string, limit int64) (*cache, error) {
	if dir == "" || limit <= 0 {
		return nil, errors.New("the git cache has no directory or no size")
	}
	c := &cache{dir: filepath.Join(dir, "trees"), budget: limit / 10 * 8, trees: map[string]*cached{}}
	if err := os.RemoveAll(c.dir); err != nil {
		return nil, fmt.Errorf("empty the git cache: %w", err)
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the git cache: %w", err)
	}
	return c, nil
}

func (c *cache) path(name string) string { return filepath.Join(c.dir, name) }

func (c *cache) has(name string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.trees[name] != nil
}

// read runs use on the directory of the tree name, if the cache holds it.
func (c *cache) read(name string, use func(dir string) error) (found bool, err error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t := c.trees[name]
	if t == nil {
		return false, nil
	}
	t.used.Store(c.clock.Add(1))
	return true, use(c.path(name))
}

// makeRoom deletes trees until size more bytes fit.
func (c *cache) makeRoom(size int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.total+size > c.budget && len(c.trees) > 0 {
		var oldest string
		for name, t := range c.trees {
			if oldest == "" || t.used.Load() < c.trees[oldest].used.Load() {
				oldest = name
			}
		}
		if err := os.RemoveAll(c.path(oldest)); err != nil {
			return fmt.Errorf("delete a tree from the git cache: %w", err)
		}
		c.total -= c.trees[oldest].bytes
		delete(c.trees, oldest)
	}
	return nil
}

// add takes in the tree that was written to path(name).
func (c *cache) add(name string) error {
	t := &cached{}
	err := filepath.WalkDir(c.path(name), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		t.bytes += info.Size()
		return nil
	})
	if err != nil {
		return errors.Join(fmt.Errorf("measure a tree in the git cache: %w", err), os.RemoveAll(c.path(name)))
	}
	t.used.Store(c.clock.Add(1))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trees[name] = t
	c.total += t.bytes
	return nil
}
