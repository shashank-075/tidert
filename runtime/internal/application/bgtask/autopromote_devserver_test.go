package bgtask

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

func TestPromote_DevServerReadyPromotesFast(t *testing.T) {
	stopServer := make(chan struct{})
	defer close(stopServer)

	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome {
		if sink := tool.LiveSinkFromContext(ctx); sink != nil {
			_, _ = io.WriteString(sink, "VITE v6.2.0  ready in 180 ms\n  ->  Local:   http://localhost:5173/\n")
		}
		select {
		case <-stopServer:
		case <-ctx.Done():
		}
		return okOutcome("SERVER EXITED")
	}}
	mgr := newTestManager(fd)
	// Full 2-minute threshold, yet a ready dev server must promote in ~1s instead of hanging 2m.
	pd := NewPromotingDispatcher(fd, mgr, 2*time.Minute)

	start := time.Now()
	out := pd.Dispatch(context.Background(), harness.ToolInvocation{
		Name:      "bash.run",
		SessionID: "devsrv",
		Args:      map[string]any{"command": "node custom-dev-server.mjs"},
	})
	elapsed := time.Since(start)
	if elapsed > 3*time.Second {
		t.Fatalf("dev server froze Dispatch for %s instead of promoting fast", elapsed)
	}
	txt := partsText(out)
	if !strings.Contains(txt, "http://localhost:5173/") || !strings.Contains(txt, "task_id") {
		t.Fatalf("expected fast dev-server promotion message, got: %q", txt)
	}
	if out.Metadata["promoted"] != true {
		t.Fatalf("expected promoted=true metadata, got %+v", out.Metadata)
	}
}

func TestManager_SendStdinImmediatelyAfterLaunch_NoRace(t *testing.T) {
	fd := &fakeDispatcher{bashFn: func(ctx context.Context) harness.ToolOutcome {
		r := tool.StdinPipeFromContext(ctx)
		if r == nil {
			return okOutcome("NO_PIPE")
		}
		buf := make([]byte, 64)
		n, _ := r.Read(buf)
		return okOutcome("GOT:" + strings.TrimSpace(string(buf[:n])))
	}}
	mgr := newTestManager(fd)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tid, err := mgr.Launch(context.Background(), harness.LaunchRequest{
				SessionID: "race_stdin",
				Tool:      "bash.run",
			})
			if err != nil {
				t.Errorf("Launch: %v", err)
				return
			}
			// Must succeed immediately without racing runTask startup.
			if err := mgr.SendStdin(context.Background(), "race_stdin", tid, "ping\n"); err != nil {
				t.Errorf("SendStdin immediately after Launch failed: %v", err)
				return
			}
			st, err := mgr.Wait(context.Background(), "race_stdin", tid, 3)
			if err != nil {
				t.Errorf("Wait: %v", err)
				return
			}
			if got, _ := st.Result.(string); got != "GOT:ping" {
				t.Errorf("unexpected result %q", got)
			}
		}()
	}
	wg.Wait()
}
