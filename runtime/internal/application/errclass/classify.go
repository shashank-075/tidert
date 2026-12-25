package errclass

import (
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
)

type Info struct {
	Error    string
	Code     string
	Category string
	Detail   string
	Retry    bool
}

// ForAudience shapes an error for who will read it. An end user of a published
// agent (principal "eu_…") is the creator's customer: never the internal cause,
// and never the creator's billing state, only that the assistant is unavailable.
// Everyone else gets the info unchanged.
func ForAudience(info Info, userID string) Info {
	if !strings.HasPrefix(userID, "eu_") {
		return info
	}
	info.Detail = ""
	switch {
	case info.Category == "billing", info.Category == "configuration", info.Category == "auth",
		info.Code == "service_unavailable":
		info.Error = "This assistant is not available right now."
	}
	return info
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func anyOf(s string, kws ...string) bool {
	for _, k := range kws {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

func stripInternalFraming(s string) string {
	cur := strings.TrimSpace(s)
	if idx := strings.Index(strings.ToLower(cur), "stream: provider error:"); idx > 0 {
		cur = cur[idx:]
	}
	for {
		prev := cur
		if strings.HasPrefix(strings.ToLower(cur), "stream: provider error:") {
			cur = strings.TrimSpace(cur[len("stream: provider error:"):])
		}
		if idx := strings.Index(strings.ToLower(cur), "rpc error:"); idx == 0 {
			if descIdx := strings.Index(cur, "desc ="); descIdx >= 0 {
				cur = strings.TrimSpace(cur[descIdx+len("desc ="):])
			}
		}
		if strings.HasPrefix(strings.ToLower(cur), "bifrost:") {
			cur = strings.TrimSpace(cur[len("bifrost:"):])
		}
		if cur == prev {
			break
		}
	}
	if cur == "" {
		return s
	}
	return cur
}

func Classify(err error) Info {
	if err == nil {
		return Info{Error: "An unexpected error occurred.", Code: "internal_error", Category: "internal", Retry: true}
	}
	msg := err.Error()
	detail := clip(msg, 500)
	cleaned := clip(stripInternalFraming(msg), 500)
	low := strings.ToLower(msg)

	switch {
	// First, because such a refusal states token counts, and 140200 reads as a 402 to the cases below.
	case contextcompact.IsContextOverflow(err):
		return Info{Error: "Message too long for the model's context window.", Code: "context_overflow", Category: "provider", Retry: false, Detail: detail}
	case strings.Contains(low, "is not set for this app; set it with") || strings.Contains(low, "uses your own keys but you have no"):
		return Info{Error: cleaned, Code: "model_key_missing", Category: "configuration", Retry: false, Detail: detail}
	case strings.Contains(low, "model_not_provided_by_tide") || strings.Contains(low, "is not provided by tide"):
		return Info{
			Error: "This model is not provided by the gateway. Configure your own credentials for this provider, or use a supported model.",
			Code:  "model_not_provided_by_tide", Category: "configuration", Retry: false, Detail: detail,
		}
	// the gateway's (bifrost's) own catalog-miss error - happens when an agent's
	// brain names a local/custom model (e.g. an Ollama tag) but the app
	// isn't actually routing direct: the model was never going to resolve,
	// so retrying it 10 more times just delays the real fix.
	case strings.Contains(low, "no db alias, no provider prefix") ||
		(strings.Contains(low, "model") && strings.Contains(low, "is unknown")):
		return Info{
			Error: "This model isn't provided by the gateway. Enable BYOK for this app (in its settings) and add your own credential for it.",
			Code:  "model_not_in_gateway_catalog", Category: "configuration", Retry: false, Detail: detail,
		}
	// Different from the case above: BYOK is already routing direct (that
	// part worked), but the provider itself doesn't have this exact model -
	// e.g. an Ollama tag that was never pulled. Same reasoning: the name is
	// wrong, retrying it verbatim 10 times changes nothing.
	case strings.Contains(low, "model") && strings.Contains(low, "not found"):
		return Info{
			Error: "The model name your provider was given doesn't exist there. Check the spelling in the Brain form, or pull/install it on your local server first.",
			Code:  "model_not_found_at_provider", Category: "configuration", Retry: false, Detail: detail,
		}
	// gRPC InvalidArgument/NotFound are client/request-shape errors by
	// definition (see the gRPC status code spec) - never transient, so never
	// worth the retry budget even when we don't have a friendlier message.
	case strings.Contains(low, "status 410") || strings.Contains(low, "410 gone"):
		return Info{
			Error: "The requested model is no longer available from the provider. Select another model.",
			Code:  "model_unavailable", Category: "provider", Retry: false, Detail: detail,
		}
	case strings.Contains(low, "provider api error") && strings.Contains(low, "status 404"):
		return Info{
			Error: "The requested model or endpoint was not found at the provider.",
			Code:  "model_not_found_at_provider", Category: "configuration", Retry: false, Detail: detail,
		}
	case strings.Contains(low, "invalidargument") || strings.Contains(low, "code = notfound"):
		return Info{Error: cleaned, Code: "invalid_argument", Category: "configuration", Retry: false, Detail: detail}
	// The gateway refuses a published project with an empty balance: final until
	// its creator tops it up, and its end users never see an upgrade pitch.
	case strings.Contains(low, "resourceexhausted") && strings.Contains(low, "this service is temporarily unavailable"):
		return Info{Error: "This service is temporarily unavailable.", Code: "service_unavailable", Category: "unavailable", Retry: false, Detail: detail}
	// The gateway refuses a product whose subscription or trial has ended: final
	// until the person subscribes, never a passing network issue.
	case strings.Contains(low, "subscription_required") || strings.Contains(low, "needs an active subscription"):
		return Info{Error: "This product needs an active subscription.", Code: "subscription_required", Category: "billing", Retry: false, Detail: detail}
	case anyOf(low, "insufficient", "quota", "balance", "billing", "payment", "402", "exceeded your current quota", "budget"):
		// Product-facing, gateway-managed billing: the user upgrades their plan,
		// they don't "check their API billing". Keep "Quota" so the client's
		// humanizeError still classifies it as a quota error (upgrade layout).
		return Info{Error: "Quota reached — upgrade your plan for more usage.", Code: "insufficient_balance", Category: "billing", Retry: false, Detail: detail}
	// The gateway passing on an upstream provider's refusal: not the user's
	// credentials, often transient, so retried and then sent to the fallback.
	case strings.Contains(low, "provider api error") && strings.Contains(low, "403"):
		return Info{Error: "The AI provider refused the request. Retrying.", Code: "provider_refused", Category: "provider", Retry: true, Detail: detail}
	case anyOf(low, "401", "unauthorized", "invalid api key", "api key", "token expired", "forbidden", "403", "authentication"):
		return Info{Error: "Authentication failed. Check your API key or token.", Code: "auth_error", Category: "auth", Retry: false, Detail: detail}
	case anyOf(low, "rate limit", "429", "too many requests", "throttl"):
		return Info{Error: "Rate limited by the provider. Please wait a moment.", Code: "rate_limited", Category: "rate_limit", Retry: true, Detail: detail}
	case anyOf(low, "context length", "context window", "maximum context", "token limit", "too long"):
		return Info{Error: "Message too long for the model's context window.", Code: "context_overflow", Category: "provider", Retry: false, Detail: detail}
	// After billing, auth, rate limits and context overflow: providers answer
	// those with a 400 too, and each tells the user something more useful.
	case strings.Contains(low, "provider api error") && (strings.Contains(low, "status 400") || strings.Contains(low, "status 422")):
		return Info{
			Error: "The AI provider rejected the request parameters.",
			Code:  "invalid_argument", Category: "provider", Retry: false, Detail: detail,
		}
	case strings.Contains(low, "lock timeout") || strings.Contains(low, "session lock"):
		return Info{Error: "Another turn is still running on this session. Wait for it to finish.", Code: "session_busy", Category: "internal", Retry: true, Detail: detail}
	case strings.Contains(low, "loop_guard_hard_kill") || strings.Contains(low, "turn aborted to prevent runaway"):
		return Info{Error: "The agent got stuck calling the same broken tool. The turn was stopped to prevent runaway. Rephrase or start a fresh session.", Code: "agent_loop_killed", Category: "internal", Retry: true, Detail: detail}
	case strings.Contains(low, "no progress") || strings.Contains(low, "safety window") || strings.Contains(low, "safety cutoff"):
		return Info{Error: "The turn stalled — a tool or model call made no progress within the safety window.", Code: "turn_stalled", Category: "internal", Retry: true, Detail: detail}
	case anyOf(low, "connection", "timeout", "timed out", "unreachable", "dns", "ssl", "eof", "reset by peer", "connection refused",
		"failed to execute http request", "code = unavailable", "circuit breaker open"):
		return Info{Error: "Network error connecting to the AI provider.", Code: "network_error", Category: "network", Retry: true, Detail: detail}
	case anyOf(low, "500", "502", "503", "504", "server error", "internal server"):
		return Info{Error: "The AI provider returned a server error. Try again.", Code: "provider_error", Category: "provider", Retry: true, Detail: detail}
	case strings.Contains(low, "permission denied") || strings.Contains(low, "permission"):
		return Info{Error: "Permission denied: " + clip(cleaned, 200), Code: "permission_denied", Category: "security", Retry: false, Detail: detail}
	default:
		return Info{Error: cleaned, Code: "internal_error", Category: "internal", Retry: true, Detail: detail}
	}
}

var permanent = map[string]bool{
	"model_not_provided_by_tide":   true,
	"model_not_in_gateway_catalog": true,
	"model_not_found_at_provider":  true,
	"model_unavailable":            true,
	"invalid_argument":             true,
	"insufficient_balance":         true,
	"subscription_required":        true,
	"service_unavailable":          true,
	"auth_error":                   true,
	"context_overflow":             true,
	"permission_denied":            true,
}

func Permanent(code string) bool {
	return permanent[code]
}
