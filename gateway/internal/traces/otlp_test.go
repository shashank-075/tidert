package traces

import (
	"strings"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/tidert/tidert/gateway/internal/db"
)

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func export(spans ...*tracepb.Span) *coltrace.ExportTraceServiceRequest {
	return &coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", "tide")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}}
}

func turnSpan() *tracepb.Span {
	return &tracepb.Span{
		TraceId: []byte{0x4b, 0xf9, 0x2f, 0x35, 0x77, 0xb3, 0x4d, 0xa6, 0xa3, 0xce, 0x92, 0x9d, 0x0e, 0x0e, 0x47, 0x36},
		SpanId:  []byte{0, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7},
		Name:    "agent turn", StartTimeUnixNano: 1_000, EndTimeUnixNano: 5_000,
		Attributes: []*commonpb.KeyValue{str("tide.app_id", "support"), str("tide.session_id", "s1"), str("tide.agent_id", "assistant")},
	}
}

func TestDecode_AProtobufAndAJSONExportGiveTheSameSpans(t *testing.T) {
	req := export(turnSpan())
	pb, _ := proto.Marshal(req)
	js, _ := protojson.Marshal(req)
	for name, body := range map[string][]byte{"application/x-protobuf": pb, "application/json": js} {
		got, _, err := Decode(body, name, Limits{})
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %v %d", name, err, len(got))
		}
		s := got[0]
		if s.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || s.SpanID != "00f067aa0ba902b7" || s.ParentSpanID != "" {
			t.Fatalf("%s: ids %+v", name, s)
		}
		if s.Service != "tide" || s.AppID != "support" || s.SessionID != "s1" || s.EndNs-s.StartNs != 4000 {
			t.Fatalf("%s: %+v", name, s)
		}
	}
}

func TestDecode_ASpanThatFailedOrCarriesAToolErrorIsAnError(t *testing.T) {
	failed := turnSpan()
	failed.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "boom"}
	tool := turnSpan()
	tool.SpanId = []byte{1, 2, 3, 4, 5, 6, 7, 8}
	tool.Name = "tool draft"
	tool.Attributes = append(tool.Attributes, str("tide.tool.error", "refused"))
	body, _ := proto.Marshal(export(failed, tool))
	got, _, _ := Decode(body, "application/x-protobuf", Limits{})
	if len(got) != 2 || !got[0].IsError || got[0].StatusMessage != "boom" || !got[1].IsError {
		t.Fatalf("%+v", got)
	}
}

func TestDecode_RespectsTheLimitsAndDropsSpansWithoutValidIDs(t *testing.T) {
	sp := turnSpan()
	sp.Attributes = append(sp.Attributes, str("big", strings.Repeat("é", 5000)))
	for i := 0; i < 300; i++ {
		sp.Attributes = append(sp.Attributes, str("k"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+i/26)), "v"))
	}
	bad := turnSpan()
	bad.TraceId = make([]byte, 16)
	body, _ := proto.Marshal(export(sp, bad))
	got, _, err := Decode(body, "application/x-protobuf", Limits{MaxAttributes: 10, MaxValueBytes: 100})
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %d", err, len(got))
	}
	if len(got[0].Attributes) > 10 {
		t.Fatalf("attributes = %d", len(got[0].Attributes))
	}
	if v, ok := got[0].Attributes["big"].(string); ok && len(v) > 104 {
		t.Fatalf("value not clipped: %d bytes", len(v))
	}
	if _, _, err := Decode([]byte("not otlp"), "application/x-protobuf", Limits{}); err == nil {
		t.Fatal("garbage decoded")
	}
}

func TestFromUsage_AGatewayCallHangsUnderItsTurnWithItsCost(t *testing.T) {
	tid, pid, app, sid := "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7", "support", "s1"
	at := time.Unix(100, 0)
	s := FromUsage(db.UsageEvent{UserID: "u1", Provider: "anthropic", Model: "m", PromptTokens: 10, TotalCostUSD: 0.02, LatencyMS: 1500,
		AppID: &app, ExternalSID: &sid, TraceID: &tid, ParentSpanID: &pid, At: at})
	if s.TraceID != tid || s.ParentSpanID != pid || s.CostUSD != 0.02 || s.AppID != app || s.SessionID != sid || s.OwnerID != "u1" {
		t.Fatalf("%+v", s)
	}
	if s.EndNs != at.UnixNano() || s.EndNs-s.StartNs != int64(1500*time.Millisecond) {
		t.Fatalf("timing %+v", s)
	}
	alone := FromUsage(db.UsageEvent{UserID: "u1", Model: "m", At: at})
	if len(alone.TraceID) != 32 || alone.ParentSpanID != "" {
		t.Fatalf("an untraced call needs its own trace: %+v", alone)
	}
}

func BenchmarkDecode100Spans(b *testing.B) {
	spans := make([]*tracepb.Span, 100)
	for i := range spans {
		sp := turnSpan()
		sp.SpanId = []byte{1, 2, 3, 4, 5, 6, 7, byte(i + 1)}
		spans[i] = sp
	}
	body, _ := proto.Marshal(export(spans...))
	b.SetBytes(int64(len(body)))
	for i := 0; i < b.N; i++ {
		_, _, _ = Decode(body, "application/x-protobuf", Limits{MaxAttributes: 128, MaxValueBytes: 4096})
	}
}

func TestDecode_AnOTLPJSONExportWithHexIDsAsTheSpecWritesThem(t *testing.T) {
	body := []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},
	 "scopeSpans":[{"spans":[
	  {"traceId":"4bf92f3577b34da6a3ce929d0e0e4736","spanId":"00f067aa0ba902b7","parentSpanId":"1111111111111111","name":"checkout","kind":2,
	   "startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000000500000000","attributes":[{"key":"shop.app_id","value":{"stringValue":"web"}}]},
	  {"traceId":"not-hex","spanId":"00f067aa0ba902b8","name":"broken"}
	 ]}]}]}`)
	got, rejected, err := Decode(body, "application/json", Limits{})
	if err != nil || len(got) != 1 || rejected != 1 {
		t.Fatalf("spans %d, rejected %d, err %v", len(got), rejected, err)
	}
	s := got[0]
	if s.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || s.SpanID != "00f067aa0ba902b7" || s.ParentSpanID != "1111111111111111" || s.AppID != "web" || s.EndNs-s.StartNs != 500_000_000 {
		t.Fatalf("%+v", s)
	}
}

func TestFromUsage_AFailedCallKeepsWhatTheProviderSaid(t *testing.T) {
	class, code, detail, status := "upstream_error", "rate_limit", "Rate limit reached for claude-sonnet: 40,000 input tokens per minute", 429
	s := FromUsage(db.UsageEvent{UserID: "u1", Model: "m", ErrorClass: &class, ErrorCode: &code, ErrorDetail: &detail, UpstreamStatus: &status})
	if !s.IsError || s.StatusMessage != "upstream_error: rate_limit — "+detail {
		t.Fatalf("status = %q", s.StatusMessage)
	}
	if s.Attributes["gateway.error.detail"] != detail || s.Attributes["gateway.error.code"] != code || s.Attributes["gateway.error.upstream_status"] != float64(429) {
		t.Fatalf("attributes = %v", s.Attributes)
	}
}
