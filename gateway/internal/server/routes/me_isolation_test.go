package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/traces"
)

func TestScrubSpanForUser_RemovesOperatorInternals(t *testing.T) {
	sp := traces.Span{
		TraceID: "0123456789abcdef0123456789abcdef",
		SpanID:  "0123456789abcdef",
		OwnerID: "u-1",
		CostUSD: 0.042,
		Attributes: map[string]any{
			"gen_ai.request.model":          "claude-sonnet-4",
			"gen_ai.usage.input_tokens":     float64(120),
			"gateway.cost.usd":              0.042,
			"gateway.cost.upstream_usd":     0.031,
			"gateway.cost.margin_usd":       0.011,
			"gateway.served_by":             "openrouter-pool-2",
			"gateway.credential_id":         "cred-secret",
			"gateway.credential_label":      "prod-key-1",
			"gateway.route_id":              "route-9",
			"gateway.failover_trail":        []string{"anthropic", "openrouter"},
			"gateway.attempts":              float64(2),
			"gateway.error.upstream_status": float64(429),
		},
	}

	got := scrubSpanForUser(sp)
	for _, hidden := range hiddenSpanAttributes {
		if _, ok := got.Attributes[hidden]; ok {
			t.Fatalf("expected hidden attribute %q to be scrubbed", hidden)
		}
	}
	if got.Attributes["gateway.cost.usd"] != 0.042 {
		t.Fatalf("expected billed cost preserved, got %v", got.Attributes["gateway.cost.usd"])
	}
	if got.Attributes["gen_ai.request.model"] != "claude-sonnet-4" {
		t.Fatalf("expected model preserved, got %v", got.Attributes["gen_ai.request.model"])
	}
	if sp.Attributes["gateway.served_by"] != "openrouter-pool-2" {
		t.Fatalf("expected original span map not to be mutated")
	}
}

func TestScrubUsageDetailEventForUser(t *testing.T) {
	prov := "openrouter"
	served := "openrouter-pool-1"
	status := 429
	detail := "internal upstream quota hit"
	e := usageDetailEvent{
		id:             7,
		ts:             time.Unix(1700000000, 0).UTC(),
		userID:         "u-1",
		provider:       prov,
		model:          "deepseek-v3",
		servedBy:       &served,
		kind:           "chat",
		cost:           0.005,
		attempts:       3,
		upstreamStatus: &status,
		errDetail:      &detail,
	}
	m := scrubUsageDetailEventForUser(e)
	if m["provider"] != nil {
		t.Fatalf("expected provider nil, got %v", m["provider"])
	}
	if m["served_by"] != "" {
		t.Fatalf("expected served_by empty, got %v", m["served_by"])
	}
	if m["upstream_status"] != nil {
		t.Fatalf("expected upstream_status nil, got %v", m["upstream_status"])
	}
	if m["error_detail"] != nil {
		t.Fatalf("expected error_detail nil, got %v", m["error_detail"])
	}
	if m["attempts"] != 1 {
		t.Fatalf("expected attempts normalized to 1, got %v", m["attempts"])
	}
	if m["failover_trail"] != nil {
		t.Fatalf("expected failover_trail nil, got %v", m["failover_trail"])
	}
	if m["cost_usd"] != 0.005 {
		t.Fatalf("expected billed cost preserved, got %v", m["cost_usd"])
	}
}

func TestUserAnalyticsAndTracesRequireAuth(t *testing.T) {
	uh := &UserHandler{}
	th := &TracesHandler{}

	checks := []struct {
		name string
		fn   http.HandlerFunc
	}{
		{"summary", uh.UsageMeSummary},
		{"timeline", uh.UsageMeTimeline},
		{"stacked", uh.UsageMeTimelineStacked},
		{"top-models", uh.UsageMeTopModels},
		{"by-month", uh.UsageMeByMonth},
		{"latency", uh.UsageMeLatencyStats},
		{"errors", uh.UsageMeErrorBreakdown},
		{"heatmap", uh.UsageMeHourlyHeatmap},
		{"cache", uh.UsageMeCacheStats},
		{"by-app", uh.UsageMeByApp},
		{"sessions-page", uh.UsageMeSessionsPage},
		{"requests-page", uh.UsageMeRequestsPage},
		{"pivot", uh.UsageMePivot},
		{"compare", uh.UsageMeCompareAliases},
		{"traces-list", th.ListMine},
		{"traces-get", th.GetMine},
		{"traces-stats", th.StatsMine},
		{"traces-tools", th.ToolsMine},
		{"traces-failures", th.FailuresMine},
		{"traces-occurrences", th.FailureOccurrencesMine},
		{"feedback-list", th.ListFeedbackMine},
		{"feedback-summary", th.FeedbackSummaryMine},
	}

	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()
			tc.fn(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: expected 401, got %d", tc.name, rec.Code)
			}
		})
	}
}

func TestUsageMePivotRejectsInternalDimensions(t *testing.T) {
	uh := &UserHandler{}
	ctx := auth.WithPrincipal(context.Background(), &auth.Principal{UserID: "u-1"})

	for _, q := range []string{
		"row=user_id&col=model&value=requests",
		"row=provider&col=model&value=requests",
		"row=served_by&col=model&value=requests",
		"row=model&col=day&value=failovers",
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/usage/me/pivot?"+q, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		uh.UsageMePivot(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("query %q: expected 400, got %d", q, rec.Code)
		}
	}
}

func TestChatAttribution_OpenStandardFallbacks(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("X-Title", "my-ide")
	r.Header.Set("X-Session-Id", "sess-123")
	a := chatAttribution(r)
	if a.AppID != "my-ide" {
		t.Fatalf("expected X-Title fallback, got %q", a.AppID)
	}
	if a.SessionID != "sess-123" {
		t.Fatalf("expected X-Session-Id fallback, got %q", a.SessionID)
	}

	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r2.Header.Set("X-Runtime-App-Id", "runtime-app")
	r2.Header.Set("X-Title", "ignored-title")
	r2.Header.Set("X-Runtime-Session-Id", "runtime-sess")
	r2.Header.Set("X-Session-Id", "ignored-sess")
	a2 := chatAttribution(r2)
	if a2.AppID != "runtime-app" || a2.SessionID != "runtime-sess" {
		t.Fatalf("expected X-Runtime-* precedence, got app=%q sess=%q", a2.AppID, a2.SessionID)
	}
}
