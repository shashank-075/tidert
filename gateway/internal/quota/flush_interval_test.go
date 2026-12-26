package quota

import (
	"testing"
	"time"
)

func TestSetFlushInterval_TakesTheConfiguredInterval(t *testing.T) {
	e := NewEngine(nil, nil)
	if e.flushInterval != 5*time.Second {
		t.Fatalf("default %s", e.flushInterval)
	}
	e.SetFlushInterval(2 * time.Second)
	e.SetFlushInterval(0)
	if e.flushInterval != 2*time.Second {
		t.Fatalf("got %s, want 2s kept over a zero", e.flushInterval)
	}
}
