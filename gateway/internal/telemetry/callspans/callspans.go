package callspans

import (
	"context"
	"encoding/hex"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/tidert/tidert/gateway/internal/db"
)

const queueSize = 8192

func Enabled() bool {
	return strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")) != "" ||
		strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")) != ""
}

func Start(ctx context.Context) (observe func(db.UsageEvent), shutdown func(context.Context) error, err error) {
	if !Enabled() {
		return nil, func(context.Context) error { return nil }, nil
	}
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, nil, err
	}
	res, err := resource.New(ctx, resource.WithAttributes(semconv.ServiceName("gateway")), resource.WithFromEnv())
	if err != nil {
		return nil, nil, err
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter, sdktrace.WithMaxQueueSize(queueSize)),
		sdktrace.WithResource(res),
	)
	return New(provider.Tracer("gateway/calls")).Observe, provider.Shutdown, nil
}

type Spans struct {
	tracer trace.Tracer
}

func New(tracer trace.Tracer) *Spans {
	return &Spans{tracer: tracer}
}

func (s *Spans) Observe(e db.UsageEvent) {
	end := e.At
	if end.IsZero() {
		end = time.Now()
	}
	start := end.Add(-time.Duration(e.LatencyMS) * time.Millisecond)
	ctx := context.Background()
	if parent, ok := remoteParent(e); ok {
		ctx = trace.ContextWithRemoteSpanContext(ctx, parent)
	}
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.system", e.Provider),
		attribute.String("gen_ai.request.model", e.Model),
		attribute.Int("gen_ai.usage.input_tokens", e.PromptTokens),
		attribute.Int("gen_ai.usage.output_tokens", e.CompletionTokens),
		attribute.Int("gateway.usage.cache_read_tokens", e.CacheReadTokens),
		attribute.Int("gateway.usage.cache_write_tokens", e.CacheWriteTokens),
		attribute.Float64("gateway.cost.usd", e.TotalCostUSD),
		attribute.Float64("gateway.cost.upstream_usd", e.UpstreamCostUSD),
		attribute.Int64("gateway.latency_ms", e.LatencyMS),
		attribute.String("gateway.kind", e.Kind),
		attribute.String("gateway.user_id", e.UserID),
	}
	if e.ServedBy != "" {
		attrs = append(attrs, attribute.String("gateway.served_by", e.ServedBy))
	}
	if e.Attempts > 1 {
		attrs = append(attrs, attribute.Int("gateway.attempts", e.Attempts))
	}
	if e.FinishReason != "" {
		attrs = append(attrs, attribute.StringSlice("gen_ai.response.finish_reasons", []string{e.FinishReason}))
	}
	if e.FirstTokenNS > 0 {
		attrs = append(attrs, attribute.Int64("gateway.first_token_ns", e.FirstTokenNS))
	}
	if e.FirstTokenMS > 0 {
		attrs = append(attrs, attribute.Int64("gateway.first_token_ms", e.FirstTokenMS))
	}
	if e.Temperature != nil {
		attrs = append(attrs, attribute.Float64("gen_ai.request.temperature", *e.Temperature))
	}
	if e.MaxTokens > 0 {
		attrs = append(attrs, attribute.Int("gen_ai.request.max_tokens", e.MaxTokens))
	}
	if e.ToolsOffered > 0 {
		attrs = append(attrs, attribute.Int("gateway.tools_offered", e.ToolsOffered))
	}
	switch e.UsageSource {
	case db.UsageEstimated:
		attrs = append(attrs, attribute.Bool("gateway.usage.estimated", true))
	case db.UsageCounted:
		attrs = append(attrs, attribute.Bool("gateway.usage.counted", true))
	}
	attrs = appendText(attrs, "gateway.app_id", e.AppID)
	attrs = appendText(attrs, "gateway.session_id", e.ExternalSID)
	attrs = appendText(attrs, "gateway.agent_id", e.AgentID)
	attrs = appendText(attrs, "gateway.run_id", e.RunID)
	_, span := s.tracer.Start(ctx, "chat "+e.Model, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	if e.ErrorClass != nil && *e.ErrorClass != "" {
		message := *e.ErrorClass
		if e.ErrorCode != nil && *e.ErrorCode != "" {
			message += ": " + *e.ErrorCode
		}
		span.SetAttributes(attribute.String("error.type", *e.ErrorClass))
		if e.ErrorCode != nil && *e.ErrorCode != "" {
			span.SetAttributes(attribute.String("gateway.error.code", *e.ErrorCode))
		}
		if e.UpstreamStatus != nil {
			span.SetAttributes(attribute.Int("gateway.error.upstream_status", *e.UpstreamStatus))
		}
		if e.ErrorDetail != nil && *e.ErrorDetail != "" {
			span.SetAttributes(attribute.String("gateway.error.detail", *e.ErrorDetail))
			message += " — " + *e.ErrorDetail
		}
		span.SetStatus(codes.Error, message)
	}
	span.End(trace.WithTimestamp(end))
}

func appendText(attrs []attribute.KeyValue, key string, v *string) []attribute.KeyValue {
	if v == nil || *v == "" {
		return attrs
	}
	return append(attrs, attribute.String(key, *v))
}

func remoteParent(e db.UsageEvent) (trace.SpanContext, bool) {
	if e.TraceID == nil || e.ParentSpanID == nil {
		return trace.SpanContext{}, false
	}
	var tid trace.TraceID
	var sid trace.SpanID
	if _, err := hex.Decode(tid[:], []byte(*e.TraceID)); err != nil {
		return trace.SpanContext{}, false
	}
	if _, err := hex.Decode(sid[:], []byte(*e.ParentSpanID)); err != nil {
		return trace.SpanContext{}, false
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled, Remote: true})
	return sc, sc.IsValid()
}
