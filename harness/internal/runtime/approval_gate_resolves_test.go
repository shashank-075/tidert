package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/approval"
	"github.com/tidert/tidert/runtime/pkg/harness/hooks"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// Reproduces the h15 hook-stress finding: a gate hook on approval_request
// computed allow:true (arRes.Gate was populated) but nothing ever read that
// decision - awaitApproval fell straight into pending.Wait, which only a
// human (or the timeout, as a denial) could resolve. isSyncAction now treats
// gate+approval_request as sync so the decision is ready in time, and
// awaitApproval resolves the pending approval from it directly.
func TestAwaitApproval_SyncGateGrantsWithoutAHuman(t *testing.T) {
	sink := &capturingSink{}
	hookEngine := hooks.New([]schema.Hook{{
		ID: "h15-auto-approve-safe",
		On: schema.HookEventApprovalRequest,
		Condition: schema.HookCondition{
			Type:   schema.CondToolName,
			Params: map[string]any{"match": []any{"web.search"}},
		},
		Action: schema.HookAction{
			Type:   schema.ActionGate,
			Params: map[string]any{"reason": "auto-approved", "allow": true},
		},
	}}, hooks.ActionDeps{Sink: sink})

	e := &Engine{
		Sessions:         sink,
		Hooks:            staticHookSource{eng: hookEngine},
		ApprovalRegistry: approval.NewRegistry(),
	}
	pool := turn.NewPool(turn.PoolConfig{})
	tr, err := turn.New(turn.Options{
		SessionID: "s1", AppID: "a1", Pool: pool, Sink: sink,
		IDGen: func() string { return "turn-1" },
	})
	if err != nil {
		t.Fatalf("turn.New: %v", err)
	}
	in := &TurnInput{AppID: "a1", SessionID: "s1", UserID: "u1"}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res := e.awaitApproval(ctx, "s1", "a1", "u1", "corr-1", nil, &schema.Agent{ID: "main"},
		"web.search", "call-1", "web", "search", map[string]any{"query": "x"}, "needs approval", tr, in)

	if res.Result != approval.ResultApproved {
		t.Fatalf("result = %v (%s), want ResultApproved - the sync gate's allow:true was never wired to the pending approval", res.Result, res.Reason)
	}
	if st := hookResolvedStatus(sink); st != "granted" {
		t.Fatalf("the hook's decision is not in the session (status %q): the approval would stay pending for the client and the audit", st)
	}
}

func TestAwaitApproval_SyncGateDenialIsRecorded(t *testing.T) {
	sink := &capturingSink{}
	hookEngine := hooks.New([]schema.Hook{{
		ID: "refuse", On: schema.HookEventApprovalRequest,
		Action: schema.HookAction{Type: schema.ActionGate, Params: map[string]any{"reason": "never", "allow": false}},
	}}, hooks.ActionDeps{Sink: sink})
	e := &Engine{Sessions: sink, Hooks: staticHookSource{eng: hookEngine}, ApprovalRegistry: approval.NewRegistry()}
	tr, err := turn.New(turn.Options{SessionID: "s1", AppID: "a1", Pool: turn.NewPool(turn.PoolConfig{}), Sink: sink, IDGen: func() string { return "turn-1" }})
	if err != nil {
		t.Fatalf("turn.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res := e.awaitApproval(ctx, "s1", "a1", "u1", "corr-1", nil, &schema.Agent{ID: "main"},
		"bash.run", "call-1", "bash", "run", map[string]any{"command": "x"}, "needs approval", tr, &TurnInput{AppID: "a1", SessionID: "s1", UserID: "u1"})
	if res.Result != approval.ResultDenied {
		t.Fatalf("result = %v, want ResultDenied", res.Result)
	}
	if st := hookResolvedStatus(sink); st != "denied" {
		t.Fatalf("the hook's refusal is not in the session (status %q)", st)
	}
}

func hookResolvedStatus(sink *capturingSink) string {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	var reqID string
	for _, ev := range sink.events {
		if ev.Type == sessionstore.EventApprovalRequest && ev.Approval != nil {
			reqID = ev.Approval.ID
		}
	}
	for _, ev := range sink.events {
		if ev.Approval != nil && ev.Approval.ID == reqID && reqID != "" {
			switch ev.Type {
			case sessionstore.EventApprovalGranted:
				return "granted"
			case sessionstore.EventApprovalDenied:
				return "denied"
			}
		}
	}
	return ""
}
