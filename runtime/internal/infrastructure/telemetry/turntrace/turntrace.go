package turntrace

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/traceid"
)

const (
	staleAfter   = 30 * time.Minute
	maxOpenTurns = 50_000
	queueSize    = 8192
)

type Subscriber interface {
	SubscribeAll(cb func(sessionstore.Event)) (*sessionstore.Subscription, error)
}

func Enabled() bool {
	return standardEndpoint() || extraURL() != ""
}

func standardEndpoint() bool {
	return strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")) != "" ||
		strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")) != ""
}

func extraURL() string {
	return strings.TrimSpace(os.Getenv("TIDE_TRACE_EXTRA_URL"))
}

// extraHeaders reads TIDE_TRACE_EXTRA_HEADERS in the OTEL_EXPORTER_OTLP_HEADERS
// format (key=value pairs separated by commas, values URL-encoded).
func extraHeaders() map[string]string {
	headers := map[string]string{}
	for _, pair := range strings.Split(os.Getenv("TIDE_TRACE_EXTRA_HEADERS"), ",") {
		key, value, ok := strings.Cut(pair, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			continue
		}
		if decoded, err := url.PathUnescape(strings.TrimSpace(value)); err == nil {
			value = decoded
		}
		headers[key] = strings.TrimSpace(value)
	}
	return headers
}

// exporters returns one exporter for the standard OTLP variables and one for
// TIDE_TRACE_EXTRA_URL. The extra one never takes the standard headers, so a
// collector's token is not sent to the second destination.
func exporters(ctx context.Context) ([]sdktrace.SpanExporter, error) {
	var out []sdktrace.SpanExporter
	if standardEndpoint() {
		exporter, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, exporter)
	}
	if target := extraURL(); target != "" {
		exporter, err := otlptracehttp.New(ctx,
			otlptracehttp.WithEndpointURL(target),
			otlptracehttp.WithHeaders(extraHeaders()),
		)
		if err != nil {
			return nil, err
		}
		out = append(out, exporter)
	}
	return out, nil
}

var maxText = textLimit()

func textLimit() int {
	if n, err := strconv.Atoi(os.Getenv("TIDE_TRACE_MAX_TEXT")); err == nil && n > 0 {
		return n
	}
	return 4096
}

// Start exports agent turns as traces. appNamespace, when set (workers.llm.app_namespace), prefixes each app id
// as the model calls name it at the gateway ("production/assistant"), so a turn and its calls sit under one app.
func Start(ctx context.Context, sessions Subscriber, logger *slog.Logger, appNamespace string) (func(context.Context) error, error) {
	if !Enabled() {
		return func(context.Context) error { return nil }, nil
	}
	targets, err := exporters(ctx)
	if err != nil {
		return nil, err
	}
	res, err := turnResource(ctx)
	if err != nil {
		return nil, err
	}
	service, _ := res.Set().Value(semconv.ServiceNameKey)
	options := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithIDGenerator(turnIDs{}),
	}
	for _, exporter := range targets {
		options = append(options, sdktrace.WithBatcher(exporter, sdktrace.WithMaxQueueSize(queueSize)))
	}
	provider := sdktrace.NewTracerProvider(options...)
	rec := NewRecorder(provider.Tracer("tide/turns"))
	rec.appNamespace = appNamespace
	sub, err := sessions.SubscribeAll(rec.Observe)
	if err != nil {
		_ = provider.Shutdown(ctx)
		return nil, err
	}
	if logger != nil {
		logger.Info("turntrace: agent turns are exported as OpenTelemetry traces", slog.String("service", service.Emit()), slog.Int("destinations", len(targets)))
	}
	return func(ctx context.Context) error {
		sub.Cancel()
		return provider.Shutdown(ctx)
	}, nil
}

func turnResource(ctx context.Context) (*resource.Resource, error) {
	return resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName("tide")),
		resource.WithFromEnv(),
	)
}

