package app

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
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

func TestEvals_AnAdministratorRunsADatasetAgainAndReadsEachMessageBesideItsOriginal(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
		c.Traces.Enabled, c.Traces.Content, c.Traces.ContentQueue, c.Traces.ContentMaxBytes = true, true, 64, 1<<16
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	user := bearer(id.token(t, "c1"))

	tokensIn := 1000
	up.reply = func(w http.ResponseWriter, body map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion", "model": "gpt-4o",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "Done."}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": tokensIn, "completion_tokens": 100, "total_tokens": tokensIn + 100}})
	}
	call := func(session, trace, text string) {
		t.Helper()
		h := append(append([]string{}, user...), "X-Runtime-Session-Id", session, "traceparent", "00-"+trace+"-00000000000000a1-01")
		msgs := []any{map[string]any{"role": "user", "content": text}}
		if code, out := g.do("POST", "/v1/chat/completions", map[string]any{"model": "m1", "messages": msgs}, h...); code != 200 {
			t.Fatalf("chat: %d %s", code, out)
		}
	}
	usageCount := func(session string) int {
		_, out := g.do("GET", "/admin/usage/sessions/"+session, nil, g.adminAuth...)
		var d struct {
			Events []any `json:"events"`
		}
		_ = json.Unmarshal(out, &d)
		return len(d.Events)
	}

	first := time.Now().Add(-time.Second).UnixNano()
	call("s-original", "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a", "Find the Blitz deal")
	time.Sleep(20 * time.Millisecond)
	second := time.Now().UnixNano()
	call("s-original", "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b", "Draft the mail to them")
	eventually(t, "the original's calls", func() bool { return usageCount("s-original") == 2 })

	_, out := g.do("POST", "/admin/datasets", map[string]any{"name": "Heavy conversations"}, g.adminAuth...)
	var ds struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(out, &ds)
	eventually(t, "the original's content", func() bool {
		code, _ := g.do("POST", "/admin/datasets/"+itoa(ds.ID)+"/cases", map[string]any{"session_id": "s-original", "reason": "sample"}, g.adminAuth...)
		return code == http.StatusCreated
	})
	_, out = g.do("GET", "/admin/datasets/"+itoa(ds.ID)+"/cases", nil, g.adminAuth...)
	var cases struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &cases); err != nil || len(cases.Items) != 1 {
		t.Fatalf("the cases: %v %s", err, out)
	}
	caseID := cases.Items[0].ID
	recording := fmt.Sprintf(`{"type":"user_message","ts":%d,"session_id":"s-original","message":{"content":"Find the Blitz deal"}}
{"type":"turn_started","ts":%d,"session_id":"s-original"}
{"type":"token_usage","ts":%d,"session_id":"s-original","cost":{"tokens_in":1000,"tokens_out":100}}
{"type":"turn_ended","ts":%d,"session_id":"s-original"}
{"type":"user_message","ts":%d,"session_id":"s-original","message":{"content":"Draft the mail to them"}}
{"type":"token_usage","ts":%d,"session_id":"s-original::worker","cost":{"tokens_in":1000,"tokens_out":100}}
`, first, first+1, first+2, first+1+int64(3*time.Second), second, second+1)
	if code, out := putRaw(t, g, "/admin/datasets/"+itoa(ds.ID)+"/cases/"+itoa(caseID)+"/events", recording, g.adminAuth...); code != 200 {
		t.Fatalf("upload the recording: %d %s", code, out)
	}

	var est struct {
		TotalUSD float64 `json:"total_usd"`
		Cases    []struct {
			Messages   int    `json:"messages"`
			OfMessages int    `json:"of_messages"`
			TokensIn   int64  `json:"tokens_in"`
			Method     string `json:"method"`
		} `json:"cases"`
	}
	_, out = g.do("GET", "/admin/evals/estimate?dataset_id="+itoa(ds.ID)+"&model=m1&messages=1", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &est); err != nil || len(est.Cases) != 1 {
		t.Fatalf("the estimate: %v %s", err, out)
	}
	if c := est.Cases[0]; c.Messages != 1 || c.OfMessages != 2 || c.TokensIn != 1000 || c.Method != "model_prices" || math.Abs(est.TotalUSD-0.0035) > 1e-9 {
		t.Fatalf("the first message at m1's prices is 1000 x $2.50/M + 100 x $10/M: %s", out)
	}

	if code, _ := g.do("POST", "/admin/evals/runs", map[string]any{"dataset_id": ds.ID, "mode": "recorded", "budget_usd": 1}, user...); code != http.StatusForbidden {
		t.Fatalf("a member started a run: %d", code)
	}
	if code, _ := g.do("POST", "/admin/evals/runs", map[string]any{"dataset_id": ds.ID, "mode": "recorded", "budget_usd": 0}, g.adminAuth...); code != http.StatusBadRequest {
		t.Fatalf("a run without a budget: %d", code)
	}
	code, out := g.do("POST", "/admin/evals/runs", map[string]any{"dataset_id": ds.ID, "name": "Runtime 2", "mode": "recorded", "model": "m1", "budget_usd": 1}, g.adminAuth...)
	if code != http.StatusCreated {
		t.Fatalf("start a run: %d %s", code, out)
	}
	var run struct {
		ID         int64   `json:"id"`
		Status     string  `json:"status"`
		Cases      int     `json:"cases"`
		Estimate   float64 `json:"estimate_usd"`
		Experiment string  `json:"experiment"`
		CreatedBy  string  `json:"created_by"`
	}
	_ = json.Unmarshal(out, &run)
	if run.Status != "queued" || run.Cases != 1 || math.Abs(run.Estimate-0.007) > 1e-9 || run.Experiment != "eval-"+itoa(run.ID) {
		t.Fatalf("the queued run: %s", out)
	}

	_, chatOnly := g.createKey(user, "chat:write")
	if code, _ := g.do("POST", "/v1/evals/claim", map[string]any{"runner": "staging"}, bearer(chatOnly.Token)...); code != http.StatusForbidden {
		t.Fatalf("a key without evals:run claimed a run: %d", code)
	}
	if code, _ := g.createKey(user, "evals:run", "chat:write"); code != http.StatusForbidden {
		t.Fatalf("expected non-admin evals:run key creation to return 403, got %d", code)
	}
	code, runnerKey := g.createKey(g.adminAuth, "evals:run", "chat:write")
	if code != 201 {
		t.Fatalf("create a runner key: %d", code)
	}
	runner := bearer(runnerKey.Token)
	code, out = g.do("POST", "/v1/evals/claim", map[string]any{"runner": "staging"}, runner...)
	if code != 200 {
		t.Fatalf("claim: %d %s", code, out)
	}
	if code, _ := g.do("POST", "/v1/evals/claim", map[string]any{"runner": "staging"}, runner...); code != http.StatusNoContent {
		t.Fatalf("a run was claimed twice: %d", code)
	}
	runPath := "/v1/evals/runs/" + itoa(run.ID)
	casePath := runPath + "/cases/" + itoa(caseID)
	if code, out := g.do("GET", casePath+"/source", nil, runner...); code != 200 || string(out) != recording {
		t.Fatalf("the source is the uploaded recording: %d %q", code, out)
	}
	if code, out := g.do("POST", casePath+"/start", map[string]any{"replay_session_id": "s-replay"}, runner...); code != http.StatusNoContent {
		t.Fatalf("start the case: %d %s", code, out)
	}
	replayStart := time.Now().Add(-time.Millisecond).UnixNano()
	tokensIn = 400
	call("s-replay", "0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c", "Find the Blitz deal")
	eventually(t, "the replay's call", func() bool { return usageCount("s-replay") == 1 })
	if code := g.export(toolSpan(t, "s-replay", "find_deal", 1200, time.Now()), user...); code != 200 {
		t.Fatalf("export the replay's tool call: %d", code)
	}
	if code, out := g.do("POST", casePath+"/finish", map[string]any{"status": "done", "message_starts": []int64{replayStart}, "message_durations_ms": []int64{1800}, "matches": map[string]int{"recorded": 0}}, runner...); code != http.StatusNoContent {
		t.Fatalf("finish the case: %d %s", code, out)
	}
	if code, out := g.do("POST", runPath+"/finish", map[string]any{"status": "done"}, runner...); code != http.StatusNoContent {
		t.Fatalf("finish the run: %d %s", code, out)
	}
	if code, _ := g.do("POST", casePath+"/finish", map[string]any{"status": "done"}, runner...); code != http.StatusConflict {
		t.Fatalf("a finished run took a result: %d", code)
	}

	var got struct {
		Run struct {
			Status   string  `json:"status"`
			Done     int     `json:"done"`
			SpentUSD float64 `json:"spent_usd"`
		} `json:"run"`
		Results []struct {
			ReplaySessionID string  `json:"replay_session_id"`
			SpentUSD        float64 `json:"spent_usd"`
		} `json:"results"`
	}
	_, out = g.do("GET", "/admin/evals/runs/"+itoa(run.ID), nil, g.adminAuth...)
	if err := json.Unmarshal(out, &got); err != nil || got.Run.Status != "done" || got.Run.Done != 1 || len(got.Results) != 1 || got.Results[0].ReplaySessionID != "s-replay" || got.Run.SpentUSD <= 0 {
		t.Fatalf("the finished run: %v %s", err, out)
	}

	var cmp struct {
		Compared int `json:"compared_messages"`
		Messages []struct {
			N        int `json:"n"`
			Original struct {
				Measured   bool    `json:"measured"`
				TokensIn   int64   `json:"tokens_in"`
				CostUSD    float64 `json:"cost_usd"`
				DurationMs int64   `json:"duration_ms"`
				Peak       int64   `json:"peak_context_tokens"`
			} `json:"original"`
			Replay *struct {
				TokensIn   int64   `json:"tokens_in"`
				CostUSD    float64 `json:"cost_usd"`
				DurationMs int64   `json:"duration_ms"`
				Tools      []struct {
					Name   string `json:"name"`
					Calls  int    `json:"calls"`
					Tokens *int64 `json:"tokens"`
				} `json:"tools"`
			} `json:"replay"`
		} `json:"messages"`
	}
	_, out = g.do("GET", "/admin/evals/runs/"+itoa(run.ID)+"/cases/"+itoa(caseID), nil, g.adminAuth...)
	if err := json.Unmarshal(out, &cmp); err != nil || cmp.Compared != 1 || len(cmp.Messages) != 2 {
		t.Fatalf("the comparison: %v %s", err, out)
	}
	m := cmp.Messages[0]
	if !m.Original.Measured || m.Original.TokensIn != 1000 || m.Replay == nil || m.Replay.TokensIn != 400 || m.Replay.CostUSD >= m.Original.CostUSD {
		t.Fatalf("the first message beside its original: %s", out)
	}
	if m.Original.DurationMs != 3000 || m.Original.Peak != 1000 || m.Replay.DurationMs != 1800 || len(m.Replay.Tools) != 1 || m.Replay.Tools[0].Name != "find_deal" || m.Replay.Tools[0].Calls != 1 || m.Replay.Tools[0].Tokens != nil {
		t.Fatalf("each message says how long it took, its largest context and how often each tool ran, with no guessed size: %s", out)
	}
	if cmp.Messages[1].Replay != nil {
		t.Fatalf("a message the replay did not reach has no replay: %s", out)
	}

	_, out = g.do("GET", "/admin/experiments/eval-"+itoa(run.ID), nil, g.adminAuth...)
	var exp struct {
		Variants []struct {
			Variant string `json:"variant"`
		} `json:"variants"`
	}
	if err := json.Unmarshal(out, &exp); err != nil || len(exp.Variants) != 2 {
		t.Fatalf("the replay and its original join the run's experiment: %v %s", err, out)
	}

	_, out = g.do("GET", "/admin/evals/estimate?dataset_id="+itoa(ds.ID)+"&model=m1&from_message=2", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &est); err != nil || len(est.Cases) != 1 || est.Cases[0].Messages != 1 || est.Cases[0].TokensIn != 1000 {
		t.Fatalf("taken up at message 2, the estimate counts the messages that follow it: %v %s", err, out)
	}
	code, out = g.do("POST", "/admin/evals/runs", map[string]any{"dataset_id": ds.ID, "from_message": 2, "mode": "recorded", "budget_usd": 1}, g.adminAuth...)
	var later struct {
		ID          int64 `json:"id"`
		FromMessage int   `json:"from_message"`
	}
	if err := json.Unmarshal(out, &later); code != http.StatusCreated || err != nil || later.FromMessage != 2 {
		t.Fatalf("a run taken up at message 2: %d %s", code, out)
	}
	_, out = g.do("GET", "/admin/evals/runs/"+itoa(later.ID)+"/cases/"+itoa(caseID), nil, g.adminAuth...)
	cmp.Messages = nil
	if err := json.Unmarshal(out, &cmp); err != nil || len(cmp.Messages) != 1 || cmp.Messages[0].N != 2 {
		t.Fatalf("its messages keep the original's numbers: %v %s", err, out)
	}
	if code, _ := g.do("POST", "/admin/evals/runs/"+itoa(later.ID)+"/stop", nil, g.adminAuth...); code != 200 {
		t.Fatalf("stop: %d", code)
	}

	code, out = g.do("POST", "/admin/evals/runs", map[string]any{"dataset_id": ds.ID, "mode": "live", "budget_usd": 1}, g.adminAuth...)
	if code != http.StatusCreated {
		t.Fatalf("queue a second run: %d %s", code, out)
	}
	var queued struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(out, &queued)
	if code, out := g.do("POST", "/admin/evals/runs/"+itoa(queued.ID)+"/stop", nil, g.adminAuth...); code != 200 || !json.Valid(out) || !strings.Contains(string(out), `"status":"stopped"`) {
		t.Fatalf("a queued run stops at once: %d %s", code, out)
	}
	if code, _ := g.do("POST", "/v1/evals/claim", map[string]any{"runner": "staging"}, runner...); code != http.StatusNoContent {
		t.Fatalf("a stopped run was claimed: %d", code)
	}
}

func toolSpan(t *testing.T, session, tool string, tokens int64, at time.Time) []byte {
	t.Helper()
	sv := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	body, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{sv("service.name", "tide")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: []byte{0x0d, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, SpanId: []byte{0, 1, 2, 3, 4, 5, 6, 7}, Name: "tool " + tool,
			StartTimeUnixNano: uint64(at.UnixNano()), EndTimeUnixNano: uint64(at.Add(time.Millisecond).UnixNano()),
			Attributes: []*commonpb.KeyValue{sv("tide.session_id", session), sv("tide.app_id", "support"),
				{Key: "tide.tool.result_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: tokens}}}},
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}
