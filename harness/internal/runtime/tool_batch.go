package runtime

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

// toolBatch follows the tool calls of one model response, run in parallel. Their results are written together once
// every call has finished, except when one of them waits for a person's approval: that wait can outlast the turn (a
// new message, a restart), so from then on each finished result is written at once. A call that has already acted
// (a task created, a mail sent) then always has its result in the session, and the agent never runs it twice.
type toolBatch struct {
	e        *Engine
	tr       *turn.Turn
	in       TurnInput
	calls    []llm.ChatToolCall
	readable bool

	mu       sync.Mutex
	ctx      context.Context
	outcomes []ToolOutcome
	done     []bool
	saved    []bool
	early    bool
}

type toolBatchKey struct{}

func (e *Engine) newToolBatch(tr *turn.Turn, in TurnInput, calls []llm.ChatToolCall, readable bool) *toolBatch {
	return &toolBatch{e: e, tr: tr, in: in, calls: calls, readable: readable}
}

func withToolBatch(ctx context.Context, b *toolBatch) context.Context {
	return context.WithValue(ctx, toolBatchKey{}, b)
}

func toolBatchOf(ctx context.Context) *toolBatch {
	b, _ := ctx.Value(toolBatchKey{}).(*toolBatch)
	return b
}

func (b *toolBatch) track(ctx context.Context, outcomes []ToolOutcome) {
	if b == nil || len(outcomes) != len(b.calls) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ctx, b.outcomes = ctx, outcomes
	b.done, b.saved = make([]bool, len(outcomes)), make([]bool, len(outcomes))
}

func (b *toolBatch) finished(i int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done == nil {
		return
	}
	b.done[i] = true
	if b.early {
		b.save(i)
	}
}

func (b *toolBatch) awaitingApproval() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done == nil {
		return
	}
	b.early = true
	for i := range b.done {
		if b.done[i] {
			b.save(i)
		}
	}
}

func (b *toolBatch) save(i int) {
	if b.saved[i] || b.e.Sessions == nil {
		return
	}
	ctx := b.ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	ev := toolResultEvent(b.e.spillWorkdir(b.in.SessionID), b.readable, b.tr, b.in, b.calls[i], b.outcomes[i])
	if _, err := b.e.Sessions.AppendDurable(ctx, ev); err != nil {
		if b.e.Logger != nil {
			b.e.Logger.Warn("runtime: tool result not written before the approval wait; it is written with the batch",
				slog.String("session_id", b.in.SessionID), slog.String("tool", b.calls[i].Name), slog.String("err", err.Error()))
		}
		return
	}
	b.saved[i] = true
	b.e.touchContext(b.in.SessionID)
}

func (b *toolBatch) savedSet() map[int]bool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out map[int]bool
	for i, s := range b.saved {
		if s {
			if out == nil {
				out = map[int]bool{}
			}
			out[i] = true
		}
	}
	return out
}