type openTurn struct {
	ctx       context.Context
	span      trace.Span
	tools     map[string]trace.Span
	approvals map[string]time.Time
	asking    map[string]time.Time
	waited    map[string]time.Duration
	lastSeen  time.Time
	reports   int
	// recalled holds the distinctive words of the passages the memory gave the model in this turn; echoed counts
	// those the agent wrote back, a raw sign of whether the memory was used.
	recalled map[string]struct{}
	echoed   map[string]struct{}
}

type endedTurn struct {
	ctx context.Context
	at  time.Time
}

type Recorder struct {
	tracer       trace.Tracer
	appNamespace string
	turns        map[string]*openTurn
	ended        map[string]endedTurn
	now          func() time.Time
}

func NewRecorder(tracer trace.Tracer) *Recorder {
	return &Recorder{tracer: tracer, turns: map[string]*openTurn{}, ended: map[string]endedTurn{}, now: time.Now}
}

func (r *Recorder) appID(id string) string {
	if id == "" || r.appNamespace == "" {
		return id
	}
	return r.appNamespace + "/" + id
}

func (r *Recorder) Observe(ev sessionstore.Event) {
	at := time.Unix(0, ev.TsUnixNano)
	if ev.TsUnixNano == 0 {
		at = r.now()
	}
	switch ev.Type {
	case sessionstore.EventTurnStarted:
		r.startTurn(ev, at)
		return
	case sessionstore.EventTurnEnded:
		r.endTurn(ev, at)
		return
	}
	t := r.turns[ev.SessionID]
	if t == nil {
		r.afterTurn(ev, at)
		return
	}
	t.lastSeen = at
	if name, attrs, ok := contextEvent(ev); ok {
		t.span.AddEvent(name, trace.WithTimestamp(at), trace.WithAttributes(attrs...))
	}
	switch ev.Type {
	case sessionstore.EventContextRecalled:
		if rc := ev.Recall; rc != nil && rc.Text != "" {
			if t.recalled == nil {
				t.recalled, t.echoed = map[string]struct{}{}, map[string]struct{}{}
			}
			for _, w := range distinctWords(passages(rc.Text)) {
				t.recalled[w] = struct{}{}
			}
		}
	case sessionstore.EventAssistantMessage:
		if m := ev.Message; m != nil && len(t.recalled) > 0 {
			text := m.Content
			for _, part := range m.Parts {
				text += " " + part.Text
			}
			for _, w := range distinctWords(text) {
				if _, ok := t.recalled[w]; ok {
					t.echoed[w] = struct{}{}
				}
			}
		}
	case sessionstore.EventToolCall:
		r.startTool(t, ev, at)
	case sessionstore.EventToolResult:
		r.endTool(t, ev, at)
	case sessionstore.EventTokenUsage, sessionstore.EventCostUpdate:
		if c := ev.Cost; c != nil {
			t.span.SetAttributes(
				attribute.Int64("tide.tokens.in", c.TokensIn),
				attribute.Int64("tide.tokens.out", c.TokensOut),
				attribute.Int64("tide.tokens.cache_read", c.CacheReadTokens),
				attribute.Float64("tide.cost.usd", c.UsdTotal),
			)
		}
	case sessionstore.EventContextTokens:
		if c := ev.CtxTokens; c != nil {
			t.span.SetAttributes(
				attribute.Int("tide.context.tokens", c.Total),
				attribute.Int("tide.context.limit", c.Limit),
				attribute.Float64("tide.context.pressure", c.Pressure),
			)
			t.span.SetAttributes(breakdownAttributes(c.Breakdown)...)
		}
	case sessionstore.EventSecurityDecision:
		recordGuard(t, ev)
	case sessionstore.EventApprovalRequest:
		if p := ev.Approval; p != nil {
			if t.approvals == nil {
				t.approvals = map[string]time.Time{}
			}
			t.approvals[p.ID] = at
			if p.CallID != "" {
				if t.asking == nil {
					t.asking, t.waited = map[string]time.Time{}, map[string]time.Duration{}
				}
				t.asking[p.CallID] = at
			}
			t.span.AddEvent("approval requested", trace.WithTimestamp(at), trace.WithAttributes(
				attribute.String("tide.approval.kind", p.Kind),
				attribute.String("tide.approval.tool", p.ToolName),
				attribute.String("tide.approval.risk", p.RiskLevel),
			))
		}
	case sessionstore.EventApprovalGranted, sessionstore.EventApprovalDenied:
		if p := ev.Approval; p != nil {
			name := "approval granted"
			if ev.Type == sessionstore.EventApprovalDenied {
				name = "approval denied"
				if p.Status == sessionstore.ApprovalAnswered {
					name = "approval answered by a message"
				}
			}
			attrs := []attribute.KeyValue{attribute.String("tide.approval.tool", p.ToolName), attribute.String("tide.approval.reason", clip(p.Reason))}
			t.stopWaiting(p.CallID, at)
			if asked, ok := t.approvals[p.ID]; ok {
				attrs = append(attrs, attribute.Int64("tide.approval.wait_ms", at.Sub(asked).Milliseconds()))
				delete(t.approvals, p.ID)
			}
			t.span.AddEvent(name, trace.WithTimestamp(at), trace.WithAttributes(attrs...))
		}
	case sessionstore.EventTurnRetry:
		if p := ev.Retry; p != nil {
			t.span.AddEvent("model call retried", trace.WithTimestamp(at), trace.WithAttributes(
				attribute.Int("tide.retry.attempt", p.Attempt),
				attribute.String("tide.retry.code", p.Code),
				attribute.String("tide.retry.message", clip(p.Message)),
			))
		}
	case sessionstore.EventError:
		if p := ev.Error; p != nil {
			message := firstNonEmpty(p.Message, p.Error)
			t.span.AddEvent("exception", trace.WithTimestamp(at), trace.WithAttributes(
				attribute.String("exception.type", firstNonEmpty(p.Code, p.Category, "error")),
				attribute.String("exception.message", clip(message)),
				attribute.String("tide.error.source", p.Source),
			))
			if p.Fatal {
				t.span.SetStatus(codes.Error, clip(message))
			}
		}
	}
}

