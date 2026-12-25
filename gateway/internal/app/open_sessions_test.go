package app

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestPlans_AThirdConversationOpenAtOnceIsRefusedUntilOneCloses(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
	})
	g.routeAs(up, "m1", "m1-upstream", id.token(t, "admin-1", "roles", []string{"admin"}))
	g.admin("POST", "/admin/quota/plans", map[string]any{
		"id": "two", "name": "Two", "quota_def": map[string]any{"concurrent_sessions": 2, "session_idle_seconds": 120},
	})
	g.admin("PUT", "/admin/quota/users/ama", map[string]any{"plan_id": "two"})
	_, key := g.createKey(bearer(id.token(t, "ama")), "chat:write")
	up.reply = jsonReplyUsage("ok", 1, 1)
	var retryAfter string
	call := func(sid string) (int, []byte) {
		h := []string{"Authorization", "Bearer " + key.Token}
		if sid != "" {
			h = append(h, "X-Runtime-Session-Id", sid)
		}
		code, header, out := g.post("/v1/chat/completions", chatOf("hi"), h...)
		retryAfter = header.Get("Retry-After")
		return code, []byte(out)
	}
	for _, sid := range []string{"a", "b", "a", "b"} {
		if code, out := call(sid); code != 200 {
			t.Fatalf("conversation %s: %d %s", sid, code, out)
		}
	}
	code, out := call("c")
	if code != 429 {
		t.Fatalf("a third open conversation must get 429, got %d %s", code, out)
	}
	var body struct {
		Error  struct{ Type string } `json:"error"`
		Detail struct {
			Metric string
			Limit  float64
			Actual float64
		} `json:"detail"`
	}
	_ = json.Unmarshal(out, &body)
	if body.Error.Type != "concurrent_sessions_exceeded" || body.Detail.Metric != "concurrent_sessions" || body.Detail.Limit != 2 || body.Detail.Actual != 2 {
		t.Fatalf("refusal must say why: %s", out)
	}
	if ra, err := strconv.Atoi(retryAfter); err != nil || ra < 110 || ra > 121 {
		t.Fatalf("Retry-After must be when the oldest conversation closes (about 120 s), got %q", retryAfter)
	}
	if code, _, _ := g.post("/v1/chat/completions", chatOf("hi"), "Authorization", "Bearer "+key.Token, "X-Session-Id", "c"); code != 429 {
		t.Fatalf("X-Session-Id names a conversation too, got %d", code)
	}
	for _, sid := range []string{"a", "b", ""} {
		if code, out := call(sid); code != 200 {
			t.Fatalf("open conversations and calls without a session keep working (%q): %d %s", sid, code, out)
		}
	}
}

func TestPlans_ALimitTheGatewayCannotReadIsRefusedWhenSaved(t *testing.T) {
	g := newGateway(t, nil)
	g.admin("POST", "/admin/quota/plans", map[string]any{"id": "ok", "name": "Ok", "quota_def": map[string]any{"concurrent_sessions": 3, "session_idle_seconds": 600}})
	for name, def := range map[string]any{
		"text count":   map[string]any{"concurrent_sessions": "two"},
		"negative":     map[string]any{"concurrent_sessions": -1},
		"idle zero":    map[string]any{"session_idle_seconds": 0},
		"idle too big": map[string]any{"session_idle_seconds": 8 * 24 * 3600},
		"rule as text": map[string]any{"requests": map[string]any{"per_day": "many"}},
		"not object":   []any{1},
	} {
		if code, out := g.do("POST", "/admin/quota/plans", map[string]any{"id": "bad", "name": "Bad", "quota_def": def}, g.adminAuth...); code != 400 {
			t.Errorf("create %s: %d %s", name, code, out)
		}
		if code, out := g.do("PUT", "/admin/quota/plans/ok", map[string]any{"quota_def": def}, g.adminAuth...); code != 400 {
			t.Errorf("update %s: %d %s", name, code, out)
		}
		if code, out := g.do("PUT", "/admin/quota/users/kim", map[string]any{"plan_id": "ok", "override_quota_def": def}, g.adminAuth...); code != 400 {
			t.Errorf("user override %s: %d %s", name, code, out)
		}
	}
	g.admin("PUT", "/admin/quota/users/kim", map[string]any{"plan_id": "ok", "override_quota_def": map[string]any{"concurrent_sessions": 1}})
}
