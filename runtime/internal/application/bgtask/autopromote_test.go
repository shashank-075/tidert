package bgtask

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

type fakeDispatcher struct {
	mu     sync.Mutex
	names  []string
	bashFn func(ctx context.Context) harness.ToolOutcome
	anyFn  func(ctx context.Context) harness.ToolOutcome
}

func (f *fakeDispatcher) Dispatch(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	f.mu.Lock()
	f.names = append(f.names, call.Name)
	f.mu.Unlock()
	if f.anyFn != nil {
		return f.anyFn(ctx)
	}
	if call.Name == "bash.run" && f.bashFn != nil {
		return f.bashFn(ctx)
	}
	return okOutcome("PASSTHROUGH:" + call.Name)
}

func okOutcome(text string) harness.ToolOutcome {
	return harness.ToolOutcome{Status: "completed", Parts: []sessionstore.MessagePart{{Type: "text", Text: text}}}
}

func partsText(o harness.ToolOutcome) string {
	var b strings.Builder
	for _, p := range o.Parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func newTestManager(d harness.ToolDispatcher) *Manager {
	m := New()
	m.AttachDispatcher(d)
	return m
}

func TestPromote_FastIsTransparent(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome { return okOutcome("BUILD DONE") }}
	mgr := newTestManager(fd)
	pd := NewPromotingDispatcher(fd, mgr, 500*time.Millisecond)

	out := pd.Dispatch(context.Background(), harness.ToolInvocation{Name: "bash.run", SessionID: "s1"})
	if out.Status != "completed" {
		t.Fatalf("status = %q", out.Status)
	}
	if txt := partsText(out); txt != "BUILD DONE" {
		t.Fatalf("not transparent, got %q", txt)
	}
	if n := len(mgr.DrainNotifications("s1")); n != 0 {
		t.Fatalf("expected no notification (waiter suppresses), got %d", n)
	}
}

// A command that ends before the caller starts to wait is answered once, never notified as well.
func TestPromote_InstantIsNeverNotified(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome { return okOutcome("DONE") }}
	mgr := newTestManager(fd)
	pd := NewPromotingDispatcher(fd, mgr, 10*time.Second)

	for i := range 5000 {
		session := fmt.Sprintf("instant-%d", i)
		if txt := partsText(pd.Dispatch(context.Background(), harness.ToolInvocation{Name: "bash.run", SessionID: session})); txt != "DONE" {
			t.Fatalf("call %d: got %q", i, txt)
		}
		if n := len(mgr.DrainNotifications(session)); n != 0 {
			t.Fatalf("call %d: the result was returned and also notified", i)
		}
	}
}

func TestPromote_SlowMovesToBackground(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
		}
		return okOutcome("BUILD DONE LATE")
	}}
	mgr := newTestManager(fd)
	pd := NewPromotingDispatcher(fd, mgr, 60*time.Millisecond)

	start := time.Now()
	out := pd.Dispatch(context.Background(), harness.ToolInvocation{Name: "bash.run", SessionID: "s2"})
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("Dispatch blocked %s — should return at the ~60ms threshold", elapsed)
	}
	txt := partsText(out)
	if !strings.Contains(txt, "moved to the background") || !strings.Contains(txt, "task_id") {
		t.Fatalf("expected promotion handoff, got %q", txt)
	}
	if out.Metadata["promoted"] != true {
		t.Fatalf("metadata.promoted not set: %+v", out.Metadata)
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(mgr.DrainNotificationsPeek("s2")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no completion notification after promotion")
		}
		time.Sleep(20 * time.Millisecond)
	}
	got := mgr.DrainNotifications("s2")
	if len(got) != 1 {
		t.Fatalf("expected 1 completion notification, got %d", len(got))
	}
}

