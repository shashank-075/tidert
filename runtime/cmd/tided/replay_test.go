package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const recorded = `{"seq":1,"type":"session_started","session_id":"orig","app_id":"assistant"}
{"seq":2,"type":"user_message","session_id":"orig","app_id":"assistant","message":{"role":"user","content":"Follow up with Blitz"}}
{"seq":3,"type":"tool_call","session_id":"orig","tool":{"name":"mcp.find_deal","status":"pending"}}
{"seq":4,"type":"tool_result","session_id":"orig","tool":{"name":"mcp.find_deal","status":"completed","arguments":{"venue":"Blitz"},"parts":[{"type":"text","text":"deal 1"}]}}
{"seq":5,"type":"token_usage","session_id":"orig","cost":{"tokens_in":2000000,"tokens_out":100000}}
{"seq":6,"type":"user_message","session_id":"orig::agent::w1","message":{"role":"user","content":"a sub-agent's task, not the person's"}}
{"seq":7,"type":"tool_result","session_id":"orig::agent::w1","tool":{"name":"mcp.gmail_create_draft","status":"completed","arguments":{"to":"a@b.c"},"parts":[{"type":"text","text":"draft"}]}}
{"seq":8,"type":"user_message","session_id":"orig","message":{"role":"user","content":"Now Club Space"}}
{"seq":9,"type":"token_usage","session_id":"orig","cost":{"tokens_in":1000000,"tokens_out":0}}
`

type fakeRuntime struct {
	mu        sync.Mutex
	calls     []string
	recording string
	sent      []string
	approved  []string
	model     string
	modes     []string
	loaded    []string
	history   []string
	turn      int
}

