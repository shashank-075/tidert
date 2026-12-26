package quota

import (
	"context"
	"sync"
	"time"
)

func ModelMetric(metric, alias string) string {
	return metric + "@" + alias
}

func (e *Engine) modelOverride(ctx context.Context, userID, alias string) *ModelOverride {
	if userID == "" || alias == "" || e.registry == nil {
		return nil
	}
	if IsProjectIdentity(userID) {
		owner, ok := e.testProjectOwner(userID)
		if !ok {
			return nil
		}
		userID = owner
	}
	rctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	def, _, err := e.registry.ResolveForUser(rctx, userID)
	cancel()
	if err != nil || def == nil || len(def.Models) == 0 {
		return nil
	}
	return def.Models[alias]
}

func (ov *ModelOverride) metric(name string) *Metric {
	switch name {
	case "requests":
		return ov.Requests
	case "tokens_total":
		return ov.TokensTotal
	case "tokens_input":
		return ov.TokensInput
	case "tokens_output":
		return ov.TokensOutput
	case "cost_usd":
		return ov.CostUSD
	case "messages":
		return ov.Messages
	case "audio_seconds":
		return ov.AudioSeconds
	case "transcriptions":
		return ov.Transcriptions
	}
	return nil
}

func (e *Engine) CheckModel(ctx context.Context, userID, alias string) *BlockInfo {
	block, _ := e.admitModel(ctx, userID, alias, false)
	return block
}

func (e *Engine) AdmitModel(ctx context.Context, userID, alias string) (*BlockInfo, func()) {
	return e.admitModel(ctx, userID, alias, true)
}

func (e *Engine) admitModel(ctx context.Context, userID, alias string, reserve bool) (*BlockInfo, func()) {
	ov := e.modelOverride(ctx, userID, alias)
	if ov == nil {
		return nil, noRelease
	}
	if IsProjectIdentity(userID) {
		if owner, ok := e.testProjectOwner(userID); ok {
			userID = owner
		}
	}
	now := time.Now().UTC()
	slot := userID + "\x00" + alias
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	user := sh.counters[userID]
	pending := float64(sh.inflight[slot])
	for _, win := range Windows {
		for _, name := range enforcedMetrics {
			m := ov.metric(name)
			rule := m.RuleByWindow(win.Key)
			if rule == nil || rule.Limit <= 0 {
				continue
			}
			metric := ModelMetric(name, alias)
			actual := 0.0
			if b := user[BucketKey(metric, win.Key, now)]; b != nil {
				actual = b.Value
			}
			usual := sh.usualLocked(userID, name)
			if v, ok := sh.usual[userID][metric]; ok {
				usual = v
			}
			if withPending := actual + pending*usual; withPending >= rule.Limit {
				_, end := windowBucket(now, win.Key)
				return &BlockInfo{
					UserID:       userID,
					BlockedUntil: end,
					Reason:       "model_quota_exceeded",
					Metric:       name,
					Window:       win.Key,
					Model:        alias,
					Limit:        rule.Limit,
					Actual:       withPending,
				}, noRelease
			}
		}
	}
	if !reserve {
		return nil, noRelease
	}
	sh.inflight[slot]++
	var once sync.Once
	return nil, func() {
		once.Do(func() {
			sh.mu.Lock()
			if sh.inflight[slot] <= 1 {
				delete(sh.inflight, slot)
			} else {
				sh.inflight[slot]--
			}
			sh.mu.Unlock()
		})
	}
}

func (e *Engine) RecordModel(ctx context.Context, userID, alias string, increments []Increment) {
	if e.modelOverride(ctx, userID, alias) == nil {
		return
	}
	scoped := make([]Increment, 0, len(increments))
	for _, inc := range increments {
		scoped = append(scoped, Increment{Metric: ModelMetric(inc.Metric, alias), Delta: inc.Delta})
	}
	e.Record(userID, scoped)
}
