package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
)

// A decision model has no prompt cache. Counted in the rate, its calls made it fall while the chat models read as much
// from their cache as before.
func TestUsageSummary_TheCacheRateLeavesDecisionCallsOut(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageReply(map[string]any{"prompt_tokens": 2000, "completion_tokens": 10, "total_tokens": 2010,
		"prompt_tokens_details": map[string]any{"cached_tokens": 1600}})
	for _, user := range []string{"chat", "decide"} {
		if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), bearer(id.token(t, user))...); code != 200 {
			t.Fatalf("%d %s", code, out)
		}
	}
	ctx := context.Background()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var n int
		_ = g.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_usage_events`).Scan(&n)
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d usage rows, want 2", n)
		}
	}
	if _, err := g.pool.Exec(ctx, `UPDATE gateway_usage_events SET kind = 'decision', cache_read_tokens = 0 WHERE user_id = 'decide'`); err != nil {
		t.Fatal(err)
	}
	code, out := g.do("GET", "/admin/usage/summary", nil, g.adminAuth...)
	var s struct {
		Totals struct {
			Input float64 `json:"tokens_input"`
			Rate  float64 `json:"cache_hit_rate"`
		} `json:"totals"`
	}
	if code != 200 || json.Unmarshal(out, &s) != nil {
		t.Fatalf("%d %s", code, out)
	}
	if s.Totals.Rate != 0.8 {
		t.Fatalf("cache rate %v, want 0.8: the chat call read 1600 of its 2000 tokens from the cache", s.Totals.Rate)
	}
	if s.Totals.Input != 4000 {
		t.Fatalf("%v input tokens, want 4000: a decision call still counts in the totals", s.Totals.Input)
	}
}
