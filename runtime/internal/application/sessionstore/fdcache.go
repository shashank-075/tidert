package sessionstore

import (
	"container/list"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
)

type fdCache struct {
	mu      sync.Mutex
	max     int
	entries map[string]*fdEntry
	order   *list.List
	holding bool
	held    []*os.File
}

type fdEntry struct {
	path string
	f    *os.File
	elem *list.Element
}

func newFDCache(max int) *fdCache {
	if max <= 0 {
		max = 1024
	}
	return &fdCache{
		max:     max,
		entries: make(map[string]*fdEntry, min(max, 8)),
		order:   list.New(),
	}
}

// Get returns the open file for path, opening it if needed; created says this
// call made the file, whose name is not durable until its directory is synced.
func (c *fdCache) Get(path string) (f *os.File, created bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if e, ok := c.entries[path]; ok {
		c.order.MoveToFront(e.elem)
		return e.f, false, nil
	}

	f, err = openJournal(path)
	if errors.Is(err, fs.ErrNotExist) {
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o644)
		created = err == nil
		if errors.Is(err, fs.ErrExist) {
			f, err = openJournal(path)
		}
	}
	if err != nil {
		return nil, false, fmt.Errorf("fd open %s: %w", path, err)
	}

	for len(c.entries) >= c.max {
		back := c.order.Back()
		if back == nil {
			break
		}
		evictPath := back.Value.(string)
		if e := c.entries[evictPath]; e != nil {
			c.closeLocked(e.f)
			delete(c.entries, evictPath)
		}
		c.order.Remove(back)
	}

	elem := c.order.PushFront(path)
	c.entries[path] = &fdEntry{path: path, f: f, elem: elem}
	return f, created, nil
}

func (c *fdCache) Drop(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[path]; ok {
		c.closeLocked(e.f)
		c.order.Remove(e.elem)
		delete(c.entries, path)
	}
}

func (c *fdCache) closeLocked(f *os.File) {
	if c.holding {
		c.held = append(c.held, f)
		return
	}
	_ = f.Close()
}

func (c *fdCache) Hold() {
	c.mu.Lock()
	c.holding = true
	c.mu.Unlock()
}

func (c *fdCache) Release() {
	c.mu.Lock()
	held := c.held
	c.held = nil
	c.holding = false
	c.mu.Unlock()
	for _, f := range held {
		_ = f.Close()
	}
}

func (c *fdCache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range c.held {
		_ = f.Close()
	}
	c.held = nil
	c.holding = false
	for _, e := range c.entries {
		_ = e.f.Close()
	}
	c.entries = map[string]*fdEntry{}
	c.order.Init()
}

func (c *fdCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
