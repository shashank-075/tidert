package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/tidert/tidert/gateway/internal/config"
)

const (
	storedTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	storedTurn  = "00f067aa0ba902b7"
)

func runtimeExport(t *testing.T) []byte {
	t.Helper()
	tid := []byte{0x4b, 0xf9, 0x2f, 0x35, 0x77, 0xb3, 0x4d, 0xa6, 0xa3, 0xce, 0x92, 0x9d, 0x0e, 0x0e, 0x47, 0x36}
	now := time.Now()
	sv := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{sv("service.name", "tide")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: tid, SpanId: []byte{0, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7}, Name: "agent turn",
			StartTimeUnixNano: uint64(now.Add(-3 * time.Second).UnixNano()), EndTimeUnixNano: uint64(now.UnixNano()),
			Attributes: []*commonpb.KeyValue{sv("tide.app_id", "support"), sv("tide.session_id", "s1"), sv("tide.agent_id", "assistant"), sv("tide.user_id", "acme:ada")},
			Events: []*tracepb.Span_Event{{
				Name: "context compacted", TimeUnixNano: uint64(now.Add(-1 * time.Second).UnixNano()),
				Attributes: []*commonpb.KeyValue{{Key: "tide.compact.tokens_freed", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 0}}}},
			}},
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func (g *gateway) export(body []byte, headers ...string) int {
	g.t.Helper()
	req, _ := http.NewRequest("POST", g.url+"/v1/traces", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestTraceStore_ATurnAndItsModelCallsAreOneStoredTraceForTheDashboard(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.004)
	user := bearer(id.token(t, "c1"))
	if code := g.export(runtimeExport(t), user...); code != 200 {
		t.Fatalf("OTLP export: %d", code)
	}
	traced := append(append([]string{}, user...), "traceparent", "00-"+storedTrace+"-"+storedTurn+"-01", "X-Runtime-Session-Id", "s1")
	if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), traced...); code != 200 {
		t.Fatalf("chat: %d %s", code, out)
	}

	var list struct {
		Items []struct {
			TraceID string  `json:"trace_id"`
			Name    string  `json:"name"`
			Spans   int     `json:"spans"`
			CostUSD float64 `json:"cost_usd"`
			AppID   string  `json:"app_id"`
			UserID  string  `json:"user_id"`
		} `json:"items"`
	}
	eventually(t, "the trace with its model call", func() bool {
		_, out := g.do("GET", "/admin/traces", nil, g.adminAuth...)
		_ = json.Unmarshal(out, &list)
		return len(list.Items) == 1 && list.Items[0].Spans == 2
	})
	if it := list.Items[0]; it.TraceID != storedTrace || it.Name != "agent turn" || it.CostUSD <= 0 || it.AppID != "support" || it.UserID != "acme:ada" {
		t.Fatalf("%+v", it)
	}
	_, mine := g.do("GET", "/admin/traces?user_id=acme:ada", nil, g.adminAuth...)
	_, others := g.do("GET", "/admin/traces?user_id=acme:bob", nil, g.adminAuth...)
	if !strings.Contains(string(mine), storedTrace) || strings.Contains(string(others), storedTrace) {
		t.Fatalf("the user filter: mine %s, others %s", mine, others)
	}

	var detail struct {
		Spans []struct {
			SpanID       string         `json:"span_id"`
			ParentSpanID string         `json:"parent_span_id"`
			Service      string         `json:"service"`
			Name         string         `json:"name"`
			CostUSD      float64        `json:"cost_usd"`
			Attributes   map[string]any `json:"attributes"`
			Events       []struct {
				Name       string         `json:"name"`
				TimeNs     int64          `json:"time_ns"`
				Attributes map[string]any `json:"attributes"`
			} `json:"events"`
		} `json:"spans"`
	}
	_, out := g.do("GET", "/admin/traces/"+storedTrace, nil, g.adminAuth...)
	if err := json.Unmarshal(out, &detail); err != nil || len(detail.Spans) != 2 {
		t.Fatalf("detail: %v %s", err, out)
	}
	call := detail.Spans[1]
	if detail.Spans[0].SpanID == storedTurn {
		call = detail.Spans[1]
	} else {
		call = detail.Spans[0]
	}
	if call.Service != "gateway" || call.ParentSpanID != storedTurn || call.CostUSD <= 0 || call.Attributes["gen_ai.usage.input_tokens"] == nil {
		t.Fatalf("the model call is not under its turn with its cost: %+v", call)
	}
	turnSpan := detail.Spans[0]
	if turnSpan.SpanID != storedTurn {
		turnSpan = detail.Spans[1]
	}
	if len(turnSpan.Events) != 1 || turnSpan.Events[0].Name != "context compacted" || turnSpan.Events[0].TimeNs == 0 || turnSpan.Events[0].Attributes["tide.compact.tokens_freed"] != float64(0) {
		t.Fatalf("the turn's compaction event is not stored with its time and attributes: %+v", turnSpan.Events)
	}

	if code, _ := g.do("GET", "/admin/traces", nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the traces: %d", code)
	}
	if code, _ := g.do("GET", "/admin/traces/not-a-trace", nil, g.adminAuth...); code != http.StatusBadRequest {
		t.Fatalf("a bad id: %d", code)
	}
	if code := g.export([]byte("garbage"), user...); code != http.StatusBadRequest {
		t.Fatalf("a garbage export: %d", code)
	}
	if code := g.export(runtimeExport(t)); code != http.StatusUnauthorized {
		t.Fatalf("an anonymous export: %d", code)
	}
}

func TestTraceStore_OffByDefaultTheRoutesDoNotExist(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	if code := g.export(runtimeExport(t), bearer(id.token(t, "c1"))...); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("export without the store: %d", code)
	}
	if code, _ := g.do("GET", "/admin/traces", nil, g.adminAuth...); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("list without the store: %d", code)
	}
}

func TestSessionAnalysis_TheSessionAPIExplainsWhereTheMoneyWent(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.004)
	user := bearer(id.token(t, "c1"))
	answer := append(append([]string{}, user...), "X-Runtime-Session-Id", "s-why", "X-Runtime-Agent-Role", "worker", "traceparent", "00-"+storedTrace+"-"+storedTurn+"-01")
	summary := append(append([]string{}, user...), "X-Runtime-Session-Id", "s-why", "X-Runtime-Agent-Role", "compaction")
	g.do("POST", "/v1/chat/completions", chatOf("answer"), answer...)
	g.do("POST", "/v1/chat/completions", chatOf("summary"), summary...)
	g.do("POST", "/v1/chat/completions", chatOf("summary"), summary...)
	writer := append(append([]string{}, user...), "X-Runtime-Session-Id", "s-why::agent::run1", "X-Runtime-Agent-Role", "specialist", "traceparent", "00-"+storedTrace+"-"+storedTurn+"-01")
	other := append(append([]string{}, user...), "X-Runtime-Session-Id", "s-whyother")
	g.do("POST", "/v1/chat/completions", chatOf("draft"), writer...)
	g.do("POST", "/v1/chat/completions", chatOf("unrelated"), other...)

	var s struct {
		Events []struct {
			AgentRole       *string `json:"agent_role"`
			TraceID         *string `json:"trace_id"`
			CacheReadTokens *int64  `json:"cache_read_tokens"`
			PromptTokens    int64   `json:"prompt_tokens"`
			CostUSD         float64 `json:"cost_usd"`
		} `json:"events"`
		Truncated bool `json:"truncated"`
		Analysis  struct {
			CostUSD float64 `json:"cost_usd"`
			ByRole  []struct {
				Role       string `json:"role"`
				Background bool   `json:"background"`
				Calls      int    `json:"calls"`
			} `json:"by_role"`
			Turns []struct {
				TraceID         string `json:"trace_id"`
				Calls           int    `json:"calls"`
				BackgroundCalls int    `json:"background_calls"`
			} `json:"turns"`
			Signals []struct {
				Kind string `json:"kind"`
			} `json:"signals"`
		} `json:"analysis"`
	}
	eventually(t, "the session's four calls, its sub-agent's included", func() bool {
		_, out := g.do("GET", "/admin/usage/sessions/s-why", nil, g.adminAuth...)
		_ = json.Unmarshal(out, &s)
		return len(s.Events) == 4
	})
	answerAt := -1
	for i, e := range s.Events {
		if e.AgentRole != nil && *e.AgentRole == "worker" {
			answerAt = i
		}
	}
	if answerAt < 0 {
		t.Fatalf("no answer call in the session: %+v", s.Events)
	}
	answerEvent := s.Events[answerAt]
	if s.Truncated || answerEvent.TraceID == nil || *answerEvent.TraceID != storedTrace || answerEvent.CacheReadTokens == nil {
		t.Fatalf("events lack the new fields: %+v", answerEvent)
	}
	if answerEvent.PromptTokens == 0 || answerEvent.CostUSD <= 0 {
		t.Fatalf("existing fields changed: %+v", answerEvent)
	}
	roles := map[string]int{}
	for _, r := range s.Analysis.ByRole {
		roles[r.Role] = r.Calls
		if r.Role == "compaction" && !r.Background {
			t.Fatal("summaries are background calls")
		}
	}
	if roles["worker"] != 1 || roles["compaction"] != 2 || roles["specialist"] != 1 || len(s.Analysis.Turns) != 1 || s.Analysis.Turns[0].Calls != 2 || s.Analysis.Turns[0].BackgroundCalls != 2 {
		t.Fatalf("analysis: %+v", s.Analysis)
	}
	found := false
	for _, sg := range s.Analysis.Signals {
		found = found || sg.Kind == "background_cost"
	}
	if !found {
		t.Fatalf("two thirds of the cost in summaries was not named: %+v", s.Analysis.Signals)
	}
	if code, _ := g.do("GET", "/admin/usage/sessions/s-why?limit=2", nil, g.adminAuth...); code != 200 {
		t.Fatalf("limit: %d", code)
	}
	var cut struct {
		Events    []any `json:"events"`
		Truncated bool  `json:"truncated"`
	}
	_, out := g.do("GET", "/admin/usage/sessions/s-why?limit=2", nil, g.adminAuth...)
	if json.Unmarshal(out, &cut) != nil || len(cut.Events) != 2 || !cut.Truncated {
		t.Fatalf("a long session is not cut at the limit: %s", out)
	}
}