func TestPromote_NonBashPassthrough(t *testing.T) {
	fd := &fakeDispatcher{}
	pd := NewPromotingDispatcher(fd, newTestManager(fd), 50*time.Millisecond)
	out := pd.Dispatch(context.Background(), harness.ToolInvocation{Name: "filesystem.read", SessionID: "s3"})
	if txt := partsText(out); txt != "PASSTHROUGH:filesystem.read" {
		t.Fatalf("not passthrough, got %q", txt)
	}
}

func TestPromote_AlreadyBackgroundPassthrough(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome { return okOutcome("DIRECT") }}
	pd := NewPromotingDispatcher(fd, newTestManager(fd), 50*time.Millisecond)
	out := pd.Dispatch(tool.WithBackground(context.Background()), harness.ToolInvocation{Name: "bash.run", SessionID: "s4"})
	if txt := partsText(out); txt != "DIRECT" {
		t.Fatalf("expected direct passthrough, got %q", txt)
	}
}

func TestPromote_NilManagerPassthrough(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome { return okOutcome("PLAIN") }}
	pd := NewPromotingDispatcher(fd, nil, 50*time.Millisecond)
	out := pd.Dispatch(context.Background(), harness.ToolInvocation{Name: "bash.run", SessionID: "s5"})
	if txt := partsText(out); txt != "PLAIN" {
		t.Fatalf("expected passthrough with nil mgr, got %q", txt)
	}
}

func TestPromote_ForcedBackgroundDetachesImmediately(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
		}
		return okOutcome("DOWNLOAD DONE")
	}}
	mgr := newTestManager(fd)
	// Threshold is deliberately much longer than the task - if the
	// background=true request fell through to the normal wait-out-the-
	// threshold path, Dispatch would either block for the full 5s or return
	// the task's own completed result well before it. Neither matches an
	// immediate detach.
	pd := NewPromotingDispatcher(fd, mgr, 5*time.Second)

	start := time.Now()
	out := pd.Dispatch(context.Background(), harness.ToolInvocation{
		Name: "bash.run", SessionID: "s6", Args: map[string]any{"background": true},
	})
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Dispatch blocked %s — background=true should detach immediately", elapsed)
	}
	txt := partsText(out)
	if !strings.Contains(txt, "as requested") || !strings.Contains(txt, "task_id") {
		t.Fatalf("expected immediate-detach handoff, got %q", txt)
	}
	if out.Metadata["promoted"] != true {
		t.Fatalf("metadata.promoted not set: %+v", out.Metadata)
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(mgr.DrainNotificationsPeek("s6")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no completion notification after forced background")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPromote_ForcedBackgroundBypassesAllowlist(t *testing.T) {
	fd := &fakeDispatcher{anyFn: func(ctx context.Context) harness.ToolOutcome {
		select {
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
		}
		return okOutcome("DONE")
	}}
	mgr := newTestManager(fd)
	pd := NewPromotingDispatcher(fd, mgr, 5*time.Second)

	// "filesystem.read" is not in promotableTools - only the explicit
	// background=true flag should be able to detach it.
	start := time.Now()
	out := pd.Dispatch(context.Background(), harness.ToolInvocation{
		Name: "filesystem.read", SessionID: "s7", Args: map[string]any{"background": true},
	})
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Dispatch blocked %s — background=true should detach immediately even off the allowlist", elapsed)
	}
	if !strings.Contains(partsText(out), "task_id") {
		t.Fatalf("expected promotion handoff, got %q", partsText(out))
	}
}

func TestPromote_DurationIsTheCommandsOwnTime(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome {
		time.Sleep(30 * time.Millisecond)
		return okOutcome("ok")
	}}
	pd := NewPromotingDispatcher(fd, newTestManager(fd), 500*time.Millisecond)
	out := pd.Dispatch(context.Background(), harness.ToolInvocation{Name: "bash.run", SessionID: "s1"})
	if out.DurationMs < 30 || out.DurationMs > 400 {
		t.Fatalf("a command that ran 30ms reports %dms; 0 lets the engine count the time before the call, an approval wait included", out.DurationMs)
	}
}
