package app

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestEmbeddings_OpenAICompatBatchAndPrepaidBilling(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
		c.GatewayServiceSecret = "emb-secret"
	})
	g.routeAs(up, "text-embed-3", "text-embedding-3-small", id.token(t, "admin-1", "roles", []string{"admin"}))
	g.admin("POST", "/admin/quota/plans", map[string]any{
		"id":        "payg",
		"name":      "Pay As You Go",
		"quota_def": map[string]any{"prepaid_only": true},
	})
	g.admin("PUT", "/admin/quota/users/fatou", map[string]any{"plan_id": "payg"})

	userJWT := bearer(id.token(t, "fatou"))
	_, key := g.createKey(userJWT, "embeddings:write")

	if code, _ := g.do("POST", "/v1/embeddings", map[string]any{
		"model": "text-embed-3",
		"input": []string{"first chunk", "second chunk"},
	}, "Authorization", "Bearer "+key.Token); code != 402 {
		t.Fatalf("expected 402 on empty prepaid wallet for /v1/embeddings, got %d", code)
	}

	g.do("POST", "/v1/internal/users/fatou/topup", map[string]any{
		"ref":        "emb-topup-1",
		"amount_usd": 2.00,
	}, "X-Gateway-Internal-Secret", "emb-secret")

	up.reply = func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"model":  "text-embedding-3-small",
			"data": []any{
				map[string]any{"object": "embedding", "index": 0, "embedding": []float64{0.1, 0.2, 0.3}},
				map[string]any{"object": "embedding", "index": 1, "embedding": []float64{0.4, 0.5, 0.6}},
			},
			"usage": map[string]any{"prompt_tokens": 120, "total_tokens": 120},
		})
	}

	code, out := g.do("POST", "/v1/embeddings", map[string]any{
		"model":      "text-embed-3",
		"input":      []string{"first chunk", "second chunk"},
		"dimensions": 3,
	}, "Authorization", "Bearer "+key.Token)
	if code != 200 {
		t.Fatalf("POST /v1/embeddings: %d %s", code, out)
	}

	var resp struct {
		Object string `json:"object"`
		Model  string `json:"model"`
		Data   []struct {
			Object    string    `json:"object"`
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("decode embeddings response: %v (%s)", err, out)
	}
	if resp.Object != "list" || resp.Model != "text-embed-3" || len(resp.Data) != 2 || len(resp.Data[0].Embedding) != 3 || resp.Usage.PromptTokens != 120 {
		t.Fatalf("unexpected embeddings payload: %s", out)
	}
}