func TestTraceStore_AJSONExportIsStoredAndRejectedSpansAreReported(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	now := time.Now().UnixNano()
	body := []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[` +
		`{"traceId":"` + storedTrace + `","spanId":"` + storedTurn + `","name":"agent turn","startTimeUnixNano":"` + strconv.FormatInt(now-1e9, 10) + `","endTimeUnixNano":"` + strconv.FormatInt(now, 10) + `"},` +
		`{"traceId":"zz","spanId":"00f067aa0ba902b8","name":"broken","startTimeUnixNano":"` + strconv.FormatInt(now, 10) + `"}]}]}]}`)
	req, _ := http.NewRequest("POST", g.url+"/v1/traces", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h := bearer(id.token(t, "c1"))
	req.Header.Set(h[0], h[1])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var got struct {
		PartialSuccess struct {
			RejectedSpans string `json:"rejectedSpans"`
		} `json:"partialSuccess"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(out, &got) != nil || got.PartialSuccess.RejectedSpans != "1" {
		t.Fatalf("%d %s", resp.StatusCode, out)
	}
	eventually(t, "the JSON span read back", func() bool {
		code, detail := g.do("GET", "/admin/traces/"+storedTrace, nil, g.adminAuth...)
		return code == 200 && bytes.Contains(detail, []byte(`"span_id":"`+storedTurn+`"`))
	})
}

func TestLiveSessions_ListsTheConversationsWorkingNowWithTheirSubAgents(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.004)
	user := bearer(id.token(t, "c1"))
	as := func(sid string) []string { return append(append([]string{}, user...), "X-Runtime-Session-Id", sid) }
	g.do("POST", "/v1/chat/completions", chatOf("plan"), as("s-team")...)
	g.do("POST", "/v1/chat/completions", chatOf("draft one"), as("s-team::agent::w1")...)
	g.do("POST", "/v1/chat/completions", chatOf("draft two"), as("s-team::agent::w2")...)
	g.do("POST", "/v1/chat/completions", chatOf("hello"), as("s-solo")...)
	g.do("POST", "/v1/chat/completions", chatOf("no session"), user...)

	var live struct {
		Total    int `json:"total"`
		Sessions []struct {
			SessionID string  `json:"session_id"`
			UserID    string  `json:"user_id"`
			Calls     int64   `json:"calls"`
			Agents    int64   `json:"agents"`
			CostUSD   float64 `json:"cost_usd"`
		} `json:"sessions"`
	}
	eventually(t, "two live conversations with all their calls", func() bool {
		_, out := g.do("GET", "/admin/usage/live/sessions", nil, g.adminAuth...)
		_ = json.Unmarshal(out, &live)
		calls := int64(0)
		for _, s := range live.Sessions {
			calls += s.Calls
		}
		return live.Total == 2 && len(live.Sessions) == 2 && calls == 4
	})
	byID := map[string]int{}
	for i, s := range live.Sessions {
		byID[s.SessionID] = i
	}
	team, solo := live.Sessions[byID["s-team"]], live.Sessions[byID["s-solo"]]
	if team.SessionID != "s-team" || team.Calls != 3 || team.Agents != 3 || team.CostUSD <= solo.CostUSD {
		t.Fatalf("the team conversation must fold its two writers: %+v", team)
	}
	if solo.SessionID != "s-solo" || solo.Calls != 1 || solo.Agents != 1 || solo.UserID == "" {
		t.Fatalf("solo conversation: %+v", solo)
	}
	if code, _ := g.do("GET", "/admin/usage/live/sessions", nil, user...); code != 403 {
		t.Fatalf("a user who does not administer the gateway reads live sessions: %d", code)
	}
}

func TestSessionAnalysis_TheSessionShowsItsCompactionsAndFlagsOneThatFreedNothing(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.004)
	user := bearer(id.token(t, "c1"))
	now := time.Now()
	sv := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	iv := func(k string, v int64) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
	}
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{sv("service.name", "tide")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SpanId: []byte{1, 1, 1, 1, 1, 1, 1, 1}, Name: "agent turn",
			StartTimeUnixNano: uint64(now.Add(-3 * time.Second).UnixNano()), EndTimeUnixNano: uint64(now.UnixNano()),
			Attributes: []*commonpb.KeyValue{sv("tide.session_id", "s-compact"), sv("tide.agent_id", "assistant")},
			Events: []*tracepb.Span_Event{
				{Name: "context compacted", TimeUnixNano: uint64(now.Add(-2 * time.Second).UnixNano()), Attributes: []*commonpb.KeyValue{iv("tide.compact.tokens_before", 240000), iv("tide.compact.tokens_freed", 0)}},
				{Name: "summary prepared", TimeUnixNano: uint64(now.Add(-1 * time.Second).UnixNano()), Attributes: []*commonpb.KeyValue{iv("tide.summary.input_tokens", 180000)}},
			},
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if code := g.export(body, user...); code != 200 {
		t.Fatalf("export: %d", code)
	}
	g.do("POST", "/v1/chat/completions", chatOf("hello"), append(append([]string{}, user...), "X-Runtime-Session-Id", "s-compact")...)

	var s struct {
		Analysis struct {
			RuntimeEvents []struct {
				Name    string             `json:"name"`
				TraceID string             `json:"trace_id"`
				Values  map[string]float64 `json:"values"`
			} `json:"runtime_events"`
			Signals []struct {
				Kind   string         `json:"kind"`
				Values map[string]any `json:"values"`
			} `json:"signals"`
		} `json:"analysis"`
	}
	eventually(t, "the session's compaction and summary", func() bool {
		_, out := g.do("GET", "/admin/usage/sessions/s-compact", nil, g.adminAuth...)
		_ = json.Unmarshal(out, &s)
		return len(s.Analysis.RuntimeEvents) == 2
	})
	c := s.Analysis.RuntimeEvents[0]
	if c.Name != "context compacted" || c.TraceID != "0102030405060708090a0b0c0d0e0f10" || c.Values["compact.tokens_before"] != 240000 || c.Values["compact.tokens_freed"] != 0 {
		t.Fatalf("compaction event: %+v", c)
	}
	flagged := false
	for _, sig := range s.Analysis.Signals {
		if sig.Kind == "compaction_freed_nothing" && sig.Values["count"] == float64(1) {
			flagged = true
		}
	}
	if !flagged {
		t.Fatalf("a compaction that freed nothing is not flagged: %+v", s.Analysis.Signals)
	}
}

