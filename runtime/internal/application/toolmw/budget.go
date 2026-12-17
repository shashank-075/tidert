package toolmw

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

type budget struct {
	maxCallsPerHour int
	costPerCall     float64
	maxCostPerHour  float64

	mu   sync.Mutex
	logs map[string][]budgetEntry
}

type budgetEntry struct {
	at   time.Time
	cost float64
}

func newBudget(cfg map[string]any, deps Deps) (Middleware, error) {
	return &budget{
		maxCallsPerHour: cfgInt(cfg, "max_calls_per_hour", 0),
		costPerCall:     cfgFloat(cfg, "cost_per_call", 0),
		maxCostPerHour:  cfgFloat(cfg, "max_cost_per_hour", 0),
		logs:            map[string][]budgetEntry{},
	}, nil
}

func (b *budget) Name() string { return "budget" }

func budgetScopeKey(ctx context.Context, cc CallContext) string {
	if id, ok := tool.IdentityFromContext(ctx); ok && id.UserID != "" {
		return id.UserID + "\x00" + cc.ModuleID
	}
	return cc.SessionID + "\x00" + cc.ModuleID
}

func (b *budget) Handle(ctx context.Context, cc CallContext, next Next) (tool.Result, error) {
	now := time.Now()
	scope := budgetScopeKey(ctx, cc)

	b.mu.Lock()
	b.purge(now, scope)
	entries := b.logs[scope]
	if b.maxCallsPerHour > 0 && len(entries) >= b.maxCallsPerHour {
		b.mu.Unlock()
		return budgetReject(fmt.Sprintf("call budget exceeded for %q: %d/%d per hour",
			cc.ModuleID, len(entries), b.maxCallsPerHour))
	}
	if b.maxCostPerHour > 0 {
		var total float64
		for _, e := range entries {
			total += e.cost
		}
		if total+b.costPerCall > b.maxCostPerHour {
			b.mu.Unlock()
			return budgetReject(fmt.Sprintf("cost budget exceeded for %q: $%.4f/$%.4f per hour",
				cc.ModuleID, total, b.maxCostPerHour))
		}
	}
	b.mu.Unlock()

	res, err := next(ctx, cc)

	if err == nil && res.Success {
		b.mu.Lock()
		if len(b.logs) > 8192 {
			b.purgeAll(now)
		}
		b.logs[scope] = append(b.logs[scope], budgetEntry{at: now, cost: b.costPerCall})
		b.mu.Unlock()
	}
	return res, err
}

func (b *budget) purge(now time.Time, scope string) {
	entries := b.logs[scope]
	if len(entries) == 0 {
		return
	}
	cutoff := now.Add(-time.Hour)
	i := 0
	for i < len(entries) && entries[i].at.Before(cutoff) {
		i++
	}
	if i >= len(entries) {
		delete(b.logs, scope)
		return
	}
	if i > 0 {
		b.logs[scope] = append(entries[:0], entries[i:]...)
	}
}

func (b *budget) purgeAll(now time.Time) {
	for k := range b.logs {
		b.purge(now, k)
	}
}

func budgetReject(msg string) (tool.Result, error) {
	return tool.Result{Success: false, Error: msg}, fmt.Errorf("toolmw: %s", msg)
}
