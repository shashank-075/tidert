// Package versioned remembers rows read from the database for as long as the version of what they came from stands still.
package versioned

import "sync"

// capacity bounds one table; past it the table starts over empty rather than growing without end.
const capacity = 100_000

type entry[T any] struct {
	version uint64
	value   T
}

// Table is ready to use as its zero value. The version is read before the database is: a write during the read moves
// it, and what the read stores is then never served.
type Table[T any] struct {
	mu      sync.RWMutex
	entries map[string]entry[T]
}

func (t *Table[T]) Get(key string, version uint64) (T, bool) {
	t.mu.RLock()
	e, ok := t.entries[key]
	t.mu.RUnlock()
	if !ok || e.version != version {
		var zero T
		return zero, false
	}
	return e.value, true
}

func (t *Table[T]) Put(key string, version uint64, value T) {
	t.mu.Lock()
	if t.entries == nil || len(t.entries) >= capacity {
		t.entries = map[string]entry[T]{}
	}
	t.entries[key] = entry[T]{version: version, value: value}
	t.mu.Unlock()
}

func (t *Table[T]) Drop(key string) {
	t.mu.Lock()
	delete(t.entries, key)
	t.mu.Unlock()
}