func TestTraceContent_TheGatewayKeepsWhatACallReceivedAndAnsweredOnlyWhenAsked(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.Traces.Enabled, c.Traces.Content, c.Traces.ContentQueue, c.Traces.ContentMaxBytes = true, true, 64, 1<<16
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	user := bearer(id.token(t, "c1"))
	traced := func(span string) []string {
		return append(append([]string{}, user...), "traceparent", "00-"+storedTrace+"-"+span+"-01")
	}
	up.reply = usageCostReply(false, 0.004)
	if code, out := g.do("POST", "/v1/chat/completions", chatOf("Draft the confirmation to Lyon"), traced("00000000000000a1")...); code != 200 {
		t.Fatalf("chat: %d %s", code, out)
	}
	up.reply = usageCostReply(true, 0.004)
	stream := chatOf("Stream the reply to Paris")
	stream["stream"] = true
	if code, _ := g.do("POST", "/v1/chat/completions", stream, traced("00000000000000a2")...); code != 200 {
		t.Fatalf("stream: %d", code)
	}

	var detail struct {
		Spans []struct {
			SpanID       string `json:"span_id"`
			ParentSpanID string `json:"parent_span_id"`
			Service      string `json:"service"`
		} `json:"spans"`
	}
	eventually(t, "both calls in the trace", func() bool {
		_, out := g.do("GET", "/admin/traces/"+storedTrace, nil, g.adminAuth...)
		_ = json.Unmarshal(out, &detail)
		return len(detail.Spans) == 2
	})
	byParent := map[string]string{}
	for _, s := range detail.Spans {
		byParent[s.ParentSpanID] = s.SpanID
	}
	type content struct {
		Input, Output string
	}
	read := func(span string) (int, content) {
		code, out := g.do("GET", "/admin/traces/"+storedTrace+"/content/"+span, nil, g.adminAuth...)
		var c content
		_ = json.Unmarshal(out, &c)
		return code, c
	}
	var unary, streamed content
	eventually(t, "both calls' content", func() bool {
		c1, u := read(byParent["00000000000000a1"])
		c2, s := read(byParent["00000000000000a2"])
		unary, streamed = u, s
		return c1 == 200 && c2 == 200
	})
	if !strings.Contains(unary.Input, "Draft the confirmation to Lyon") || !strings.Contains(unary.Output, "hi") {
		t.Fatalf("unary content: %+v", unary)
	}
	type choice struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	}
	var answer []choice
	if err := json.Unmarshal([]byte(streamed.Output), &answer); err != nil || !strings.Contains(streamed.Input, "Stream the reply to Paris") || len(answer) != 1 || answer[0].Message.Content != "hi" {
		t.Fatalf("streamed content: %v %+v", err, streamed)
	}

	up.reply = func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		for _, delta := range []string{
			`{"role":"assistant","content":"Looking up the deals."}`,
			`{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"find_deal","arguments":""}}]}`,
			`{"tool_calls":[{"index":0,"function":{"arguments":"{\"venue\": \"Bli"}}]}`,
			`{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"find_deal","arguments":"{\"venue\": \"Club Space\"}"}}]}`,
			`{"tool_calls":[{"index":0,"function":{"arguments":"tz\"}"}}]}`,
		} {
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":%s}]}\n\n", delta)
		}
		fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
	tools := chatOf("Find the Blitz and Club Space deals")
	tools["stream"] = true
	if code, _ := g.do("POST", "/v1/chat/completions", tools, traced("00000000000000a3")...); code != 200 {
		t.Fatalf("tool stream: %d", code)
	}
	eventually(t, "the tool call's span", func() bool {
		_, out := g.do("GET", "/admin/traces/"+storedTrace, nil, g.adminAuth...)
		_ = json.Unmarshal(out, &detail)
		for _, s := range detail.Spans {
			byParent[s.ParentSpanID] = s.SpanID
		}
		return len(detail.Spans) == 3
	})
	var called content
	eventually(t, "the tool call's content", func() bool {
		code, c := read(byParent["00000000000000a3"])
		called = c
		return code == 200
	})
	answer = nil
	if err := json.Unmarshal([]byte(called.Output), &answer); err != nil || len(answer) != 1 {
		t.Fatalf("tool stream content: %v %s", err, called.Output)
	}
	got := answer[0]
	if got.Message.Content != "Looking up the deals." || got.FinishReason != "tool_calls" || len(got.Message.ToolCalls) != 2 ||
		got.Message.ToolCalls[0].ID != "call_a" || got.Message.ToolCalls[0].Function.Name != "find_deal" || got.Message.ToolCalls[0].Function.Arguments != `{"venue": "Blitz"}` ||
		got.Message.ToolCalls[1].ID != "call_b" || got.Message.ToolCalls[1].Function.Arguments != `{"venue": "Club Space"}` {
		t.Fatalf("the streamed tool calls were not kept whole: %+v", got)
	}
	if code, _ := g.do("GET", "/admin/traces/"+storedTrace+"/content/"+byParent["00000000000000a1"], nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read a call's content: %d", code)
	}

	off := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	off.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	if code, out := off.do("GET", "/admin/traces/"+storedTrace+"/content/00000000000000a1", nil, off.adminAuth...); code != 404 || !strings.Contains(string(out), "content_off") {
		t.Fatalf("content capture off: %d %s", code, out)
	}
}

