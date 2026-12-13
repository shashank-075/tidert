package app

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestDatasets_AConversationOfAnyAgentFrameworkIsFrozenAsATestCase(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.Traces.Enabled, c.Traces.Content, c.Traces.ContentQueue, c.Traces.ContentMaxBytes = true, true, 64, 1<<16
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	user := bearer(id.token(t, "c1"))

	up.reply = func(w http.ResponseWriter, body map[string]any) {
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		message := map[string]any{"role": "assistant"}
		switch {
		case strings.Contains(asText(last["content"]), "Summarize"):
			message["content"] = "Summary of the conversation."
		case last["role"] == "user" && strings.Contains(asText(last["content"]), "Blitz"):
			message["tool_calls"] = []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "find_deal", "arguments": `{"venue":"Blitz"}`}}}
		case last["role"] == "user":
			message["tool_calls"] = []any{map[string]any{"id": "call_2", "type": "function", "function": map[string]any{"name": "draft_mail", "arguments": `{"deal_id":"42"}`}}}
		case strings.Contains(asText(last["content"]), "error"):
			message["content"] = "I could not draft it: the contact's language is unknown."
		default:
			message["content"] = "Deal 42 is the Blitz show."
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion", "model": "gpt-4o",
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110}})
	}
	call := func(trace string, msgs []any, extra ...string) {
		t.Helper()
		h := append(append([]string{}, user...), "X-Runtime-Session-Id", "s-dataset", "traceparent", "00-"+trace+"-00000000000000a1-01")
		h = append(h, extra...)
		if code, out := g.do("POST", "/v1/chat/completions", map[string]any{"model": "m1", "messages": msgs}, h...); code != 200 {
			t.Fatalf("chat: %d %s", code, out)
		}
	}
	turn1, turn2 := strings.Repeat("1a", 16), strings.Repeat("2b", 16)
	system := map[string]any{"role": "system", "content": "You help a booking agency."}
	ask1 := map[string]any{"role": "user", "content": "Find the Blitz deal"}
	toolCall1 := map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "find_deal", "arguments": `{"venue":"Blitz"}`}}}}
	result1 := map[string]any{"role": "tool", "tool_call_id": "call_1", "content": `{"deal_id":"42","venue":"Blitz"}`}
	answer1 := map[string]any{"role": "assistant", "content": "Deal 42 is the Blitz show."}
	ask2 := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Draft the mail to them"}}}
	toolCall2 := map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_2", "type": "function", "function": map[string]any{"name": "draft_mail", "arguments": `{"deal_id":"42"}`}}}}
	result2 := map[string]any{"role": "tool", "tool_call_id": "call_2", "content": `{"status":"error","error":{"message":"Write this mail in English"}}`}

	call(turn1, []any{system, ask1})
	call(turn1, []any{system, ask1, toolCall1, result1})
	call(turn2, []any{system, ask1, toolCall1, result1, answer1, ask2})
	call(turn2, []any{system, map[string]any{"role": "user", "content": "Summarize this conversation"}}, "X-Runtime-Agent-Role", "compaction")
	call(turn2, []any{system, ask1, toolCall1, result1, answer1, ask2, toolCall2, result2})

	eventually(t, "the five calls and their content", func() bool {
		stored := 0
		for _, trace := range []string{turn1, turn2} {
			_, out := g.do("GET", "/admin/traces/"+trace, nil, g.adminAuth...)
			var d struct {
				Spans []struct {
					SpanID string `json:"span_id"`
				} `json:"spans"`
			}
			_ = json.Unmarshal(out, &d)
			for _, sp := range d.Spans {
				if code, _ := g.do("GET", "/admin/traces/"+trace+"/content/"+sp.SpanID, nil, g.adminAuth...); code == 200 {
					stored++
				}
			}
		}
		return stored == 5
	})

	code, out := g.do("POST", "/admin/datasets", map[string]any{"name": "Mail drafting", "description": "Mails the agent could not draft"}, g.adminAuth...)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, out)
	}
	var ds struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(out, &ds)
	if code, _ := g.do("POST", "/admin/datasets", map[string]any{"name": "Mail drafting"}, g.adminAuth...); code != http.StatusConflict {
		t.Fatalf("a second dataset with the same name: %d", code)
	}
	path := "/admin/datasets/" + itoa(ds.ID)

	type caseInfo struct {
		ID        int64    `json:"id"`
		SessionID string   `json:"session_id"`
		Title     string   `json:"title"`
		Reason    string   `json:"reason"`
		Turns     int      `json:"turns"`
		ToolCalls int      `json:"tool_calls"`
		Complete  bool     `json:"complete"`
		Gaps      []string `json:"gaps"`
	}
	code, out = g.do("POST", path+"/cases", map[string]any{"trace_id": turn2, "reason": "failure", "note": "draft_mail refused"}, g.adminAuth...)
	if code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, out)
	}
	var added caseInfo
	_ = json.Unmarshal(out, &added)
	if added.ToolCalls != 2 {
		t.Fatalf("the tool calls: %+v", added)
	}
	if added.SessionID != "s-dataset" || added.Reason != "failure" || added.Turns != 2 || !added.Complete || added.Title != "Find the Blitz deal" || len(added.Gaps) != 0 {
		t.Fatalf("the case: %+v", added)
	}
	if code, _ := g.do("POST", path+"/cases", map[string]any{"session_id": "s-dataset", "reason": "failure"}, g.adminAuth...); code != http.StatusConflict {
		t.Fatalf("the same conversation twice: %d", code)
	}

	var got struct {
		View struct {
			Format string `json:"format"`
			Source struct {
				Kind     string   `json:"kind"`
				Models   []string `json:"models"`
				Complete bool     `json:"complete"`
			} `json:"source"`
			Turns []struct {
				TraceID    string `json:"trace_id"`
				User       string `json:"user"`
				Answer     string `json:"answer"`
				ModelCalls int    `json:"model_calls"`
				Steps      []struct {
					Tool   string `json:"tool"`
					Args   string `json:"args"`
					Result string `json:"result"`
					Error  bool   `json:"error"`
				} `json:"steps"`
			} `json:"turns"`
		} `json:"view"`
	}
	_, out = g.do("GET", path+"/cases/"+itoa(added.ID), nil, g.adminAuth...)
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	v := got.View
	if v.Format != "tide.case.v1" || v.Source.Kind != "gateway" || !v.Source.Complete || len(v.Source.Models) != 1 || len(v.Turns) != 2 {
		t.Fatalf("the view: %s", out)
	}
	first, second := v.Turns[0], v.Turns[1]
	if first.TraceID != turn1 || first.User != "Find the Blitz deal" || first.Answer != "Deal 42 is the Blitz show." || first.ModelCalls != 2 ||
		len(first.Steps) != 1 || first.Steps[0].Tool != "find_deal" || first.Steps[0].Args != `{"venue":"Blitz"}` || !strings.Contains(first.Steps[0].Result, `"deal_id":"42"`) || first.Steps[0].Error {
		t.Fatalf("the first turn: %+v", first)
	}
	if second.User != "Draft the mail to them" || !strings.HasPrefix(second.Answer, "I could not draft it") || second.ModelCalls != 2 ||
		len(second.Steps) != 1 || second.Steps[0].Tool != "draft_mail" || !second.Steps[0].Error {
		t.Fatalf("the second turn, without the compaction call: %+v", second)
	}

	events := "{\"type\":\"turn.started\"}\n{\"type\":\"turn.ended\"}\n"
	if code, out := putRaw(t, g, path+"/cases/"+itoa(added.ID)+"/events", events, g.adminAuth...); code != 200 || !strings.Contains(string(out), `"events_bytes":`+itoa(int64(len(events)))) {
		t.Fatalf("upload the runtime's recording: %d %s", code, out)
	}
	if code, out := g.do("GET", path+"/cases/"+itoa(added.ID)+"/events", nil, g.adminAuth...); code != 200 || string(out) != events {
		t.Fatalf("read the runtime's recording back: %d %q", code, out)
	}

	var list struct {
		Datasets []struct {
			Name       string `json:"name"`
			Cases      int    `json:"cases"`
			Complete   int    `json:"complete_cases"`
			WithEvents int    `json:"cases_with_events"`
		} `json:"datasets"`
	}
	_, out = g.do("GET", "/admin/datasets", nil, g.adminAuth...)
	if err := json.Unmarshal(out, &list); err != nil || len(list.Datasets) != 1 || list.Datasets[0].Cases != 1 || list.Datasets[0].Complete != 1 || list.Datasets[0].WithEvents != 1 {
		t.Fatalf("the list: %v %s", err, out)
	}
	if code, _ := g.do("GET", "/admin/datasets", nil, user...); code != http.StatusForbidden {
		t.Fatalf("a non-admin read the datasets: %d", code)
	}
	if code, _ := g.do("DELETE", path, nil, g.adminAuth...); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := g.do("GET", path+"/cases/"+itoa(added.ID), nil, g.adminAuth...); code != http.StatusNotFound {
		t.Fatalf("a deleted dataset's case: %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func putRaw(t *testing.T, g *gateway, path, body string, headers ...string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest("PUT", g.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-ndjson")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func asText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}
