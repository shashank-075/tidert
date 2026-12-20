package userskills

import "sync"

// bodyCacheBytes is how much instruction text one generation of the cache holds.
const bodyCacheBytes = 16 << 20

// bodyCache keeps the skills agents loaded lately. It holds two generations:
// when the young one is full it becomes the old one, and what was not read
// since the last turn-over goes away.
type bodyCache struct {
	mu         sync.Mutex
	young, old map[uint64]Skill
	size       int
}

func (c *bodyCache) get(rev uint64) (Skill, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sk, ok := c.young[rev]; ok {
		return sk, true
	}
	sk, ok := c.old[rev]
	if ok {
		c.add(rev, sk)
	}
	return sk, ok
}

func (c *bodyCache) put(rev uint64, sk Skill) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.add(rev, sk)
}

func (c *bodyCache) add(rev uint64, sk Skill) {
	if c.young == nil || c.size+len(sk.Instructions) > bodyCacheBytes {
		c.young, c.old, c.size = map[uint64]Skill{}, c.young, 0
	}
	if _, ok := c.young[rev]; !ok {
		c.size += len(sk.Instructions)
	}
	c.young[rev] = sk
}