func TestTraceStore_SearchAcrossTracesAndSumUpEachTool(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	user := bearer(id.token(t, "c1"))
	now := time.Now()
	sv := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	turn := func(trace byte, seconds int) *tracepb.Span {
		return &tracepb.Span{
			TraceId: bytes.Repeat([]byte{trace}, 16), SpanId: []byte{trace, 0, 0, 0, 0, 0, 0, 1}, Name: "agent turn",
			StartTimeUnixNano: uint64(now.Add(-time.Duration(seconds) * time.Second).UnixNano()), EndTimeUnixNano: uint64(now.UnixNano()),
			Attributes: []*commonpb.KeyValue{sv("tide.session_id", "s-search"), sv("tide.agent_id", "assistant")},
		}
	}
	tool := func(trace, n byte, name, failure string) *tracepb.Span {
		s := &tracepb.Span{
			TraceId: bytes.Repeat([]byte{trace}, 16), SpanId: []byte{trace, n, 0, 0, 0, 0, 0, 2}, ParentSpanId: []byte{trace, 0, 0, 0, 0, 0, 0, 1}, Name: "tool " + name,
			StartTimeUnixNano: uint64(now.Add(-2 * time.Second).UnixNano()), EndTimeUnixNano: uint64(now.Add(-1 * time.Second).UnixNano()),
		}
		if failure != "" {
			s.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: failure}
		}
		return s
	}
	reported := tool(0xbb, 3, "context_builder__report_problem", "")
	reported.Attributes = []*commonpb.KeyValue{
		sv("runtime.report.summary", "The draft tool refuses every mail to this promoter"), sv("runtime.report.tried", "Answer the Lyon offer"),
		sv("runtime.report.blocker", "gmail_create_draft says: Write this mail in English"), sv("runtime.report.severity", "blocking"),
		sv("runtime.report.needs", "The contact's language"), sv("runtime.report.tool", "mcp.gmail_create_draft"),
	}
	refused := `tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"invalid_input","message":"Write this mail in English: no thread or saved language"}}`
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{sv("service.name", "tide")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
			turn(0xaa, 40), tool(0xaa, 1, "mcp.gmail_create_draft", refused), tool(0xaa, 2, "mcp.search_directory", ""),
			turn(0xbb, 5), tool(0xbb, 1, "mcp.search_directory", ""), tool(0xbb, 2, "mcp.gmail_create_draft", ""), reported,
		}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if code := g.export(body, user...); code != 200 {
		t.Fatalf("export: %d", code)
	}
	failed, quick := strings.Repeat("aa", 16), strings.Repeat("bb", 16)
	ids := func(path string) []string {
		_, out := g.do("GET", path, nil, g.adminAuth...)
		var l struct {
			Items []struct {
				TraceID string `json:"trace_id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(out, &l)
		var got []string
		for _, it := range l.Items {
			got = append(got, it.TraceID)
		}
		return got
	}
	eventually(t, "both traces", func() bool { return len(ids("/admin/traces")) == 2 })
	for path, want := range map[string][]string{
		"/admin/traces?tool=mcp.gmail_create_draft":                    {quick, failed},
		"/admin/traces?tool=mcp.gmail_create_draft&tool_failed=true":   {failed},
		"/admin/traces?error=english":                                  {failed},
		"/admin/traces?error=timeout":                                  nil,
		"/admin/traces?min_duration_ms=20000":                          {failed},
		"/admin/traces?tool=mcp.search_directory&min_duration_ms=1000": {quick, failed},
	} {
		if got := ids(path); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s = %v, want %v", path, got, want)
		}
	}
	if code, _ := g.do("GET", "/admin/traces?min_cost=abc", nil, g.adminAuth...); code != 400 {
		t.Fatalf("a bad min_cost: %d", code)
	}

	var stats struct {
		Tools []struct {
			Name      string `json:"name"`
			Calls     int    `json:"calls"`
			Errors    int    `json:"errors"`
			TopErrors []struct {
				Message string `json:"message"`
				Count   int    `json:"count"`
				TraceID string `json:"trace_id"`
				LastNs  int64  `json:"last_ns"`
			} `json:"top_errors"`
		} `json:"tools"`
		Complete bool `json:"complete"`
	}
	_, out := g.do("GET", "/admin/traces/stats", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &stats); err != nil || !stats.Complete || len(stats.Tools) != 3 {
		t.Fatalf("stats: %v %s", err, out)
	}
	for _, tl := range stats.Tools {
		if tl.Name == "mcp.gmail_create_draft" && (tl.Calls != 2 || tl.Errors != 1 || len(tl.TopErrors) != 1 || tl.TopErrors[0].Message != "Write this mail in English" || tl.TopErrors[0].TraceID != failed || tl.TopErrors[0].LastNs == 0) {
			t.Fatalf("the draft tool's stats: %+v", tl)
		}
	}
	if code, _ := g.do("GET", "/admin/traces/stats", nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the stats: %d", code)
	}

	var failures struct {
		Causes []struct {
			Kind     string   `json:"kind"`
			Step     string   `json:"step"`
			Code     string   `json:"code"`
			Message  string   `json:"message"`
			Count    int      `json:"count"`
			Traces   int      `json:"traces"`
			Sessions int      `json:"sessions"`
			Recent   []string `json:"recent_traces"`
			Tried    string   `json:"tried"`
			Blocker  string   `json:"blocker"`
			Needs    string   `json:"needs"`
			Reporter string   `json:"reporter"`
		} `json:"causes"`
	}
	_, out = g.do("GET", "/admin/traces/failures", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &failures); err != nil || len(failures.Causes) != 2 {
		t.Fatalf("failures: %v %s", err, out)
	}
	draft, report := failures.Causes[0], failures.Causes[1]
	if draft.Kind == "reported" {
		draft, report = report, draft
	}
	if report.Kind != "reported" || report.Step != "mcp.gmail_create_draft" || report.Code != "blocking" || report.Message != "The draft tool refuses every mail to this promoter" ||
		report.Tried != "Answer the Lyon offer" || report.Needs != "The contact's language" || !strings.Contains(report.Blocker, "Write this mail in English") || report.Recent[0] != quick || report.Reporter != "context_builder__report_problem" {
		t.Fatalf("the agent's report: %+v", report)
	}
	if draft.Kind != "tool" || draft.Step != "mcp.gmail_create_draft" || draft.Message != "Write this mail in English" || draft.Count != 1 || draft.Sessions != 1 || draft.Recent[0] != failed {
		t.Fatalf("the draft's failure: %+v", failures.Causes)
	}
	var reports struct {
		Items []struct {
			TraceID string `json:"trace_id"`
			Error   string `json:"error"`
		} `json:"items"`
	}
	_, out = g.do("GET", "/admin/traces/failures/occurrences?kind=reported&step=mcp.gmail_create_draft&code=blocking&message="+url.QueryEscape(report.Message), nil, g.adminAuth...)
	if err := json.Unmarshal(out, &reports); err != nil || len(reports.Items) != 1 || reports.Items[0].TraceID != quick || reports.Items[0].Error != report.Message {
		t.Fatalf("each report of a reported problem: %v %s", err, out)
	}
	if code, _ := g.do("GET", "/admin/traces/failures", nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the failures: %d", code)
	}

	resolve := map[string]string{"kind": draft.Kind, "step": draft.Step, "code": draft.Code, "message": draft.Message, "status": "resolved", "note": "the writer reads the thread's language"}
	if code, _ := g.do("PUT", "/admin/traces/failures/state", resolve, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin changed a failure's status: %d", code)
	}
	if code, out := g.do("PUT", "/admin/traces/failures/state", map[string]string{"kind": draft.Kind, "step": draft.Step, "status": "done"}, g.adminAuth...); code != http.StatusBadRequest {
		t.Fatalf("an unknown status: %d %s", code, out)
	}
	if code, out := g.do("PUT", "/admin/traces/failures/state", resolve, g.adminAuth...); code != http.StatusOK {
		t.Fatalf("resolve: %d %s", code, out)
	}
	var states struct {
		Causes []struct {
			Kind       string `json:"kind"`
			Status     string `json:"status"`
			StatusNote string `json:"status_note"`
			StatusNs   int64  `json:"status_ns"`
			FirstNs    int64  `json:"first_ns"`
			LastNs     int64  `json:"last_ns"`
		} `json:"causes"`
	}
	_, out = g.do("GET", "/admin/traces/failures", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &states); err != nil || len(states.Causes) != 2 {
		t.Fatalf("failures after the decision: %v %s", err, out)
	}
	for _, c := range states.Causes {
		want := "open"
		if c.Kind == "tool" {
			want = "resolved"
		}
		if c.Status != want || c.FirstNs == 0 || c.LastNs < c.FirstNs || (want == "resolved" && (c.StatusNote != resolve["note"] || c.StatusNs == 0)) {
			t.Fatalf("each cause carries when it failed and what was decided: %+v", states.Causes)
		}
	}
}

func TestAnalytics_AnyPeriodByDefaultAndACapOnlyWhenConfigured(t *testing.T) {
	id := newIssuer(t)
	open := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true; c.Traces.RetentionDays = 30 })
	open.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	for _, path := range []string{"/admin/usage/latency-stats?days=400", "/admin/usage/cache-stats?days=3650", "/admin/usage/error-breakdown?days=1000"} {
		if code, out := open.do("GET", path, nil, open.adminAuth...); code != 200 {
			t.Fatalf("%s without a configured cap: %d %s", path, code, out)
		}
	}
	_, out := open.do("GET", "/admin/traces", nil, open.adminAuth...)
	var list struct {
		RetentionDays int `json:"retention_days"`
	}
	if json.Unmarshal(out, &list) != nil || list.RetentionDays != 30 {
		t.Fatalf("the trace list does not say how long traces are kept: %s", out)
	}

	capped := newGateway(t, func(c *config.Config) { id.trust(c); c.AnalyticsMaxDays = 100 })
	capped.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	if code, _ := capped.do("GET", "/admin/usage/latency-stats?days=100", nil, capped.adminAuth...); code != 200 {
		t.Fatalf("a period within the configured cap: %d", code)
	}
	if code, out := capped.do("GET", "/admin/usage/latency-stats?days=101", nil, capped.adminAuth...); code != 400 || !strings.Contains(string(out), "between 1 and 100") {
		t.Fatalf("a period past the configured cap: %d %s", code, out)
	}
}

func TestTraceStore_AModelCallSaysWhyItStoppedAndWithWhichSettings(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	user := bearer(id.token(t, "c1"))
	traced := func(span string) []string {
		return append(append([]string{}, user...), "traceparent", "00-"+storedTrace+"-"+span+"-01")
	}
	up.reply = usageCostReply(false, 0.004)
	body := chatOf("hello")
	body["temperature"] = 0.2
	body["max_tokens"] = 900
	body["tools"] = []any{
		map[string]any{"type": "function", "function": map[string]any{"name": "find_deal", "parameters": map[string]any{"type": "object"}}},
		map[string]any{"type": "function", "function": map[string]any{"name": "send_mail", "parameters": map[string]any{"type": "object"}}},
	}
	if code, out := g.do("POST", "/v1/chat/completions", body, traced("00000000000000b1")...); code != 200 {
		t.Fatalf("chat: %d %s", code, out)
	}
	up.reply = usageCostReply(true, 0.004)
	stream := chatOf("hi")
	stream["stream"] = true
	if code, _ := g.do("POST", "/v1/chat/completions", stream, traced("00000000000000b2")...); code != 200 {
		t.Fatalf("stream: %d", code)
	}
	var detail struct {
		Spans []struct {
			ParentSpanID string         `json:"parent_span_id"`
			Attributes   map[string]any `json:"attributes"`
		} `json:"spans"`
	}
	eventually(t, "both calls", func() bool {
		_, out := g.do("GET", "/admin/traces/"+storedTrace, nil, g.adminAuth...)
		_ = json.Unmarshal(out, &detail)
		return len(detail.Spans) == 2
	})
	for _, s := range detail.Spans {
		a := s.Attributes
		if a["gen_ai.response.finish_reasons"] != "stop" {
			t.Fatalf("%s: no finish reason: %v", s.ParentSpanID, a)
		}
		if s.ParentSpanID == "00000000000000b1" && (a["gen_ai.request.temperature"] != 0.2 || a["gen_ai.request.max_tokens"] != float64(900) || a["gateway.tools_offered"] != float64(2)) {
			t.Fatalf("the unary call's settings: %v", a)
		}
	}
}

func TestSessions_ASubAgentIsPartOfItsConversationAndTheListSorts(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.004)
	user := bearer(id.token(t, "c1"))
	as := func(sid string) []string { return append(append([]string{}, user...), "X-Runtime-Session-Id", sid) }
	g.do("POST", "/v1/chat/completions", chatOf("one"), as("s-solo")...)
	g.do("POST", "/v1/chat/completions", chatOf("plan"), as("s-team")...)
	g.do("POST", "/v1/chat/completions", chatOf("draft"), as("s-team::agent::w1")...)
	g.do("POST", "/v1/chat/completions", chatOf("draft"), as("s-team::agent::w2")...)

	type row struct {
		SessionID string  `json:"session_id"`
		Events    int     `json:"events"`
		Agents    int     `json:"distinct_agents"`
		CostUSD   float64 `json:"cost_usd"`
	}
	list := func(q string) []row {
		var l struct {
			Sessions []row `json:"sessions"`
		}
		_, out := g.do("GET", "/admin/usage/sessions"+q, nil, g.adminAuth...)
		_ = json.Unmarshal(out, &l)
		return l.Sessions
	}
	eventually(t, "two conversations with all their calls", func() bool {
		l := list("")
		return len(l) == 2 && l[0].Events+l[1].Events == 4
	})
	byCost := list("?sort=cost")
	if byCost[0].SessionID != "s-team" || byCost[0].Events != 3 || byCost[0].Agents != 3 || byCost[0].CostUSD <= byCost[1].CostUSD {
		t.Fatalf("by cost: %+v", byCost)
	}
	if asc := list("?sort=events&order=asc"); asc[0].SessionID != "s-solo" {
		t.Fatalf("fewest calls first: %+v", asc)
	}
	if code, _ := g.do("GET", "/admin/usage/sessions?sort=name", nil, g.adminAuth...); code != 400 {
		t.Fatalf("an unknown sort: %d", code)
	}
	var page struct {
		Sessions []row `json:"sessions"`
		HasMore  bool  `json:"has_more"`
	}
	_, out := g.do("GET", "/admin/usage/sessions?sort=cost&limit=1", nil, g.adminAuth...)
	_ = json.Unmarshal(out, &page)
	if len(page.Sessions) != 1 || page.Sessions[0].SessionID != "s-team" || !page.HasMore {
		t.Fatalf("first page: %s", out)
	}
	_, out = g.do("GET", "/admin/usage/sessions?sort=cost&limit=1&offset=1", nil, g.adminAuth...)
	page.Sessions, page.HasMore = nil, false
	_ = json.Unmarshal(out, &page)
	if len(page.Sessions) != 1 || page.Sessions[0].SessionID != "s-solo" || page.HasMore {
		t.Fatalf("second page: %s", out)
	}
	if l := list("?q=TEAM"); len(l) != 1 || l[0].SessionID != "s-team" {
		t.Fatalf("search: %+v", l)
	}
	if l := list("?errors=true"); len(l) != 0 {
		t.Fatalf("errors only, none failed: %+v", l)
	}
	var users struct {
		Users []struct {
			UserID   string `json:"user_id"`
			Sessions int    `json:"sessions"`
			Events   int    `json:"events"`
		} `json:"users"`
	}
	_, out = g.do("GET", "/admin/usage/sessions?group=user&sort=sessions", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &users); err != nil || len(users.Users) != 1 || users.Users[0].Sessions != 2 || users.Users[0].Events != 4 {
		t.Fatalf("by user: %s", out)
	}
}

func TestExperiments_TwoVariantsOfTheSameConversationsAreComparedSideBySide(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	user := bearer(id.token(t, "c1"))
	call := func(variant, version, session, trace string, cost float64) {
		up.reply = usageCostReply(false, cost)
		h := append(append([]string{}, user...), "X-Runtime-Experiment", "memory-tree", "X-Runtime-Variant", variant, "X-Runtime-Version", version,
			"X-Runtime-Session-Id", session, "traceparent", "00-"+trace+"-00000000000000a1-01")
		if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), h...); code != 200 {
			t.Fatalf("chat: %d %s", code, out)
		}
	}
	for _, v := range []struct {
		name, version string
		cost          float64
	}{{"baseline", "1.4.0", 0.04}, {"tree-on", "1.5.0", 0.01}} {
		call(v.name, v.version, "replay-"+v.name+"-nicolas", strings.Repeat("a", 31)+string(v.name[0]), v.cost)
		call(v.name, v.version, "replay-"+v.name+"-nicolas", strings.Repeat("b", 31)+string(v.name[0]), v.cost)
		call(v.name, v.version, "replay-"+v.name+"-nicolas::agent::w1", strings.Repeat("b", 31)+string(v.name[0]), v.cost)
	}
	up.reply = usageCostReply(false, 0.02)
	if code, out := g.do("POST", "/v1/chat/completions", chatOf("not in the experiment"), user...); code != 200 {
		t.Fatalf("chat: %d %s", code, out)
	}

	var list struct {
		Experiments []struct {
			Experiment string `json:"experiment"`
			Variants   int    `json:"variants"`
			Calls      int    `json:"calls"`
		} `json:"experiments"`
	}
	eventually(t, "the experiment's six calls", func() bool {
		_, out := g.do("GET", "/admin/experiments", nil, g.adminAuth...)
		_ = json.Unmarshal(out, &list)
		return len(list.Experiments) == 1 && list.Experiments[0].Calls == 6
	})
	if list.Experiments[0].Experiment != "memory-tree" || list.Experiments[0].Variants != 2 {
		t.Fatalf("list: %+v", list)
	}
	var ex struct {
		Variants []struct {
			Variant        string   `json:"variant"`
			Versions       []string `json:"versions"`
			Calls          int      `json:"calls"`
			Messages       int      `json:"messages"`
			Sessions       int      `json:"sessions"`
			CostPerMessage float64  `json:"cost_per_message_usd"`
		} `json:"variants"`
		Sessions []struct {
			Session string `json:"session_id"`
			Variant string `json:"variant"`
			Calls   int    `json:"calls"`
		} `json:"sessions"`
	}
	_, out := g.do("GET", "/admin/experiments/memory-tree", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &ex); err != nil || len(ex.Variants) != 2 {
		t.Fatalf("experiment: %v %s", err, out)
	}
	base, tree := ex.Variants[0], ex.Variants[1]
	if base.Variant != "baseline" || base.Calls != 3 || base.Messages != 2 || base.Sessions != 1 || base.Versions[0] != "1.4.0" {
		t.Fatalf("baseline: %+v", base)
	}
	if tree.Variant != "tree-on" || tree.CostPerMessage >= base.CostPerMessage || tree.Versions[0] != "1.5.0" {
		t.Fatalf("tree-on: %+v against %+v", tree, base)
	}
	if len(ex.Sessions) != 2 || ex.Sessions[0].Calls != 3 {
		t.Fatalf("per session: %+v", ex.Sessions)
	}
	if code, _ := g.do("GET", "/admin/experiments/nothing", nil, g.adminAuth...); code != 404 {
		t.Fatalf("an unknown experiment: %d", code)
	}
	var versions struct {
		Points []struct {
			Version string `json:"version"`
			Calls   int    `json:"calls"`
		} `json:"points"`
	}
	eventually(t, "the three versions, the call outside the experiment included", func() bool {
		_, out = g.do("GET", "/admin/usage/versions", nil, g.adminAuth...)
		return json.Unmarshal(out, &versions) == nil && len(versions.Points) == 3
	})
	if code, _ := g.do("GET", "/admin/experiments", nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the experiments: %d", code)
	}
}

func TestExperiments_AnyConversationJoinsAnExperimentWithoutTheRuntimeKnowing(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	user := bearer(id.token(t, "c1"))
	call := func(session string, cost float64) {
		up.reply = usageCostReply(false, cost)
		if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), append(append([]string{}, user...), "X-Runtime-Session-Id", session)...); code != 200 {
			t.Fatalf("chat: %d %s", code, out)
		}
	}
	call("nicolas-prod", 0.05)
	call("nicolas-prod::agent::w1", 0.01)
	call("replay-7", 0.02)
	call("unrelated", 0.09)
	add := func(session, variant, source string) int {
		body := map[string]string{"session_id": session, "variant": variant, "source_session_id": source}
		code, out := g.do("POST", "/admin/experiments/memory-tree/sessions", body, g.adminAuth...)
		if code != 200 {
			t.Logf("add %s: %d %s", session, code, out)
		}
		return code
	}
	if add("nicolas-prod", "original", "") != 200 || add("replay-7", "tree-on", "nicolas-prod") != 200 {
		t.Fatal("could not add the conversations")
	}
	if add("x::agent::w1", "v", "") != 400 || add("x", "", "") != 400 {
		t.Fatal("a sub-agent session or a missing variant was accepted")
	}
	var ex struct {
		Variants []struct {
			Variant string  `json:"variant"`
			Calls   int     `json:"calls"`
			Cost    float64 `json:"cost_usd"`
		} `json:"variants"`
		Sessions []struct {
			Session string `json:"session_id"`
			Source  string `json:"source_session_id"`
			Variant string `json:"variant"`
		} `json:"sessions"`
	}
	eventually(t, "the two conversations", func() bool {
		_, out := g.do("GET", "/admin/experiments/memory-tree", nil, g.adminAuth...)
		ex.Variants = nil
		_ = json.Unmarshal(out, &ex)
		return len(ex.Variants) == 2 && ex.Variants[0].Calls == 2
	})
	if ex.Variants[0].Variant != "original" || ex.Variants[1].Variant != "tree-on" || ex.Variants[1].Calls != 1 {
		t.Fatalf("variants: %+v", ex.Variants)
	}
	if len(ex.Sessions) != 2 || ex.Sessions[1].Source != "nicolas-prod" {
		t.Fatalf("sessions: %+v", ex.Sessions)
	}
	var list struct {
		Experiments []struct {
			Experiment string `json:"experiment"`
			Calls      int    `json:"calls"`
		} `json:"experiments"`
	}
	_, out := g.do("GET", "/admin/experiments", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &list); err != nil || len(list.Experiments) != 1 || list.Experiments[0].Calls != 3 {
		t.Fatalf("list: %v %s", err, out)
	}
	if code, _ := g.do("DELETE", "/admin/experiments/memory-tree/sessions/replay-7", nil, g.adminAuth...); code != http.StatusNoContent {
		t.Fatalf("remove: %d", code)
	}
	if code, _ := g.do("DELETE", "/admin/experiments/memory-tree/sessions/replay-7", nil, g.adminAuth...); code != http.StatusNotFound {
		t.Fatalf("remove twice: %d", code)
	}
	if code, _ := g.do("POST", "/admin/experiments/memory-tree/sessions", map[string]string{"session_id": "a", "variant": "b"}, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin added a conversation: %d", code)
	}
}

func TestTraceStore_EachFailureOfACauseSaysWhoWhereAndWhichCallsHoldItsArguments(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	user := bearer(id.token(t, "c1"))
	now := time.Now()
	sv := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	at := func(s float64) uint64 { return uint64(now.Add(time.Duration(s * float64(time.Second))).UnixNano()) }
	refused := `tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"invalid_input","message":"Write this mail in English: no thread or saved language"}}`
	var spans []*tracepb.Span
	failure := func(trace byte, ago float64, session, who, agent, msg string) {
		tid := bytes.Repeat([]byte{trace}, 16)
		turn := []byte{trace, 0, 0, 0, 0, 0, 0, 1}
		spans = append(spans,
			&tracepb.Span{TraceId: tid, SpanId: turn, Name: "agent turn", StartTimeUnixNano: at(-ago - 5), EndTimeUnixNano: at(-ago + 5),
				Attributes: []*commonpb.KeyValue{sv("tide.session_id", session), sv("tide.agent_id", agent), sv("tide.user_id", who), sv("tide.app_id", "support")}},
			&tracepb.Span{TraceId: tid, SpanId: []byte{trace, 1, 0, 0, 0, 0, 0, 2}, ParentSpanId: turn, Name: "chat anthropic/claude-haiku-5.5", StartTimeUnixNano: at(-ago - 3), EndTimeUnixNano: at(-ago - 1),
				Attributes: []*commonpb.KeyValue{sv("gen_ai.request.model", "anthropic/claude-haiku-5.5")}},
			&tracepb.Span{TraceId: tid, SpanId: []byte{trace, 2, 0, 0, 0, 0, 0, 2}, ParentSpanId: turn, Name: "tool mcp.gmail_create_draft", StartTimeUnixNano: at(-ago), EndTimeUnixNano: at(-ago + 0.7),
				Attributes: []*commonpb.KeyValue{sv(map[bool]string{true: "acme.tool.call_id", false: "tide.tool.call_id"}[trace == 0xa1], "call-"+string(rune('a'+trace%16)))}, Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: msg}},
			&tracepb.Span{TraceId: tid, SpanId: []byte{trace, 3, 0, 0, 0, 0, 0, 2}, ParentSpanId: turn, Name: "chat anthropic/claude-haiku-5.5", StartTimeUnixNano: at(-ago + 1), EndTimeUnixNano: at(-ago + 2),
				Attributes: []*commonpb.KeyValue{sv("gen_ai.request.model", "anthropic/claude-haiku-5.5")}},
		)
	}
	failure(0xa1, 300, "conv-1::mail_writer#7", "acme:ada", "mail_writer", refused)
	failure(0xa2, 200, "conv-2", "acme:bob", "assistant", refused)
	failure(0xa3, 100, "conv-1", "acme:ada", "assistant", refused)
	failure(0xa4, 50, "conv-3", "acme:ada", "assistant", `tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"not_found","message":"No such thread"}}`)
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{sv("service.name", "tide")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if code := g.export(body, user...); code != 200 {
		t.Fatalf("export: %d", code)
	}

	type occurrence struct {
		TraceID       string `json:"trace_id"`
		SpanID        string `json:"span_id"`
		Error         string `json:"error"`
		UserID        string `json:"user_id"`
		AppID         string `json:"app_id"`
		SessionID     string `json:"session_id"`
		Conversation  string `json:"conversation"`
		Agent         string `json:"agent"`
		SubAgent      bool   `json:"sub_agent"`
		Model         string `json:"model"`
		CallID        string `json:"call_id"`
		RequestSpanID string `json:"request_span_id"`
		NextSpanID    string `json:"next_span_id"`
		DurationMs    int64  `json:"duration_ms"`
	}
	type page struct {
		Items       []occurrence `json:"items"`
		NextBefore  string       `json:"next_before"`
		ContentKept bool         `json:"content_kept"`
	}
	cause := "/admin/traces/failures/occurrences?kind=tool&step=mcp.gmail_create_draft&code=invalid_input&message=" + url.QueryEscape("Write this mail in English")
	list := func(path string) page {
		t.Helper()
		code, out := g.do("GET", path, nil, g.adminAuth...)
		var p page
		if code != 200 || json.Unmarshal(out, &p) != nil {
			t.Fatalf("%s: %d %s", path, code, out)
		}
		return p
	}
	eventually(t, "the failures", func() bool { return len(list(cause).Items) == 3 })

	p := list(cause)
	newest, oldest := p.Items[0], p.Items[2]
	if newest.TraceID != strings.Repeat("a3", 16) || oldest.TraceID != strings.Repeat("a1", 16) || p.NextBefore != "" {
		t.Fatalf("newest first, one page: %+v", p)
	}
	if oldest.UserID != "acme:ada" || oldest.AppID != "support" || oldest.Conversation != "conv-1" || !oldest.SubAgent || oldest.Agent != "mail_writer" || oldest.Model != "anthropic/claude-haiku-5.5" || oldest.DurationMs != 700 {
		t.Fatalf("who, where and which agent: %+v", oldest)
	}
	if oldest.SpanID != "a102000000000002" || oldest.RequestSpanID != "a101000000000002" || oldest.NextSpanID != "a103000000000002" || oldest.CallID == "" || !strings.Contains(oldest.Error, "no thread or saved language") {
		t.Fatalf("the step and the model calls around it: %+v", oldest)
	}

	first := list(cause + "&limit=2")
	if len(first.Items) != 2 || first.NextBefore == "" {
		t.Fatalf("first page: %+v", first)
	}
	second := list(cause + "&limit=2&before=" + first.NextBefore)
	if len(second.Items) != 1 || second.Items[0].TraceID != oldest.TraceID || second.NextBefore != "" {
		t.Fatalf("second page: %+v", second)
	}
	if got := list(cause + "&user_id=acme:bob"); len(got.Items) != 1 || got.Items[0].Conversation != "conv-2" {
		t.Fatalf("one user's failures: %+v", got)
	}
	if got := list(cause + "&session=conv-1"); len(got.Items) != 2 {
		t.Fatalf("one conversation's failures, its sub-agents included: %+v", got)
	}
	if got := list("/admin/traces/failures/occurrences?kind=tool&step=mcp.gmail_create_draft&code=not_found&message=" + url.QueryEscape("No such thread")); len(got.Items) != 1 || got.Items[0].Conversation != "conv-3" {
		t.Fatalf("another cause of the same tool: %+v", got)
	}
	if code, _ := g.do("GET", "/admin/traces/failures/occurrences?step=x", nil, g.adminAuth...); code != http.StatusBadRequest {
		t.Fatalf("no kind: %d", code)
	}
	if code, _ := g.do("GET", cause, nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the failures: %d", code)
	}
}

func TestFeedback_UsersRateTheirTracesAndReviewersWorkThroughTheNegativeOnes(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	user, other := bearer(id.token(t, "c1")), bearer(id.token(t, "c2"))
	if code := g.export(runtimeExport(t), user...); code != 200 {
		t.Fatalf("export: %d", code)
	}
	eventually(t, "the trace", func() bool {
		code, _ := g.do("GET", "/admin/traces/"+storedTrace, nil, g.adminAuth...)
		return code == 200
	})
	type fb struct {
		ID         int64   `json:"id"`
		TraceID    string  `json:"trace_id"`
		SpanID     string  `json:"span_id"`
		Kind       string  `json:"kind"`
		Score      *int    `json:"score"`
		Label      string  `json:"label"`
		Comment    string  `json:"comment"`
		Author     string  `json:"author"`
		UserID     string  `json:"user_id"`
		SessionID  string  `json:"session_id"`
		AppID      string  `json:"app_id"`
		ReviewedAt *string `json:"reviewed_at"`
		ReviewedBy string  `json:"reviewed_by"`
	}
	type page struct {
		Items      []fb   `json:"items"`
		NextBefore string `json:"next_before"`
	}
	list := func(path string) page {
		t.Helper()
		code, out := g.do("GET", path, nil, g.adminAuth...)
		var p page
		if code != 200 || json.Unmarshal(out, &p) != nil {
			t.Fatalf("%s: %d %s", path, code, out)
		}
		return p
	}

	for _, c := range []struct {
		who  []string
		body map[string]any
		want int
	}{
		{user, map[string]any{"trace_id": storedTrace, "score": -1, "comment": "It wrote to the wrong promoter"}, 201},
		{user, map[string]any{"session_id": "s1", "score": 1}, 201},
		{other, map[string]any{"trace_id": storedTrace, "score": -1}, 404},
		{other, map[string]any{"session_id": "s1", "score": -1}, 404},
		{user, map[string]any{"trace_id": storedTrace, "score": 5}, 400},
		{user, map[string]any{"trace_id": storedTrace}, 400},
		{user, map[string]any{"trace_id": "nothex", "score": 1}, 400},
		{user, map[string]any{"trace_id": storedTrace, "score": 1, "extra": true}, 400},
	} {
		if code, out := g.do("POST", "/v1/feedback", c.body, c.who...); code != c.want {
			t.Fatalf("feedback %v: %d, want %d: %s", c.body, code, c.want, out)
		}
	}

	neg := list("/admin/feedback?rating=negative&status=to_review")
	if len(neg.Items) != 1 {
		t.Fatalf("the review queue: %+v", neg)
	}
	bad := neg.Items[0]
	if bad.Kind != "feedback" || *bad.Score != -1 || bad.Comment != "It wrote to the wrong promoter" || bad.TraceID != storedTrace || bad.UserID != "acme:ada" || bad.SessionID != "s1" || bad.AppID != "support" || bad.Author == "" || bad.ReviewedAt != nil {
		t.Fatalf("a user's rating: %+v", bad)
	}

	code, out := g.do("POST", "/admin/traces/"+storedTrace+"/feedback", map[string]any{"span_id": storedTurn, "label": "wrong recipient", "comment": "find_deal matched two deals", "score": -1}, g.adminAuth...)
	if code != 201 {
		t.Fatalf("a reviewer's note: %d %s", code, out)
	}
	if code, _ := g.do("POST", "/admin/traces/"+strings.Repeat("0", 32)+"/feedback", map[string]any{"comment": "x"}, g.adminAuth...); code != 404 {
		t.Fatalf("a note on a missing trace: %d", code)
	}
	onTrace := list("/admin/traces/" + storedTrace + "/feedback")
	if len(onTrace.Items) != 3 || onTrace.Items[0].Kind != "note" || onTrace.Items[0].SpanID != storedTurn || onTrace.Items[0].Label != "wrong recipient" {
		t.Fatalf("everything said about the trace, newest first: %+v", onTrace)
	}

	var sum struct {
		Summary struct {
			Positive int            `json:"positive"`
			Negative int            `json:"negative"`
			Notes    int            `json:"notes"`
			ToReview int            `json:"to_review"`
			Labels   map[string]int `json:"labels"`
		} `json:"summary"`
	}
	_, out = g.do("GET", "/admin/feedback/summary", nil, g.adminAuth...)
	if json.Unmarshal(out, &sum) != nil || sum.Summary.Positive != 1 || sum.Summary.Negative != 1 || sum.Summary.Notes != 1 || sum.Summary.ToReview != 1 || sum.Summary.Labels["wrong recipient"] != 1 {
		t.Fatalf("summary: %s", out)
	}

	code, out = g.do("PATCH", "/admin/feedback/"+strconv.FormatInt(bad.ID, 10), map[string]any{"reviewed": true, "label": "wrong recipient"}, g.adminAuth...)
	var reviewed fb
	if code != 200 || json.Unmarshal(out, &reviewed) != nil || reviewed.ReviewedAt == nil || reviewed.ReviewedBy == "" || reviewed.Label != "wrong recipient" {
		t.Fatalf("review: %d %s", code, out)
	}
	if got := list("/admin/feedback?rating=negative&status=to_review"); len(got.Items) != 0 {
		t.Fatalf("a reviewed rating left the queue: %+v", got)
	}
	if got := list("/admin/feedback?status=reviewed&label=" + url.QueryEscape("wrong recipient")); len(got.Items) != 1 {
		t.Fatalf("reviewed, by label: %+v", got)
	}
	first := list("/admin/feedback?limit=2")
	second := list("/admin/feedback?limit=2&before=" + first.NextBefore)
	if len(first.Items) != 2 || first.NextBefore == "" || len(second.Items) != 1 || second.NextBefore != "" {
		t.Fatalf("pages: %+v %+v", first, second)
	}
	if code, _ := g.do("DELETE", "/admin/feedback/"+strconv.FormatInt(bad.ID, 10), nil, g.adminAuth...); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := g.do("DELETE", "/admin/feedback/"+strconv.FormatInt(bad.ID, 10), nil, g.adminAuth...); code != 404 {
		t.Fatalf("delete twice: %d", code)
	}
	for _, path := range []string{"/admin/feedback", "/admin/feedback/summary", "/admin/traces/" + storedTrace + "/feedback"} {
		if code, _ := g.do("GET", path, nil, user...); code != http.StatusForbidden {
			t.Fatalf("a non-admin read %s: %d", path, code)
		}
	}
	if code, _ := g.do("PATCH", "/admin/feedback/1", map[string]any{"reviewed": true}, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin reviewed: %d", code)
	}
}

// A developer reads how the agents use each tool: how often and in how many turns, which fail and how, whether the
// agent calls a failed tool again, how large the results are, what comes before and after, what agents search for,
// the tools they reach through discovery and the ones they invent, for all apps or one.
func TestTraceStore_ToolInsightsExplainHowAgentsUseTheirTools(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	user := bearer(id.token(t, "c1"))
	now := time.Now()
	sv := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	iv := func(k string, v int64) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
	}
	turn := func(trace byte, app string) *tracepb.Span {
		return &tracepb.Span{
			TraceId: bytes.Repeat([]byte{trace}, 16), SpanId: []byte{trace, 0, 0, 0, 0, 0, 0, 1}, Name: "agent turn",
			StartTimeUnixNano: uint64(now.Add(-time.Minute).UnixNano()), EndTimeUnixNano: uint64(now.UnixNano()),
			Attributes: []*commonpb.KeyValue{sv("tide.app_id", app), sv("tide.session_id", "s-"+app), sv("tide.user_id", "u-"+app), sv("tide.turn.status", "done")},
		}
	}
	var spans []*tracepb.Span
	tool := func(trace, n byte, name, failure string, attrs ...*commonpb.KeyValue) {
		s := &tracepb.Span{
			TraceId: bytes.Repeat([]byte{trace}, 16), SpanId: []byte{trace, n, 0, 0, 0, 0, 0, 2}, ParentSpanId: []byte{trace, 0, 0, 0, 0, 0, 0, 1}, Name: "tool " + name,
			StartTimeUnixNano: uint64(now.Add(-time.Minute + time.Duration(n)*time.Second).UnixNano()), EndTimeUnixNano: uint64(now.Add(-time.Minute + time.Duration(n)*time.Second + 300*time.Millisecond).UnixNano()),
			Attributes: attrs,
		}
		if failure != "" {
			s.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: failure}
		}
		spans = append(spans, s)
	}
	spans = append(spans, turn(0xa1, "shop"), turn(0xa2, "shop"), turn(0xa3, "desk"))
	notFound := `tool=shop.lookup_order: {"status":"error","error":{"code":"not_found","message":"No order with this number"}}`
	tool(0xa1, 1, "context_builder.search_tools", "", sv("tide.tool.query", "refund an order"))
	tool(0xa1, 2, "context_builder.execute_tool", "", sv("tide.tool.target", "shop.refund_order"))
	tool(0xa1, 3, "shop.lookup_order", notFound)
	tool(0xa1, 4, "shop.lookup_order", notFound)
	tool(0xa1, 5, "shop.lookup_order", "")
	tool(0xa2, 1, "context_builder.search_tools", "", sv("tide.tool.query", "Refund an order"))
	tool(0xa2, 2, "shop.lookup_order", "")
	tool(0xa2, 3, "shop.lookup_order", "")
	tool(0xa3, 1, "shop_refund_order", "", sv("tide.tool.approval", "declined"))
	chat := func(trace, n byte, atHalfSeconds int, input int64) {
		at := now.Add(-time.Minute + time.Duration(atHalfSeconds)*500*time.Millisecond)
		spans = append(spans, &tracepb.Span{
			TraceId: bytes.Repeat([]byte{trace}, 16), SpanId: []byte{trace, n, 9, 0, 0, 0, 0, 3}, ParentSpanId: []byte{trace, 0, 0, 0, 0, 0, 0, 1}, Name: "chat m1",
			StartTimeUnixNano: uint64(at.UnixNano()), EndTimeUnixNano: uint64(at.Add(100 * time.Millisecond).UnixNano()),
			Attributes: []*commonpb.KeyValue{iv("gen_ai.usage.input_tokens", input)},
		})
	}
	chat(0xa1, 1, 1, 1000)
	chat(0xa1, 2, 5, 1400)
	chat(0xa1, 3, 7, 1460)
	chat(0xa1, 4, 9, 1520)
	chat(0xa1, 5, 11, 10600)
	chat(0xa2, 1, 1, 2000)
	chat(0xa2, 2, 3, 2150)
	chat(0xa2, 3, 5, 2350)
	chat(0xa2, 4, 7, 2400)
	chat(0xa3, 1, 1, 5000)
	chat(0xa3, 2, 3, 3000)
	tool(0xa3, 4, "shop.issue_voucher", "", iv("tide.tool.approval_wait_ms", 200))
	tool(0xa3, 3, "shop.notify_customer", "", &commonpb.KeyValue{Key: "tide.tool.interrupted", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}})
	tool(0xa3, 2, "shop.cancel_all", `denied by security policy (gate1a_module): tool "shop.cancel_all" is not one of this agent's tools; do not call it again`)
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{sv("service.name", "tide")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if code := g.export(body, user...); code != 200 {
		t.Fatalf("export: %d", code)
	}

	type usage struct {
		Name         string `json:"name"`
		Kind         string `json:"kind"`
		Calls        int    `json:"calls"`
		ViaDiscovery int    `json:"via_discovery"`
		Turns        int    `json:"turns"`
		PerTurnMax   int    `json:"per_turn_max"`
		Errors       int    `json:"errors"`
		Retried      int    `json:"retried_after_failure"`
		Declined     int    `json:"declined"`
		Interrupted  int    `json:"interrupted"`
		Latency      struct {
			Max          float64 `json:"max"`
			ApprovalWait float64 `json:"approval_wait"`
		} `json:"latency"`
		NextInput struct {
			Measured int     `json:"measured"`
			Grouped  int     `json:"grouped"`
			Max      float64 `json:"max"`
			Total    int64   `json:"total"`
			Sizes    [5]int  `json:"sizes"`
		} `json:"next_input"`
		ErrorGroups []struct {
			Message string `json:"message"`
			Count   int    `json:"count"`
		} `json:"error_groups"`
		Before []struct {
			Name string `json:"name"`
		} `json:"before"`
	}
	var report struct {
		Turns           int     `json:"turns"`
		NextInputTokens int64   `json:"next_input_tokens"`
		Calls           int     `json:"calls"`
		Errors          int     `json:"errors"`
		Tools           []usage `json:"tools"`
		Discovery       struct {
			Searches int `json:"searches"`
			Executes int `json:"executes"`
			Queries  []struct {
				Query string `json:"query"`
				Count int    `json:"count"`
			} `json:"queries"`
			Reached []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			} `json:"reached"`
			Unknown []struct {
				Name string `json:"name"`
			} `json:"unknown_tools"`
		} `json:"discovery"`
		Findings []struct {
			Kind string `json:"kind"`
			Tool string `json:"tool"`
		} `json:"findings"`
	}
	read := func(app string) map[string]usage {
		eventually(t, "the eleven tool calls", func() bool {
			_, out := g.do("GET", "/admin/traces/tools?hours=24&app_id="+app, nil, g.adminAuth...)
			_ = json.Unmarshal(out, &report)
			return app != "" || report.Calls == 12
		})
		byName := map[string]usage{}
		for _, u := range report.Tools {
			byName[u.Name] = u
		}
		return byName
	}

	all := read("")
	if report.Turns != 3 || report.Errors != 3 {
		t.Fatalf("turns %d errors %d", report.Turns, report.Errors)
	}
	lookup := all["shop.lookup_order"]
	if lookup.Calls != 5 || lookup.Turns != 2 || lookup.PerTurnMax != 3 || lookup.Errors != 2 || lookup.Retried != 2 {
		t.Fatalf("lookup_order: %+v", lookup)
	}
	if len(lookup.ErrorGroups) != 1 || lookup.ErrorGroups[0].Message != "No order with this number" || lookup.ErrorGroups[0].Count != 2 {
		t.Fatalf("its failures are grouped by what the tool said: %+v", lookup.ErrorGroups)
	}
	if lookup.NextInput.Measured != 5 || lookup.NextInput.Grouped != 0 || lookup.NextInput.Max != 9080 || lookup.NextInput.Total != 9450 || lookup.NextInput.Sizes != [5]int{4, 0, 0, 1, 0} {
		t.Fatalf("measured next input: %+v", lookup.NextInput)
	}
	if len(lookup.Before) == 0 || lookup.Before[0].Name != "shop.lookup_order" {
		t.Fatalf("what comes before: %+v", lookup.Before)
	}
	refund := all["shop.refund_order"]
	if refund.Calls != 2 || refund.ViaDiscovery != 1 || refund.Declined != 1 {
		t.Fatalf("the tool reached through execute_tool and called by its wire name is one tool: %+v", refund)
	}
	if refund.NextInput.Grouped != 1 || refund.NextInput.Measured != 0 {
		t.Fatalf("a call made together with another tool counts only in its group, and a round whose input shrank is not measured: %+v", refund.NextInput)
	}
	if report.NextInputTokens != 10000 {
		t.Fatalf("every measured round once, groups included: %d", report.NextInputTokens)
	}
	if v := all["shop.issue_voucher"]; v.Latency.Max != 100 || v.Latency.ApprovalWait != 200 {
		t.Fatalf("the wait for a person is not the tool's time: %+v", v.Latency)
	}
	if n := all["shop.notify_customer"]; n.Interrupted != 1 || n.Errors != 0 {
		t.Fatalf("a call cut by the end of its turn is interrupted, not failed: %+v", n)
	}
	if _, ok := all["context_builder.execute_tool"]; ok {
		t.Fatal("execute_tool is counted as the tool it ran")
	}
	if all["context_builder.search_tools"].Kind != "discovery" {
		t.Fatalf("search_tools is discovery: %+v", all["context_builder.search_tools"])
	}
	d := report.Discovery
	if d.Searches != 2 || d.Executes != 1 || len(d.Queries) != 1 || d.Queries[0].Count != 2 || d.Reached[0].Name != "shop.refund_order" {
		t.Fatalf("discovery: %+v", d)
	}
	if len(d.Unknown) != 1 || d.Unknown[0].Name != "shop.cancel_all" {
		t.Fatalf("a tool the agent does not have: %+v", d.Unknown)
	}
	kinds := map[string]string{}
	for _, f := range report.Findings {
		kinds[f.Kind] = f.Tool
	}
	if kinds["failing"] != "shop.lookup_order" || kinds["unknown_tool"] != "shop.cancel_all" || kinds["context"] != "shop.lookup_order" {
		t.Fatalf("findings: %+v", report.Findings)
	}
	if report.Findings[0].Kind != "unknown_tool" {
		t.Fatalf("the most serious finding comes first: %+v", report.Findings)
	}

	desk := read("desk")
	if report.Turns != 1 || report.Calls != 4 || desk["shop.lookup_order"].Calls != 0 || desk["shop.refund_order"].Calls != 1 {
		t.Fatalf("one app's tools: %+v", report.Tools)
	}
	if code, _ := g.do("GET", "/admin/traces/tools", nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the tool statistics: %d", code)
	}
	past := url.Values{"from": {now.Add(-72 * time.Hour).UTC().Format(time.RFC3339)}, "to": {now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)}}
	_, out := g.do("GET", "/admin/traces/tools?"+past.Encode(), nil, g.adminAuth...)
	var before struct {
		Calls  int   `json:"calls"`
		FromNs int64 `json:"from_ns"`
		ToNs   int64 `json:"to_ns"`
	}
	if json.Unmarshal(out, &before) != nil || before.Calls != 0 || before.ToNs != now.Add(-24*time.Hour).UTC().Truncate(time.Second).UnixNano() {
		t.Fatalf("a period before the calls counts none of them: %s", out)
	}
}