func (r *Recorder) startTurn(ev sessionstore.Event, at time.Time) {
	r.sweep(at)
	if old := r.turns[ev.SessionID]; old != nil {
		r.close(old, at, codes.Error, "a new turn started before this one ended")
	}
	attrs := []attribute.KeyValue{
		attribute.String("tide.session_id", ev.SessionID),
		attribute.String("tide.app_id", r.appID(ev.AppID)),
		attribute.String("tide.user_id", ev.UserID),
	}
	if ev.Turn != nil {
		attrs = append(attrs, attribute.String("tide.turn_id", ev.Turn.TurnID), attribute.String("tide.agent_id", ev.Turn.AgentID))
	}
	ctx := context.Background()
	if ev.Turn != nil {
		if ids, ok := traceid.Of(ev.SessionID, ev.Turn.TurnID, ev.Turn.TraceParent); ok {
			ctx = context.WithValue(ctx, turnIDsKey{}, turnSpanIDs{trace: ids.Trace, span: ids.Span})
			if ids.HasParent {
				ctx = trace.ContextWithRemoteSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
					TraceID: ids.Trace, SpanID: ids.Parent, TraceFlags: trace.FlagsSampled, Remote: true,
				}))
			}
		}
	}
	_, span := r.tracer.Start(ctx, "agent turn", trace.WithTimestamp(at), trace.WithAttributes(attrs...))
	r.turns[ev.SessionID] = &openTurn{ctx: trace.ContextWithSpan(context.Background(), span), span: span, tools: map[string]trace.Span{}, lastSeen: at}
}

