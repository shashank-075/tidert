package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestUsageSummary_ACallRecordedThisInstantIsCounted(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageReply(map[string]any{"prompt_tokens": 2000, "completion_tokens": 10, "total_tokens": 2010})
	for _, user := range []string{"before", "now"} {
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
	if _, err := g.pool.Exec(ctx, `UPDATE gateway_usage_events SET created_at = $1 WHERE user_id = 'now'`, time.Now().UTC().Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	code, out := g.do("GET", "/admin/usage/summary", nil, g.adminAuth...)
	var s struct {
		Totals struct {
			Requests float64 `json:"requests"`
			Input    float64 `json:"tokens_input"`
		} `json:"totals"`
	}
	if code != 200 || json.Unmarshal(out, &s) != nil {
		t.Fatalf("%d %s", code, out)
	}
	if s.Totals.Requests != 2 || s.Totals.Input != 4000 {
		t.Fatalf("%v requests and %v input tokens, want 2 and 4000: a call stamped at the same instant as the summary, or by a clock a little ahead, still counts this month", s.Totals.Requests, s.Totals.Input)
	}
}