func (f *fakeRuntime) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == "POST" && r.URL.Path == "/v1/conversations":
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		f.model, _ = req["model"].(string)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"id":"rep-1"}`)
	case r.Method == "POST" && r.URL.Path == "/v1/conversations/rep-1/replay/history":
		f.history = append(f.history, r.URL.Query().Get("before"))
		fmt.Fprint(w, `{"messages":1}`)
		case r.Method == "POST" && r.URL.Path == "/v1/conversations/rep-1/replay":
		f.recording = string(body)
		f.loaded = append(f.loaded, string(body))
		f.modes = append(f.modes, r.URL.Query().Get("mode"))
		fmt.Fprint(w, `{"tool_calls":2}`)
	case r.Method == "POST" && r.URL.Path == "/v1/conversations/rep-1/messages":
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		f.sent = append(f.sent, req["content"].(string))
		f.turn++
		w.WriteHeader(http.StatusAccepted)
	case r.Method == "GET" && r.URL.Path == "/v1/conversations/rep-1/events":
		w.Header().Set("Content-Type", "text/event-stream")
		if f.turn == 1 && len(f.approved) == 0 {
			fmt.Fprint(w, "id: 10\nevent: approval.requested\ndata: {\"id\":\"ap-1\",\"seq\":10}\n\n")
			return
		}
		fmt.Fprintf(w, "id: %d\nevent: turn.ended\ndata: {\"seq\":%d}\n\n", 20+f.turn, 20+f.turn)
	case r.Method == "POST" && r.URL.Path == "/v1/conversations/rep-1/approvals/ap-1":
		f.approved = append(f.approved, string(body))
	case r.Method == "GET" && r.URL.Path == "/v1/conversations/rep-1/replay":
		if f.modes[len(f.modes)-1] == "live" {
			fmt.Fprint(w, `{"mode":"live","matches":{"live":2},"verdicts":{"fixed":1,"not_called":1},"calls":[{"tool":"mcp.gmail_create_draft","args":"{}","original":{"status":"errored","error":"Write this mail in English"},"replay":{"status":"completed"},"verdict":"fixed"},{"tool":"mcp.find_deal","args":"{\"venue\":\"Blitz\"}","original":{"status":"completed"},"verdict":"not_called"}]}`)
			return
		}
		fmt.Fprint(w, `{"mode":"recorded","matches":{"exact":1,"diverged":1}}`)
	case r.Method == "DELETE" && r.URL.Path == "/v1/conversations/rep-1/replay":
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestReplay_ACommandRunsTheOriginalMessagesAgainstItsRecordingAndJoinsTheExperiment(t *testing.T) {
	dir := t.TempDir()
	events := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(events, []byte(recorded), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntime{}
	srv := httptest.NewServer(rt)
	defer srv.Close()
	var joined map[string]any
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/experiments/new-model/sessions" || r.Header.Get("Authorization") != "Bearer gk" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&joined)
		w.WriteHeader(http.StatusCreated)
	}))
	defer gw.Close()

	var out, errOut bytes.Buffer
	args := []string{"-events", events, "-runtime", srv.URL, "-token", "tok", "-model", "openai/gpt-6-luna", "-price-in", "1", "-price-out", "4", "-experiment", "new-model", "-gateway", gw.URL, "-gateway-key", "gk"}
	if code := runReplay(args, &out, &errOut); code != 0 || len(rt.calls) != 0 {
		t.Fatalf("without -yes nothing may be sent: code %d, calls %v, %s", code, rt.calls, errOut.String())
	}
	if !strings.Contains(out.String(), "2 of 2 user messages") || !strings.Contains(out.String(), "about $3.40") || !strings.Contains(out.String(), "Nothing was sent") {
		t.Fatalf("plan: %s", out.String())
	}
	out.Reset()
	if code := runReplay(append(args[:len(args):len(args)], "-turns", "1"), &out, &errOut); code != 0 || !strings.Contains(out.String(), "2000000 input and 100000 output tokens for these messages") || !strings.Contains(out.String(), "about $2.40") {
		t.Fatalf("the estimate of the first message counts only its own tokens: %s", out.String())
	}

	out.Reset()
	if code := runReplay(append(args[:len(args):len(args)], "-from", "2"), &out, &errOut); code != 0 || !strings.Contains(out.String(), "messages 2 to 2 of 2") || !strings.Contains(out.String(), "1000000 input and 0 output tokens for these messages") || !strings.Contains(out.String(), "about $1.00") {
		t.Fatalf("taken up at message 2, the estimate counts only the messages sent: %s", out.String())
	}
	if code := runReplay(append(args[:len(args):len(args)], "-from", "3"), &out, &errOut); code != 2 {
		t.Fatalf("a message past the last: %d", code)
	}
	out.Reset()
	if code := runReplay(append(args[:len(args):len(args)], "-from", "2", "-yes"), &out, &errOut); code != 0 || strings.Join(rt.history, ",") != "2" || strings.Join(rt.sent, "|") != "Now Club Space" {
		t.Fatalf("taken up at message 2: history %v, sent %v, %s", rt.history, rt.sent, errOut.String())
	}
	rt.sent, rt.history, rt.turn, rt.approved, rt.modes = nil, nil, 0, nil, nil

	out.Reset()
	if code := runReplay(append(args, "-yes"), &out, &errOut); code != 0 {
		t.Fatalf("replay: %d %s", code, errOut.String())
	}
	if rt.model != "openai/gpt-6-luna" {
		t.Fatalf("the replay model was not asked for: %q", rt.model)
	}
	if strings.Count(rt.recording, "\n") != 2 || !strings.Contains(rt.recording, "deal 1") || !strings.Contains(rt.recording, "draft") || strings.Contains(rt.recording, "user_message") {
		t.Fatalf("the recording must hold every tool result, sub-agents' included, and nothing else: %q", rt.recording)
	}
	if strings.Join(rt.sent, "|") != "Follow up with Blitz|Now Club Space" {
		t.Fatalf("only the person's messages are replayed, in order: %v", rt.sent)
	}
	if len(rt.approved) != 1 || !strings.Contains(rt.approved[0], `"approve"`) {
		t.Fatalf("approvals: %v", rt.approved)
	}
	if rt.calls[len(rt.calls)-1] != "DELETE /v1/conversations/rep-1/replay" {
		t.Fatalf("the recording is not released: %v", rt.calls)
	}
	if joined["session_id"] != "rep-1" || joined["variant"] != "openai/gpt-6-luna" || joined["source_session_id"] != "orig" {
		t.Fatalf("experiment: %v", joined)
	}
	if len(rt.modes) != 1 || rt.modes[0] != "live" {
		t.Fatalf("a replay runs the tools for real unless asked otherwise: %v", rt.modes)
	}
	for _, want := range []string{
		"tool calls against the original: fixed 1, not_called 1",
		`fixed          mcp.gmail_create_draft: failed with "Write this mail in English", now completed`,
		`not called     mcp.find_deal {"venue":"Blitz"} (the original called it)`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the live comparison lacks %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	if code := runReplay(append(args, "-mode", "recorded", "-yes"), &out, &errOut); code != 0 || rt.modes[1] != "recorded" || !strings.Contains(out.String(), "tool answers: diverged 1, exact 1") {
		t.Fatalf("recorded: %d %v %s", code, rt.modes, out.String())
	}
	if code := runReplay(append(args, "-mode", "dry"), &out, &errOut); code != 2 {
		t.Fatalf("an unknown mode must be refused: %d", code)
	}
}