func (r *Recorder) endTurn(ev sessionstore.Event, at time.Time) {
	t := r.turns[ev.SessionID]
	if t == nil {
		return
	}
	code, message := codes.Ok, ""
	if len(t.recalled) > 0 {
		t.span.SetAttributes(attribute.Int("tide.recall.words_given", len(t.recalled)), attribute.Int("tide.recall.words_echoed", len(t.echoed)))
	}
	if p := ev.Turn; p != nil {
		t.span.SetAttributes(attribute.String("tide.turn.status", p.Status), attribute.String("tide.turn.phase", p.Phase))
		if p.Code != "" {
			t.span.SetAttributes(attribute.String("tide.turn.code", p.Code))
		}
		switch p.Status {
		case "errored":
			code, message = codes.Error, clip(turnFailure(p))
		case "interrupted":
			reason := firstNonEmpty(p.Reason, p.Detail, "no reason was given")
			t.span.SetAttributes(attribute.String("tide.turn.interrupted_by", clip(reason)))
			t.span.AddEvent("turn.interrupted", trace.WithTimestamp(at), trace.WithAttributes(attribute.String("reason", clip(reason)), attribute.String("phase", p.Phase)))
		}
	}
	r.close(t, at, code, message)
	delete(r.turns, ev.SessionID)
	r.ended[ev.SessionID] = endedTurn{ctx: t.ctx, at: at}
}

// afterTurn draws what the runtime does to a session's context once its turn
// has ended (the recount, a background compaction, the next summary) as a
// short span under that turn, so it stays in the turn's trace.
func (r *Recorder) afterTurn(ev sessionstore.Event, at time.Time) {
	last, ok := r.ended[ev.SessionID]
	if !ok || at.Sub(last.at) > staleAfter {
		return
	}
	name, attrs, ok := contextEvent(ev)
	if !ok {
		return
	}
	_, span := r.tracer.Start(last.ctx, name, trace.WithTimestamp(at), trace.WithAttributes(attrs...))
	span.AddEvent(name, trace.WithTimestamp(at), trace.WithAttributes(attrs...))
	span.End(trace.WithTimestamp(at))
}

