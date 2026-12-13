package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/tidert/tidert/gateway/internal/config"
)

type inbox struct {
	mu     sync.Mutex
	got    []map[string]any
	paths  []string
	status int
}

func newInbox(t *testing.T) (*inbox, *httptest.Server) {
	in := &inbox{status: 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		in.mu.Lock()
		in.got, in.paths = append(in.got, m), append(in.paths, r.URL.Path)
		status := in.status
		in.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":` + strconv.FormatBool(status == 200) + `,"description":"chat not found"}`))
	}))
	t.Cleanup(srv.Close)
	return in, srv
}

func (in *inbox) messages() []map[string]any {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]map[string]any{}, in.got...)
}

type otlpSpan struct {
	id     byte
	parent byte
	name   string
	failed string
	attrs  map[string]string
}

func spansExport(t *testing.T, trace byte, spans ...otlpSpan) []byte {
	t.Helper()
	tid := []byte{0xab, trace, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	now := time.Now()
	var out []*tracepb.Span
	for _, s := range spans {
		sp := &tracepb.Span{TraceId: tid, SpanId: []byte{trace, s.id, 0, 0, 0, 0, 0, 1}, Name: s.name,
			StartTimeUnixNano: uint64(now.Add(-2 * time.Second).UnixNano()), EndTimeUnixNano: uint64(now.UnixNano())}
		if s.parent != 0 {
			sp.ParentSpanId = []byte{trace, s.parent, 0, 0, 0, 0, 0, 1}
		}
		if s.failed != "" {
			sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: s.failed}
		}
		for k, v := range s.attrs {
			sp.Attributes = append(sp.Attributes, &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}})
		}
		out = append(out, sp)
	}
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "tide"}}}}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: out}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAlerts_ATeamIsToldOnceWhenARuleCrossesItsThresholdAndWhenItIsBackUnder(t *testing.T) {
	hook, hookSrv := newInbox(t)
	tg, tgSrv := newInbox(t)
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.Traces.Enabled = true
		c.Alerts = config.AlertsConfig{DashboardURL: "https://dash.example/", TelegramAPI: tgSrv.URL}
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	user := bearer(id.token(t, "c1"))
	admin := func(method, path string, body any, want int) []byte {
		t.Helper()
		code, out := g.do(method, path, body, g.adminAuth...)
		if code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, code, want, out)
		}
		return out
	}
	idOf := func(out []byte) string {
		var v struct{ ID int64 }
		_ = json.Unmarshal(out, &v)
		return strconv.FormatInt(v.ID, 10)
	}
	check := func(rule string) map[string]any {
		t.Helper()
		var r map[string]any
		_ = json.Unmarshal(admin("POST", "/admin/alerts/rules/"+rule+"/check", nil, 200), &r)
		return r
	}

	if code, _ := g.do("GET", "/admin/alerts", nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the alerts: %d", code)
	}
	if code, _ := g.do("POST", "/admin/alerts/channels", map[string]any{"name": "x", "kind": "webhook", "secret": hookSrv.URL}, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin added a channel: %d", code)
	}
	admin("POST", "/admin/alerts/channels", map[string]any{"name": "ops", "kind": "webhook", "secret": "not a url"}, 400)
	admin("POST", "/admin/alerts/channels", map[string]any{"name": "ops", "kind": "telegram", "secret": "123:abc"}, 400)
	admin("POST", "/admin/alerts/channels", map[string]any{"name": "ops", "kind": "pager", "secret": hookSrv.URL}, 400)

	webhook := idOf(admin("POST", "/admin/alerts/channels", map[string]any{"name": "ops hook", "kind": "webhook", "secret": hookSrv.URL + "/hook-secret-path"}, 201))
	telegram := idOf(admin("POST", "/admin/alerts/channels", map[string]any{"name": "team phones", "kind": "telegram", "target": "-100200", "secret": "4242:SECRET-BOT-TOKEN"}, 201))
	overview := admin("GET", "/admin/alerts", nil, 200)
	if strings.Contains(string(overview), "hook-secret-path") || strings.Contains(string(overview), "SECRET-BOT-TOKEN") || !strings.Contains(string(overview), `"can_add_channels":true`) {
		t.Fatalf("the overview shows a channel's secret or cannot add channels: %s", overview)
	}

	var tested struct {
		Delivered bool
		Error     string
	}
	_ = json.Unmarshal(admin("POST", "/admin/alerts/channels/"+telegram+"/test", nil, 200), &tested)
	if !tested.Delivered || len(tg.messages()) != 1 || tg.paths[0] != "/bot4242:SECRET-BOT-TOKEN/sendMessage" || tg.messages()[0]["chat_id"] != "-100200" {
		t.Fatalf("telegram test: %+v %v %v", tested, tg.paths, tg.messages())
	}
	hook.status = 500
	_ = json.Unmarshal(admin("POST", "/admin/alerts/channels/"+webhook+"/test", nil, 200), &tested)
	if tested.Delivered || !strings.Contains(tested.Error, "500") || strings.Contains(tested.Error, "hook-secret-path") {
		t.Fatalf("a failing channel says why without its address: %+v", tested)
	}
	hook.status = 200
	hook.got = nil

	admin("POST", "/admin/alerts/rules", map[string]any{"name": "x", "kind": "failures", "threshold": 2, "window_minutes": 10, "channel_id": 999}, 400)
	admin("POST", "/admin/alerts/rules", map[string]any{"name": "x", "kind": "failures", "threshold": 0, "window_minutes": 10, "channel_id": 1}, 400)
	failures := idOf(admin("POST", "/admin/alerts/rules", map[string]any{"name": "Tools failing", "kind": "failures", "threshold": 2, "window_minutes": 10, "channel_id": json.Number(webhook)}, 201))
	if r := check(failures); r["state"] != "ok" || r["value"] != 0.0 || len(hook.messages()) != 0 {
		t.Fatalf("a quiet rule: %v %v", r, hook.messages())
	}

	root := otlpSpan{id: 1, name: "agent turn", attrs: map[string]string{"tide.app_id": "support", "tide.user_id": "acme:ada", "tide.session_id": "s1"}}
	if code := g.export(spansExport(t, 1, root,
		otlpSpan{id: 2, parent: 1, name: "tool mcp.find_deal", failed: "deal not found"},
		otlpSpan{id: 3, parent: 1, name: "tool mcp.find_deal", failed: "deal not found"},
	), user...); code != 200 {
		t.Fatalf("export: %d", code)
	}
	eventually(t, "the failures to be counted", func() bool { return check(failures)["state"] == "firing" })
	msgs := hook.messages()
	if len(msgs) != 1 || msgs[0]["state"] != "fired" || msgs[0]["value"] != 2.0 || msgs[0]["link"] != "https://dash.example/traces?view=failures" {
		t.Fatalf("one notification when the rule fires: %v", msgs)
	}
	ex := msgs[0]["examples"].([]any)[0].(map[string]any)
	text := msgs[0]["text"].(string)
	if ex["trace_id"] != "ab010000000000000000000000000001" || ex["user_id"] != "acme:ada" || ex["what"] != "tool mcp.find_deal failed" || ex["detail"] != "deal not found" ||
		!strings.Contains(text, "[FIRING] Tools failing: 2 failed steps") || !strings.Contains(text, "https://dash.example/traces/ab010000000000000000000000000001") {
		t.Fatalf("the message says who, what and where: %v", msgs[0])
	}
	check(failures)
	if len(hook.messages()) != 1 {
		t.Fatalf("a rule that stays over is told once: %v", hook.messages())
	}

	twin := idOf(admin("POST", "/admin/alerts/rules", map[string]any{"name": "Checked by four gateways", "kind": "failures", "threshold": 1, "window_minutes": 10, "channel_id": json.Number(webhook)}, 201))
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); g.do("POST", "/admin/alerts/rules/"+twin+"/check", nil, g.adminAuth...) }()
	}
	wg.Wait()
	if got := hook.messages(); len(got) != 2 || !strings.Contains(got[1]["text"].(string), "Checked by four gateways") {
		t.Fatalf("checked at once by several gateways, a rule is told once: %d messages", len(got))
	}
	admin("DELETE", "/admin/alerts/rules/"+twin, nil, 204)

	reports := idOf(admin("POST", "/admin/alerts/rules", map[string]any{"name": "Agent blocked", "kind": "reports", "threshold": 1, "window_minutes": 60, "channel_id": json.Number(telegram)}, 201))
	report := func(trace byte, summary string) {
		if code := g.export(spansExport(t, trace, root, otlpSpan{id: 2, parent: 1, name: "tool report_problem", attrs: map[string]string{"tide.report.summary": summary, "tide.report.severity": "blocking"}}), user...); code != 200 {
			t.Fatalf("export: %d", code)
		}
	}
	report(2, "No mailbox is connected, the reply cannot be sent")
	eventually(t, "the report", func() bool { return check(reports)["state"] == "firing" })
	report(3, "The calendar refuses the new date")
	eventually(t, "the second report", func() bool { check(reports); return len(tg.messages()) == 3 })
	tgs := tg.messages()
	if !strings.Contains(tgs[1]["text"].(string), "No mailbox is connected") || !strings.Contains(tgs[1]["text"].(string), "agent report (blocking)") ||
		!strings.Contains(tgs[2]["text"].(string), "1 new") || !strings.Contains(tgs[2]["text"].(string), "The calendar refuses") {
		t.Fatalf("each new report reaches the team: %v", tgs)
	}

	g.export(runtimeExport(t), user...)
	bad := idOf(admin("POST", "/admin/alerts/rules", map[string]any{"name": "Unhappy users", "kind": "bad_feedback", "threshold": 1, "window_minutes": 60, "app_id": "support", "channel_id": json.Number(webhook)}, 201))
	eventually(t, "the rated trace", func() bool {
		code, _ := g.do("POST", "/v1/feedback", map[string]any{"trace_id": storedTrace, "score": -1, "comment": "It wrote to the wrong promoter"}, user...)
		return code == 201
	})
	if r := check(bad); r["state"] != "firing" || !strings.Contains(hook.messages()[len(hook.messages())-1]["text"].(string), "It wrote to the wrong promoter") {
		t.Fatalf("a bad rating: %v %v", r, hook.messages())
	}

	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.75)
	if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), bearer(id.token(t, "spender"))...); code != 200 {
		t.Fatalf("chat: %d %s", code, out)
	}
	cost := idOf(admin("POST", "/admin/alerts/rules", map[string]any{"name": "Spend", "kind": "cost", "threshold": 0.5, "window_minutes": 60, "channel_id": json.Number(webhook)}, 201))
	eventually(t, "the spend", func() bool { return check(cost)["state"] == "firing" })
	last := hook.messages()[len(hook.messages())-1]
	if !strings.Contains(last["text"].(string), "$0.75 spent") || last["examples"].([]any)[0].(map[string]any)["user_id"] != "spender" {
		t.Fatalf("spend names who spent: %v", last)
	}
	var patched map[string]any
	_ = json.Unmarshal(admin("PATCH", "/admin/alerts/rules/"+cost, map[string]any{"threshold": 5}, 200), &patched)
	if patched["state"] != "ok" || patched["threshold"] != 5.0 || patched["name"] != "Spend" {
		t.Fatalf("a changed rule starts over and keeps its other fields: %v", patched)
	}

	if _, err := g.pool.Exec(context.Background(), `DELETE FROM gateway_trace_spans WHERE is_error`); err != nil {
		t.Fatal(err)
	}
	before := len(hook.messages())
	if r := check(failures); r["state"] != "ok" {
		t.Fatalf("back under: %v", r)
	}
	if msgs := hook.messages(); len(msgs) != before+1 || msgs[before]["state"] != "resolved" || !strings.Contains(msgs[before]["text"].(string), "[RESOLVED] Tools failing") {
		t.Fatalf("one notification when it is back under: %v", msgs)
	}
	var events struct {
		Items []struct {
			Kind      string
			Delivered bool
			Message   string
		}
	}
	_ = json.Unmarshal(admin("GET", "/admin/alerts/events?rule_id="+failures, nil, 200), &events)
	if len(events.Items) != 2 || events.Items[0].Kind != "resolved" || events.Items[1].Kind != "fired" || !events.Items[1].Delivered {
		t.Fatalf("the rule's history: %+v", events)
	}

	admin("DELETE", "/admin/alerts/channels/"+webhook, nil, 409)
	for _, r := range []string{failures, bad, cost} {
		admin("DELETE", "/admin/alerts/rules/"+r, nil, 204)
	}
	admin("DELETE", "/admin/alerts/rules/"+failures, nil, 404)
	admin("DELETE", "/admin/alerts/channels/"+webhook, nil, 204)
}
