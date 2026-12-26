package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestPlans_AModelLimitStopsThatModelAndOnlyThatModel(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
	})
	admin := id.token(t, "admin-1", "roles", []string{"admin"})
	g.routeAs(up, "big", "big-upstream", admin)
	g.routeAs(up, "small", "small-upstream", admin)
	g.admin("POST", "/admin/quota/plans", map[string]any{
		"id": "capped", "name": "Capped",
		"quota_def": map[string]any{"models": map[string]any{"big": map[string]any{"requests": map[string]any{"per_day": 2}}}},
	})
	g.admin("PUT", "/admin/quota/users/ines", map[string]any{"plan_id": "capped"})
	g.admin("PUT", "/admin/quota/users/omar", map[string]any{"plan_id": "capped", "override_quota_def": map[string]any{"models": map[string]any{"small": map[string]any{"requests": map[string]any{"per_day": 1}}}}})
	_, key := g.createKey(bearer(id.token(t, "ines")), "chat:write", "embeddings:write")
	up.reply = jsonReplyUsage("ok", 1, 1)
	auth := []string{"Authorization", "Bearer " + key.Token}
	chat := func(body map[string]any) (int, string) {
		code, _, out := g.post("/v1/chat/completions", body, auth...)
		return code, out
	}
	for i := range 2 {
		if code, out := chat(map[string]any{"model": "big", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}); code != 200 {
			t.Fatalf("call %d to big: %d %s", i+1, code, out)
		}
	}
	code, out := chat(map[string]any{"model": "big", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	var body struct {
		Error struct {
			Type    string
			Message string
		} `json:"error"`
		Detail struct {
			Reason string
			Metric string
			Window string
			Model  string
			Limit  float64
		} `json:"detail"`
	}
	_ = json.Unmarshal([]byte(out), &body)
	if code != 429 || body.Detail.Reason != "model_quota_exceeded" || body.Detail.Model != "big" || body.Detail.Metric != "requests" || body.Detail.Window != "per_day" || body.Detail.Limit != 2 || !strings.Contains(body.Error.Message, "big") {
		t.Fatalf("a third call to big must be refused and say which model: %d %s", code, out)
	}
	if code, _, out := g.post("/v1/messages", map[string]any{"model": "big", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, auth...); code != 429 {
		t.Fatalf("/v1/messages counts the same limit: %d %s", code, out)
	}
	if code, _, out := g.post("/v1/responses", map[string]any{"model": "big", "input": "hi"}, auth...); code != 429 {
		t.Fatalf("/v1/responses counts the same limit: %d %s", code, out)
	}
	if code, _, out := g.post("/v1/embeddings", map[string]any{"model": "big", "input": "hi"}, auth...); code != 429 {
		t.Fatalf("/v1/embeddings counts the same limit: %d %s", code, out)
	}
	if code, out := chat(map[string]any{"model": "small", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}); code != 200 {
		t.Fatalf("another model is not limited: %d %s", code, out)
	}
	_, omarKey := g.createKey(bearer(id.token(t, "omar")), "chat:write")
	for i, want := range []int{200, 429} {
		if code, _, out := g.post("/v1/chat/completions", map[string]any{"model": "small", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, "Authorization", "Bearer "+omarKey.Token); code != want {
			t.Fatalf("a user's own override in short form applies, call %d: %d %s", i+1, code, out)
		}
	}
	before := up.count()
	code, out = chat(map[string]any{"model": "big", "models": []string{"small"}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if code != 200 || up.count() != before+1 || up.last()["model"] != "small-upstream" {
		t.Fatalf("a call that names a fallback goes to it: %d %s (upstream model %v)", code, out, up.last()["model"])
	}
}