func contextEvent(ev sessionstore.Event) (string, []attribute.KeyValue, bool) {
	switch ev.Type {
	case sessionstore.EventTokenUsage:
		if c := ev.Cost; c != nil && c.ContextTokens > 0 {
			return "context measured", []attribute.KeyValue{attribute.Int64("tide.context.tokens", c.ContextTokens)}, true
		}
	case sessionstore.EventContextTokens:
		if c := ev.CtxTokens; c != nil {
			return "context measured", append([]attribute.KeyValue{
				attribute.Int("tide.context.tokens", c.Total),
				attribute.Int("tide.context.limit", c.Limit),
				attribute.Int("tide.context.window", c.Window),
				attribute.Float64("tide.context.pressure", c.Pressure),
			}, breakdownAttributes(c.Breakdown)...), true
		}
	case sessionstore.EventContextCompacting:
		if c := ev.CtxCompact; c != nil {
			return "context compacting", []attribute.KeyValue{
				attribute.String("tide.compact.reason", c.Reason),
				attribute.String("tide.compact.strategy", c.Strategy),
				attribute.Int("tide.compact.messages_dropped", c.MessagesDropped),
			}, true
		}
	case sessionstore.EventContextCompacted:
		if c := ev.CtxCompact; c != nil {
			name := "context compacted"
			if c.Reason == contextcompact.CauseRecapUpdate {
				name = "recap updated"
			} else if c.Strategy == contextcompact.OutcomeAborted || c.Strategy == contextcompact.OutcomeUnapplied {
				name = "compaction not applied"
			}
			return name, []attribute.KeyValue{
				attribute.String("tide.compact.reason", c.Reason),
				attribute.Int("tide.compact.measured_tokens", c.MeasuredTokens),
				attribute.Int("tide.compact.trigger_tokens", c.TriggerTokens),
				attribute.Int("tide.compact.limit_tokens", c.LimitTokens),
				attribute.Int("tide.compact.provider_tokens", c.ProviderTokens),
				attribute.Int("tide.compact.tokens_before", c.TokensBefore),
				attribute.Int("tide.compact.tokens_freed", c.TokensFreed),
				attribute.Int("tide.compact.tokens_after", c.NewContextTokens),
				attribute.Int("tide.compact.messages_dropped", c.MessagesDropped),
				attribute.Int("tide.compact.keep_recent", c.KeepRecent),
				attribute.String("tide.compact.strategy", c.Strategy),
				attribute.Bool("tide.compact.recover", c.Recover),
				attribute.String("tide.compact.method", c.Method),
				attribute.Int("tide.compact.summary_bytes", c.SummaryBytes),
				attribute.Int64("tide.compact.cutoff_seq", int64(c.CutoffSeq)),
			}, true
		}
	case sessionstore.EventContextRecalled:
		if r := ev.Recall; r != nil {
			outcome := r.Outcome
			if outcome == "" {
				outcome = "injected"
			}
			return "memory recall", []attribute.KeyValue{
				attribute.String("tide.recall.outcome", outcome),
				attribute.String("tide.recall.query", clip(r.Query)),
				attribute.Int("tide.recall.found", r.Found),
				attribute.Int("tide.recall.given", len(r.Seqs)+len(r.Quoted)),
				attribute.Int("tide.recall.bytes", len(r.Text)),
				attribute.Int64("tide.recall.target_seq", int64(r.TargetSeq)),
			}, true
		}
	case sessionstore.EventContextNodeSummarized:
		if n := ev.TreeNode; n != nil {
			return "memory tree node", []attribute.KeyValue{
				attribute.Int("tide.tree.level", n.Level),
				attribute.Int64("tide.tree.from_seq", int64(n.FromSeq)),
				attribute.Int64("tide.tree.to_seq", int64(n.ToSeq)),
				attribute.Int("tide.tree.messages", n.Messages),
				attribute.Int("tide.tree.bytes", len(n.Text)),
				attribute.String("tide.tree.model", n.Model),
				attribute.String("tide.tree.source", n.Source),
			}, true
		}
	case sessionstore.EventContextSummaryPrepared, sessionstore.EventContextSegmentSummarized:
		if c := ev.CtxSummary; c != nil {
			name := "summary prepared"
			if ev.Type == sessionstore.EventContextSegmentSummarized {
				name = "segment summarized"
			}
			return name, []attribute.KeyValue{
				attribute.Int("tide.summary.input_tokens", c.InputTokens),
				attribute.Int("tide.summary.bytes", len(c.Summary)),
				attribute.String("tide.summary.model", c.Model),
			}, true
		}
	}
	return "", nil, false
}

func (r *Recorder) startTool(t *openTurn, ev sessionstore.Event, at time.Time) {
	if ev.Tool == nil || ev.Tool.CallID == "" {
		return
	}
	attrs := []attribute.KeyValue{
		attribute.String("tide.tool.name", ev.Tool.Name),
		attribute.String("tide.tool.call_id", ev.Tool.CallID),
	}
	if target := discoveryArg(ev.Tool, "execute_tool", "name"); target != "" {
		attrs = append(attrs, attribute.String("tide.tool.target", target))
	}
	if query := discoveryArg(ev.Tool, "search_tools", "query"); query != "" {
		attrs = append(attrs, attribute.String("tide.tool.query", clip(query)))
	}
	if skill := discoveryArg(ev.Tool, "use_skill", "command"); skill != "" {
		attrs = append(attrs, attribute.String("tide.skill.name", clip(strings.TrimPrefix(strings.TrimSpace(skill), "/"))))
	}
	_, span := r.tracer.Start(t.ctx, "tool "+ev.Tool.Name, trace.WithTimestamp(at), trace.WithAttributes(attrs...))
	t.tools[ev.Tool.CallID] = span
	if isProblemReport(ev.Tool.Name) {
		recordProblemReport(t, span, ev.Tool.Arguments, at)
	}
}

