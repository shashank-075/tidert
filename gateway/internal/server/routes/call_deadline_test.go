package routes

import (
	"testing"
	"time"
)

func TestCallDeadline_FollowsTheConfiguredMaximum(t *testing.T) {
	t.Cleanup(func() { SetCallMaxDuration(defaultCallMaxDuration) })
	SetCallMaxDuration(90 * time.Second)
	if left := time.Until(callDeadline()); left < 89*time.Second || left > 90*time.Second {
		t.Fatalf("deadline in %s, want 90s", left)
	}
	SetCallMaxDuration(0)
	if left := time.Until(callDeadline()); left < 89*time.Second {
		t.Fatalf("a zero maximum must keep the current one, got %s", left)
	}
}
