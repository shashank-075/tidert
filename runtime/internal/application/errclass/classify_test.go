package errclass

import (
	"errors"
	"strings"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		msg          string
		wantCode     string
		wantCategory string
		wantRetry    bool
	}{
		{"Error code: 401 Unauthorized", "auth_error", "auth", false},
		{"stream: provider error: rpc error: code = PermissionDenied desc = bifrost: provider API error (status 403)", "provider_refused", "provider", true},
		{"403 Forbidden: invalid token", "auth_error", "auth", false},
		{"invalid api key provided", "auth_error", "auth", false},
		{"insufficient balance for this request", "insufficient_balance", "billing", false},
		{"stream: provider error: rpc error: code = FailedPrecondition desc = bifrost: This product needs an active subscription.", "subscription_required", "billing", false},
		{"stream: provider error: rpc error: code = ResourceExhausted desc = bifrost: This service is temporarily unavailable.", "service_unavailable", "unavailable", false},
		{"upstream 503 Service Temporarily Unavailable", "provider_error", "provider", true},
		{"you exceeded your current quota", "insufficient_balance", "billing", false},
		{"429 Too Many Requests", "rate_limited", "rate_limit", true},
		{"this exceeds the model's context window", "context_overflow", "provider", false},
		{"rpc error: code = InvalidArgument desc = This model's maximum context length is 131072 tokens. However, your messages resulted in 140200 tokens.", "context_overflow", "provider", false},
		{"connection refused dialing gateway", "network_error", "network", true},
		{"upstream 503 server error", "provider_error", "provider", true},
		{"permission denied: workdir policy", "permission_denied", "security", false},
		{"session lock timeout", "session_busy", "internal", true},
		{"turn safety cutoff exceeded (no progress)", "turn_stalled", "internal", true},
		{"the model 'x' is not provided by TideRT", "model_not_provided_by_tide", "configuration", false},
		{`rpc error: code = InvalidArgument desc = bifrost: model "qwen25-7b-gpu:latest" is unknown (no DB alias, no provider prefix)`, "model_not_in_gateway_catalog", "configuration", false},
		{"rpc error: code = InvalidArgument desc = something else entirely malformed", "invalid_argument", "configuration", false},
		{`rpc error: code = NotFound desc = bifrost: model 'qwen25-7b-gpu:latest' not found`, "model_not_found_at_provider", "configuration", false},
		{"rpc error: code = NotFound desc = something else entirely missing", "invalid_argument", "configuration", false},
		{"stream: provider error: rpc error: code = Unknown desc = bifrost: provider API error (status 410)", "model_unavailable", "provider", false},
		{"stream: provider error: rpc error: code = Unknown desc = bifrost: provider API error (status 404)", "model_not_found_at_provider", "configuration", false},
		{"stream: provider error: rpc error: code = Unknown desc = bifrost: provider API error (status 400)", "invalid_argument", "provider", false},
		{"bifrost: provider API error (status 400): insufficient balance on this account", "insufficient_balance", "billing", false},
		{"bifrost: provider API error (status 400): invalid api key", "auth_error", "auth", false},
		{"bifrost: provider API error (status 400): prompt is too long for this model", "context_overflow", "provider", false},
		{"bifrost: provider API error (status 422): unknown field temperature", "invalid_argument", "provider", false},
		{"some totally unexpected thing", "internal_error", "internal", true},
	}
	for _, c := range cases {
		got := Classify(errors.New(c.msg))
		if got.Code != c.wantCode || got.Category != c.wantCategory || got.Retry != c.wantRetry {
			t.Errorf("Classify(%q) = {code:%q cat:%q retry:%v}, want {code:%q cat:%q retry:%v}",
				c.msg, got.Code, got.Category, got.Retry, c.wantCode, c.wantCategory, c.wantRetry)
		}
		if got.Error == "" || !strings.Contains(got.Detail, c.msg[:min(len(c.msg), 10)]) {
			t.Errorf("Classify(%q) missing human error/detail: %+v", c.msg, got)
		}
	}
	if got := Classify(nil); got.Code != "internal_error" {
		t.Errorf("Classify(nil) code = %q, want internal_error", got.Code)
	}

	notInCatalog := Classify(errors.New(`bifrost: model "qwen25-7b-gpu:latest" is unknown (no DB alias, no provider prefix)`))
	if !strings.Contains(strings.ToLower(notInCatalog.Error), "byok") {
		t.Errorf("model_not_in_gateway_catalog message should point the user at BYOK, got: %q", notInCatalog.Error)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestPermanent_MatchesTheClassifiersRetryVerdict(t *testing.T) {
	for _, msg := range []string{
		"model_not_provided_by_tide", "no db alias, no provider prefix", "model foo not found",
		"rpc error: code = NotFound", "insufficient balance", "401 unauthorized", "429 too many requests",
		"maximum context length", "session lock timeout", "loop_guard_hard_kill", "no progress",
		"connection refused", "502 bad gateway", "permission denied", "provider API error (status 410)", "boom",
	} {
		info := Classify(errors.New(msg))
		if Permanent(info.Code) == info.Retry {
			t.Errorf("%q: code %s retry=%v but permanent=%v", msg, info.Code, info.Retry, Permanent(info.Code))
		}
	}
}

func TestClassify_AMissingModelKeyIsAConfigurationErrorNotARetry(t *testing.T) {
	for _, msg := range []string{
		"runtime: the model key DEEPSEEK_API_KEY is not set for this app; set it with: tide secret set code-agent DEEPSEEK_API_KEY",
		"runtime: this app uses your own keys but you have no deepseek credential — add one in Settings › Credentials, or turn BYOK off for this app",
	} {
		got := Classify(errors.New(msg))
		if got.Code != "model_key_missing" || got.Retry || got.Category != "configuration" {
			t.Fatalf("%q: %+v", msg, got)
		}
		if !strings.Contains(got.Error, "DEEPSEEK_API_KEY") && !strings.Contains(got.Error, "credential") {
			t.Fatalf("the message keeps what to do: %q", got.Error)
		}
	}
}

func TestClassify_AProviderThatCannotBeReachedIsANetworkErrorSaidPlainly(t *testing.T) {
	for _, raw := range []string{
		"runtime: llm chat (iter 0): stream: provider error: rpc error: code = Unavailable desc = bifrost: failed to execute HTTP request to provider API",
		"failed to execute HTTP request to provider API",
		"circuit breaker open for provider vllm",
	} {
		info := Classify(errors.New(raw))
		if info.Code != "network_error" || !info.Retry || info.Error != "Network error connecting to the AI provider." {
			t.Errorf("%q: %+v", raw, info)
		}
	}
	info := Classify(errors.New("runtime: llm chat (iter 3): stream: provider error: rpc error: code = Internal desc = bifrost: the upstream said no"))
	if info.Error != "the upstream said no" {
		t.Errorf("the runtime's own framing reaches the person: %q", info.Error)
	}
}