// discoveryArg is an argument of a tool-discovery call: the tool execute_tool ran, or what search_tools looked for.
// It lets a trace say which tool an agent reached through discovery and which ones it searched for.
func discoveryArg(p *sessionstore.ToolPayload, tool, arg string) string {
	if !isBuiltin(p.Name, tool) {
		return ""
	}
	v, _ := p.Arguments[arg].(string)
	return strings.TrimSpace(v)
}

func isBuiltin(name, tool string) bool {
	n := strings.ToLower(name)
	return n == tool || strings.HasSuffix(n, "."+tool) || strings.HasSuffix(n, "__"+tool)
}

func isProblemReport(name string) bool {
	n := strings.ToLower(name)
	return n == "report_problem" || strings.HasSuffix(n, ".report_problem") || strings.HasSuffix(n, "__report_problem") || strings.HasSuffix(n, "_report_problem")
}

func recordProblemReport(t *openTurn, span trace.Span, args map[string]any, at time.Time) {
	text := func(k string) string {
		v, _ := args[k].(string)
		return clip(strings.TrimSpace(v))
	}
	attrs := []attribute.KeyValue{
		attribute.String("tide.report.summary", text("summary")),
		attribute.String("tide.report.tried", text("tried")),
		attribute.String("tide.report.blocker", text("blocker")),
		attribute.String("tide.report.severity", strings.ToLower(text("severity"))),
	}
	if v := text("needs"); v != "" {
		attrs = append(attrs, attribute.String("tide.report.needs", v))
	}
	if v := text("tool"); v != "" {
		attrs = append(attrs, attribute.String("tide.report.tool", v))
	}
	span.SetAttributes(attrs...)
	span.AddEvent("agent.problem_reported", trace.WithTimestamp(at), trace.WithAttributes(attrs...))
	t.reports++
	t.span.SetAttributes(attribute.Int("tide.turn.problems_reported", t.reports))
}

func (r *Recorder) endTool(t *openTurn, ev sessionstore.Event, at time.Time) {
	if ev.Tool == nil {
		return
	}
	span := t.tools[ev.Tool.CallID]
	if span == nil {
		return
	}
	delete(t.tools, ev.Tool.CallID)
	t.stopWaiting(ev.Tool.CallID, at)
	if w := t.waited[ev.Tool.CallID]; w > 0 {
		span.SetAttributes(attribute.Int64("tide.tool.approval_wait_ms", w.Milliseconds()))
		delete(t.waited, ev.Tool.CallID)
	}
	if ev.Tool.DurationMs > 0 {
		span.SetAttributes(attribute.Int64("tide.tool.duration_ms", ev.Tool.DurationMs))
	}
	if ranking, ok := ev.Tool.Metadata["search_ranking"].(string); ok {
		span.SetAttributes(attribute.String("tide.tool.search.ranking", ranking))
		if decision, ok := ev.Tool.Metadata["search_decision"].(string); ok {
			span.SetAttributes(attribute.String("tide.tool.search.decision", decision))
		}
		if ms, ok := toInt64(ev.Tool.Metadata["search_decision_ms"]); ok {
			span.SetAttributes(attribute.Int64("tide.tool.search.decision_ms", ms))
		}
	}
	if m, ok := ev.Tool.Metadata["replay"].(string); ok {
		span.SetAttributes(attribute.String("tide.tool.replay", m))
		t.span.SetAttributes(attribute.Bool("tide.turn.replay", true))
	}
	if decision, ok := ev.Tool.Metadata["approval"].(string); ok && (decision == "declined" || decision == "pending" || decision == "answered") {
		span.SetAttributes(attribute.String("tide.tool.approval", decision))
	} else if ev.Tool.Error != "" || ev.Tool.Status == "error" {
		message := clip(firstNonEmpty(ev.Tool.Error, ev.Tool.Detail, "the tool failed"))
		span.SetAttributes(attribute.String("tide.tool.error", message))
		span.SetStatus(codes.Error, message)
		t.span.SetAttributes(attribute.Bool("tide.turn.tool_failed", true))
	} else if message := firstNonEmpty(errorInOutput(ev.Tool.Output), errorInOutput(textOfParts(ev.Tool.Parts))); message != "" {
		message = clip(message)
		span.SetAttributes(attribute.String("tide.tool.error", message), attribute.Bool("tide.tool.error_in_result", true))
		span.SetStatus(codes.Error, message)
		t.span.SetAttributes(attribute.Bool("tide.turn.tool_failed", true))
	}
	span.End(trace.WithTimestamp(at))
}

