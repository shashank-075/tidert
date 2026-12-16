package embeddings

import (
	"fmt"
	"testing"
	"time"
)

// Applications that left give their vectors back; the ones still building indexes keep theirs.
func TestVectorCache_LetsGoOfIdleApplications(t *testing.T) {
	clock := time.Unix(1_000_000, 0)
	c := newTextVectors()
	c.now = func() time.Time { return clock }
	for app := range 50 {
		for tool := range 20 {
			c.put(fmt.Sprint("app-", app), "m", fmt.Sprint("tool ", tool), Vector{1})
		}
	}
	clock = clock.Add(VectorIdle - time.Minute)
	for tool := range 20 {
		if _, ok := c.get("app-7", "m", fmt.Sprint("tool ", tool)); !ok {
			t.Fatal("a vector left before its time")
		}
	}
	clock = clock.Add(2 * time.Minute)
	c.put("app-new", "m", "tool 0", Vector{1})
	if len(c.m) != 21 {
		t.Fatalf("%d vectors kept, want the 20 of the app still used and the new one", len(c.m))
	}
	if _, ok := c.get("app-8", "m", "tool 0"); ok {
		t.Error("an idle application still holds vectors")
	}
	if _, ok := c.get("app-new", "m", "tool 1"); ok {
		t.Error("an application read a vector it never computed")
	}
}
