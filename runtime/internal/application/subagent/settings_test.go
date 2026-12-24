package subagent_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/subagent"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

type scriptedRunner struct {
	do func(ctx context.Context, spec harness.SubAgentSpec) error
}

func (r scriptedRunner) RunSubAgent(ctx context.Context, spec harness.SubAgentSpec) (harness.AgentResult, error) {
	err := r.do(ctx, spec)
	return harness.AgentResult{RunID: spec.RunID, Content: "done"}, err
}

func managerWith(set subagent.Settings, do func(ctx context.Context, spec harness.SubAgentSpec) error) *subagent.Manager {
	m := subagent.New(nil)
	m.AttachRunner(scriptedRunner{do: do})
	m.AttachSink(nopSink{})
	m.Settings = func(string) subagent.Settings { return set }
	return m
}

func levels(n int) *int { return &n }

func spawnChain(t *testing.T, set subagent.Settings, depth int) error {
	t.Helper()
	var m *subagent.Manager
	errs := make(chan error, depth+1)
	m = managerWith(set, func(ctx context.Context, spec harness.SubAgentSpec) error {
		if spec.Depth+1 < depth {
			child, err := m.Spawn(ctx, subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w", ParentRunID: spec.RunID})
			errs <- err
			if err == nil {
				_, _ = m.Wait(ctx, "root", child, 0)
			}
		}
		return nil
	})
	if _, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w"}); err != nil {
		return err
	}
	deadline := time.After(5 * time.Second)
	for i := 0; i < depth-1; i++ {
		select {
		case err := <-errs:
			if err != nil {
				return err
			}
		case <-deadline:
			t.Fatalf("the chain stalled at link %d of %d", i, depth)
		}
	}
	return nil
}

func TestSettings_DepthIsTheAppsChoice(t *testing.T) {
	if err := spawnChain(t, subagent.Settings{}, 2); !errors.Is(err, subagent.ErrNoNestedSpawn) {
		t.Fatalf("without max_depth a sub-agent starts none: %v", err)
	}
	if err := spawnChain(t, subagent.Settings{MaxDepth: levels(3)}, 3); err != nil {
		t.Fatalf("max_depth 3 allows three levels: %v", err)
	}
	if err := spawnChain(t, subagent.Settings{MaxDepth: levels(3)}, 4); !errors.Is(err, subagent.ErrDepth) {
		t.Fatalf("max_depth 3 refuses a fourth level: %v", err)
	}
	if err := spawnChain(t, subagent.Settings{MaxDepth: levels(0)}, 12); err != nil {
		t.Fatalf("max_depth 0 sets no limit: %v", err)
	}
}

func TestSettings_TheOperatorBoundsTheApp(t *testing.T) {
	m := managerWith(subagent.Settings{}, func(context.Context, harness.SubAgentSpec) error { return nil })
	m.MaxAgentsPerRoot = 2
	for i := 0; i < 2; i++ {
		if _, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w"}); !errors.Is(err, subagent.ErrBudget) {
		t.Fatalf("the operator's bound applies to an app that sets none: %v", err)
	}
}

func TestSettings_MaxRunsCountsEveryRunOfAConversation(t *testing.T) {
	m := managerWith(subagent.Settings{MaxRuns: 3}, func(context.Context, harness.SubAgentSpec) error { return nil })
	reqs := []subagent.SpawnRequest{{AppID: "a", RootSession: "root", AgentID: "w"}, {AppID: "a", RootSession: "root", AgentID: "w"}}
	ids, err := m.SpawnBatch(context.Background(), reqs)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = m.WaitAll(context.Background(), "root", ids, time.Minute)
	if _, err := m.SpawnBatch(context.Background(), reqs); !errors.Is(err, subagent.ErrBudget) {
		t.Fatalf("a batch past max_runs is refused whole: %v", err)
	}
	if _, err := m.Spawn(context.Background(), reqs[0]); err != nil {
		t.Fatalf("the third run fits: %v", err)
	}
	if _, err := m.Spawn(context.Background(), reqs[0]); !errors.Is(err, subagent.ErrBudget) {
		t.Fatalf("a fourth run is refused, even after the others ended: %v", err)
	}
	unlimited := managerWith(subagent.Settings{}, func(context.Context, harness.SubAgentSpec) error { return nil })
	many := make([]subagent.SpawnRequest, 2000)
	for i := range many {
		many[i] = reqs[0]
	}
	if _, err := unlimited.SpawnBatch(context.Background(), many); err != nil {
		t.Fatalf("without max_runs there is no limit: %v", err)
	}
}