// stopWaiting ends the wait for a person's decision on a tool call: the time it waited is not the tool's own.
func (t *openTurn) stopWaiting(callID string, at time.Time) {
	if asked, ok := t.asking[callID]; ok && callID != "" {
		t.waited[callID] += at.Sub(asked)
		delete(t.asking, callID)
	}
}

func (r *Recorder) close(t *openTurn, at time.Time, code codes.Code, message string) {
	for id, span := range t.tools {
		span.SetAttributes(attribute.Bool("tide.tool.interrupted", true))
		span.End(trace.WithTimestamp(at))
		delete(t.tools, id)
	}
	if code == codes.Error {
		t.span.SetStatus(codes.Error, message)
	}
	t.span.End(trace.WithTimestamp(at))
}

func (r *Recorder) sweep(at time.Time) {
	for sid, e := range r.ended {
		if at.Sub(e.at) > staleAfter || len(r.ended) > maxOpenTurns {
			delete(r.ended, sid)
		}
	}
	for sid, t := range r.turns {
		if at.Sub(t.lastSeen) > staleAfter || len(r.turns) > maxOpenTurns {
			r.close(t, at, codes.Error, "no end of turn was seen")
			delete(r.turns, sid)
		}
	}
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxText {
		return s
	}
	return s[:maxText] + "…"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type turnIDsKey struct{}

type turnSpanIDs struct {
	trace trace.TraceID
	span  trace.SpanID
}

type turnIDs struct{}

func (turnIDs) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if ids, ok := ctx.Value(turnIDsKey{}).(turnSpanIDs); ok {
		return ids.trace, ids.span
	}
	return randomIDs()
}

func (turnIDs) NewSpanID(ctx context.Context, _ trace.TraceID) trace.SpanID {
	if ids, ok := ctx.Value(turnIDsKey{}).(turnSpanIDs); ok {
		return ids.span
	}
	_, span := randomIDs()
	return span
}

func randomIDs() (trace.TraceID, trace.SpanID) {
	var t trace.TraceID
	var s trace.SpanID
	_, _ = rand.Read(t[:])
	_, _ = rand.Read(s[:])
	return t, s
}

func turnFailure(p *sessionstore.TurnPayload) string {
	reason := firstNonEmpty(p.Reason, p.Code)
	switch {
	case reason != "" && p.Detail != "" && p.Detail != reason:
		return reason + " — " + p.Detail
	case reason != "":
		return reason
	case p.Detail != "":
		return p.Detail
	case p.Phase != "":
		return "the turn failed while " + p.Phase + ", without a reason"
	}
	return "the turn failed without a reason"
}

const maxInspected = 64 << 10

func errorInOutput(out any) string {
	switch v := out.(type) {
	case map[string]any:
		return errorInMap(v)
	case string:
		text := strings.TrimSpace(v)
		if len(text) > maxInspected || !strings.HasPrefix(text, "{") || !strings.Contains(text, "error") {
			return ""
		}
		var m map[string]any
		if json.Unmarshal([]byte(text), &m) != nil {
			return ""
		}
		return errorInMap(m)
	}
	return ""
}

