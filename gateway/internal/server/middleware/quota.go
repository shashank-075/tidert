package middleware

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/wire"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/extension"
	"github.com/tidert/tidert/gateway/internal/metrics"
	"github.com/tidert/tidert/gateway/internal/quota"
)

// RequireQuota gates the request on the user's quota state, PRE-DISPATCH:
// sticky-block fast path (pure RAM dict lookup) plus a synchronous
// evaluation of the live counters against the plan (registry TTL cache —
// no per-call DB IO in steady state). An at-limit user is refused on the
// very next request instead of one supervisor tick later, and blocks
// survive restarts (first request re-evaluates the Boot-restored counters).
func RequireQuota(engine *quota.Engine, gate extension.AccessGate) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := auth.FromContext(r.Context())
			if !ok || p == nil || p.UserID == "" {
				next.ServeHTTP(w, r)
				return
			}
			if p.IsAdmin() {
				next.ServeHTTP(w, r)
				return
			}
			appID := wire.Header(r.Header, "App-Id")
			appOrigin := wire.Header(r.Header, "App-Origin")
			if boundApp := principalBoundApp(p); boundApp != "" {
				appID = boundApp
				appOrigin = ""
			}
			if gate != nil {
				allowTrial := p.TokenType != "api_key" && (engine == nil || engine.CheckBlock(p.UserID) == nil)
				if routedReq, routed := gate(w, r, p.UserID, appID, appOrigin, allowTrial); routed {
					if routedReq != nil {
						if hold := quota.WalletHoldFrom(routedReq.Context()); hold != nil {
							defer hold.Release()
						}
						next.ServeHTTP(w, routedReq)
					}
					return
				}
			}
			if engine == nil {
				next.ServeHTTP(w, r)
				return
			}
			ctx := quota.WithSessionID(r.Context(), wire.SessionID(r.Header))
			r = r.WithContext(ctx)
			block, overageMode, release := engine.Admit(r.Context(), p.UserID)
			if block != nil && block.Reason == "wallet_in_use" {
				quota.WaitForWallet(r.Context(), func() bool {
					block, overageMode, release = engine.Admit(r.Context(), p.UserID)
					return block == nil || block.Reason != "wallet_in_use"
				})
			}
			if block == nil {
				hold := (*quota.WalletHold)(nil)
				if overageMode {
					hold = engine.HoldWallet(p.UserID, release)
				}
				if hold != nil {
					defer hold.Release()
					r = r.WithContext(quota.WithWalletHold(r.Context(), hold))
				} else {
					defer release()
				}
				if overageMode {
					// Plan is exhausted but the USD wallet is covering this
					// request — tag it so the async recorder debits the wallet
					// by the request's real cost. No extra work for normal
					// (within-plan) requests: they never reach this branch.
					r = r.WithContext(quota.WithOverageMode(r.Context()))
				}
				next.ServeHTTP(w, r)
				return
			}
			WriteQuotaBlock(w, block)
		})
	}
}

func principalBoundApp(p *auth.Principal) string {
	if p == nil || len(p.RawClaims) == 0 {
		return ""
	}
	for _, k := range []string{"app", "app_id"} {
		if s, ok := p.RawClaims[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func WriteQuotaBlock(w http.ResponseWriter, block *quota.BlockInfo) {
	metrics.QuotaBlocks.WithLabelValues(block.Metric, block.Window).Inc()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Quota-Metric", block.Metric)
	w.Header().Set("X-Quota-Window", block.Window)
	w.Header().Set("X-Quota-Limit", strconv.FormatFloat(block.Limit, 'f', -1, 64))
	w.Header().Set("X-Quota-Current", strconv.FormatFloat(block.Actual, 'f', -1, 64))
	retryAfter := block.BlockedUntil.UTC().Format("2006-01-02T15:04:05Z")
	w.Header().Set("X-Quota-Reset", retryAfter)
	status := http.StatusTooManyRequests
	if block.Reason == "wallet_empty" {
		status = http.StatusPaymentRequired
	}
	if wait := time.Until(block.BlockedUntil); status != http.StatusPaymentRequired && wait > 0 && (wait < time.Minute || block.Reason == "concurrent_sessions_exceeded") {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	}
	w.WriteHeader(status)
	// "error" is the OpenAI-shape block standard clients parse;
	// "detail" keeps the machine-readable legacy structure. The
	// structured fields ALSO ride in error.param (JSON string —
	// bifrost preserves param but drops "detail") so a future client
	// CAN surface a usage gauge. Nothing consumes param yet, and the
	// message stays number-free so users only see "upgrade".
	quotaParam, _ := json.Marshal(map[string]any{
		"metric": block.Metric, "window": block.Window,
		"limit": block.Limit, "actual": block.Actual, "retry_after": retryAfter,
	})
	message, errType := "Plan quota reached. Upgrade your plan to continue.", "quota_exceeded"
	if block.Metric == "prepaid_usd" { // a project's end user: never an upgrade pitch
		message, errType = "This service is temporarily unavailable.", "project_balance_exhausted"
	}
	if block.Reason == "wallet_in_use" {
		message, errType = "Too many requests at once for the remaining credit. Retry in a moment.", "wallet_in_use"
	}
	if block.Reason == "wallet_empty" {
		message, errType = "Insufficient wallet balance. Top up your account to continue.", "insufficient_balance"
	}
	if block.Reason == "concurrent_sessions_exceeded" {
		message, errType = "Too many conversations open at once for this plan. Finish one or retry later.", "concurrent_sessions_exceeded"
	}
	detail := map[string]any{
		"code":        "quota_exceeded",
		"reason":      block.Reason,
		"metric":      block.Metric,
		"window":      block.Window,
		"limit":       block.Limit,
		"actual":      block.Actual,
		"retry_after": retryAfter,
	}
	if block.Model != "" {
		message = "Plan quota reached for model " + block.Model + ". Use another model or upgrade your plan."
		detail["model"] = block.Model
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "error",
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    "quota_exceeded",
			"param":   string(quotaParam),
		},
		"detail": detail,
	})
}
