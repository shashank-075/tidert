package app

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestInternalWallet_TopupIdempotencyXAPIKeyAndPrepaidEnforcement(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
		c.GatewayServiceSecret = "topup-secret"
	})
	g.routeAs(up, "m1", "up-model", id.token(t, "admin-1", "roles", []string{"admin"}))
	g.admin("POST", "/admin/quota/plans", map[string]any{
		"id":        "payg",
		"name":      "Pay As You Go",
		"quota_def": map[string]any{"prepaid_only": true},
	})
	g.admin("PUT", "/admin/quota/users/amina", map[string]any{"plan_id": "payg"})

	userJWT := bearer(id.token(t, "amina"))
	code, key := g.createKey(userJWT, "chat:write", "models:read")
	if code != 201 {
		t.Fatalf("create api key: %d", code)
	}
	xAPIKey := []string{"X-Api-Key", key.Token}

	if code, out := g.do("GET", "/v1/models", nil, xAPIKey...); code != 200 {
		t.Fatalf("GET /v1/models with X-Api-Key: %d %s", code, out)
	}

	up.reply = jsonReplyUsage("hello", 1000, 500)
	code, out := g.do("POST", "/v1/chat/completions", chatOf("hi"), xAPIKey...)
	if code != 402 {
		t.Fatalf("expected 402 before wallet topup, got %d: %s", code, out)
	}
	if up.count() != 0 {
		t.Fatalf("blocked request reached upstream: %d", up.count())
	}
	for path, want := range map[string]int{"/v1/models/m1": 200, "/v1/models/no/such-model": 404} {
		if code, out := g.do("GET", path, nil, xAPIKey...); code != want {
			t.Fatalf("GET %s = %d, want %d: %s", path, code, want, out)
		}
	}

	if code, _ := g.do("POST", "/v1/internal/users/amina/topup", map[string]any{"ref": "tx-1", "amount_usd": 3.50}); code != 401 {
		t.Fatalf("missing secret must return 401, got %d", code)
	}
	if code, _ := g.do("POST", "/v1/internal/users/amina/topup", map[string]any{"ref": "tx-1", "amount_usd": 3.50}, "X-Gateway-Internal-Secret", "wrong"); code != 401 {
		t.Fatalf("wrong secret must return 401, got %d", code)
	}
	if code, _ := g.do("POST", "/v1/internal/users/amina/topup", map[string]any{"ref": "", "amount_usd": 3.50}, "X-Gateway-Internal-Secret", "topup-secret"); code != 400 {
		t.Fatalf("empty ref must return 400, got %d", code)
	}
	if code, _ := g.do("POST", "/v1/internal/users/amina/topup", map[string]any{"ref": "tx-bad", "amount_usd": 0}, "X-Gateway-Internal-Secret", "topup-secret"); code != 400 {
		t.Fatalf("non-positive amount must return 400, got %d", code)
	}

	code, out = g.do("POST", "/v1/internal/users/amina/topup", map[string]any{"ref": "tx-1", "amount_usd": 3.50}, "X-Gateway-Internal-Secret", "topup-secret")
	if code != 200 {
		t.Fatalf("topup: %d %s", code, out)
	}
	var topupResp struct {
		Applied    bool    `json:"applied"`
		BalanceUSD float64 `json:"balance_usd"`
	}
	if err := json.Unmarshal(out, &topupResp); err != nil || !topupResp.Applied || math.Abs(topupResp.BalanceUSD-3.50) > 1e-6 {
		t.Fatalf("unexpected topup response: %s", out)
	}

	code, out = g.do("POST", "/v1/internal/users/amina/topup", map[string]any{"ref": "tx-1", "amount_usd": 3.50}, "X-Gateway-Internal-Secret", "topup-secret")
	if code != 200 {
		t.Fatalf("duplicate topup: %d %s", code, out)
	}
	if err := json.Unmarshal(out, &topupResp); err != nil || topupResp.Applied || math.Abs(topupResp.BalanceUSD-3.50) > 1e-6 {
		t.Fatalf("duplicate topup must not double-credit: %s", out)
	}

	code, out = g.do("GET", "/v1/credits", nil, xAPIKey...)
	if code != 200 {
		t.Fatalf("GET /v1/credits: %d %s", code, out)
	}
	var creditsResp struct {
		Data struct {
			TotalCredits          float64 `json:"total_credits"`
			RemainingCredits      float64 `json:"remaining_credits"`
			WalletBalanceUSD      float64 `json:"wallet_balance_usd"`
			WalletGrantedTotalUSD float64 `json:"wallet_granted_total_usd"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &creditsResp); err != nil {
		t.Fatalf("decode credits: %v (%s)", err, out)
	}
	if math.Abs(creditsResp.Data.WalletBalanceUSD-3.50) > 1e-6 || math.Abs(creditsResp.Data.RemainingCredits-3.50) > 1e-6 || math.Abs(creditsResp.Data.TotalCredits-3.50) > 1e-6 {
		t.Fatalf("unexpected credits payload: %s", out)
	}

	if code, out := g.do("POST", "/v1/chat/completions", chatOf("hi"), xAPIKey...); code != 200 {
		t.Fatalf("funded request with X-Api-Key failed: %d %s", code, out)
	}

	eventually(t, "wallet balance is debited after usage recording", func() bool {
		c, b := g.do("GET", "/v1/internal/users/amina/wallet", nil, "X-Gateway-Internal-Secret", "topup-secret")
		if c != 200 {
			return false
		}
		var w struct {
			BalanceUSD      float64 `json:"balance_usd"`
			GrantedTotalUSD float64 `json:"granted_total_usd"`
		}
		_ = json.Unmarshal(b, &w)
		return w.GrantedTotalUSD == 3.50 && w.BalanceUSD < 3.50 && w.BalanceUSD > 3.40
	})

	_, out = g.do("GET", "/v1/credits", nil, xAPIKey...)
	var spent struct {
		Data struct {
			TotalUsage float64 `json:"total_usage"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &spent); err != nil || spent.Data.TotalUsage <= 0 {
		t.Fatalf("credits must report what was spent: %v %s", err, out)
	}
}