func TestSettings_MaxParallelQueuesTheRest(t *testing.T) {
	var now, peak atomic.Int32
	release := make(chan struct{})
	m := managerWith(subagent.Settings{MaxParallel: 2}, func(ctx context.Context, spec harness.SubAgentSpec) error {
		n := now.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		now.Add(-1)
		return nil
	})
	reqs := make([]subagent.SpawnRequest, 6)
	for i := range reqs {
		reqs[i] = subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w"}
	}
	ids, err := m.SpawnBatch(context.Background(), reqs)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		queued := 0
		for _, s := range m.List("root") {
			if s.Status == "queued" {
				queued++
			}
		}
		// A run counts as started once its work began: its status changes a moment before.
		if queued == 4 && now.Load() == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("2 runs should work and 4 wait their turn: %d work, %d wait", now.Load(), queued)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	snaps, err := m.WaitAll(context.Background(), "root", ids, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snaps {
		if s.Status != "completed" {
			t.Fatalf("every run completes in its turn: %+v", s)
		}
	}
	if peak.Load() != 2 {
		t.Fatalf("%d runs worked at once, max_parallel is 2", peak.Load())
	}
}

func TestSettings_ATimedOutRunFailsWithItsReason(t *testing.T) {
	m := managerWith(subagent.Settings{RunTimeout: 50 * time.Millisecond}, func(ctx context.Context, _ harness.SubAgentSpec) error {
		<-ctx.Done()
		return ctx.Err()
	})
	id, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w"})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Wait(context.Background(), "root", id, 5*time.Second)
	if s.Status != "errored" || !strings.Contains(s.Error, "run_timeout") {
		t.Fatalf("a run past its timeout: %+v", s)
	}
}

func TestSettings_ARunPastItsTokenBudgetStops(t *testing.T) {
	var calls atomic.Int32
	m := managerWith(subagent.Settings{RunMaxTokens: 1000}, func(ctx context.Context, _ harness.SubAgentSpec) error {
		rec := harness.RecorderFromContext(ctx)
		for ctx.Err() == nil {
			calls.Add(1)
			rec.AddLLMCall(300, 100)
		}
		return ctx.Err()
	})
	id, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w"})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Wait(context.Background(), "root", id, 5*time.Second)
	if s.Status != "errored" || !strings.Contains(s.Error, "run_max_tokens") || calls.Load() != 3 {
		t.Fatalf("the run stops at its third call (1,200 tokens): %d calls, %+v", calls.Load(), s)
	}
}

func TestSpawn_ASubAgentRunsWithTheClientContextItWasGiven(t *testing.T) {
	cc := map[string]any{"signed_in_user": map[string]any{"name": "Ada"}}
	got := make(chan map[string]any, 2)
	m := managerWith(subagent.Settings{}, func(ctx context.Context, spec harness.SubAgentSpec) error {
		got <- spec.ClientContext
		return nil
	})
	if _, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w", ClientContext: cc}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SpawnBatch(context.Background(), []subagent.SpawnRequest{{AppID: "a", RootSession: "root", AgentID: "w", ClientContext: cc}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case c := <-got:
			if c["signed_in_user"] == nil {
				t.Fatalf("run %d started without the client context: %v", i, c)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the run never started")
		}
	}
}

func TestSpawn_ASubAgentRunsUnderTheTraceOfTheTurnThatStartedIt(t *testing.T) {
	tp := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	got := make(chan string, 2)
	m := managerWith(subagent.Settings{}, func(ctx context.Context, spec harness.SubAgentSpec) error {
		got <- spec.TraceParent
		return nil
	})
	if _, err := m.Spawn(context.Background(), subagent.SpawnRequest{AppID: "a", RootSession: "root", AgentID: "w", TraceParent: tp}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SpawnBatch(context.Background(), []subagent.SpawnRequest{{AppID: "a", RootSession: "root", AgentID: "w", TraceParent: tp}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case v := <-got:
			if v != tp {
				t.Fatalf("run %d started outside its parent's trace: %q", i, v)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the run never started")
		}
	}
}
