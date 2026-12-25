package subagent_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/subagent"
)

func TestInbox_ARunningRunTakesAMessageAndAnEndedOneRefusesIt(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	m := newMgr(func(ctx context.Context, spec harness.SubAgentSpec) (harness.AgentResult, error) {
		close(started)
		<-release
		return harness.AgentResult{Status: "completed"}, nil
	})
	var unread []string
	m.AttachUnread(func(root, runID string) { unread = append(unread, root+"/"+runID) })

	if err := m.Deliver("root", "nobody#00000000", func() error { return nil }); !errors.Is(err, subagent.ErrNotFound) {
		t.Fatalf("an unknown run: %v, want ErrNotFound", err)
	}
	id, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "app", RootSession: "root", AgentID: "writer", Task: "draft"})
	if err != nil {
		t.Fatal(err)
	}
	<-started

	puts := 0
	if err := m.Deliver("root", id, func() error { puts++; return nil }); err != nil || puts != 1 {
		t.Fatalf("a running run: err=%v puts=%d, want the message put once", err, puts)
	}
	boom := errors.New("store down")
	if err := m.Deliver("root", id, func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("the put's own error must come back: %v", err)
	}

	close(release)
	if _, err := m.Wait(context.Background(), "root", id, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(unread) != 1 || unread[0] != "root/"+id {
		t.Fatalf("the unread hook ran %v, want once for root/%s", unread, id)
	}
	if err := m.Deliver("root", id, func() error { puts++; return nil }); !errors.Is(err, subagent.ErrNotRunning) || puts != 1 {
		t.Fatalf("an ended run: err=%v puts=%d, want ErrNotRunning and no put", err, puts)
	}
}

func TestInbox_AQueuedRunRefusesAMessage(t *testing.T) {
	release := make(chan struct{})
	started := make(chan string, 2)
	m := newMgr(func(ctx context.Context, spec harness.SubAgentSpec) (harness.AgentResult, error) {
		started <- spec.RunID
		select {
		case <-release:
		case <-ctx.Done():
		}
		return harness.AgentResult{Status: "completed"}, nil
	})
	m.Settings = func(string) subagent.Settings { return subagent.Settings{MaxParallel: 1} }
	first, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "app", RootSession: "root", AgentID: "a", Task: "one"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	second, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "app", RootSession: "root", AgentID: "b", Task: "two"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		s, _ := m.Status("root", second)
		if s.Status == "queued" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second run never queued: %q", s.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := m.Deliver("root", second, func() error { t.Error("a queued run got a message"); return nil }); !errors.Is(err, subagent.ErrNotRunning) {
		t.Fatalf("a queued run: %v, want ErrNotRunning", err)
	}
	if err := m.Deliver("root", first, func() error { return nil }); err != nil {
		t.Fatalf("the running run: %v", err)
	}
	close(release)
	if _, err := m.WaitAll(context.Background(), "root", []string{first, second}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestInbox_EveryMessageAcceptedIsReadOrReportedUnread(t *testing.T) {
	for round := 0; round < 50; round++ {
		var (
			mu        sync.Mutex
			accepted  int
			seenByRun int
			closed    atomic.Bool
			afterEnd  atomic.Int64
			unreadAt  int
			unreadRan int
		)
		started := make(chan struct{})
		m := newMgr(func(ctx context.Context, spec harness.SubAgentSpec) (harness.AgentResult, error) {
			close(started)
			for i := 0; i < 20; i++ {
				mu.Lock()
				seenByRun = accepted
				mu.Unlock()
				time.Sleep(50 * time.Microsecond)
			}
			return harness.AgentResult{Status: "completed"}, nil
		})
		m.AttachUnread(func(root, runID string) {
			closed.Store(true)
			mu.Lock()
			unreadAt, unreadRan = accepted, unreadRan+1
			mu.Unlock()
		})
		id, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "app", RootSession: "root", AgentID: "w", Task: "t"})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					_ = m.Deliver("root", id, func() error {
						if closed.Load() {
							afterEnd.Add(1)
						}
						mu.Lock()
						accepted++
						mu.Unlock()
						return nil
					})
				}
			}()
		}
		wg.Wait()
		if _, err := m.Wait(context.Background(), "root", id, 2*time.Second); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if unreadRan != 1 {
			t.Fatalf("round %d: the unread hook ran %d times, want 1", round, unreadRan)
		}
		if afterEnd.Load() != 0 {
			t.Fatalf("round %d: %d messages were accepted after the inbox closed", round, afterEnd.Load())
		}
		if unreadAt != accepted {
			t.Fatalf("round %d: %d messages accepted but the unread check saw %d: some would be lost", round, accepted, unreadAt)
		}
		if seenByRun > accepted {
			t.Fatalf("round %d: impossible count", round)
		}
		mu.Unlock()
	}
}

func TestInbox_APanickingRunStillReportsItsUnreadMessages(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	m := newMgr(func(ctx context.Context, spec harness.SubAgentSpec) (harness.AgentResult, error) {
		close(started)
		<-release
		panic("engine bug")
	})
	ran := make(chan string, 2)
	m.AttachUnread(func(root, runID string) { ran <- runID })
	id, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "app", RootSession: "root", AgentID: "w", Task: "t"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := m.Deliver("root", id, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	close(release)
	if _, err := m.Wait(context.Background(), "root", id, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ran:
		if got != id {
			t.Fatalf("unread hook for %q, want %q", got, id)
		}
	case <-time.After(time.Second):
		t.Fatal("a run that panicked never reported its unread messages")
	}
	if len(ran) != 0 {
		t.Fatal("the unread hook ran twice")
	}
	if err := m.Deliver("root", id, func() error { return nil }); !errors.Is(err, subagent.ErrNotRunning) {
		t.Fatalf("after the panic: %v, want ErrNotRunning", err)
	}
}
