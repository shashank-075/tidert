package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const frozenCase = `{"format":"tide.case.v1","source":{"kind":"gateway","session_id":"orig-2","app_id":"assistant","complete":true},"turns":[
{"user":"Find the Blitz deal","steps":[{"tool":"mcp_crm__find_deal","call_id":"c1","args":"{\"venue\":\"Blitz\"}","result":"{\"deal_id\":\"42\"}"}],"answer":"Deal 42.","cost_usd":0.25},
{"user":"Draft the mail to them","steps":[{"tool":"mcp_crm__draft_mail","call_id":"c2","args":"{\"deal_id\":\"42\"}","result":"{\"status\":\"error\"}","error":true},{"tool":"mcp_crm__send","call_id":"c3","args":"{}","missed":true}],"answer":"I could not.","cost_usd":0.5}]}`

type fakeGateway struct {
	mu     sync.Mutex
	joined []map[string]any
	spend  float64
	reads  []string
}

func (f *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer gk" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.reads = append(f.reads, r.Method+" "+r.URL.Path)
	switch {
	case r.URL.Path == "/admin/datasets/7":
		fmt.Fprint(w, `{"id":7,"name":"Mail drafting"}`)
	case r.URL.Path == "/admin/datasets/7/cases" && r.URL.Query().Get("before") == "":
		fmt.Fprint(w, `{"items":[{"id":3,"session_id":"orig-3","title":"Just chat","events_bytes":0},{"id":2,"session_id":"orig-2","title":"Blitz mail","events_bytes":0}],"next_before":2}`)
	case r.URL.Path == "/admin/datasets/7/cases" && r.URL.Query().Get("before") == "2":
		fmt.Fprint(w, `{"items":[{"id":1,"session_id":"orig","title":"Follow up","events_bytes":900}]}`)
	case r.URL.Path == "/admin/datasets/7/cases/1/events":
		fmt.Fprint(w, recorded)
	case r.URL.Path == "/admin/datasets/7/cases/2":
		fmt.Fprintf(w, `{"case":{"id":2},"view":%s}`, frozenCase)
	case r.URL.Path == "/admin/datasets/7/cases/3":
		fmt.Fprint(w, `{"case":{"id":3},"view":{"format":"tide.case.v1","source":{"session_id":"orig-3"},"turns":[{"user":"Hello","answer":"Hi"}]}}`)
	case strings.HasPrefix(r.URL.Path, "/admin/usage/sessions/"):
		fmt.Fprintf(w, `{"summary":{"total_cost_usd":%g}}`, f.spend)
	case r.Method == "POST" && r.URL.Path == "/admin/experiments/dataset-7/sessions":
		var j map[string]any
		_ = json.NewDecoder(r.Body).Decode(&j)
		f.joined = append(f.joined, j)
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestEval_EveryCaseOfADatasetIsReplayedWithinTheBudgetAndJoinsTheExperiment(t *testing.T) {
	gw := &fakeGateway{}
	gsrv := httptest.NewServer(gw)
	defer gsrv.Close()
	rt := &fakeRuntime{}
	rsrv := httptest.NewServer(rt)
	defer rsrv.Close()
	args := []string{"-dataset", "7", "-gateway", gsrv.URL, "-gateway-key", "gk", "-runtime", rsrv.URL, "-token", "tok", "-price-in", "1", "-price-out", "4"}

	var out, errOut bytes.Buffer
	if code := runEval(args, &out, &errOut); code != 0 || len(rt.calls) != 0 {
		t.Fatalf("without -yes nothing may be sent: code %d, calls %v, %s", code, rt.calls, errOut.String())
	}
	plan := out.String()
	for _, want := range []string{
		"#7 Mail drafting, 3 cases",
		"#1      2 messages, 2 tool results (runtime recording), ~$3.4000  Follow up",
		"#2      2 messages, 2 tool results (gateway view), ~$0.7500  Blitz mail",
		"#3      1 messages, 0 tool results (gateway view), no estimate  Just chat",
		"tools       run for real",
		"about $4.15 for 2 of 3 cases that can run",
		"Nothing was sent",
	} {
		if !strings.Contains(plan, want) {
			t.Fatalf("the plan lacks %q:\n%s", want, plan)
		}
	}

	out.Reset()
	if code := runEval(append(args, "-mode", "recorded"), &out, &errOut); code != 0 || !strings.Contains(out.String(), "#3      skip  Just chat: no tool result was recorded") {
		t.Fatalf("a recorded replay of a conversation without tools would reach real systems: %s", out.String())
	}

	out.Reset()
	gw.spend = 0
	if code := runEval(append(args, "-budget", "1", "-yes"), &out, &errOut); code != 0 {
		t.Fatalf("eval: %d %s %s", code, out.String(), errOut.String())
	}
	if len(rt.sent) != 0 || !strings.Contains(out.String(), "Stopped before case 1") {
		t.Fatalf("a case that would pass the budget must not start: sent %v\n%s", rt.sent, out.String())
	}

	out.Reset()
	if code := runEval(append(args, "-budget", "4", "-yes"), &out, &errOut); code != 0 {
		t.Fatalf("eval: %d %s %s", code, out.String(), errOut.String())
	}
	if strings.Join(rt.sent, "|") != "Follow up with Blitz|Now Club Space" || !strings.Contains(out.String(), "Stopped before case 2") {
		t.Fatalf("the estimate of the replays already run counts until the gateway measures them: sent %v\n%s", rt.sent, out.String())
	}

	rt.sent, gw.joined, rt.loaded = nil, nil, nil
	out.Reset()
	if code := runEval(append(args, "-budget", "10", "-yes"), &out, &errOut); code != 0 {
		t.Fatalf("eval: %d %s %s", code, out.String(), errOut.String())
	}
	if strings.Join(rt.sent, "|") != "Follow up with Blitz|Now Club Space|Find the Blitz deal|Draft the mail to them|Hello" {
		t.Fatalf("every case that can run is replayed, oldest first: %v", rt.sent)
	}
	if len(rt.loaded) != 3 || !strings.Contains(rt.loaded[1], `"name":"mcp_crm__draft_mail"`) || !strings.Contains(rt.loaded[1], `"status":"errored"`) || strings.Contains(rt.loaded[1], "mcp_crm__send") || rt.loaded[2] != "" {
		t.Fatalf("a gateway case answers with its recorded results, failures included, and never with a result it did not see: %q", rt.loaded)
	}
	if len(gw.joined) != 3 || gw.joined[1]["source_session_id"] != "orig-2" || gw.joined[1]["variant"] != "replay" {
		t.Fatalf("experiment: %v", gw.joined)
	}
	if !strings.Contains(out.String(), "3 replayed, 0 failed, 0 skipped") || !strings.Contains(out.String(), "tool calls against the originals: fixed 3, not_called 3") {
		t.Fatalf("summary: %s", out.String())
	}
}
