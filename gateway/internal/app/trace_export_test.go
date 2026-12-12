package app

import (
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/tidert/tidert/gateway/internal/config"
)

type collector struct {
	mu    sync.Mutex
	spans []*tracepb.Span
}

func newCollector(t *testing.T) *collector {
	c := &collector{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req coltrace.ExportTraceServiceRequest
		if proto.Unmarshal(body, &req) == nil {
			c.mu.Lock()
			for _, rs := range req.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					c.spans = append(c.spans, ss.Spans...)
				}
			}
			c.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		out, _ := proto.Marshal(&coltrace.ExportTraceServiceResponse{})
		_, _ = w.Write(out)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "50")
	return c
}

func (c *collector) find(traceID string) *tracepb.Span {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.spans {
		if hex.EncodeToString(s.TraceId) == traceID {
			return s
		}
	}
	return nil
}

func TestTrace_ACollectorReceivesEachModelCallUnderItsTurnWithItsCost(t *testing.T) {
	col := newCollector(t)
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.004)
	headers := append(bearer(id.token(t, "c1")), "traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "X-Runtime-Session-Id", "s1")
	if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), headers...); code != 200 {
		t.Fatalf("chat: %d %s", code, out)
	}
	var span *tracepb.Span
	eventually(t, "the call's span at the collector", func() bool {
		span = col.find("4bf92f3577b34da6a3ce929d0e0e4736")
		return span != nil
	})
	if hex.EncodeToString(span.ParentSpanId) != "00f067aa0ba902b7" {
		t.Fatalf("the call hangs under %x, not under its turn", span.ParentSpanId)
	}
	var cost float64
	var session string
	latencyMS := int64(-1)
	for _, kv := range span.Attributes {
		switch kv.Key {
		case "gateway.cost.usd":
			cost = kv.Value.GetDoubleValue()
		case "gateway.session_id":
			session = kv.Value.GetStringValue()
		case "gateway.latency_ms":
			latencyMS = kv.Value.GetIntValue()
		}
	}
	if cost <= 0 || session != "s1" {
		t.Fatalf("cost %v, session %q", cost, session)
	}
	if latencyMS < 0 || int64(span.EndTimeUnixNano-span.StartTimeUnixNano) != latencyMS*int64(time.Millisecond) {
		t.Fatalf("the span lasts %dns, the call took %dms", span.EndTimeUnixNano-span.StartTimeUnixNano, latencyMS)
	}
}

func TestTrace_WithoutACollectorTheGatewayExportsNothingAndServesAsBefore(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.004)
	if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), append(bearer(id.token(t, "c1")), "traceparent", "garbage")...); code != 200 {
		t.Fatalf("chat: %d %s", code, out)
	}
}
