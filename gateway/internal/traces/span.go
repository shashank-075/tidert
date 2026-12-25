package traces

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/db"
)

const (
	StatusUnset = 0
	StatusOK    = 1
	StatusError = 2
)

// gatewayService is the service of the spans the gateway makes itself.
const gatewayService = "gateway"

type Span struct {
	TraceID       string         `json:"trace_id"`
	SpanID        string         `json:"span_id"`
	ParentSpanID  string         `json:"parent_span_id,omitempty"`
	OwnerID       string         `json:"-"`
	Service       string         `json:"service"`
	Name          string         `json:"name"`
	StartNs       int64          `json:"start_ns"`
	EndNs         int64          `json:"end_ns"`
	StatusCode    int            `json:"status_code"`
	StatusMessage string         `json:"status_message,omitempty"`
	IsError       bool           `json:"is_error"`
	CostUSD       float64        `json:"cost_usd"`
	AppID         string         `json:"app_id,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	UserID        string         `json:"user_id,omitempty"`
	Attributes    map[string]any `json:"attributes"`
	Events        []Event        `json:"events,omitempty"`
	// later adds what takes time to compute, on the trace store's own workers, never on the request or on the usage
	// recorder's.
	later func(map[string]any)
	// recorded says that the gateway made this span itself, from a call it served.
	recorded bool
}

// finish computes what the span left for later.
func (s *Span) finish() {
	if s.later == nil {
		return
	}
	if s.Attributes == nil {
		s.Attributes = map[string]any{}
	}
	s.later(s.Attributes)
	s.later = nil
}

type Event struct {
	Name       string         `json:"name"`
	TimeNs     int64          `json:"time_ns"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

func (s *Span) derive() {
	if s.Attributes == nil {
		s.Attributes = map[string]any{}
	}
	if s.StatusCode == StatusError {
		s.IsError = true
	}
	for k, v := range s.Attributes {
		switch {
		case s.AppID == "" && strings.HasSuffix(k, ".app_id"):
			s.AppID, _ = v.(string)
		case s.SessionID == "" && strings.HasSuffix(k, ".session_id"):
			s.SessionID, _ = v.(string)
		case s.UserID == "" && (k == "enduser.id" || strings.HasSuffix(k, ".user_id")):
			s.UserID, _ = v.(string)
		case k == "gateway.cost.usd":
			if f, ok := v.(float64); ok {
				s.CostUSD = f
			}
		case strings.HasSuffix(k, ".tool.error") || k == "error.type":
			if str, ok := v.(string); ok && str != "" {
				s.IsError = true
			}
		}
	}
}

func FromUsage(e db.UsageEvent) Span {
	end := e.At
	if end.IsZero() {
		end = time.Now()
	}
	start := end.Add(-time.Duration(e.LatencyMS) * time.Millisecond)
	s := Span{
		SpanID:   e.CallID,
		OwnerID:  e.UserID,
		Service:  gatewayService,
		recorded: true,
		Name:     "chat " + e.Model,
		StartNs:  start.UnixNano(),
		EndNs:    end.UnixNano(),
		Attributes: map[string]any{
			"gen_ai.system":                    e.Provider,
			"gen_ai.request.model":             e.Model,
			"gen_ai.usage.input_tokens":        float64(e.PromptTokens),
			"gen_ai.usage.output_tokens":       float64(e.CompletionTokens),
			"gateway.usage.cache_read_tokens":  float64(e.CacheReadTokens),
			"gateway.usage.cache_write_tokens": float64(e.CacheWriteTokens),
			"gateway.cost.usd":                 e.TotalCostUSD,
			"gateway.cost.upstream_usd":        e.UpstreamCostUSD,
			"gateway.latency_ms":               float64(e.LatencyMS),
			"gateway.kind":                     e.Kind,
		},
	}
	if e.TraceID != nil && e.ParentSpanID != nil {
		s.TraceID, s.ParentSpanID = *e.TraceID, *e.ParentSpanID
	} else {
		s.TraceID = randomHex(16)
	}
	if e.ServedBy != "" {
		s.Attributes["gateway.served_by"] = e.ServedBy
	}
	if e.Attempts > 1 {
		s.Attributes["gateway.attempts"] = float64(e.Attempts)
	}
	put := func(k string, v *string) {
		if v != nil && *v != "" {
			s.Attributes[k] = *v
		}
	}
	if e.UserID != "" {
		s.Attributes["gateway.user_id"] = e.UserID
	}
	switch e.UsageSource {
	case db.UsageEstimated:
		s.Attributes["gateway.usage.estimated"] = true
	case db.UsageCounted:
		s.Attributes["gateway.usage.counted"] = true
	}
	if parts := e.ContextParts; parts != nil {
		s.later = func(attrs map[string]any) {
			if b := parts(); b != nil {
				attrs["gateway.context"] = b
			}
		}
	}
	if e.FinishReason != "" {
		s.Attributes["gen_ai.response.finish_reasons"] = e.FinishReason
	}
	if e.FirstTokenNS > 0 {
		s.Attributes["gateway.first_token_ns"] = float64(e.FirstTokenNS)
	}
	if e.FirstTokenMS > 0 {
		s.Attributes["gateway.first_token_ms"] = float64(e.FirstTokenMS)
	}
	if e.Temperature != nil {
		s.Attributes["gen_ai.request.temperature"] = *e.Temperature
	}
	if e.MaxTokens > 0 {
		s.Attributes["gen_ai.request.max_tokens"] = float64(e.MaxTokens)
	}
	if e.ToolsOffered > 0 {
		s.Attributes["gateway.tools_offered"] = float64(e.ToolsOffered)
	}
	put("gateway.app_id", e.AppID)
	put("gateway.session_id", e.ExternalSID)
	put("gateway.agent_id", e.AgentID)
	put("gateway.agent_role", e.AgentRole)
	put("gateway.run_id", e.RunID)
	if e.ErrorClass != nil && *e.ErrorClass != "" {
		s.StatusCode = StatusError
		s.StatusMessage = *e.ErrorClass
		if e.ErrorCode != nil && *e.ErrorCode != "" {
			s.StatusMessage += ": " + *e.ErrorCode
		}
		s.Attributes["error.type"] = *e.ErrorClass
		if e.ErrorCode != nil && *e.ErrorCode != "" {
			s.Attributes["gateway.error.code"] = *e.ErrorCode
		}
		if e.UpstreamStatus != nil {
			s.Attributes["gateway.error.upstream_status"] = float64(*e.UpstreamStatus)
		}
		if e.ErrorDetail != nil && *e.ErrorDetail != "" {
			s.Attributes["gateway.error.detail"] = *e.ErrorDetail
			s.StatusMessage += " — " + *e.ErrorDetail
		}
	}
	if s.SpanID == "" {
		s.SpanID = randomHex(8)
	}
	if s.SpanID == "" {
		s.SpanID = randomHex(8)
	}
	s.derive()
	return s
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
