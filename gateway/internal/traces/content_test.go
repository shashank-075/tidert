package traces

import (
	"testing"
	"time"
)

func TestOfferContent_NeverWaitsAndDoesNothingWhenOff(t *testing.T) {
	var off *Store
	off.OfferContent(Content{SpanID: "a"})
	s := &Store{content: make(chan Content, 1)}
	start := time.Now()
	for i := 0; i < 1000; i++ {
		s.OfferContent(Content{SpanID: "a", Input: []byte("x")})
	}
	if time.Since(start) > 50*time.Millisecond {
		t.Fatalf("offering content waited %s", time.Since(start))
	}
	if len(s.content) != 1 || s.Dropped() != 999 {
		t.Fatalf("queued %d, dropped %d", len(s.content), s.Dropped())
	}
	if (&Store{}).ContentEnabled() {
		t.Fatal("a store without a content queue says content is kept")
	}
}
