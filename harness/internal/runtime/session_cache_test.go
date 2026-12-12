package runtime

import (
	"fmt"
	"testing"
)

func TestSessionCache_KeepsOnlyTheMostRecentlyUsedSessions(t *testing.T) {
	var c sessionCache[int]
	for i := range 10 {
		c.get(fmt.Sprint(i), 4, func() int { return i })
	}
	c.get("6", 4, func() int { return -1 })
	c.store("new", 99, 4)
	if c.len() != 4 {
		t.Fatalf("%d sessions kept, want 4", c.len())
	}
	if _, ok := c.load("7"); ok {
		t.Fatal("the least recently used session must be dropped")
	}
	if v, ok := c.load("6"); !ok || v != 6 {
		t.Fatalf("a session used recently must stay with its value, got %d %v", v, ok)
	}
}