// A tool's weight is measured only from the provider's own counts: when the call after it was estimated by the gateway
// because the provider sent no usage, the tool is not measured at all.
func TestTraceStore_AToolIsNeverMeasuredFromAnEstimate(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.Traces.Enabled = true })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	now := time.Now()
	at := func(halfSeconds int) uint64 {
		return uint64(now.Add(-time.Minute + time.Duration(halfSeconds)*500*time.Millisecond).UnixNano())
	}
	iv := func(k string, v int64) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
	}
	estimated := &commonpb.KeyValue{Key: "gateway.usage.estimated", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}}
	var spans []*tracepb.Span
	for i, tr := range []struct {
		id       byte
		estimate bool
	}{{0xb1, false}, {0xb2, true}} {
		traceID := bytes.Repeat([]byte{tr.id}, 16)
		root := []byte{tr.id, 0, 0, 0, 0, 0, 0, 1}
		spans = append(spans,
			&tracepb.Span{TraceId: traceID, SpanId: root, Name: "agent turn", StartTimeUnixNano: at(0), EndTimeUnixNano: at(20)},
			&tracepb.Span{TraceId: traceID, SpanId: []byte{tr.id, 1, 0, 0, 0, 0, 0, 3}, ParentSpanId: root, Name: "chat m1", StartTimeUnixNano: at(1), EndTimeUnixNano: at(2),
				Attributes: []*commonpb.KeyValue{iv("gen_ai.usage.input_tokens", 1000)}},
			&tracepb.Span{TraceId: traceID, SpanId: []byte{tr.id, 2, 0, 0, 0, 0, 0, 2}, ParentSpanId: root, Name: "tool shop.lookup_order", StartTimeUnixNano: at(3), EndTimeUnixNano: at(4)},
		)
		next := &tracepb.Span{TraceId: traceID, SpanId: []byte{tr.id, 3, 0, 0, 0, 0, 0, 3}, ParentSpanId: root, Name: "chat m1", StartTimeUnixNano: at(5), EndTimeUnixNano: at(6),
			Attributes: []*commonpb.KeyValue{iv("gen_ai.usage.input_tokens", int64(1400+i*100))}}
		if tr.estimate {
			next.Attributes = append(next.Attributes, estimated)
		}
		spans = append(spans, next)
	}
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "tide"}}}}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if code := g.export(body, bearer(id.token(t, "c1"))...); code != 200 {
		t.Fatalf("export: %d", code)
	}
	var report struct {
		Calls int `json:"calls"`
		Tools []struct {
			NextInput struct {
				Measured int   `json:"measured"`
				Total    int64 `json:"total"`
			} `json:"next_input"`
		} `json:"tools"`
	}
	eventually(t, "the two tool calls", func() bool {
		_, out := g.do("GET", "/admin/traces/tools?hours=24", nil, g.adminAuth...)
		return json.Unmarshal(out, &report) == nil && report.Calls == 2
	})
	if len(report.Tools) != 1 || report.Tools[0].NextInput.Measured != 1 || report.Tools[0].NextInput.Total != 400 {
		t.Fatalf("only the call followed by the provider's own count is measured: %+v", report.Tools)
	}
}
