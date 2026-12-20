package approval

import (
	"context"
	"sync"
	"time"
)

type Result int

const (
	ResultApproved Result = iota

	ResultDenied

	ResultTimeout

	ResultCancelled

	ResultApprovedAlways

	// ResultAnswered is a person who wrote a message instead of deciding: the action is not run, and was not refused.
	ResultAnswered
)

func (r Result) String() string {
	switch r {
	case ResultApproved:
		return "approved"
	case ResultApprovedAlways:
		return "approved_always"
	case ResultDenied:
		return "denied"
	case ResultTimeout:
		return "timeout"
	case ResultCancelled:
		return "cancelled"
	case ResultAnswered:
		return "answered"
	default:
		return "unknown"
	}
}

type Resolution struct {
	Result Result
	Reason string
}

type Registry struct {
	mu      sync.Mutex
	waiters map[string]chan Resolution
}

func NewRegistry() *Registry {
	return &Registry{
		waiters: make(map[string]chan Resolution),
	}
}

func (r *Registry) Wait(ctx context.Context, requestID string, timeout time.Duration) Resolution {
	return r.Arm(requestID).Wait(ctx, timeout)
}

func (r *Registry) Arm(requestID string) *Pending {
	if r == nil {
		return &Pending{}
	}
	return &Pending{r: r, id: requestID, ch: r.register(requestID)}
}

type Pending struct {
	r  *Registry
	id string
	ch chan Resolution
}

// ParkMargin is how long before the turn's deadline an approval wait ends, so it parks rather than dies with the turn.
const ParkMargin = 30 * time.Second

func (p *Pending) Wait(ctx context.Context, timeout time.Duration) Resolution {
	if p == nil || p.r == nil {
		return Resolution{Result: ResultCancelled, Reason: "no approval registry wired"}
	}
	defer p.r.unregister(p.id)

	// The wait ends ParkMargin before the turn that waits: a wait cut by the turn's deadline is cancelled and the
	// person can no longer answer, while one that ends by its timeout parks the request, answerable later. With the
	// approval timeout equal to the turn's (one hour), every long wait was cancelled.
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline) - ParkMargin
		if left < time.Millisecond {
			left = time.Millisecond
		}
		if timeout <= 0 || left < timeout {
			timeout = left
		}
	}

	var timeoutCh <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timeoutCh = t.C
	}

	select {
	case res := <-p.ch:
		return res
	case <-ctx.Done():
		if res, ok := p.taken(); ok {
			return res
		}
		return Resolution{Result: ResultCancelled, Reason: ctx.Err().Error()}
	case <-timeoutCh:
		if res, ok := p.taken(); ok {
			return res
		}
		return Resolution{Result: ResultTimeout,
			Reason: "approval not granted within " + timeout.String()}
	}
}

func (p *Pending) taken() (Resolution, bool) {
	select {
	case res := <-p.ch:
		return res, true
	default:
		return Resolution{}, false
	}
}

func (r *Registry) Resolve(requestID string, res Resolution) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	ch, ok := r.waiters[requestID]
	if !ok {
		r.mu.Unlock()
		return false
	}
	delete(r.waiters, requestID)
	r.mu.Unlock()
	ch <- res
	return true
}

func (r *Registry) register(requestID string) chan Resolution {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := make(chan Resolution, 1)
	r.waiters[requestID] = ch
	return ch
}

func (r *Registry) unregister(requestID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.waiters, requestID)
}

func (r *Registry) Live(requestID string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.waiters[requestID]
	return ok
}

func (r *Registry) Pending() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.waiters)
}