func errorInMap(m map[string]any) string {
	failed := m["isError"] == true || m["is_error"] == true
	if s, ok := m["status"].(string); ok && (s == "error" || s == "failed") {
		failed = true
	}
	e := m["error"]
	if !failed && (e == nil || e == "" || e == false) {
		return ""
	}
	switch v := e.(type) {
	case string:
		if v != "" {
			return v
		}
	case map[string]any:
		b, _ := json.Marshal(map[string]any{"status": "error", "error": v})
		return string(b)
	}
	if text := textOfContent(m["content"]); text != "" {
		return text
	}
	if msg, ok := m["message"].(string); ok && msg != "" {
		return msg
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func textOfContent(c any) string {
	items, ok := c.([]any)
	if !ok {
		return ""
	}
	var parts []string
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			if t, ok := m["text"].(string); ok && t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func textOfParts(parts []sessionstore.MessagePart) string {
	if len(parts) != 1 || parts[0].Type != sessionstore.PartTypeText {
		return ""
	}
	return parts[0].Text
}

// distinctWords are the words of a text that can tell one passage from another: numbers, and words of six letters or
// more, lower-cased. The recall block's own markup is left out.
func distinctWords(text string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		digit := strings.IndexFunc(f, unicode.IsDigit) >= 0
		if (digit && len(f) >= 3) || (!digit && utf8.RuneCountInString(f) >= 6) {
			out = append(out, f)
		}
	}
	return out
}

// passages is a recall block without its opening lines, which tell the model what the block is.
func passages(block string) string {
	if !strings.HasPrefix(block, "<recalled>") {
		return block
	}
	for range 2 {
		if i := strings.IndexByte(block, '\n'); i >= 0 {
			block = block[i+1:]
		}
	}
	return block
}

// toInt64 reads a number from event metadata, which arrives as an int64 in process and as a float64 once stored.
func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	}
	return 0, false
}

// recordGuard writes the guard's decision on the span of the call it judged. Other gates are not traced here.
func recordGuard(t *openTurn, ev sessionstore.Event) {
	p := ev.Security
	if p == nil || p.Gate != "guard" {
		return
	}
	span := t.tools[p.CallID]
	if span == nil {
		return
	}
	span.SetAttributes(
		attribute.String("tide.tool.guard.decision", p.Decision),
		attribute.String("tide.tool.guard.reason", clip(p.Reason)),
		attribute.Int64("tide.tool.guard.ms", p.DurationMs),
	)
	if p.Rule != "" {
		span.SetAttributes(attribute.String("tide.tool.guard.rule", p.Rule))
	}
	if p.Observed {
		span.SetAttributes(attribute.Bool("tide.tool.guard.observed", true))
	}
}

// breakdownAttributes is what a measured context is made of, one attribute a part.
func breakdownAttributes(b *sessionstore.ContextBreakdown) []attribute.KeyValue {
	if b == nil {
		return nil
	}
	return []attribute.KeyValue{
		attribute.Int("tide.context.parts_total", b.Total),
		attribute.Int("tide.context.instructions", b.Instructions),
		attribute.Int("tide.context.tools", b.Tools),
		attribute.Int("tide.context.summary", b.Summary),
		attribute.Int("tide.context.recalls", b.Recalls),
		attribute.Int("tide.context.user", b.User),
		attribute.Int("tide.context.last_user", b.LastUser),
		attribute.Int("tide.context.assistant", b.Assistant),
		attribute.Int("tide.context.tool_calls", b.ToolCalls),
		attribute.Int("tide.context.tool_results", b.ToolResults),
		attribute.Int("tide.context.media", b.Media),
		attribute.Int("tide.context.framing", b.Framing),
		attribute.Bool("tide.context.framing_measured", b.FramingMeasured),
		attribute.Bool("tide.context.exact", b.Exact),
	}
}
