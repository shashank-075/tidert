package runtime

import (
	"container/list"
	"sync"
)

const DefaultSessionCacheSize = 4096

type sessionCache[T any] struct {
	mu    sync.Mutex
	items map[string]*list.Element
	order list.List
}

type sessionEntry[T any] struct {
	key string
	val T
}

func (c *sessionCache[T]) get(key string, limit int, create func() T) T {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]*list.Element{}
	}
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*sessionEntry[T]).val
	}
	v := create()
	c.items[key] = c.order.PushFront(&sessionEntry[T]{key: key, val: v})
	c.trim(limit)
	return v
}

func (c *sessionCache[T]) load(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*sessionEntry[T]).val, true
	}
	var zero T
	return zero, false
}

func (c *sessionCache[T]) store(key string, v T, limit int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]*list.Element{}
	}
	if el, ok := c.items[key]; ok {
		el.Value.(*sessionEntry[T]).val = v
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&sessionEntry[T]{key: key, val: v})
	c.trim(limit)
}

func (c *sessionCache[T]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

func (c *sessionCache[T]) trim(limit int) {
	if limit <= 0 {
		limit = DefaultSessionCacheSize
	}
	for len(c.items) > limit {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.items, last.Value.(*sessionEntry[T]).key)
	}
}
