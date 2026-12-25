package runtime

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/safego"
)

type toolTimeKey struct{}

type toolTime struct {
	turn  context.Context
	limit time.Duration
	asked atomic.Bool
}

// WithToolTimeout gives a tool call its time. AskPerson stops that clock while a person answers.
func WithToolTimeout(turn context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithValue(turn, toolTimeKey{}, &toolTime{turn: turn, limit: limit}), limit)
}

func toolTimeOf(ctx context.Context) *toolTime {
	t, _ := ctx.Value(toolTimeKey{}).(*toolTime)
	return t
}

// outOfTime tells whether a tool call used up its time. The minutes a person took to answer do not count: what the
// tool did after them is its result.
func outOfTime(ctx context.Context) bool {
	t := toolTimeOf(ctx)
	return t != nil && !t.asked.Load() && ctx.Err() == context.DeadlineExceeded && t.turn.Err() == nil
}

// AskPerson runs ask for as long as the person takes: the turn stays alive and only its own end cuts the wait.
func AskPerson(ctx context.Context, ask func(context.Context)) {
	if t := toolTimeOf(ctx); t != nil {
		t.asked.Store(true)
		ctx = t.turn
	}
	stop := make(chan struct{})
	defer close(stop)
	safego.Go("runtime.keepaliveTicker", func() { keepaliveTicker(ctx, stop) })
	ask(ctx)
}

// AfterPerson gives a call that goes on once the person has answered the whole of its time again.
func AfterPerson(ctx context.Context) (context.Context, context.CancelFunc) {
	if t := toolTimeOf(ctx); t != nil {
		return WithToolTimeout(t.turn, t.limit)
	}
	return ctx, func() {}
}
